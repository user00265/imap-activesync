// Package imap_test is the spec-driven, black-box conformance suite for the IMAP
// connection / pool / monitor package. Tests stand up an in-memory IMAP server
// (third_party/go-imap-v2/imapserver/imapmemserver) advertising configurable
// capability sets and assert the package's behavior against the relevant RFCs —
// never against the implementation. Every RFC claim cites the LOCAL spec file in
// docs/rfc that was verified for this suite.
//
// RFC anchors verified against the local docs/rfc copies:
//   - RFC 3501 §6.1.1 (CAPABILITY), §6.1.2 (NOOP), §6.2.3 (LOGIN: "NO - login
//     failure: user name or password rejected"), §6.3.1 (SELECT).
//   - RFC 9051 §6.1.1/§6.1.2/§6.2.3/§6.3.2 (IMAP4rev2 equivalents).
//   - RFC 2177 §3: the IDLE command "may be used with any IMAP4 server
//     implementation that returns IDLE as one of the supported capabilities";
//     "If the server does not advertise the IDLE capability, the client MUST NOT
//     use the IDLE command and must poll for mailbox updates"; while IDLE is
//     active "the server is now free to send untagged EXISTS, EXPUNGE, and other
//     messages at any time"; clients "are advised to terminate the IDLE and
//     re-issue it at least every 29 minutes".
//   - RFC 5465 §3: "IMAP servers that support this extension advertise the NOTIFY
//     capability." §3.1: NOTIFY command, "BAD - Command unknown, invalid,
//     unsupported, or has unknown arguments."
package imap_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"imap-activesync/internal/imap"
	"imap-activesync/internal/logger"
	"imap-activesync/internal/secret"
)

const (
	testUser = "test-user@example.com"
	testPass = "test-pass"
)

func discardLogger() *logger.Logger { return logger.New(logger.LevelError, "text") }

// ---- in-memory IMAP server harness ----

// imapServer is a running in-memory IMAP server with a configurable advertised
// capability set, so mode-selection tiers (NOTIFY → IDLE → poll) can each be
// exercised independently.
type imapServer struct {
	addr string
	user *imapmemserver.User
}

