// Package imap manages IMAP connections to backend servers on behalf of EAS
// accounts: one monitor connection per account (NOTIFY/IDLE/poll, chosen from
// CAPABILITY) plus an elastic pool of data connections fed by a FIFO queue.
// It is built on a local fork of go-imap/v2 (see third_party/go-imap-v2) whose
// RFC 5465 NOTIFY encoder bugs are patched.
package imap

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset" // init sets message.CharsetReader (body decode); charset.Reader feeds the WordDecoder (headers)

	"imap-activesync/internal/logger"
	"imap-activesync/internal/secret"
)

// MonitorMode is how a connection watches a mailbox for changes. The daemon
// prefers NOTIFY, falls back to IDLE, and uses polling as the universal floor.
type MonitorMode int

const (
	// ModePoll periodically re-examines mailboxes (works against any server).
	ModePoll MonitorMode = iota
	// ModeIdle uses RFC 2177 IDLE.
	ModeIdle
	// ModeNotify uses RFC 5465 NOTIFY.
	ModeNotify
)

func (m MonitorMode) String() string {
	switch m {
	case ModeNotify:
		return "NOTIFY"
	case ModeIdle:
		return "IDLE"
	case ModePoll:
		return "POLL"
	default:
		return "unknown"
	}
}

// DialConfig configures a single IMAP connection.
type DialConfig struct {
	// Address is the backend "host:port".
	Address string
	// StartTLS upgrades a plain connection with STARTTLS (port 143) instead of
	// negotiating implicit TLS at connect (port 993).
	StartTLS bool
	// TLSConfig overrides the default TLS configuration. Nil uses Go's secure
	// defaults (verify the chain and host).
	TLSConfig *tls.Config
	// Handler receives unilateral data (new mail, expunges, flag changes). It
	// MUST be wired before dialing so no notification is missed.
	Handler *imapclient.UnilateralDataHandler
}

// Conn is one IMAP connection plus the change-detection mode negotiated from
// the server's advertised capabilities.
type Conn struct {
	c       *imapclient.Client
	mode    MonitorMode
	addr    string
	log     *logger.Logger
	qresync bool // QRESYNC enabled on this connection (data pool only)
}

// Dial opens a TLS IMAP connection, verifies capabilities, and selects the
// change-detection mode (NOTIFY → IDLE → poll). It refuses servers it cannot
// reach or whose greeting/capability handshake fails; a server lacking both
// NOTIFY and IDLE still connects and is driven by polling.
func Dial(cfg DialConfig, log *logger.Logger) (*Conn, error) {
	opts := &imapclient.Options{
		TLSConfig:             cfg.TLSConfig,
		UnilateralDataHandler: cfg.Handler,
		// Decode RFC 2047 encoded-words in ENVELOPE headers (Subject/From/…) for
		// every charset go-message knows, not just the ASCII/UTF-8/Latin-1 the
		// stdlib default handles.
		WordDecoder: &mime.WordDecoder{CharsetReader: charset.Reader},
		// TCP keepalive probes idle sockets so the OS surfaces a dead connection to
		// the go-imap read loop via a network error, which closes Client.Closed().
		// Without this, a NAT/firewall that silently drops idle connections leaves
		// the read loop blocked forever (idleReadTimeout = 0).
		Dialer: &net.Dialer{
			Timeout:   30 * time.Second, // preserve go-imap's defaultDialTimeout
			KeepAlive: 30 * time.Second,
		},
	}
	// At TRACE, mirror the raw IMAP protocol (commands + responses) into the log.
	// Credentials are redacted and long lines (message bodies) truncated by the
	// tracer. Gated so normal runs pay nothing for the tee.
	if log != nil && log.Enabled(context.Background(), logger.LevelTrace) {
		opts.DebugWriter = newIMAPTracer(log)
	}
	// STARTTLS (port 143) dials plaintext then upgrades; implicit TLS (port 993)
	// negotiates TLS at connect. Either way the session is TLS-protected before
	// LOGIN.
	dial := imapclient.DialTLS
	scheme := "implicit-tls"
	if cfg.StartTLS {
		dial = imapclient.DialStartTLS
		scheme = "starttls"
	}
	cl, err := dial(cfg.Address, opts)
	if err != nil {
		// A refused dial / failed TLS handshake is transient: tag it so the EAS
		// layer answers 503 (back off) rather than a generic 500.
		return nil, fmt.Errorf("imap: dial %s (%s): %w: %w", cfg.Address, scheme, ErrUnavailable, err)
	}

	// The change-detection mode is negotiated AFTER login (see Login). IDLE and
	// NOTIFY are commonly advertised only post-authentication, and the post-auth
	// CAPABILITY is the authoritative one (RFC 3501 / RFC 9051 §6.1.1); reading it
	// pre-auth both misses those extensions and wastes a round trip. Default to
	// the poll floor until login negotiates the real mode.
	if log != nil {
		// Transport only: TCP + TLS are up, but the session is NOT usable until
		// LOGIN succeeds. The authenticated/ready milestone is logged in Login.
		log.Trace("imap transport connected", "addr", cfg.Address, "scheme", scheme)
	}
	return &Conn{c: cl, mode: ModePoll, addr: cfg.Address, log: log}, nil
}

