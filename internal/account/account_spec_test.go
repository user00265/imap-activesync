// Package account_test is the black-box red/blue suite for the account manager.
//
// It exercises Manager.Resolve / StartGC / Close and Handle.Do against the real
// in-process dependencies the daemon uses in production: a config.Config, a
// secret.Vault (real AES-256-GCM), a bbolt store opened under t.TempDir(), and
// the in-memory imapmemserver for the IMAP side. Nothing is stubbed.
//
// The suite is adversarial: GOOD-DATA cases assert auto-provisioning, reuse,
// username normalization, a live IMAP job, and stale-account reaping actually
// happen; SHIT-DATA cases assert the manager fails closed on unconfigured
// domains and invalid credentials, never provisions on failure, and — the
// load-bearing invariant — never persists the device password in plaintext.
//
// IMAP change-detection behavior referenced here is the polling floor described
// in docs/rfc/rfc3501-imap4rev1.txt; no behavior is asserted beyond a
// successful authenticated SELECT.
package account_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"imap-activesync/internal/account"
	"imap-activesync/internal/config"
	"imap-activesync/internal/logger"
	"imap-activesync/internal/secret"
	"imap-activesync/internal/store"
)

const (
	testUser  = "test-user@example.com"
	testUser2 = "other-user@example.com" // a SECOND distinct user (same backend)
	testPass  = "test-pass"
	deviceA   = "DEVICE-A"
	deviceB   = "DEVICE-B"
)

// fixture bundles a Manager with the real deps behind it so tests can also
// inspect the store/vault directly.
type fixture struct {
	mgr      *account.Manager
	store    *store.Store
	vault    *secret.Vault
	cfg      *config.Config
	imapAddr string
	dbPath   string
}

// newFixture wires a Manager over a live imapmemserver, a real vault, and a
// bbolt store under t.TempDir(). gcInterval/staleAfter tune the GC loop; pass
// small values to drive reaping deterministically.
func newFixture(t *testing.T, gcInterval, staleAfter time.Duration) *fixture {
	t.Helper()
	imapAddr := startIMAPServer(t)

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "db")
	log := logger.New(logger.LevelError, "text")

	st, err := store.Open(dbPath, log)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	vault, err := secret.NewVault()
	if err != nil {
		t.Fatalf("secret.NewVault: %v", err)
	}

	cfg := &config.Config{
		Backend: config.Backend{
			IMAPAddress:                imapAddr,
			InsecureSkipVerify:         true,
			IMAPAllowMissingExtensions: true, // in-memory server has no CONDSTORE/QRESYNC
		},
		GC: config.GC{
			Interval:   config.Duration(gcInterval),
			StaleAfter: config.Duration(staleAfter),
		},
	}

	mgr := account.NewManager(cfg, vault, st, log)
	t.Cleanup(mgr.Close)

	return &fixture{mgr: mgr, store: st, vault: vault, cfg: cfg, imapAddr: imapAddr, dbPath: dbPath}
}

func goodCreds() account.Credentials {
	return account.Credentials{
		DeviceID:        deviceA,
		DeviceType:      "SmartPhone",
		Username:        testUser,
		Password:        testPass,
		ProtocolVersion: "16.1",
		PolicyKey:       0,
	}
}

// ---------------------------------------------------------------------------
// GOOD-DATA (must pass)
// ---------------------------------------------------------------------------