// startServer stands up an imapmemserver advertising exactly caps (with an INBOX)
// and returns its address. The caller controls the advertised CAPABILITY response,
// which is what Dial gates the monitor mode on (RFC 3501 §6.1.1; mode tiers per
// RFC 5465 §3 / RFC 2177 §3).
func startServer(t *testing.T, caps goimap.CapSet) *imapServer {
	t.Helper()
	cert := selfSignedCert(t)
	mem := imapmemserver.New()
	user := imapmemserver.NewUser(testUser, testPass)
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatalf("create INBOX: %v", err)
	}
	mem.AddUser(user)

	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		TLSConfig:    &tls.Config{Certificates: []tls.Certificate{cert}}, // #nosec G402 -- test self-signed cert
		InsecureAuth: true,
		Caps:         caps,
	})
	ln, err := tls.Listen("tcp", "localhost:0", &tls.Config{Certificates: []tls.Certificate{cert}}) // #nosec G402
	if err != nil {
		t.Fatalf("imap listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })
	return &imapServer{addr: ln.Addr().String(), user: user}
}

// append injects a message into a mailbox. imapmemserver's Append queues a
// num-messages update on the mailbox tracker, which an idling session on that
// mailbox observes as an untagged EXISTS (RFC 2177 §3).
func (s *imapServer) append(t *testing.T, mailbox, raw string) {
	t.Helper()
	if _, err := s.user.Append(mailbox, literal(raw), &goimap.AppendOptions{}); err != nil {
		t.Fatalf("append to %q: %v", mailbox, err)
	}
}

// bytes.Reader already satisfies goimap.LiteralReader (io.Reader + Size() int64).
func literal(s string) goimap.LiteralReader {
	return bytes.NewReader([]byte(s))
}

const sampleMsg = "From: a@example.com\r\nTo: b@example.com\r\nSubject: hi\r\n\r\nbody\r\n"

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

func insecureTLS() *tls.Config {
	return &tls.Config{InsecureSkipVerify: true} // #nosec G402 -- test self-signed cert
}

func sealPass(t *testing.T, plain string) secret.Value {
	t.Helper()
	v, err := secret.NewVault()
	if err != nil {
		t.Fatalf("secret.NewVault: %v", err)
	}
	val, err := v.SealString(plain)
	if err != nil {
		t.Fatalf("SealString: %v", err)
	}
	return val
}

// capSet builds a CapSet from the given capabilities.
func capSet(caps ...goimap.Cap) goimap.CapSet {
	cs := goimap.CapSet{}
	for _, c := range caps {
		cs[c] = struct{}{}
	}
	return cs
}

// startCapStub stands up a minimal TLS line-oriented IMAP stub that advertises
// exactly `caps` in its CAPABILITY response (RFC 3501 §6.1.1) and answers
// LOGOUT, so Dial's mode gate can be exercised against capability sets that the
// full imapmemserver will not advertise in the pre-authentication state — most
// importantly NOTIFY (RFC 5465 §3), which imapmemserver never advertises, and
// IDLE (RFC 2177 §3), which imapmemserver advertises only AFTER login.
//
// This is a wire stub, not a conformant server: it implements only the greeting,
// CAPABILITY, and LOGOUT exchanges that Dial + Conn.Close perform. It exists
// solely to drive the capability-to-mode mapping under test.
func startCapStub(t *testing.T, caps ...goimap.Cap) string {
	t.Helper()
	cert := selfSignedCert(t)
	ln, err := tls.Listen("tcp", "localhost:0", &tls.Config{Certificates: []tls.Certificate{cert}}) // #nosec G402
	if err != nil {
		t.Fatalf("stub listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	atoms := make([]string, 0, 2+len(caps))
	atoms = append(atoms, "CAPABILITY", "IMAP4rev1")
	for _, c := range caps {
		atoms = append(atoms, string(c))
	}
	capLine := strings.Join(atoms, " ")

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveCapStub(conn, capLine)
		}
	}()
	return ln.Addr().String()
}

func serveCapStub(conn net.Conn, capLine string) {
	defer func() { _ = conn.Close() }()
	br := bufio.NewReader(conn)
	// Untagged OK greeting (no capability code, so the client issues CAPABILITY).
	if _, err := conn.Write([]byte("* OK stub ready\r\n")); err != nil {
		return
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		tag, cmd := fields[0], strings.ToUpper(fields[1])
		switch cmd {
		case "CAPABILITY":
			_, _ = conn.Write([]byte("* " + capLine + "\r\n" + tag + " OK CAPABILITY completed\r\n"))
		case "LOGIN":
			// Accept any credentials; mode negotiation re-reads CAPABILITY here.
			_, _ = conn.Write([]byte(tag + " OK LOGIN completed\r\n"))
		case "LOGOUT":
			_, _ = conn.Write([]byte("* BYE logging out\r\n" + tag + " OK LOGOUT completed\r\n"))
			return
		case "NOOP":
			_, _ = conn.Write([]byte(tag + " OK NOOP completed\r\n"))
		default:
			_, _ = conn.Write([]byte(tag + " BAD unsupported by stub\r\n"))
		}
	}
}

// ========================================================================
// GOOD-DATA: Dial + capability gate (the core behavior).
// ========================================================================

// TestDialModeSelection asserts that the monitor mode chosen by Dial is driven
// solely by the advertised CAPABILITY set (RFC 3501 §6.1.1), preferring NOTIFY
// (advertised per RFC 5465 §3), then IDLE (RFC 2177 §3: usable only when the
// server "returns IDLE as one of the supported capabilities"), then poll as the
// universal floor (RFC 2177 §3: a server not advertising IDLE means the client
// "MUST ... poll for mailbox updates").
func TestDialModeSelection(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		caps []goimap.Cap
		want imap.MonitorMode
	}{
		{
			name: "notify_preferred_over_idle",
			caps: []goimap.Cap{goimap.CapNotify, goimap.CapIdle},
			want: imap.ModeNotify,
		},
		{
			name: "notify_alone",
			caps: []goimap.Cap{goimap.CapNotify},
			want: imap.ModeNotify,
		},
		{
			name: "idle_when_no_notify",
			caps: []goimap.Cap{goimap.CapIdle},
			want: imap.ModeIdle,
		},
		{
			name: "poll_floor_when_neither",
			caps: nil, // IMAP4rev1 only
			want: imap.ModePoll,
		},
		{
			name: "rev2_implies_idle",
			// IMAP4rev2 folds IDLE in (RFC 9051 §6.3.x; the local go-imap
			// capability table marks CapIdle as implied by IMAP4rev2), so a
			// rev2 server without an explicit IDLE atom still yields IDLE mode.
			caps: []goimap.Cap{goimap.CapIMAP4rev2},
			want: imap.ModeIdle,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr := startCapStub(t, tc.caps...)
			cn, err := imap.Dial(imap.DialConfig{Address: addr, TLSConfig: insecureTLS()}, discardLogger())
			if err != nil {
				t.Fatalf("Dial: %v", err)
			}
			t.Cleanup(func() { _ = cn.Close() })
			// Mode is a monitor-only concern, negotiated from the post-auth
			// CAPABILITY by NegotiateMode (data-pool connections skip it).
			if err := cn.Login(testUser, sealPass(t, testPass)); err != nil {
				t.Fatalf("Login: %v", err)
			}
			if err := cn.NegotiateMode(); err != nil {
				t.Fatalf("NegotiateMode: %v", err)
			}
			if got := cn.Mode(); got != tc.want {
				t.Fatalf("Mode() = %v, want %v (advertised caps %v)", got, tc.want, tc.caps)
			}
		})
	}
}

