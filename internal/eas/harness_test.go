// Package eas_test holds the spec-driven, black-box conformance suite. Tests
// drive the public ActiveSync HTTP surface (eas.NewServer) with WBXML commands
// against real in-memory backends (imapmemserver for IMAP; go-webdav handlers for
// CardDAV/CalDAV) and assert the daemon's behavior against the [MS-AS*] specs —
// never against the implementation. Expectations are cited to spec sections.
package eas_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"imap-activesync/internal/account"
	"imap-activesync/internal/config"
	"imap-activesync/internal/eas"
	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/logger"
	"imap-activesync/internal/secret"
	"imap-activesync/internal/store"
)

const (
	testUser = "test-user@example.com"
	testPass = "test-pass"
)

// harness is a running daemon backed by an in-memory IMAP server.
type harness struct {
	t        *testing.T
	user     *imapmemserver.User
	card     *memCardDAV
	cal      *memCalDAV
	smtp     *smtpCapture
	imapAddr string
	baseURL  string
	auth     string
	deviceID string
}

// harnessOpts configures the backends a test needs.
type harnessOpts struct {
	mailboxes []string // mailboxes to create beyond INBOX (e.g. "Notes")
	// specialMailboxes are mailboxes created with an RFC 6154 SPECIAL-USE attr
	// (e.g. "\Sent" → goimap.MailboxAttrSent), so FolderSync sees the IMAP
	// SPECIAL-USE classification rather than a display-name guess.
	specialMailboxes map[string]goimap.MailboxAttr
	modules          string // YAML body of the `modules:` block (without the key)
	extraYAML        string // extra top-level config YAML, prepended verbatim (e.g. ping:)
	carddav          bool   // wire an in-memory CardDAV backend (h.card)
	caldav           bool   // wire an in-memory CalDAV backend (h.cal)
	smtp             bool   // wire an in-memory SMTP capture server (h.smtp)
	// imapAddrOverride, when set, is used verbatim as the backend imap_address
	// instead of starting a live in-memory server — for backend-unreachable tests
	// (point it at a closed port). h.user is nil in that case.
	imapAddrOverride string
	// qresync advertises CONDSTORE+QRESYNC on the in-memory server and requires
	// them (no legacy fallback), so the daemon exercises the MODSEQ-cursor sync
	// path (RFC 7162). Default (false) keeps the legacy diff path.
	qresync bool
}