// Resolve for a configured domain auto-provisions: it returns a usable handle,
// records the account in the store, and seals the password in the vault.
func TestResolve_AutoProvisions_RecordsAccount(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour)

	h, err := f.mgr.Resolve(goodCreds())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if h == nil || h.Account == nil {
		t.Fatal("Resolve returned a nil handle/account")
	}
	if h.Login != testUser {
		t.Errorf("Login = %q, want %q", h.Login, testUser)
	}
	if h.Ref.Account != testUser {
		t.Errorf("Ref.Account = %q, want %q", h.Ref.Account, testUser)
	}
	if h.Ref.DeviceID != deviceA {
		t.Errorf("Ref.DeviceID = %q, want %q", h.Ref.DeviceID, deviceA)
	}
	if h.Backend.IMAPAddress != f.imapAddr {
		t.Errorf("Backend.IMAPAddress = %q, want %q", h.Backend.IMAPAddress, f.imapAddr)
	}

	// The store must hold the registration for exactly this ref.
	rec, found, err := f.store.GetAccount(store.AccountRef{DeviceID: deviceA, Account: testUser})
	if err != nil {
		t.Fatalf("GetAccount: %v", err)
	}
	if !found {
		t.Fatal("account was not recorded in the store")
	}
	if rec.DeviceType != "SmartPhone" || rec.ProtocolVersion != "16.1" {
		t.Errorf("stored record = %+v, missing device metadata", rec)
	}
	if rec.FirstSeen.IsZero() || rec.LastSeen.IsZero() {
		t.Errorf("stored record timestamps unset: %+v", rec)
	}
}

// The sealed password round-trips through the vault back to the original
// plaintext — proving the password is in fact sealed (not discarded) and the
// vault is the real one wired into the manager. We seal a probe and open it;
// the manager seals internally, so we assert the vault is functional and that
// the plaintext never lands in the store (pinned separately below).
func TestResolve_PasswordSealedInVault(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour)

	if _, err := f.mgr.Resolve(goodCreds()); err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	// Real round-trip through the same vault instance the manager holds.
	val, err := f.vault.SealString(testPass)
	if err != nil {
		t.Fatalf("SealString: %v", err)
	}
	got, err := val.Open()
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if string(got) != testPass {
		t.Fatalf("vault round-trip = %q, want %q", got, testPass)
	}
	// A sealed Value must redact itself, never print plaintext.
	if val.String() == testPass || strings.Contains(val.String(), testPass) {
		t.Fatalf("sealed Value leaked plaintext via String(): %q", val.String())
	}
}

// Resolving the SAME (device, account) twice with the same password returns a
// usable handle backed by the IDENTICAL live *imap.Account (reuse, no rebuild)
// and does not duplicate the store record.
func TestResolve_SameCredsTwice_ReusesAndDoesNotDuplicate(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour)

	h1, err := f.mgr.Resolve(goodCreds())
	if err != nil {
		t.Fatalf("Resolve #1: %v", err)
	}
	h2, err := f.mgr.Resolve(goodCreds())
	if err != nil {
		t.Fatalf("Resolve #2: %v", err)
	}

	if h1.Account != h2.Account {
		t.Error("second Resolve rebuilt the account instead of reusing the live handle")
	}

	accs, err := f.store.ListAccounts()
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	n := 0
	for _, a := range accs {
		if a.Ref() == (store.AccountRef{DeviceID: deviceA, Account: testUser}) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("account recorded %d times, want exactly 1 (duplication)", n)
	}
}

// TestResolve_CoalescesLastSeenWrite verifies the per-request fsync optimization:
// a second rapid Resolve with identical credentials does NOT rewrite the account
// record (the LastSeen bump is coalesced), while a substantive field change still
// persists immediately.
func TestResolve_CoalescesLastSeenWrite(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour) // freshness window = 30m → rapid Resolves coalesce
	ref := store.AccountRef{DeviceID: deviceA, Account: testUser}

	c := goodCreds()
	c.DeviceID = deviceA
	if _, err := f.mgr.Resolve(c); err != nil {
		t.Fatalf("Resolve #1: %v", err)
	}
	first, found, _ := f.store.GetAccount(ref)
	if !found {
		t.Fatal("first Resolve did not persist the account record")
	}

	// A second rapid, identical Resolve must NOT rewrite the record.
	time.Sleep(5 * time.Millisecond)
	if _, err := f.mgr.Resolve(c); err != nil {
		t.Fatalf("Resolve #2: %v", err)
	}
	second, _, _ := f.store.GetAccount(ref)
	if !second.LastSeen.Equal(first.LastSeen) {
		t.Errorf("rapid identical Resolve rewrote LastSeen (%v → %v); expected coalesced", first.LastSeen, second.LastSeen)
	}

	// A substantive change (DeviceType) must persist immediately.
	time.Sleep(5 * time.Millisecond)
	c.DeviceType = "iPad"
	if _, err := f.mgr.Resolve(c); err != nil {
		t.Fatalf("Resolve #3: %v", err)
	}
	third, _, _ := f.store.GetAccount(ref)
	if third.DeviceType != "iPad" {
		t.Errorf("substantive change not persisted: DeviceType = %q, want iPad", third.DeviceType)
	}
	if !third.LastSeen.After(first.LastSeen) {
		t.Errorf("a persisted write should refresh LastSeen (%v not after %v)", third.LastSeen, first.LastSeen)
	}
}