// TestModeStringer guards the human-readable mode names used in logs.
func TestModeStringer(t *testing.T) {
	t.Parallel()
	for mode, want := range map[imap.MonitorMode]string{
		imap.ModeNotify: "NOTIFY",
		imap.ModeIdle:   "IDLE",
		imap.ModePoll:   "POLL",
	} {
		if got := mode.String(); got != want {
			t.Fatalf("%d.String() = %q, want %q", mode, got, want)
		}
	}
}

// ========================================================================
// GOOD-DATA: Login.
// ========================================================================

// TestLoginSuccess asserts a correct username + sealed password authenticates
// and yields a usable client (RFC 3501 §6.2.3: "OK - login completed, now in
// authenticated state").
func TestLoginSuccess(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	cn, err := imap.Dial(imap.DialConfig{Address: srv.addr, TLSConfig: insecureTLS()}, discardLogger())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = cn.Close() })
	if err := cn.Login(testUser, sealPass(t, testPass)); err != nil {
		t.Fatalf("Login: %v", err)
	}
	// Client() must be usable post-login: SELECT is only valid in the
	// authenticated state (RFC 3501 §6.3.1).
	if _, err := cn.Client().Select("INBOX", &goimap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		t.Fatalf("post-login SELECT INBOX: %v", err)
	}
}

// ========================================================================
// SHIT-DATA: Login / Dial failures must fail closed (no panic).
// ========================================================================

// TestLoginWrongPassword asserts a rejected password surfaces an error with no
// panic (RFC 3501 §6.2.3: "NO - login failure: user name or password rejected").
func TestLoginWrongPassword(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	cn, err := imap.Dial(imap.DialConfig{Address: srv.addr, TLSConfig: insecureTLS()}, discardLogger())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = cn.Close() })
	if err := cn.Login(testUser, sealPass(t, "wrong-pass")); err == nil {
		t.Fatal("Login with wrong password: want error, got nil")
	}
}

// TestDialRefused asserts an unreachable backend produces a Dial error, not a
// panic or nil connection.
func TestDialRefused(t *testing.T) {
	t.Parallel()
	// Bind then immediately close to obtain a port nothing listens on.
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "localhost:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	cn, err := imap.Dial(imap.DialConfig{Address: addr, TLSConfig: insecureTLS()}, discardLogger())
	if err == nil {
		_ = cn.Close()
		t.Fatal("Dial to refused address: want error, got nil")
	}
}

// TestDialBadTLS asserts certificate verification is enforced by default (nil
// TLSConfig → Go secure defaults): dialing a self-signed server without
// InsecureSkipVerify must error.
func TestDialBadTLS(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1))
	cn, err := imap.Dial(imap.DialConfig{Address: srv.addr, TLSConfig: nil}, discardLogger())
	if err == nil {
		_ = cn.Close()
		t.Fatal("Dial with default (verifying) TLS to self-signed server: want error, got nil")
	}
}

// ========================================================================
// GOOD-DATA: Pool — Do runs a job, reuses connections, caps concurrency,
// drains idle connections.
// ========================================================================

// dialLogin builds a ConnectFunc against srv.
func dialLogin(t *testing.T, srv *imapServer) imap.ConnectFunc {
	pass := sealPass(t, testPass)
	return func(ctx context.Context) (*imap.Conn, error) {
		cn, err := imap.Dial(imap.DialConfig{Address: srv.addr, TLSConfig: insecureTLS()}, discardLogger())
		if err != nil {
			return nil, err
		}
		if err := cn.Login(testUser, pass); err != nil {
			_ = cn.Close()
			return nil, err
		}
		return cn, nil
	}
}

// TestPoolDoRunsJob asserts Do executes a Job against a live, authenticated
// client (RFC 3501 §6.3.1 SELECT succeeds only in the authenticated state).
func TestPoolDoRunsJob(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	p := imap.NewPool(dialLogin(t, srv), discardLogger())
	t.Cleanup(p.Close)

	var ran bool
	err := p.Do(context.Background(), func(ctx context.Context, c *imapclient.Client) error {
		_, err := c.Select("INBOX", &goimap.SelectOptions{ReadOnly: true}).Wait()
		ran = true
		return err
	})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if !ran {
		t.Fatal("job did not run")
	}
}

// TestPoolReusesConnection asserts that sequential jobs ride the single warm
// connection rather than dialing per job. We observe this through the public
// Workers() counter: after a job completes, the warm worker stays alive (the
// pool "keeps a single warm connection until the server closes it").
func TestPoolReusesConnection(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))

	var dials int32
	connect := func(ctx context.Context) (*imap.Conn, error) {
		atomic.AddInt32(&dials, 1)
		return dialLogin(t, srv)(ctx)
	}
	p := imap.NewPool(connect, discardLogger())
	t.Cleanup(p.Close)

	noop := func(ctx context.Context, c *imapclient.Client) error { return c.Noop().Wait() }
	for i := range 5 {
		if err := p.Do(context.Background(), noop); err != nil {
			t.Fatalf("Do #%d: %v", i, err)
		}
	}
	if got := atomic.LoadInt32(&dials); got != 1 {
		t.Fatalf("sequential jobs dialed %d times, want 1 (warm connection should be reused)", got)
	}
}

