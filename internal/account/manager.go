// Package account auto-provisions EAS accounts from device-presented
// credentials: it takes the username verbatim as the backend login, seals the
// password in the in-memory vault, registers the (device, account) pair for GC,
// and owns the live per-account IMAP resources (monitor + data pool). The daemon
// fronts a single backend (no per-tenant routing). Passwords are never persisted;
// on restart the device re-authenticates.
package account

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"sync"
	"time"

	"imap-activesync/internal/config"
	"imap-activesync/internal/imap"
	"imap-activesync/internal/logger"
	"imap-activesync/internal/secret"
	"imap-activesync/internal/store"
)

// Credentials are extracted from an EAS request: the device identity plus the
// HTTP Basic auth username/password (and an optional separate domain field).
type Credentials struct {
	DeviceID        string
	DeviceType      string
	Username        string // opaque credential, sent to the backend verbatim as the login
	Password        string // plaintext from Basic auth; sealed immediately
	ProtocolVersion string
	PolicyKey       uint32
}

// Handle is the resolved account: its store key, live IMAP resources, backend,
// and the login string passed to the backend.
type Handle struct {
	Ref     store.AccountRef
	Account *imap.Account
	Backend config.Backend
	Login   string
}

// Do runs an IMAP job against the account's data-connection pool.
func (h *Handle) Do(ctx context.Context, fn imap.Job) error {
	return h.Account.Do(ctx, fn)
}

// Subscribe registers THIS device as a consumer of change hints for the given
// mailboxes on the account's (shared) monitor and returns its per-device
// notification stream. A device is woken only for the mailboxes it subscribes to.
func (h *Handle) Subscribe(mailboxes []string) <-chan imap.Notification {
	return h.Account.Subscribe(h.Ref.DeviceID, mailboxes)
}

// Unsubscribe removes this device's monitor subscription.
func (h *Handle) Unsubscribe() {
	h.Account.Unsubscribe(h.Ref.DeviceID)
}

// Manager resolves and caches live accounts.
type Manager struct {
	cfg   *config.Config
	vault *secret.Vault
	store *store.Store
	log   *logger.Logger

	mu   sync.Mutex
	live map[backendKey]*sharedAccount
	wg   sync.WaitGroup

	// persistMu guards lastPersist, the per-device "when did we last write the
	// account record" cache that coalesces the LastSeen-only refresh every Resolve
	// would otherwise fsync. Separate from mu so the decision never holds the main
	// manager lock over store I/O.
	persistMu   sync.Mutex
	lastPersist map[store.AccountRef]persistRecord
}

// persistRecord is the last persisted account state for a device, used to decide
// whether a Resolve needs a fresh store write.
type persistRecord struct {
	at         time.Time
	deviceType string
	proto      string
}

// backendKey identifies a shared connection set: one login against one backend
// host. Every device authenticated with that same login@server shares it.
type backendKey string

func newBackendKey(login, address string) backendKey {
	return backendKey(login + "\x00" + address)
}

// sharedAccount is one login@server's connection set (monitor + pool), shared
// across every device authenticated with that login. refs is the set of attached
// device refs — the explicit refcount: built on the first ref, closed on the
// last detach.
type sharedAccount struct {
	account *imap.Account
	pwHash  [32]byte
	label   string // accountKey, for logging
	refs    map[store.AccountRef]struct{}
}

// NewManager creates an account manager.
func NewManager(cfg *config.Config, vault *secret.Vault, st *store.Store, log *logger.Logger) *Manager {
	return &Manager{
		cfg:         cfg,
		vault:       vault,
		store:       st,
		log:         log,
		live:        make(map[backendKey]*sharedAccount),
		lastPersist: make(map[store.AccountRef]persistRecord),
	}
}

// shouldPersistAccount reports whether the device's account record needs a store
// write now, coalescing the LastSeen-only refresh that every Resolve would
// otherwise fsync. It returns true (and records the new state) when the device is
// new to the cache, a substantive field (DeviceType/ProtocolVersion) changed, or
// the freshness window elapsed. The window (GC.StaleAfter/2) keeps the stored
// LastSeen ahead of the GC cutoff so an actively-resolving device is never reaped.
func (m *Manager) shouldPersistAccount(ref store.AccountRef, deviceType, proto string) bool {
	window := m.cfg.GC.StaleAfter.Std() / 2
	now := time.Now()
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	if prev, ok := m.lastPersist[ref]; ok &&
		prev.deviceType == deviceType && prev.proto == proto &&
		now.Sub(prev.at) < window {
		return false // nothing substantive changed and LastSeen is still fresh enough
	}
	m.lastPersist[ref] = persistRecord{at: now, deviceType: deviceType, proto: proto}
	return true
}