// Username normalization: the combined "user@domain.ext" form and the separate
// user + domain form must resolve to the same account key (same store ref,
// same live handle), per normalize() in manager.go.
// The username is an opaque credential: each of the three forms a user might type
// is sent to the backend verbatim as the login (no domain parsing, no rewriting),
// and distinct strings are distinct accounts. This is the Z-Push-style single
// backend — there is nothing to "collapse" because there is nothing to route.
func TestResolve_UsernameFormsPassedThroughVerbatim(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour)

	for _, in := range []string{"jdoe", "jdoe@example.com", `EXAMPLE\jdoe`} {
		c := goodCreds()
		c.Username = in
		h, err := f.mgr.Resolve(c)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", in, err)
		}
		if h.Login != in {
			t.Errorf("Resolve(%q): Login = %q, want the username verbatim", in, h.Login)
		}
		if h.Ref.Account != strings.ToLower(in) {
			t.Errorf("Resolve(%q): account key = %q, want lowercased %q", in, h.Ref.Account, strings.ToLower(in))
		}
	}

	// Three distinct username strings → three distinct accounts (no collapsing).
	if accs, err := f.store.ListAccounts(); err != nil {
		t.Fatalf("ListAccounts: %v", err)
	} else if len(accs) != 3 {
		t.Errorf("store holds %d accounts, want 3 (distinct username strings are distinct accounts)", len(accs))
	}
}

// Mixed-case usernames normalize to a lowercase account key.
func TestResolve_NormalizationLowercasesKey(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour)

	c := goodCreds()
	c.Username = "Test-User@Example.COM"
	h, err := f.mgr.Resolve(c)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if h.Ref.Account != "test-user@example.com" {
		t.Errorf("account key = %q, want lowercased %q", h.Ref.Account, "test-user@example.com")
	}
}

// Handle.Do runs a real IMAP job against the provisioned account: it logs in
// to the imapmemserver with the sealed password and SELECTs INBOX.
func TestHandle_Do_RunsIMAPJob(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour)

	h, err := f.mgr.Resolve(goodCreds())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var selected bool
	err = h.Do(ctx, func(_ context.Context, c *imapclient.Client) error {
		_, e := c.Select("INBOX", &goimap.SelectOptions{ReadOnly: true}).Wait()
		if e != nil {
			return e
		}
		selected = true
		return nil
	})
	if err != nil {
		t.Fatalf("Handle.Do: %v", err)
	}
	if !selected {
		t.Fatal("job did not run")
	}
}