// TestPoolMaxConnsCapsConcurrency asserts WithMaxConns(N) bounds concurrency:
// with N=2 and 6 jobs that each park until released, never more than N jobs run
// (hold a connection) at once. Deterministic via a counting barrier — the test
// blocks on channel sends/receives, it does not sleep-and-hope. The 150ms
// negative window only bounds how long we wait to (dis)prove an over-spawn.
func TestPoolMaxConnsCapsConcurrency(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))

	const maxConns = 2
	const jobs = 6

	var concurrent int32 // jobs currently parked (each holds one connection)
	var peak int32
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	entered := make(chan struct{}, jobs)

	p := imap.NewPool(dialLogin(t, srv), discardLogger(), imap.WithMaxConns(maxConns))
	t.Cleanup(func() { releaseAll(); p.Close() })

	var job imap.Job = func(_ context.Context, _ *imapclient.Client) error {
		n := atomic.AddInt32(&concurrent, 1)
		for {
			old := atomic.LoadInt32(&peak)
			if n <= old || atomic.CompareAndSwapInt32(&peak, old, n) {
				break
			}
		}
		entered <- struct{}{}
		<-release // hold the connection open until the test releases
		atomic.AddInt32(&concurrent, -1)
		return nil
	}

	var wg sync.WaitGroup
	for range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = p.Do(context.Background(), job)
		}()
	}

	// Exactly `maxConns` jobs can be parked at once; the rest are queued behind
	// the connection cap. Drain `maxConns` entry tokens, then prove no
	// (maxConns+1)-th arrives while all parked jobs are held.
	for range maxConns {
		<-entered
	}
	select {
	case <-entered:
		t.Fatalf("a %d-th job ran concurrently: WithMaxConns(%d) cap breached", maxConns+1, maxConns)
	case <-time.After(150 * time.Millisecond):
	}
	if got := atomic.LoadInt32(&peak); got > maxConns {
		t.Fatalf("peak concurrent jobs = %d, want <= %d", got, maxConns)
	}

	releaseAll()
	wg.Wait()
}