func newHarness(t *testing.T, opts harnessOpts) *harness {
	t.Helper()
	var user *imapmemserver.User
	imapAddr := opts.imapAddrOverride
	if imapAddr == "" {
		imapAddr, user = startIMAPServer(t, opts.mailboxes, opts.specialMailboxes, opts.qresync)
	}

	dir := t.TempDir()
	backend := "  imap_address: " + quote(imapAddr) + "\n  insecure_skip_verify: true\n"
	if !opts.qresync {
		// The in-memory server advertises no CONDSTORE/QRESYNC unless opts.qresync
		// is set, so allow the legacy diff path (which reproduces pre-cursor output).
		backend += "  imap_allow_missing_extensions: true\n"
	}
	h := &harness{t: t, user: user, imapAddr: imapAddr, deviceID: "DEV1"}
	if opts.carddav {
		h.card = newMemCardDAV()
		backend += "  carddav_url: " + quote(startDAVServer(t, h.card.handler())) + "\n"
	}
	if opts.caldav {
		h.cal = newMemCalDAV()
		backend += "  caldav_url: " + quote(startDAVServer(t, h.cal.handler())) + "\n"
	}
	if opts.smtp {
		h.smtp = &smtpCapture{}
		backend += "  smtp_address: " + quote(startSMTPServer(t, h.smtp)) + "\n  smtp_starttls: false\n"
	}
	cfgYAML := "backend:\n" + backend
	if opts.modules != "" {
		cfgYAML = "modules:\n" + opts.modules + cfgYAML
	}
	cfgYAML = opts.extraYAML + cfgYAML
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := writeFile(cfgPath, cfgYAML); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	vault, err := secret.NewVault()
	if err != nil {
		t.Fatalf("secret.NewVault: %v", err)
	}
	st, err := store.Open(filepath.Join(dir, "db"), logger.New(logger.LevelError, "text"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	mgr := account.NewManager(cfg, vault, st, logger.New(logger.LevelError, "text"))
	ts := httptest.NewServer(eas.NewServer(cfg, mgr, st, logger.New(logger.LevelError, "text")).Handler())
	t.Cleanup(ts.Close)

	h.baseURL = ts.URL
	h.auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(testUser+":"+testPass))
	return h
}

// post sends a WBXML command and returns the decoded response root (nil for an
// empty body). It fails the test on any transport error or non-200 status.
func (h *harness) post(cmd string, root *wbxml.Element) *wbxml.Element {
	h.t.Helper()
	out, err := h.postRaw(cmd, root)
	if err != nil {
		h.t.Fatalf("%s: %v", cmd, err)
	}
	return out
}

// postRaw is post without test-failing — safe to call from a goroutine (e.g. a
// blocking Ping long-poll). The caller asserts on the test goroutine.
func (h *harness) postRaw(cmd string, root *wbxml.Element) (*wbxml.Element, error) {
	body, err := wbxml.Marshal(root)
	if err != nil {
		return nil, fmt.Errorf("marshal: %w", err)
	}
	url := h.baseURL + "/Microsoft-Server-ActiveSync?User=u&DeviceId=" + h.deviceID + "&DeviceType=SmartPhone&Cmd=" + cmd
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", h.auth)
	req.Header.Set("Content-Type", "application/vnd.ms-sync.wbxml")
	req.Header.Set("MS-ASProtocolVersion", "16.1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		return nil, err
	}
	if buf.Len() == 0 {
		return nil, nil
	}
	return wbxml.Unmarshal(buf.Bytes())
}

// postBytes sends an arbitrary request body (not necessarily valid WBXML) and
// returns the HTTP status code and raw response body — for transport-level
// negative tests.
func (h *harness) postBytes(cmd string, body []byte) (int, []byte) {
	h.t.Helper()
	url := h.baseURL + "/Microsoft-Server-ActiveSync?User=u&DeviceId=" + h.deviceID + "&DeviceType=SmartPhone&Cmd=" + cmd
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", h.auth)
	req.Header.Set("Content-Type", "application/vnd.ms-sync.wbxml")
	req.Header.Set("MS-ASProtocolVersion", "16.1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("post %s: %v", cmd, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// postStatus sends a WBXML command as testUser with the given Basic-auth password
// and returns the HTTP status code plus the full response header — for
// transport-level status-code conformance tests (401 challenge, 503 Retry-After,
// etc.). It does not fail the test on a non-200 status.
func (h *harness) postStatus(cmd string, root *wbxml.Element, pass string) (int, http.Header) {
	h.t.Helper()
	body, err := wbxml.Marshal(root)
	if err != nil {
		h.t.Fatalf("marshal: %v", err)
	}
	url := h.baseURL + "/Microsoft-Server-ActiveSync?User=u&DeviceId=" + h.deviceID + "&DeviceType=SmartPhone&Cmd=" + cmd
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	req.SetBasicAuth(testUser, pass)
	req.Header.Set("Content-Type", "application/vnd.ms-sync.wbxml")
	req.Header.Set("MS-ASProtocolVersion", "16.1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("post %s: %v", cmd, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, resp.Header
}

// imapFlags reads, over a fresh IMAP connection, the flags of every message in a
// mailbox keyed by UID — used to verify what the daemon actually STORE'd on the
// backend (e.g. \Answered after SmartReply).
func (h *harness) imapFlags(mailbox string) map[uint32][]goimap.Flag {
	h.t.Helper()
	c, err := imapclient.DialTLS(h.imapAddr, &imapclient.Options{
		TLSConfig: &tls.Config{InsecureSkipVerify: true}, // #nosec G402 -- test self-signed cert
	})
	if err != nil {
		h.t.Fatalf("imap dial: %v", err)
	}
	defer func() { _ = c.Logout().Wait() }()
	if err := c.Login(testUser, testPass).Wait(); err != nil {
		h.t.Fatalf("imap login: %v", err)
	}
	if _, err := c.Select(mailbox, &goimap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		h.t.Fatalf("imap select %q: %v", mailbox, err)
	}
	var seq goimap.SeqSet
	seq.AddRange(1, 0) // 1:*
	msgs, err := c.Fetch(seq, &goimap.FetchOptions{UID: true, Flags: true}).Collect()
	if err != nil {
		h.t.Fatalf("imap fetch flags: %v", err)
	}
	out := make(map[uint32][]goimap.Flag, len(msgs))
	for _, m := range msgs {
		out[uint32(m.UID)] = m.Flags
	}
	return out
}

// imapMessages reads the raw RFC 5322 bytes of every message in a mailbox over a
// fresh IMAP connection — used to inspect what the daemon actually wrote (e.g. to
// confirm no header injection survived translation).
func (h *harness) imapMessages(mailbox string) [][]byte {
	h.t.Helper()
	c, err := imapclient.DialTLS(h.imapAddr, &imapclient.Options{
		TLSConfig: &tls.Config{InsecureSkipVerify: true}, // #nosec G402 -- test self-signed cert
	})
	if err != nil {
		h.t.Fatalf("imap dial: %v", err)
	}
	defer func() { _ = c.Logout().Wait() }()
	if err := c.Login(testUser, testPass).Wait(); err != nil {
		h.t.Fatalf("imap login: %v", err)
	}
	if _, err := c.Select(mailbox, &goimap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		h.t.Fatalf("imap select %q: %v", mailbox, err)
	}
	var seq goimap.SeqSet
	seq.AddRange(1, 0)
	msgs, err := c.Fetch(seq, &goimap.FetchOptions{BodySection: []*goimap.FetchItemBodySection{{Peek: true}}}).Collect()
	if err != nil {
		h.t.Fatalf("imap fetch bodies: %v", err)
	}
	out := make([][]byte, 0, len(msgs))
	for _, m := range msgs {
		if len(m.BodySection) > 0 {
			out = append(out, m.BodySection[0].Bytes)
		}
	}
	return out
}

// flagsContain reports whether a flag set includes want.
func flagsContain(flags []goimap.Flag, want goimap.Flag) bool {
	for _, f := range flags {
		if f == want {
			return true
		}
	}
	return false
}

// imapAppend injects a raw RFC 5322 message into a mailbox (test fixture setup).
func (h *harness) imapAppend(mailbox, raw string) {
	h.t.Helper()
	if _, err := h.user.Append(mailbox, bytes.NewReader([]byte(raw)), &goimap.AppendOptions{}); err != nil {
		h.t.Fatalf("imap append to %q: %v", mailbox, err)
	}
}

// advFolder is a folder as advertised by FolderSync.
type advFolder struct {
	serverID string
	display  string
	typ      string
}

// folderSync performs an initial FolderSync (key 0) and returns the advertised
// folders ([MS-ASCMD] 2.2.1.5).
func (h *harness) folderSync() []advFolder {
	h.t.Helper()
	resp := h.post("FolderSync", wbxml.Node(wbxml.TagFolderHierarchyFolderSync,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, "0")))
	changes := resp.Child(wbxml.TagFolderHierarchyChanges)
	if changes == nil {
		h.t.Fatalf("FolderSync: no Changes element (status=%q)", resp.ChildText(wbxml.TagFolderHierarchyStatus))
	}
	adds := changes.ChildrenWith(wbxml.TagFolderHierarchyAdd)
	out := make([]advFolder, 0, len(adds))
	for _, a := range adds {
		out = append(out, advFolder{
			serverID: a.ChildText(wbxml.TagFolderHierarchyServerId),
			display:  a.ChildText(wbxml.TagFolderHierarchyDisplayName),
			typ:      a.ChildText(wbxml.TagFolderHierarchyType),
		})
	}
	return out
}

// folderOfType returns the ServerId of the first folder advertised with the
// given EAS folder type, failing the test if none is present.
func (h *harness) folderOfType(typ string) string {
	h.t.Helper()
	for _, f := range h.folderSync() {
		if f.typ == typ {
			return f.serverID
		}
	}
	h.t.Fatalf("FolderSync advertised no folder of type %s", typ)
	return ""
}

// syncCollection issues a Sync for one collection and returns its <Collection>
// response element ([MS-ASCMD] 2.2.1.21).
func (h *harness) syncCollection(collID, syncKey string, cmds ...*wbxml.Element) *wbxml.Element {
	return h.syncWith(collID, syncKey, nil, cmds...)
}

// syncWith is syncCollection with an optional Options element (e.g. an
// airsyncbase:BodyPreference) inserted before Commands, per the Sync schema.
func (h *harness) syncWith(collID, syncKey string, opts *wbxml.Element, cmds ...*wbxml.Element) *wbxml.Element {
	h.t.Helper()
	coll := wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, syncKey),
		wbxml.Text(wbxml.TagAirSyncCollectionId, collID),
	)
	if opts != nil {
		coll.Append(opts)
	}
	if len(cmds) > 0 {
		c := wbxml.Node(wbxml.TagAirSyncCommands)
		c.Append(cmds...)
		coll.Append(c)
	}
	resp := h.post("Sync", wbxml.Node(wbxml.TagAirSyncSync, wbxml.Node(wbxml.TagAirSyncCollections, coll)))
	if resp == nil {
		h.t.Fatalf("Sync: empty response")
	}
	rc := resp.Child(wbxml.TagAirSyncCollections).Child(wbxml.TagAirSyncCollection)
	if rc == nil {
		h.t.Fatalf("Sync: no Collection in response")
	}
	return rc
}

// syncWithSupported is syncCollection with a <Supported> element inserted as a
// direct child of <Collection> (before <Commands>), per [MS-ASCMD] 2.2.3.182.
func (h *harness) syncWithSupported(collID, syncKey string, supported *wbxml.Element, cmds ...*wbxml.Element) *wbxml.Element {
	h.t.Helper()
	coll := wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, syncKey),
		wbxml.Text(wbxml.TagAirSyncCollectionId, collID),
	)
	if supported != nil {
		coll.Append(supported)
	}
	if len(cmds) > 0 {
		c := wbxml.Node(wbxml.TagAirSyncCommands)
		c.Append(cmds...)
		coll.Append(c)
	}
	resp := h.post("Sync", wbxml.Node(wbxml.TagAirSyncSync, wbxml.Node(wbxml.TagAirSyncCollections, coll)))
	if resp == nil {
		h.t.Fatalf("Sync: empty response")
	}
	rc := resp.Child(wbxml.TagAirSyncCollections).Child(wbxml.TagAirSyncCollection)
	if rc == nil {
		h.t.Fatalf("Sync: no Collection in response")
	}
	return rc
}

