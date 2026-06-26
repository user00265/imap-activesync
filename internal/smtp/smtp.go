// Package smtp submits outbound messages to a domain's SMTP submission endpoint
// on behalf of an EAS account. It is used by SendMail (and the planned
// SmartReply / SmartForward).
package smtp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"time"
)

// Submission failure classes. SendMail/SmartReply/SmartForward map these to the
// [MS-ASCMD] §2.2.2 ComposeMail Status the device receives:
//   - ErrNoRecipients      → 119 MessageHasNoRecipient
//   - ErrTransient         → 111 ServerErrorRetryLater (connection/greet/TLS)
//   - ErrRecipientRejected → 116 MessageRecipientUnresolved (RCPT TO refused)
//   - anything else        → 120 MailSubmissionFailed
var (
	// ErrNoRecipients is returned when a message has no envelope recipients.
	ErrNoRecipients = errors.New("smtp: message has no recipients")
	// ErrTransient wraps a connection-level failure (dial, greeting, STARTTLS)
	// that may succeed on a later attempt.
	ErrTransient = errors.New("smtp: transient submission failure")
	// ErrRecipientRejected wraps an SMTP server rejecting a RCPT TO address.
	ErrRecipientRejected = errors.New("smtp: recipient rejected")
)

const dialTimeout = 30 * time.Second

// Submitter sends messages to one submission endpoint.
type Submitter struct {
	addr      string
	startTLS  bool
	tlsConfig *tls.Config
}

// New returns a Submitter for addr ("host:port"). When startTLS is false the
// connection uses implicit TLS (e.g. port 465); when true it upgrades a plain
// connection with STARTTLS (e.g. port 587). tlsConfig may be nil for secure
// defaults.
func New(addr string, startTLS bool, tlsConfig *tls.Config) *Submitter {
	return &Submitter{addr: addr, startTLS: startTLS, tlsConfig: tlsConfig}
}

// Send authenticates (when offered) and submits msg from `from` to the given
// recipients. The connection is always TLS-protected before AUTH.
func (s *Submitter) Send(ctx context.Context, username, password, from string, to []string, msg []byte) error {
	if len(to) == 0 {
		return ErrNoRecipients
	}
	host, _, err := net.SplitHostPort(s.addr)
	if err != nil {
		return fmt.Errorf("smtp: address %q: %w", s.addr, err)
	}

	client, err := s.dial(ctx, host)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	if ok, _ := client.Extension("AUTH"); ok && password != "" {
		// Custom PLAIN auth: net/smtp's PlainAuth refuses on a connection it
		// doesn't know is TLS (implicit-TLS dials look plain to it), but we only
		// ever reach here over TLS.
		if err := client.Auth(&plainAuth{username: username, password: password}); err != nil {
			return wrapSMTP("auth", err, false)
		}
	}
	if err := client.Mail(from); err != nil {
		return wrapSMTP(fmt.Sprintf("MAIL FROM <%s>", from), err, false)
	}
	for _, rcpt := range to {
		if err := client.Rcpt(rcpt); err != nil {
			return wrapSMTP(fmt.Sprintf("RCPT TO <%s>", rcpt), err, true)
		}
	}
	w, err := client.Data()
	if err != nil {
		return wrapSMTP("DATA", err, false)
	}
	if _, err := w.Write(msg); err != nil {
		return wrapSMTP("write body", err, false)
	}
	if err := w.Close(); err != nil {
		return wrapSMTP("finalize body", err, false)
	}
	if err := client.Quit(); err != nil {
		return wrapSMTP("QUIT", err, false)
	}
	return nil
}

// wrapSMTP classifies an SMTP command error by its reply code (RFC 5321 §4.2.1):
// a 4yz reply is transient (retry later → 111); a 5yz reply on RCPT TO is a
// rejected recipient (→ 116). Anything else stays a generic submission failure
// (→ 120). recipient marks the RCPT TO stage, where a 5yz means "bad address".
func wrapSMTP(stage string, err error, recipient bool) error {
	var te *textproto.Error
	if errors.As(err, &te) {
		switch {
		case te.Code >= 400 && te.Code < 500:
			return fmt.Errorf("smtp: %s: %w: %w", stage, ErrTransient, err)
		case recipient && te.Code >= 500 && te.Code < 600:
			return fmt.Errorf("smtp: %s: %w: %w", stage, ErrRecipientRejected, err)
		}
	}
	return fmt.Errorf("smtp: %s: %w", stage, err)
}

func (s *Submitter) dial(ctx context.Context, host string) (*smtp.Client, error) {
	netDialer := &net.Dialer{Timeout: dialTimeout}

	if s.startTLS {
		conn, err := netDialer.DialContext(ctx, "tcp", s.addr)
		if err != nil {
			return nil, fmt.Errorf("smtp: dial %s: %w: %w", s.addr, ErrTransient, err)
		}
		client, err := smtp.NewClient(conn, host)
		if err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("smtp: greet: %w: %w", ErrTransient, err)
		}
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(s.tlsForHost(host)); err != nil {
				_ = client.Close()
				return nil, fmt.Errorf("smtp: STARTTLS: %w: %w", ErrTransient, err)
			}
		} else {
			// STARTTLS was requested but the server does not advertise it (or a
			// MITM stripped it from the EHLO response). Abort rather than
			// downgrade — we authenticate with PLAIN and must never transmit the
			// credential or message body in the clear (RFC 3207 §4: a client that
			// cannot start TLS SHOULD abort the connection).
			_ = client.Close()
			return nil, fmt.Errorf("smtp: STARTTLS requested but not offered by %s; refusing to send credentials over plaintext", s.addr)
		}
		return client, nil
	}

	tlsDialer := &tls.Dialer{NetDialer: netDialer, Config: s.tlsForHost(host)}
	conn, err := tlsDialer.DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return nil, fmt.Errorf("smtp: TLS dial %s: %w: %w", s.addr, ErrTransient, err)
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("smtp: greet: %w: %w", ErrTransient, err)
	}
	return client, nil
}

func (s *Submitter) tlsForHost(host string) *tls.Config {
	if s.tlsConfig != nil {
		return s.tlsConfig
	}
	return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
}

// plainAuth implements SASL PLAIN without net/smtp's TLS-detection guard (the
// caller guarantees TLS).
type plainAuth struct {
	username, password string
}

func (a *plainAuth) Start(_ *smtp.ServerInfo) (string, []byte, error) {
	return "PLAIN", []byte("\x00" + a.username + "\x00" + a.password), nil
}

func (a *plainAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("smtp: unexpected server challenge")
	}
	return nil, nil
}