// TestPoolIdleTimeoutDrains asserts WithIdleTimeout drains transient (non-warm)
// connections after the timeout while keeping one warm connection. We force a
// transient worker by holding the warm worker busy, then assert the worker count
// falls back to the single warm connection once idle.
func TestPoolIdleTimeoutDrains(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))

	p := imap.NewPool(dialLogin(t, srv), discardLogger(),
		imap.WithMaxConns(4),
		imap.WithIdleTimeout(50*time.Millisecond),
	)
	t.Cleanup(p.Close)

	// Park two jobs concurrently to force a second (transient) worker to spawn.
	release := make(chan struct{})
	entered := make(chan struct{}, 2)
	var park imap.Job = func(_ context.Context, _ *imapclient.Client) error {
		entered <- struct{}{}
		<-release
		return nil
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); _ = p.Do(context.Background(), park) }()
	}
	<-entered
	<-entered
	if got := p.Workers(); got < 2 {
		t.Fatalf("expected >=2 workers while 2 jobs parked, got %d", got)
	}
	close(release)
	wg.Wait()

	// After the idle timeout the transient worker must drain back to the single
	// warm connection. Poll the public Workers() counter (bounded) rather than
	// sleeping a fixed duration.
	deadline := time.Now().Add(3 * time.Second)
	for p.Workers() > 1 {
		if time.Now().After(deadline) {
			t.Fatalf("idle workers did not drain: Workers()=%d, want <=1", p.Workers())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ========================================================================
// SHIT-DATA: Pool failure modes.
// ========================================================================

// TestPoolJobErrorPropagatesAndPoolUsable asserts a Job returning a (non
// connection-level) error is surfaced verbatim to the caller and does NOT poison
// the pool: a subsequent good job still runs. isConnErr treats *imap.Error as a
// server rejection that leaves the connection usable, so a returned sentinel
// error must not recycle the connection.
func TestPoolJobErrorPropagatesAndPoolUsable(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	p := imap.NewPool(dialLogin(t, srv), discardLogger())
	t.Cleanup(p.Close)

	sentinel := errors.New("boom")
	err := p.Do(context.Background(), func(ctx context.Context, c *imapclient.Client) error {
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("job error: got %v, want %v", err, sentinel)
	}

	// Pool must remain usable.
	var ran bool
	if err := p.Do(context.Background(), func(ctx context.Context, c *imapclient.Client) error {
		ran = true
		return c.Noop().Wait()
	}); err != nil {
		t.Fatalf("follow-up Do after bad job: %v", err)
	}
	if !ran {
		t.Fatal("follow-up job did not run (pool poisoned by prior error)")
	}
}

// TestPoolConnErrorRecyclesAndRetries asserts the bounded retry contract: a Job
// that fails with a CONNECTION-level error (io.EOF here — isConnErr treats EOF as
// a dead connection, distinct from a server *imap.Error) causes the pool to
// recycle the connection and retry the job on a fresh one. The first attempt
// fails, the second succeeds, and Do returns nil.
func TestPoolConnErrorRecyclesAndRetries(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))

	var dials int32
	connect := func(ctx context.Context) (*imap.Conn, error) {
		atomic.AddInt32(&dials, 1)
		return dialLogin(t, srv)(ctx)
	}
	p := imap.NewPool(connect, discardLogger())
	t.Cleanup(p.Close)

	var attempts int32
	err := p.Do(context.Background(), func(ctx context.Context, c *imapclient.Client) error {
		if atomic.AddInt32(&attempts, 1) == 1 {
			return io.ErrUnexpectedEOF // connection-level: forces recycle + retry
		}
		return nil // retried attempt succeeds
	})
	if err != nil {
		t.Fatalf("Do with one transient conn error: got %v, want nil after retry", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 2 {
		t.Fatalf("job ran %d times, want 2 (one failure + one retry)", got)
	}
	// A recycle must have dialed a fresh connection for the retry.
	if got := atomic.LoadInt32(&dials); got < 2 {
		t.Fatalf("dials = %d, want >= 2 (connection should be recycled on conn error)", got)
	}
}

// TestPoolConnErrorExhaustsAttempts asserts the retry bound: a Job that ALWAYS
// fails with a connection-level error is retried only up to maxJobAttempts and
// then surfaces the error, rather than requeuing forever.
func TestPoolConnErrorExhaustsAttempts(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	p := imap.NewPool(dialLogin(t, srv), discardLogger())
	t.Cleanup(p.Close)

	var attempts int32
	err := p.Do(context.Background(), func(ctx context.Context, c *imapclient.Client) error {
		atomic.AddInt32(&attempts, 1)
		return io.ErrUnexpectedEOF
	})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Do with persistent conn error: got %v, want io.ErrUnexpectedEOF", err)
	}
	// Bounded at maxJobAttempts (2): one initial + one retry.
	if got := atomic.LoadInt32(&attempts); got != 2 {
		t.Fatalf("job ran %d times, want exactly 2 (bounded retry)", got)
	}

	// Pool remains usable after exhausting retries.
	if err := p.Do(context.Background(), func(ctx context.Context, c *imapclient.Client) error {
		return c.Noop().Wait()
	}); err != nil {
		t.Fatalf("follow-up Do after exhausted retries: %v", err)
	}
}

// TestPoolCtxCancelAbortsJob asserts a cancelled context aborts the Do wait and
// returns the context error.
func TestPoolCtxCancelAbortsJob(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	p := imap.NewPool(dialLogin(t, srv), discardLogger())
	t.Cleanup(p.Close)

	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- p.Do(ctx, func(jobCtx context.Context, c *imapclient.Client) error {
			close(started)
			<-jobCtx.Done() // block until pool ctx OR our cancel unblocks Do
			return jobCtx.Err()
		})
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Do after cancel: got %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Do did not return after context cancel")
	}
}

// TestPoolClosedRejects asserts Do on a closed pool returns ErrPoolClosed, not a
// panic on a closed channel.
func TestPoolClosedRejects(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1))
	p := imap.NewPool(dialLogin(t, srv), discardLogger())
	p.Close()
	if err := p.Do(context.Background(), func(context.Context, *imapclient.Client) error { return nil }); !errors.Is(err, imap.ErrPoolClosed) {
		t.Fatalf("Do on closed pool: got %v, want ErrPoolClosed", err)
	}
}

// ========================================================================
// GOOD-DATA: Account.Watch end-to-end push (IDLE tier) + poll floor.
// ========================================================================

// newAccount wires an Account against srv with fast monitor timers so tests run
// deterministically without depending on production-default 45s/29m intervals.
func newAccount(t *testing.T, srv *imapServer, mailboxes []string) *imap.Account {
	t.Helper()
	a := imap.NewAccount(imap.AccountConfig{
		Address:      srv.addr,
		TLSConfig:    insecureTLS(),
		Username:     testUser,
		Password:     sealPass(t, testPass),
		Mailboxes:    mailboxes,
		NoopInterval: 100 * time.Millisecond,
		IdleRefresh:  200 * time.Millisecond,
		PollInterval: 100 * time.Millisecond,
		MinBackoff:   20 * time.Millisecond,
		MaxBackoff:   200 * time.Millisecond,
	}, discardLogger())
	t.Cleanup(a.Close)
	return a
}

// appendUntilDelivered injects messages until the monitor delivers a steady-state
// (non-resync) change hint for the mailbox. The monitor emits its "resync" hint
// BEFORE entering IDLE; a change landing in that startup window is (correctly)
// folded into the resync rather than surfaced separately, and IDLE is
// edge-triggered. So we keep appending — once the monitor is actively idling, the
// next append surfaces as a change. Deterministic (bounded by the deadline), not
// a fixed "sleep and hope" for the monitor to reach IDLE.
func appendUntilDelivered(t *testing.T, srv *imapServer, ch <-chan imap.Notification, mailbox string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	retry := time.NewTicker(200 * time.Millisecond)
	defer retry.Stop()
	srv.append(t, mailbox, sampleMsg)
	for {
		select {
		case n := <-ch:
			if n.Mailbox == mailbox && n.Reason != "resync" {
				return
			}
		case <-retry.C:
			srv.append(t, mailbox, sampleMsg)
		case <-deadline:
			t.Fatalf("no steady-state change hint for %q within deadline", mailbox)
		}
	}
}