// plainBodyPreference is a Sync Options element requesting plain-text bodies
// (airsyncbase:BodyPreference Type 1, [MS-ASAIRS] 2.2.2.7).
func plainBodyPreference() *wbxml.Element {
	return wbxml.Node(wbxml.TagAirSyncOptions,
		wbxml.Node(wbxml.TagAirSyncBaseBodyPreference,
			wbxml.Text(wbxml.TagAirSyncBaseType, "1")))
}

// prime performs the initial Sync (key 0 → key 1) for a collection and returns
// the new SyncKey.
func (h *harness) prime(collID string) string {
	h.t.Helper()
	rc := h.syncCollection(collID, "0")
	return rc.ChildText(wbxml.TagAirSyncSyncKey)
}

// ---- in-memory IMAP server ----

func startIMAPServer(t *testing.T, mailboxes []string, special map[string]goimap.MailboxAttr, qresync bool) (addr string, user *imapmemserver.User) {
	t.Helper()
	cert := selfSignedCert(t)
	mem := imapmemserver.New()
	user = imapmemserver.NewUser(testUser, testPass)
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatalf("create INBOX: %v", err)
	}
	for _, mb := range mailboxes {
		if err := user.Create(mb, nil); err != nil {
			t.Fatalf("create %q: %v", mb, err)
		}
	}
	for mb, attr := range special {
		if err := user.Create(mb, &goimap.CreateOptions{SpecialUse: []goimap.MailboxAttr{attr}}); err != nil {
			t.Fatalf("create special-use %q: %v", mb, err)
		}
	}
	mem.AddUser(user)

	caps := goimap.CapSet{goimap.CapIMAP4rev1: {}, goimap.CapIMAP4rev2: {}, goimap.CapIdle: {}}
	if qresync {
		caps[goimap.CapCondStore] = struct{}{}
		caps[goimap.CapQResync] = struct{}{}
	}
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		TLSConfig:    &tls.Config{Certificates: []tls.Certificate{cert}},
		InsecureAuth: true,
		Caps:         caps,
	})
	ln, err := tls.Listen("tcp", "localhost:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatalf("imap listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })
	return ln.Addr().String(), user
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

// ---- small helpers ----

func quote(s string) string { return fmt.Sprintf("%q", s) }

func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}