// forgetPersisted drops a device's coalescing cache entry (on eviction).
func (m *Manager) forgetPersisted(ref store.AccountRef) {
	m.persistMu.Lock()
	delete(m.lastPersist, ref)
	m.persistMu.Unlock()
}

// Resolve normalizes the credentials, registers the account, and returns its
// live IMAP handle (building it on first use, rebuilding it if the password
// changed).
func (m *Manager) Resolve(creds Credentials) (*Handle, error) {
	// The username is an opaque credential: whatever the device's owner typed
	// ("jdoe", "jdoe@example.com", or "EXAMPLE\jdoe") is sent to the backend
	// verbatim as the login. The account key is its lowercased form, for stable
	// per-device store keys. There is no domain parsing or per-tenant routing —
	// this daemon fronts one backend (like Z-Push).
	accountKey, login, err := normalize(creds.Username)
	if err != nil {
		return nil, err
	}
	backend := m.cfg.Backend
	if backend.IMAPAddress == "" {
		return nil, errors.New("account: no backend configured")
	}

	ref := store.AccountRef{DeviceID: creds.DeviceID, Account: accountKey}
	// Persist the per-device record only when it actually needs writing — every
	// EAS request hits Resolve, and an unconditional PutAccount fsyncs each time
	// just to bump LastSeen. shouldPersistAccount coalesces the LastSeen-only case.
	if m.shouldPersistAccount(ref, creds.DeviceType, creds.ProtocolVersion) {
		// The policy key is server-authoritative: only Provision sets it. Preserve
		// any existing value rather than overwriting it with the client-presented
		// one, so enforcement can actually compare the two ([MS-ASCMD] Status 144).
		existing, _, _ := m.store.GetAccount(ref)
		if err := m.store.PutAccount(store.Account{
			DeviceID:        creds.DeviceID,
			DeviceType:      creds.DeviceType,
			Account:         accountKey,
			ProtocolVersion: creds.ProtocolVersion,
			PolicyKey:       existing.PolicyKey,
		}); err != nil {
			return nil, err
		}
	}

	pwHash := sha256.Sum256([]byte(creds.Password))
	// Ordering invariant holds under coalescing: a device's FIRST Resolve always
	// persists (it isn't in the coalescing cache yet), so its store record exists
	// before the ref is attached below — a concurrent GC's snapshot can't miss it.
	// Later Resolves coalesce the write but the record already exists.
	bk := newBackendKey(login, backend.IMAPAddress)

	m.mu.Lock()
	defer m.mu.Unlock()

	sa, exists := m.live[bk]
	switch {
	case exists && sa.pwHash == pwHash:
		// Same credentials: attach this device to the shared connection set.
		sa.refs[ref] = struct{}{}
		if m.log != nil {
			m.log.Debug("account reused", "account", accountKey, "device", creds.DeviceID)
		}
		return &Handle{Ref: ref, Account: sa.account, Backend: backend, Login: login}, nil

	case exists:
		// Password changed: rebuild the shared connection set (latest password
		// wins). Attached devices are preserved — they re-subscribe on their next
		// request and ride the rebuilt connection.
		sa.account.Close()
		acct, err := m.buildAccount(accountKey, login, backend, creds.Password)
		if err != nil {
			return nil, err
		}
		sa.refs[ref] = struct{}{}
		m.live[bk] = &sharedAccount{account: acct, pwHash: pwHash, label: accountKey, refs: sa.refs}
		if m.log != nil {
			m.log.Notice("account rebuilt (credential change)", "account", accountKey, "device", creds.DeviceID)
		}
		acct.Start()
		return &Handle{Ref: ref, Account: acct, Backend: backend, Login: login}, nil

	default:
		// First device for this login@server: build the shared connection set.
		acct, err := m.buildAccount(accountKey, login, backend, creds.Password)
		if err != nil {
			return nil, err
		}
		m.live[bk] = &sharedAccount{
			account: acct, pwHash: pwHash, label: accountKey,
			refs: map[store.AccountRef]struct{}{ref: {}},
		}
		if m.log != nil {
			m.log.Notice("account provisioned", "account", accountKey, "device", creds.DeviceID, "backend", backend.IMAPAddress)
		}
		// Eagerly bring up the monitor (push) and a warm data connection the moment
		// the user first authenticates — not lazily on the first Ping, which a
		// device sending only bodyless Pings would never trigger.
		acct.Start()
		return &Handle{Ref: ref, Account: acct, Backend: backend, Login: login}, nil
	}
}