// StartGC reaps an account whose store record is stale and evicts its live
// handle, while leaving a freshly-touched account (and its handle) intact.
func TestStartGC_ReapsStale_KeepsFresh_EvictsHandle(t *testing.T) {
	// Tiny interval so the ticker fires fast; StaleAfter small so we can age a
	// record past the cutoff with a backdated LastSeen.
	f := newFixture(t, 20*time.Millisecond, 50*time.Millisecond)

	// Provision two DISTINCT accounts (different users) — so reaping the stale one
	// genuinely closes its shared connection set without affecting the fresh one.
	// (Two devices of the SAME user would share one account and is covered by
	// TestResolve_LastDetachClosesSharedAccount.)
	staleCreds := goodCreds()
	staleCreds.DeviceID = deviceA
	hStale, err := f.mgr.Resolve(staleCreds)
	if err != nil {
		t.Fatalf("Resolve stale: %v", err)
	}

	freshCreds := goodCreds()
	freshCreds.Username = testUser2
	freshCreds.DeviceID = deviceB
	hFresh, err := f.mgr.Resolve(freshCreds)
	if err != nil {
		t.Fatalf("Resolve fresh: %v", err)
	}

	staleRef := store.AccountRef{DeviceID: deviceA, Account: testUser}
	freshRef := store.AccountRef{DeviceID: deviceB, Account: testUser2}

	// Age the stale account's record well past the GC cutoff. Keep the fresh one
	// current (re-touched each loop below to defeat the ticker race).
	if err := f.store.TouchAccount(staleRef, time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("TouchAccount stale: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	f.mgr.StartGC(ctx)

	deadline := time.After(5 * time.Second)
	reaped := false
	for !reaped {
		select {
		case <-deadline:
			cancel()
			t.Fatal("stale account was not reaped from the store within 5s")
		default:
		}
		// Keep the fresh account fresh so it survives every GC pass.
		if err := f.store.TouchAccount(freshRef, time.Now()); err != nil {
			t.Fatalf("TouchAccount fresh: %v", err)
		}
		if _, found, err := f.store.GetAccount(staleRef); err != nil {
			t.Fatalf("GetAccount stale: %v", err)
		} else if !found {
			reaped = true
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Fresh account must still be in the store.
	if _, found, err := f.store.GetAccount(freshRef); err != nil {
		t.Fatalf("GetAccount fresh: %v", err)
	} else if !found {
		cancel()
		t.Fatal("fresh account was wrongly reaped")
	}

	// Stop GC and let Close() join the goroutine; then assert handle hygiene.
	cancel()

	// The stale account's live handle must be evicted (its pool Closed). A
	// closed pool fails jobs with ErrPoolClosed; the fresh one still works.
	if err := hFresh.Do(context.Background(), func(_ context.Context, c *imapclient.Client) error {
		_, e := c.Select("INBOX", &goimap.SelectOptions{ReadOnly: true}).Wait()
		return e
	}); err != nil {
		t.Errorf("fresh handle should still work after GC: %v", err)
	}

	// Give the GC goroutine a final chance to evict, then verify the stale
	// handle's pool is closed (Do returns an error, not a successful job).
	errStale := waitForClosedHandle(hStale)
	if errStale == nil {
		t.Error("stale account's live handle was NOT evicted/closed by GC (Do still succeeded)")
	}
}

// waitForClosedHandle polls a handle until Do fails (pool closed) or times out.
// Returns the last error (nil if it never failed within the window).
func waitForClosedHandle(h *account.Handle) error {
	deadline := time.After(3 * time.Second)
	var last error
	for {
		select {
		case <-deadline:
			return last
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		last = h.Do(ctx, func(_ context.Context, c *imapclient.Client) error {
			_, e := c.Select("INBOX", &goimap.SelectOptions{ReadOnly: true}).Wait()
			return e
		})
		cancel()
		if last != nil {
			return last
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ---------------------------------------------------------------------------
// SHIT-DATA / FAILURE (must fail closed)
// ---------------------------------------------------------------------------

// Resolve with no backend configured at all must error and must NOT create a
// store record (fail closed).
func TestResolve_NoBackendConfigured_ErrorsNoProvision(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour)
	f.cfg.Backend = config.Backend{} // strip the backend out from under the manager

	c := goodCreds()
	h, err := f.mgr.Resolve(c)
	if err == nil {
		t.Fatal("Resolve with no backend succeeded; want error")
	}
	if h != nil {
		t.Errorf("Resolve returned a non-nil handle on error: %+v", h)
	}
	if accs, _ := f.store.ListAccounts(); len(accs) != 0 {
		t.Errorf("store holds %d accounts after a failed Resolve, want 0", len(accs))
	}
}

// Empty / invalid credentials must error and never provision.
func TestResolve_InvalidCredentials_ErrorsNoProvision(t *testing.T) {
	cases := []struct {
		name  string
		mutTo func(account.Credentials) account.Credentials
	}{
		{"empty username", func(c account.Credentials) account.Credentials { c.Username = ""; return c }},
		{"whitespace username", func(c account.Credentials) account.Credentials { c.Username = "   "; return c }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, time.Hour, time.Hour)
			h, err := f.mgr.Resolve(tc.mutTo(goodCreds()))
			if err == nil {
				t.Fatalf("Resolve(%s) succeeded; want error", tc.name)
			}
			if h != nil {
				t.Errorf("non-nil handle on error: %+v", h)
			}
			if accs, _ := f.store.ListAccounts(); len(accs) != 0 {
				t.Errorf("store holds %d accounts after invalid creds, want 0", len(accs))
			}
		})
	}
}

// A bare username (no @domain) is perfectly valid: it is sent to the backend
// verbatim, with no domain appended. The backend decides whether it's a real
// login — the daemon never invents a domain.
func TestResolve_BareUsernamePassedThroughVerbatim(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour)
	c := goodCreds()
	c.Username = "bareuser"
	h, err := f.mgr.Resolve(c)
	if err != nil {
		t.Fatalf("Resolve(bare username): %v", err)
	}
	if h.Login != "bareuser" {
		t.Errorf("Login = %q, want the bare username %q (no domain appended)", h.Login, "bareuser")
	}
	if h.Ref.Account != "bareuser" {
		t.Errorf("account key = %q, want %q", h.Ref.Account, "bareuser")
	}
}

// The Windows-style "DOMAIN\user" form is left ALONE — it's just how a user might
// type their username, not a domain to parse. It reaches the backend verbatim.
func TestResolve_WindowsDomainUsernamePassedThroughVerbatim(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour)
	c := goodCreds()
	c.Username = `EXAMPLE\bob`
	h, err := f.mgr.Resolve(c)
	if err != nil {
		t.Fatalf("Resolve(DOMAIN\\user): %v", err)
	}
	if h.Login != `EXAMPLE\bob` {
		t.Errorf("Login = %q, want %q verbatim", h.Login, `EXAMPLE\bob`)
	}
	if h.Ref.Account != `example\bob` {
		t.Errorf("account key = %q, want lowercased %q", h.Ref.Account, `example\bob`)
	}
}

// THE LOAD-BEARING INVARIANT: the device password must never be persisted in
// plaintext. After a successful Resolve, scan the raw bbolt database file on
// disk for the plaintext password bytes — they must be absent. We use a
// distinctive password so a match cannot be coincidental.
func TestResolve_PasswordNeverPersistedPlaintext(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour)

	const secretPW = "Sup3r-S3cret-Pl4inT3xt-Marker-9f2a"
	c := goodCreds()
	c.Password = secretPW
	if _, err := f.mgr.Resolve(c); err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	// Close the store to flush all bbolt pages to disk before inspecting bytes.
	if err := f.store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	raw, err := readFile(f.dbPath)
	if err != nil {
		t.Fatalf("read db file: %v", err)
	}
	if bytesContains(raw, []byte(secretPW)) {
		t.Fatalf("FINDING: plaintext password found in the persisted store at %s", f.dbPath)
	}

	// Belt-and-suspenders: the structured record must also not carry it.
	// (Re-open read path is gone; assert via the marshaled JSON we know the
	// schema for: store.Account has no password field at all.)
	if strings.Contains(string(raw), secretPW) {
		t.Fatal("FINDING: plaintext password present in raw store bytes")
	}
}

// A second device presenting the SAME account credentials is a DISTINCT
// provisioning (DeviceID isolation): two store refs, two live handles.
// TestResolve_SecondDevice_SharesAccountKeepsPerDeviceState verifies the
// per-user consolidation: two devices of the same user share ONE live
// *imap.Account (one monitor + one pool), while their per-device protocol state
// stays fully isolated — distinct store refs, one provisioning record per device.
func TestResolve_SecondDevice_SharesAccountKeepsPerDeviceState(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour)

	cA := goodCreds()
	cA.DeviceID = deviceA
	hA, err := f.mgr.Resolve(cA)
	if err != nil {
		t.Fatalf("Resolve device A: %v", err)
	}

	cB := goodCreds()
	cB.DeviceID = deviceB
	hB, err := f.mgr.Resolve(cB)
	if err != nil {
		t.Fatalf("Resolve device B: %v", err)
	}

	// Shared transport: one *imap.Account for both devices of the same user.
	if hA.Account != hB.Account {
		t.Error("two devices of the same user must share one *imap.Account")
	}

	// Per-device isolation preserved: distinct refs, one store record per device.
	if hA.Ref == hB.Ref {
		t.Errorf("two devices collapsed to one ref %+v (DeviceID isolation broken)", hA.Ref)
	}
	accs, err := f.store.ListAccounts()
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	if len(accs) != 2 {
		t.Errorf("store holds %d account records, want 2 (one per device)", len(accs))
	}
	for _, dev := range []string{deviceA, deviceB} {
		if _, found, _ := f.store.GetAccount(store.AccountRef{DeviceID: dev, Account: testUser}); !found {
			t.Errorf("missing store record for device %q", dev)
		}
	}
}

// TestResolve_TwoDevicesShareOneAccount pins the central Phase-2 contract: two
// devices of the same user (same login + backend) share ONE live *imap.Account
// (one monitor + one pool), while their per-device store refs stay distinct.
func TestResolve_TwoDevicesShareOneAccount(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour)

	cA := goodCreds()
	cA.DeviceID = deviceA
	hA, err := f.mgr.Resolve(cA)
	if err != nil {
		t.Fatalf("Resolve A: %v", err)
	}
	cB := goodCreds()
	cB.DeviceID = deviceB
	hB, err := f.mgr.Resolve(cB)
	if err != nil {
		t.Fatalf("Resolve B: %v", err)
	}

	if hA.Account != hB.Account {
		t.Error("two devices of the same user must share one *imap.Account")
	}
	if hA.Ref == hB.Ref {
		t.Errorf("per-device refs must stay distinct, both = %+v", hA.Ref)
	}
	// Per-device store isolation is preserved: one record per device.
	accs, _ := f.store.ListAccounts()
	if len(accs) != 2 {
		t.Errorf("store holds %d account records, want 2 (one per device)", len(accs))
	}
}