// waitForNotification blocks until a hint with the exact mailbox AND reason
// arrives, ignoring unrelated hints (e.g. the initial "resync" the monitor emits
// on every (re)connect after seeding state — its gap-resync per RFC 2177's
// disconnect-window rationale).
// watched mailboxes in this suite happen to be INBOX.
//
//nolint:unparam // wantMailbox is a deliberate general parameter; all current
func waitForNotification(t *testing.T, ch <-chan imap.Notification, wantMailbox, wantReason string, timeout time.Duration) {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case n := <-ch:
			if n.Mailbox == wantMailbox && n.Reason == wantReason {
				return
			}
		case <-deadline:
			t.Fatalf("no %q notification for %q within %v", wantReason, wantMailbox, timeout)
		}
	}
}

// TestWatchDeliversNotificationOnNewMail is the end-to-end push test: with the
// monitor watching INBOX, appending a message must produce a change Notification
// for INBOX. This asserts the OBSERVABLE contract (a watched mailbox that gains a
// message yields a hint) without asserting the transport, because — see FINDING:
// IDLE/NOTIFY mode is gated pre-auth — the live monitor resolves to POLL against
// imapmemserver and surfaces the change via STATUS polling (RFC 2177 §3: a client
// that cannot IDLE "must poll for mailbox updates"; here that floor is what runs).
func TestWatchDeliversNotificationOnNewMail(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	a := newAccount(t, srv, []string{"INBOX"})
	ch := a.Watch([]string{"INBOX"})

	// Drain the initial "resync" hint emitted once the monitor session is up.
	waitForNotification(t, ch, "INBOX", "resync", 3*time.Second)

	// A steady-state change to INBOX must surface as a change hint. The "resync"
	// is emitted before watchIdle enters IDLE; since IDLE is edge-triggered, we
	// inject until one lands during active IDLE (see appendUntilDelivered).
	appendUntilDelivered(t, srv, ch, "INBOX")
}

// TestMonitorModeNegotiatedPostAuth verifies the mode is negotiated from the
// POST-authentication CAPABILITY (FIXED). imapmemserver advertises IDLE only in
// the authenticated state — the RFC-sanctioned norm (RFC 3501 §6.1.1 / RFC 9051
// §6.1.1: the capability set may change after login) — so a pre-auth read would
// miss it. Dial defers mode selection to Login: pre-login the mode is the poll
// floor; after Login it reflects the server's real (IDLE) support.
func TestMonitorModeNegotiatedPostAuth(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	cn, err := imap.Dial(imap.DialConfig{Address: srv.addr, TLSConfig: insecureTLS()}, discardLogger())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = cn.Close() })

	// Before negotiation the mode is the poll floor (neither Dial nor Login reads
	// CAPABILITY — mode is a monitor-only concern).
	if got := cn.Mode(); got != imap.ModePoll {
		t.Fatalf("pre-login Mode()=%v, want ModePoll (negotiation deferred)", got)
	}
	if err := cn.Login(testUser, sealPass(t, testPass)); err != nil {
		t.Fatalf("Login: %v", err)
	}
	// Login alone does NOT negotiate a mode (data-pool connections stay at POLL).
	if got := cn.Mode(); got != imap.ModePoll {
		t.Fatalf("post-login Mode()=%v, want ModePoll (Login must not negotiate)", got)
	}
	// The monitor connection negotiates post-auth and picks up IDLE.
	if err := cn.NegotiateMode(); err != nil {
		t.Fatalf("NegotiateMode: %v", err)
	}
	if got := cn.Mode(); got != imap.ModeIdle {
		t.Fatalf("post-negotiate Mode()=%v, want ModeIdle (from post-auth CAPABILITY)", got)
	}
}

// TestWatchDeliversViaIdleOnIMAP4rev1 verifies the monitor delivers changes via
// IDLE against a plain IMAP4rev1 server. imapmemserver advertises IDLE (a core
// IMAP4rev1 extension) only post-authentication, so with mode negotiated at Login
// the monitor correctly enters IDLE here — appending a message surfaces an EXISTS
// change for INBOX. (The pure poll floor — monitor.go's "poll" emit — is not
// reachable end-to-end against this mock, since it always offers IDLE post-auth;
// poll-mode SELECTION is covered by TestDialModeSelection's poll case.)
func TestWatchDeliversViaIdleOnIMAP4rev1(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1)) // server adds IDLE post-auth
	a := newAccount(t, srv, []string{"INBOX"})
	ch := a.Watch([]string{"INBOX"})

	waitForNotification(t, ch, "INBOX", "resync", 3*time.Second)
	appendUntilDelivered(t, srv, ch, "INBOX")
}