// buildAccount seals the password and constructs the per-(login@server) IMAP
// account. The account log is keyed by account only (it is shared across the
// user's devices); the monitor/pool add their own conn/role.
func (m *Manager) buildAccount(accountKey, login string, backend config.Backend, password string) (*imap.Account, error) {
	sealed, err := m.vault.SealString(password)
	if err != nil {
		return nil, err
	}
	acctLog := m.log
	if acctLog != nil {
		acctLog = acctLog.With("account", accountKey)
	}
	return imap.NewAccount(imap.AccountConfig{
		Address:                backend.IMAPAddress,
		StartTLS:               backend.IMAPStartTLS,
		TLSConfig:              backend.TLSConfig(),
		Username:               login,
		Password:               sealed,
		Mailboxes:              []string{"INBOX"},
		AllowMissingExtensions: backend.IMAPAllowMissingExtensions,
	}, acctLog), nil
}

// StartGC runs periodic stale-account reaping until ctx is cancelled.
func (m *Manager) StartGC(ctx context.Context) {
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		t := time.NewTicker(m.cfg.GC.Interval.Std())
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				m.gcOnce()
			}
		}
	}()
}

func (m *Manager) gcOnce() {
	cutoff := time.Now().Add(-m.cfg.GC.StaleAfter.Std())
	reaped, err := m.store.GCStale(cutoff)
	if err != nil {
		if m.log != nil {
			m.log.Error("account GC failed", "err", err)
		}
		return
	}
	if m.log != nil && reaped > 0 {
		m.log.Debug("account GC swept", "reaped", reaped)
	}
	m.evictMissing()
	m.gcContacts()
}

// gcContacts reaps stale learned contacts across all known accounts.
func (m *Manager) gcContacts() {
	accounts, err := m.store.ListAccounts()
	if err != nil {
		return
	}
	now := time.Now().UTC()
	seen := make(map[string]struct{}, len(accounts))
	for _, a := range accounts {
		if _, dup := seen[a.Account]; dup {
			continue
		}
		seen[a.Account] = struct{}{}
		if reaped, err := m.store.GCStaleContacts(a.Account, now); err != nil && m.log != nil {
			m.log.Error("account GC: contact sweep failed", "account", a.Account, "err", err)
		} else if reaped > 0 && m.log != nil {
			m.log.Debug("account GC: reaped stale contacts", "account", a.Account, "count", reaped)
		}
	}
}

// evictMissing closes live accounts whose store records have been reaped.
func (m *Manager) evictMissing() {
	accounts, err := m.store.ListAccounts()
	if err != nil {
		if m.log != nil {
			m.log.Error("account GC: list failed", "err", err)
		}
		return
	}
	present := make(map[store.AccountRef]struct{}, len(accounts))
	for _, a := range accounts {
		present[a.Ref()] = struct{}{}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for bk, sa := range m.live {
		// Detach any device whose store record has been reaped...
		for ref := range sa.refs {
			if _, ok := present[ref]; !ok {
				delete(sa.refs, ref)
				sa.account.Unsubscribe(ref.DeviceID)
				m.forgetPersisted(ref)
				if m.log != nil {
					m.log.Notice("account device detached (idle)", "account", ref.Account, "device", ref.DeviceID)
				}
			}
		}
		// ...and tear down the shared connection set only when its LAST device is gone.
		if len(sa.refs) == 0 {
			sa.account.Close()
			delete(m.live, bk)
			if m.log != nil {
				m.log.Notice("account reaped (idle, last device)", "account", sa.label)
			}
		}
	}
}

// Close tears down all live accounts.
func (m *Manager) Close() {
	m.wg.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	for bk, sa := range m.live {
		sa.account.Close()
		delete(m.live, bk)
	}
}

// normalize turns the device-supplied username into the login sent to the backend
// and a stable account key. The username is treated as an OPAQUE credential — the
// three forms a user might type ("jdoe", "jdoe@example.com", "EXAMPLE\jdoe") are
// just variations of how they enter it, NOT a domain to route on. The login is the
// username verbatim (trimmed); the account key is its lowercased form so that, e.g.
// "JDoe" and "jdoe" share one device's sync state. The daemon fronts a single
// backend, so there is nothing to route and a bare username is perfectly valid.
func normalize(username string) (accountKey, login string, err error) {
	login = strings.TrimSpace(username)
	if login == "" {
		return "", "", errors.New("account: empty username")
	}
	// The account key becomes a component of NUL-joined store keys; a control
	// character (especially NUL) could forge a key aliasing another account.
	if strings.IndexFunc(login, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return "", "", errors.New("account: username contains a forbidden control character")
	}
	return strings.ToLower(login), login, nil
}