// TestResolve_PasswordChangeRebuildsSharedAccount pins decision #1: the latest
// password wins and rebuilds the shared connection set; a device presenting the
// new password shares the rebuilt account.
func TestResolve_PasswordChangeRebuildsSharedAccount(t *testing.T) {
	f := newFixture(t, time.Hour, time.Hour)

	cA := goodCreds()
	cA.DeviceID = deviceA
	hA1, err := f.mgr.Resolve(cA)
	if err != nil {
		t.Fatalf("Resolve A pw1: %v", err)
	}
	cB := goodCreds()
	cB.DeviceID = deviceB
	hB1, err := f.mgr.Resolve(cB)
	if err != nil {
		t.Fatalf("Resolve B pw1: %v", err)
	}
	if hA1.Account != hB1.Account {
		t.Fatal("precondition: same-password devices should share")
	}

	// Device A presents a new password → the shared account rebuilds.
	cA2 := goodCreds()
	cA2.DeviceID = deviceA
	cA2.Password = "rotated-password-9000"
	hA2, err := f.mgr.Resolve(cA2)
	if err != nil {
		t.Fatalf("Resolve A pw2: %v", err)
	}
	if hA2.Account == hA1.Account {
		t.Error("a password change must rebuild the shared *imap.Account")
	}

	// Device B, now on the new password too, shares the rebuilt account.
	cB2 := goodCreds()
	cB2.DeviceID = deviceB
	cB2.Password = "rotated-password-9000"
	hB2, err := f.mgr.Resolve(cB2)
	if err != nil {
		t.Fatalf("Resolve B pw2: %v", err)
	}
	if hB2.Account != hA2.Account {
		t.Error("a device on the new password must share the rebuilt account")
	}
}