// Login authenticates the connection. The password is opened from its sealed
// in-memory form only for the duration of the LOGIN and zeroed immediately after.
// Change-detection mode is NOT negotiated here — that is a monitor-only concern
// (see NegotiateMode); data-pool connections never watch and so skip it.
func (cn *Conn) Login(username string, password secret.Value) error {
	return password.Use(func(pt []byte) error {
		if err := cn.c.Login(username, string(pt)).Wait(); err != nil {
			return fmt.Errorf("imap: login %s: %w: %w", username, loginErrorClass(err), err)
		}
		if cn.log != nil {
			// The connection is now authenticated and usable — the real "established".
			cn.log.Debug("imap connection ready", "addr", cn.addr)
		}
		return nil
	})
}

// NegotiateMode selects the change-detection mode from the post-auth CAPABILITY
// (NOTIFY > IDLE > poll). Only the dedicated monitor connection calls this;
// NOTIFY/IDLE is never enabled on the data pool, whose connections exist solely
// to run the FIFO job queue (fetch/store/flag/move/expunge).
func (cn *Conn) NegotiateMode() error {
	caps, err := cn.c.Capability().Wait()
	if err != nil {
		// Post-auth capability is a live-server hiccup, not a credential problem.
		return fmt.Errorf("imap: capability %s: %w: %w", cn.addr, ErrUnavailable, err)
	}
	switch {
	case caps.Has(imap.CapNotify):
		cn.mode = ModeNotify
	case caps.Has(imap.CapIdle):
		cn.mode = ModeIdle
	default:
		cn.mode = ModePoll
	}
	if cn.log != nil {
		cn.log.Debug("imap mode negotiated", "addr", cn.addr, "mode", cn.mode.String())
	}
	return nil
}

// EnsureSyncExtensions verifies the backend advertises CONDSTORE + QRESYNC
// (RFC 7162) and, when present, issues ENABLE QRESYNC on this connection so the
// sync engine can use CHANGEDSINCE/VANISHED and the server reports expunges as
// VANISHED. Only the data pool calls this; the monitor stays on EXPUNGE/NOTIFY.
// Returns ErrMissingExtensions if the server lacks the extensions, leaving the
// caller to decide between refusing the connection and falling back to legacy.
func (cn *Conn) EnsureSyncExtensions() error {
	caps := cn.c.Caps()
	// CONDSTORE/QRESYNC are commonly advertised only post-authentication, so the
	// cached (greeting) capability set may not list them. Refresh before deciding
	// they're absent — otherwise a capable backend gets wrongly refused.
	if !caps.Has(imap.CapCondStore) || !caps.Has(imap.CapQResync) {
		c, err := cn.c.Capability().Wait()
		if err != nil {
			return fmt.Errorf("imap: capability %s: %w: %w", cn.addr, ErrUnavailable, err)
		}
		caps = c
	}
	if !caps.Has(imap.CapCondStore) || !caps.Has(imap.CapQResync) {
		return ErrMissingExtensions
	}
	if _, err := cn.c.Enable(imap.CapQResync).Wait(); err != nil {
		return fmt.Errorf("imap: enable qresync %s: %w: %w", cn.addr, ErrUnavailable, err)
	}
	cn.qresync = true
	return nil
}

// SupportsQResync reports whether QRESYNC was enabled on this connection.
func (cn *Conn) SupportsQResync() bool { return cn.qresync }

// loginErrorClass maps a failed LOGIN to its disposition. A handful of RFC 5530
// response codes mean "the server is temporarily unable", which is transient
// (back off); every other LOGIN failure — AUTHENTICATIONFAILED, AUTHORIZATIONFAILED,
// EXPIRED, or a bare NO — means the credential was refused, so the device must
// re-authenticate rather than retry a password the backend has already rejected.
func loginErrorClass(err error) error {
	var ie *imap.Error
	if errors.As(err, &ie) {
		switch ie.Code {
		case imap.ResponseCodeUnavailable, imap.ResponseCodeContactAdmin,
			imap.ResponseCodeServerBug, imap.ResponseCodePrivacyRequired:
			// PRIVACYREQUIRED (RFC 5530): the server demands a stronger TLS/privacy
			// layer — a transport condition, not a wrong credential. Re-prompting
			// for a password can never fix it, so treat it as transient.
			return ErrUnavailable
		}
	}
	return ErrAuth
}

// Mode returns the negotiated change-detection mode.
func (cn *Conn) Mode() MonitorMode { return cn.mode }

// Client exposes the underlying go-imap client for command execution by the
// connection pool and monitor.
func (cn *Conn) Client() *imapclient.Client { return cn.c }

// Log returns this connection's scoped logger (carries conn id + role), so
// callers can keep a connection's whole lifetime under one correlation key.
func (cn *Conn) Log() *logger.Logger { return cn.log }

// logoutTimeout bounds the polite LOGOUT on Close. A LOGOUT against a
// silently-dead socket would otherwise block on the client's ~30s read timeout,
// and Close runs serialized during pool shutdown — so N dead connections would
// stall shutdown by N×30s. Time-box it and fall back to closing the socket.
const logoutTimeout = 2 * time.Second

// Close logs out and closes the connection. LOGOUT is best-effort and time-boxed
// so a dead connection cannot stall shutdown.
func (cn *Conn) Close() error {
	if cn.log != nil {
		cn.log.Debug("imap disconnecting", "addr", cn.addr)
	}
	done := make(chan error, 1)
	go func() { done <- cn.c.Logout().Wait() }()
	select {
	case err := <-done:
		if err != nil {
			_ = cn.c.Close()
			return fmt.Errorf("imap: logout %s: %w", cn.addr, err)
		}
		return nil
	case <-time.After(logoutTimeout):
		// LOGOUT is taking too long (likely a dead socket); drop the connection.
		_ = cn.c.Close()
		return nil
	}
}