// TestWatchSameSetReusesMonitor asserts that Watch with an unchanged mailbox set
// returns the same notification channel (steady-state Ping must not churn the
// monitor connection).
func TestWatchSameSetReusesMonitor(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	a := newAccount(t, srv, []string{"INBOX"})
	ch1 := a.Watch([]string{"INBOX"})
	ch2 := a.Watch([]string{"INBOX"})
	if ch1 != ch2 {
		t.Fatal("Watch with same mailbox set returned a different channel (monitor churned)")
	}
}

// TestWatchEmptyDefaultsToInbox asserts Watch(nil) defaults to INBOX rather than
// watching nothing.
func TestWatchEmptyDefaultsToInbox(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	a := newAccount(t, srv, nil)
	ch := a.Watch(nil)
	waitForNotification(t, ch, "INBOX", "resync", 3*time.Second)
}

// TestAccountDoUsesPool exercises the Account → Pool path end-to-end with a real
// data job (independent of the monitor).
func TestAccountDoUsesPool(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	a := imap.NewAccount(imap.AccountConfig{
		Address:                srv.addr,
		TLSConfig:              insecureTLS(),
		Username:               testUser,
		Password:               sealPass(t, testPass),
		Mailboxes:              []string{"INBOX"},
		AllowMissingExtensions: true, // test server advertises no CONDSTORE/QRESYNC
	}, discardLogger())
	t.Cleanup(a.Close)

	if err := a.Do(context.Background(), func(ctx context.Context, c *imapclient.Client) error {
		_, err := c.Select("INBOX", &goimap.SelectOptions{ReadOnly: true}).Wait()
		return err
	}); err != nil {
		t.Fatalf("Account.Do: %v", err)
	}
}

// ========================================================================
// Monitor reconnect/backoff (driven via the exported Monitor API).
// ========================================================================

// TestMonitorReconnectsAfterConnectFailure asserts the monitor's resilience
// contract: a Connect that fails initially does not kill the monitor; it retries
// with backoff and, once Connect succeeds, establishes a session and emits the
// gap-resync hint. Deterministic — the test gates Connect on an atomic counter
// and blocks on the notification channel, no fixed sleeps.
func TestMonitorReconnectsAfterConnectFailure(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1))
	pass := sealPass(t, testPass)

	var calls int32
	connect := func(ctx context.Context, h *imapclient.UnilateralDataHandler) (*imap.Conn, error) {
		if atomic.AddInt32(&calls, 1) <= 2 {
			return nil, errors.New("simulated connect failure")
		}
		cn, err := imap.Dial(imap.DialConfig{Address: srv.addr, TLSConfig: insecureTLS(), Handler: h}, discardLogger())
		if err != nil {
			return nil, err
		}
		if err := cn.Login(testUser, pass); err != nil {
			_ = cn.Close()
			return nil, err
		}
		return cn, nil
	}

	m := imap.NewMonitor(imap.MonitorConfig{
		Connect:      connect,
		Mailboxes:    []string{"INBOX"},
		PollInterval: 100 * time.Millisecond,
		MinBackoff:   10 * time.Millisecond,
		MaxBackoff:   50 * time.Millisecond,
	}, discardLogger())
	m.Start()
	t.Cleanup(m.Close)

	waitForNotification(t, m.Notifications(), "INBOX", "resync", 3*time.Second)
	if got := atomic.LoadInt32(&calls); got < 3 {
		t.Fatalf("Connect called %d times; expected retries past the 2 failures", got)
	}
}

// TestMonitorReconfigureInPlaceKeepsConnection pins the Phase-0 contract: changing
// the watched mailbox set reconfigures the monitor on the LIVE connection (no
// redial), and the newly-added mailbox is then actively watched. Fewer
// connections is the whole point of per-user consolidation; in-place reconfigure
// is the mechanism, so "a folder-set change must not redial" is the invariant.
func TestMonitorReconfigureInPlaceKeepsConnection(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	if err := srv.user.Create("Archive", nil); err != nil {
		t.Fatalf("create Archive: %v", err)
	}
	pass := sealPass(t, testPass)

	var calls int32
	connect := func(_ context.Context, h *imapclient.UnilateralDataHandler) (*imap.Conn, error) {
		atomic.AddInt32(&calls, 1)
		cn, err := imap.Dial(imap.DialConfig{Address: srv.addr, TLSConfig: insecureTLS(), Handler: h}, discardLogger())
		if err != nil {
			return nil, err
		}
		if err := cn.Login(testUser, pass); err != nil {
			_ = cn.Close()
			return nil, err
		}
		return cn, nil
	}

	m := imap.NewMonitor(imap.MonitorConfig{
		Connect:      connect,
		Mailboxes:    []string{"INBOX"},
		NoopInterval: 100 * time.Millisecond,
		IdleRefresh:  150 * time.Millisecond,
		PollInterval: 100 * time.Millisecond,
		MinBackoff:   10 * time.Millisecond,
		MaxBackoff:   50 * time.Millisecond,
	}, discardLogger())
	m.Start()
	t.Cleanup(m.Close)
	ch := m.Notifications()

	// Initial session up: exactly one dial, INBOX resync.
	waitForNotification(t, ch, "INBOX", "resync", 3*time.Second)
	dialed := atomic.LoadInt32(&calls)
	if dialed != 1 {
		t.Fatalf("expected exactly 1 dial to bring up the monitor, got %d", dialed)
	}

	// Add Archive to the watched set on the live connection.
	m.SetMailboxes([]string{"INBOX", "Archive"})

	// The newly-added mailbox is seeded + resync'd by the in-place reconfigure...
	waitForNotification(t, ch, "Archive", "resync", 3*time.Second)
	// ...and crucially, without redialing.
	if got := atomic.LoadInt32(&calls); got != dialed {
		t.Fatalf("reconfigure redialed the monitor: dial count %d -> %d", dialed, got)
	}

	// Archive is now actively watched: a steady-state change surfaces, still on the
	// same connection.
	appendUntilDelivered(t, srv, ch, "Archive")
	if got := atomic.LoadInt32(&calls); got != dialed {
		t.Fatalf("delivery redialed the monitor: dial count %d -> %d", dialed, got)
	}
}