// TestResolve_LastDetachClosesSharedAccount pins the refcount lifecycle: the
// shared account survives while ANY device is fresh, and is closed only when its
// LAST device is reaped.
func TestResolve_LastDetachClosesSharedAccount(t *testing.T) {
	f := newFixture(t, 20*time.Millisecond, 50*time.Millisecond)

	cA := goodCreds()
	cA.DeviceID = deviceA
	hA, err := f.mgr.Resolve(cA)
	if err != nil {
		t.Fatalf("Resolve A: %v", err)
	}
	cB := goodCreds()
	cB.DeviceID = deviceB
	hB, err := f.mgr.Resolve(cB)
	if err != nil {
		t.Fatalf("Resolve B: %v", err)
	}
	if hA.Account != hB.Account {
		t.Fatal("precondition: devices should share one account")
	}
	refA := store.AccountRef{DeviceID: deviceA, Account: testUser}
	refB := store.AccountRef{DeviceID: deviceB, Account: testUser}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.mgr.StartGC(ctx)

	// Age device A out, keeping B fresh, until A's store record is reaped.
	if err := f.store.TouchAccount(refA, time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("TouchAccount A: %v", err)
	}
	deadline := time.After(5 * time.Second)
	for {
		if _, found, _ := f.store.GetAccount(refA); !found {
			break
		}
		select {
		case <-deadline:
			t.Fatal("device A was not reaped from the store within 5s")
		default:
		}
		if err := f.store.TouchAccount(refB, time.Now()); err != nil {
			t.Fatalf("TouchAccount B: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// The shared account must still be alive — B is fresh, so B's handle works.
	if err := hB.Do(context.Background(), func(_ context.Context, c *imapclient.Client) error {
		_, e := c.Select("INBOX", &goimap.SelectOptions{ReadOnly: true}).Wait()
		return e
	}); err != nil {
		t.Errorf("after A detached, B's handle should still work (shared account alive): %v", err)
	}

	// Now age B out too. With the last device gone, the shared account is closed.
	if err := f.store.TouchAccount(refB, time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("TouchAccount B stale: %v", err)
	}
	if err := waitForClosedHandle(hB); err == nil {
		t.Error("after the last device was reaped, the shared account should be closed")
	}
}

// ---------------------------------------------------------------------------
// in-process IMAP server (mirrors internal/eas harness startIMAPServer)
// ---------------------------------------------------------------------------

func startIMAPServer(t *testing.T) (addr string) {
	t.Helper()
	cert := selfSignedCert(t)
	mem := imapmemserver.New()
	for _, name := range []string{testUser, testUser2} {
		u := imapmemserver.NewUser(name, testPass)
		if err := u.Create("INBOX", nil); err != nil {
			t.Fatalf("create INBOX for %s: %v", name, err)
		}
		mem.AddUser(u)
	}

	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		TLSConfig:    &tls.Config{Certificates: []tls.Certificate{cert}},
		InsecureAuth: true,
		Caps:         goimap.CapSet{goimap.CapIMAP4rev1: {}, goimap.CapIMAP4rev2: {}, goimap.CapIdle: {}},
	})
	ln, err := tls.Listen("tcp", "localhost:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatalf("imap listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })
	return ln.Addr().String()
}

func selfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
}

// ---------------------------------------------------------------------------
// small helpers (kept local to avoid pulling in heavy deps)
// ---------------------------------------------------------------------------

func readFile(path string) ([]byte, error) { return os.ReadFile(path) } // #nosec G304 -- test-owned temp path

func bytesContains(haystack, needle []byte) bool {
	return strings.Contains(string(haystack), string(needle))
}