// monitorConnect returns a MonitorConnectFunc that dials + logs in against srv,
// wiring the unilateral handler so change hints are delivered.
func monitorConnect(t *testing.T, srv *imapServer) imap.MonitorConnectFunc {
	t.Helper()
	pass := sealPass(t, testPass)
	return func(_ context.Context, h *imapclient.UnilateralDataHandler) (*imap.Conn, error) {
		cn, err := imap.Dial(imap.DialConfig{Address: srv.addr, TLSConfig: insecureTLS(), Handler: h}, discardLogger())
		if err != nil {
			return nil, err
		}
		if err := cn.Login(testUser, pass); err != nil {
			_ = cn.Close()
			return nil, err
		}
		return cn, nil
	}
}

// TestMonitorFanOutPerSubscriber pins the per-device isolation guarantee: a
// mailbox's change hint reaches only subscribers of that mailbox. One monitor,
// two devices — INBOX-only and Archive-only — and an Archive change reaches the
// Archive device and NEVER the INBOX device.
func TestMonitorFanOutPerSubscriber(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	if err := srv.user.Create("Archive", nil); err != nil {
		t.Fatalf("create Archive: %v", err)
	}

	m := imap.NewMonitor(imap.MonitorConfig{
		Connect:      monitorConnect(t, srv),
		Mailboxes:    []string{"INBOX", "Archive"},
		NoopInterval: 100 * time.Millisecond,
		IdleRefresh:  150 * time.Millisecond,
		PollInterval: 100 * time.Millisecond,
		MinBackoff:   10 * time.Millisecond,
		MaxBackoff:   50 * time.Millisecond,
	}, discardLogger())

	// Subscribe before Start so both are registered when the session resync fires.
	chInbox := m.Subscribe("devA", []string{"INBOX"})
	chArchive := m.Subscribe("devB", []string{"Archive"})
	m.Start()
	t.Cleanup(m.Close)

	// Each subscriber receives only its own mailbox's resync.
	waitForNotification(t, chInbox, "INBOX", "resync", 3*time.Second)
	waitForNotification(t, chArchive, "Archive", "resync", 3*time.Second)

	// A change to Archive reaches the Archive subscriber...
	appendUntilDelivered(t, srv, chArchive, "Archive")

	// ...and never leaks to the INBOX-only subscriber.
	deadline := time.After(700 * time.Millisecond)
	for {
		select {
		case n := <-chInbox:
			if n.Mailbox == "Archive" {
				t.Fatalf("INBOX-only subscriber got an Archive hint (%s) — fan-out filter leaked", n.Reason)
			}
		case <-deadline:
			return
		}
	}
}

// TestMonitorResyncFansToAllSubscribers pins that the gap-resync hint emitted
// when a session comes up reaches EVERY subscriber of the mailbox — so each
// device re-pulls after a (re)connect, not just one.
func TestMonitorResyncFansToAllSubscribers(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))

	m := imap.NewMonitor(imap.MonitorConfig{
		Connect:      monitorConnect(t, srv),
		Mailboxes:    []string{"INBOX"},
		NoopInterval: 100 * time.Millisecond,
		IdleRefresh:  150 * time.Millisecond,
		PollInterval: 100 * time.Millisecond,
		MinBackoff:   10 * time.Millisecond,
		MaxBackoff:   50 * time.Millisecond,
	}, discardLogger())

	chA := m.Subscribe("devA", []string{"INBOX"})
	chB := m.Subscribe("devB", []string{"INBOX"})
	m.Start()
	t.Cleanup(m.Close)

	waitForNotification(t, chA, "INBOX", "resync", 3*time.Second)
	waitForNotification(t, chB, "INBOX", "resync", 3*time.Second)
}
