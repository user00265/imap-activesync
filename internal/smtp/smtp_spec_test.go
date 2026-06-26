package smtp_test

// Spec-first, black-box conformance suite for the SMTP submission client
// (internal/smtp.Submitter). Every expectation cites the local RFC text under
// docs/rfc/ with the section that was verified there. The suite drives the
// public surface (New + Send) against the in-process mock in
// mockserver_test.go and asserts on the bytes the client put on the wire.
//
// Verified RFC sections (file → section → behaviour):
//   docs/rfc/rfc5321-smtp.txt §3.3   — MAIL FROM:<reverse-path>, one RCPT TO
//                                       per recipient, then DATA; 250 OK; a
//                                       550 reply rejects a recipient.
//   docs/rfc/rfc5321-smtp.txt §4.5.2 — DATA transparency: a body line whose
//                                       first char is '.' gets a leading '.'
//                                       stuffed, removed by the receiver.
//   docs/rfc/rfc4954-smtp-auth.txt §4 — AUTH mechanism [initial-response];
//                                       initial-response is BASE64 (RFC 4648).
//   docs/rfc/rfc4954-smtp-auth.txt §4 (l.265-277) / §6 (l.573,600)
//                                     — success = 235, failure = 535.
//   docs/rfc/rfc4954-smtp-auth.txt §4.1 (l.385) — the PLAIN [RFC 4616]
//                                       initial-response decodes to
//                                       authzid NUL authcid NUL passwd; the
//                                       worked example dGVzdAB0ZXN0ADEyMzQ=
//                                       is "test\0test\01234".
//   docs/rfc/rfc3207-starttls.txt §4 / §4.1 — STARTTLS upgrades a plain
//                                       session; a client that cannot reach a
//                                       protected channel SHOULD abort.

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"imap-activesync/internal/smtp"
)

const (
	testUser = "alice@example.com"
	testPass = "s3cr3t-pass"
	testFrom = "alice@example.com"
)

// insecureTLS trusts the mock's self-signed cert. The eas notes and the
// production config both rely on InsecureSkipVerify for self-signed backends;
// here it is the only honest way to talk to a throwaway localhost cert.
func insecureTLS() *tls.Config {
	return &tls.Config{InsecureSkipVerify: true} //nolint:gosec // test-only self-signed cert
}

func waitReceived(t *testing.T, sink *smtpCapture) captureSnapshot {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snap := sink.snapshot(); snap.received {
			return snap
		}
		time.Sleep(2 * time.Millisecond)
	}
	return sink.snapshot()
}

// ---------------------------------------------------------------------------
// GOOD DATA — must pass.
// ---------------------------------------------------------------------------

// Implicit-TLS happy path: the envelope and body must match what the client
// transmitted. RFC 5321 §3.3 (MAIL FROM / one RCPT TO per recipient / DATA).
func TestSend_ImplicitTLS_EnvelopeAndBody(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{implicitTLS: true, advertiseAuth: true}, sink)

	to := []string{"bob@example.net", "carol@example.org"}
	msg := []byte("From: alice@example.com\r\n" +
		"To: bob@example.net\r\n" +
		"Subject: hello\r\n" +
		"\r\n" +
		"body line one\r\n")

	s := smtp.New(addr, false, insecureTLS())
	if err := s.Send(context.Background(), testUser, testPass, testFrom, to, msg); err != nil {
		t.Fatalf("Send: %v", err)
	}

	snap := waitReceived(t, sink)
	if !snap.received {
		t.Fatal("server never completed DATA")
	}
	// RFC 5321 §3.3: MAIL FROM:<reverse-path>.
	if snap.from != testFrom {
		t.Errorf("MAIL FROM reverse-path = %q, want %q (RFC 5321 §3.3)", snap.from, testFrom)
	}
	// RFC 5321 §3.3: one RCPT TO per recipient, in order.
	if !slices.Equal(snap.rcpt, to) {
		t.Errorf("RCPT TO = %v, want %v (RFC 5321 §3.3)", snap.rcpt, to)
	}
	// DATA must be the exact msg bytes.
	if !bytes.Equal(snap.data, msg) {
		t.Errorf("DATA body = %q, want %q", snap.data, msg)
	}
	// The whole session was encrypted (implicit TLS).
	if snap.dataPlain {
		t.Error("DATA was transmitted before TLS protection")
	}
}

// AUTH PLAIN credential format. RFC 4954 §4.1 (worked example l.385) +
// RFC 4616 PLAIN: initial-response = authzid NUL authcid NUL passwd, base64.
func TestSend_AuthPlain_CredentialFormat(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{implicitTLS: true, advertiseAuth: true}, sink)

	s := smtp.New(addr, false, insecureTLS())
	err := s.Send(context.Background(), testUser, testPass, testFrom,
		[]string{"bob@example.net"}, []byte("Subject: x\r\n\r\nhi\r\n"))
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	snap := waitReceived(t, sink)

	if !snap.authSeen {
		t.Fatal("client never issued AUTH despite advertised AUTH PLAIN (RFC 4954 §4)")
	}
	// RFC 4616 PLAIN format as shown decoded in RFC 4954 §4.1: the raw
	// initial-response is authzid NUL authcid NUL passwd. The client sends an
	// empty authzid.
	wantRaw := []byte("\x00" + testUser + "\x00" + testPass)
	if !bytes.Equal(snap.authRaw, wantRaw) {
		t.Errorf("PLAIN initial-response = %q, want %q (RFC 4954 §4.1 / RFC 4616)", snap.authRaw, wantRaw)
	}
	if snap.authUser != testUser || snap.authPass != testPass {
		t.Errorf("decoded creds = (%q,%q), want (%q,%q)", snap.authUser, snap.authPass, testUser, testPass)
	}
}

// STARTTLS transport: New(addr, true, tls) must upgrade the plain session
// before sending the body. RFC 3207 §4 (STARTTLS upgrades the session).
func TestSend_StartTLS_EnvelopeAndBody(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{advertiseTLS: true, advertiseAuth: true}, sink)

	to := []string{"bob@example.net"}
	msg := []byte("Subject: starttls\r\n\r\nover an upgraded channel\r\n")

	s := smtp.New(addr, true, insecureTLS())
	if err := s.Send(context.Background(), testUser, testPass, testFrom, to, msg); err != nil {
		t.Fatalf("Send (STARTTLS): %v", err)
	}
	snap := waitReceived(t, sink)

	if !snap.startTLS {
		t.Error("STARTTLS handshake never happened (RFC 3207 §4)")
	}
	if snap.dataPlain {
		t.Error("DATA reached the server before the STARTTLS upgrade — cleartext leak (RFC 3207 §4)")
	}
	if snap.from != testFrom || !slices.Equal(snap.rcpt, to) {
		t.Errorf("envelope = from %q rcpt %v, want from %q rcpt %v", snap.from, snap.rcpt, testFrom, to)
	}
	if !bytes.Equal(snap.data, msg) {
		t.Errorf("DATA body = %q, want %q", snap.data, msg)
	}
	// Credentials must not have crossed the wire before TLS came up.
	if snap.authSeen && snap.dataPlain {
		t.Error("AUTH issued before TLS upgrade")
	}
}

// Multiple recipients each get their own RCPT TO. RFC 5321 §3.3 ("series of
// one or more RCPT commands").
func TestSend_MultipleRecipients(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{implicitTLS: true, advertiseAuth: true}, sink)

	to := []string{"a@x.test", "b@y.test", "c@z.test"}
	s := smtp.New(addr, false, insecureTLS())
	if err := s.Send(context.Background(), testUser, testPass, testFrom, to,
		[]byte("Subject: multi\r\n\r\nhi\r\n")); err != nil {
		t.Fatalf("Send: %v", err)
	}
	snap := waitReceived(t, sink)
	if !slices.Equal(snap.rcpt, to) {
		t.Errorf("RCPT TO = %v, want one per recipient %v (RFC 5321 §3.3)", snap.rcpt, to)
	}
}

// Dot-stuffing transparency. A body line beginning with '.' must survive the
// round trip byte-for-byte. RFC 5321 §4.5.2.
func TestSend_DotStuffing_Transparency(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{implicitTLS: true, advertiseAuth: true}, sink)

	// A line that is a single "." and a line starting with "." — both are the
	// dangerous cases §4.5.2 exists for.
	msg := []byte("Subject: dots\r\n" +
		"\r\n" +
		"normal line\r\n" +
		".this line starts with a dot\r\n" +
		"..already two dots\r\n" +
		"trailing\r\n")

	s := smtp.New(addr, false, insecureTLS())
	if err := s.Send(context.Background(), testUser, testPass, testFrom,
		[]string{"bob@example.net"}, msg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	snap := waitReceived(t, sink)
	if !bytes.Equal(snap.data, msg) {
		t.Errorf("dot-stuffed body did not round-trip (RFC 5321 §4.5.2)\n got: %q\nwant: %q", snap.data, msg)
	}
}

// No AUTH advertised → the client must not attempt AUTH and must still
// deliver. RFC 4954 §4 (AUTH is an advertised extension; absent it, none is
// attempted).
func TestSend_NoAuthAdvertised_SkipsAuth(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{implicitTLS: true, advertiseAuth: false}, sink)

	s := smtp.New(addr, false, insecureTLS())
	if err := s.Send(context.Background(), testUser, testPass, testFrom,
		[]string{"bob@example.net"}, []byte("Subject: x\r\n\r\nhi\r\n")); err != nil {
		t.Fatalf("Send: %v", err)
	}
	snap := waitReceived(t, sink)
	if snap.authSeen {
		t.Error("client issued AUTH although the server did not advertise it (RFC 4954 §4)")
	}
	if !snap.received {
		t.Error("message not delivered when AUTH is unavailable")
	}
}

// ---------------------------------------------------------------------------
// SHIT DATA / FAILURE — must fail closed (return an error).
// ---------------------------------------------------------------------------

// Server rejects AUTH with 535 → Send MUST return an error. RFC 4954 §4
// (l.274-277) / §6 (l.600): 535 = credentials invalid.
func TestSend_AuthRejected535_Errors(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{implicitTLS: true, advertiseAuth: true, rejectAuth: true}, sink)

	s := smtp.New(addr, false, insecureTLS())
	err := s.Send(context.Background(), testUser, testPass, testFrom,
		[]string{"bob@example.net"}, []byte("Subject: x\r\n\r\nhi\r\n"))
	if err == nil {
		t.Fatal("Send returned nil on a 535 AUTH rejection — failure swallowed as success (RFC 4954 §6)")
	}
	if sink.snapshot().received {
		t.Error("message was delivered despite AUTH being rejected")
	}
}

// A recipient rejected with 550 → Send MUST return an error. RFC 5321 §3.3
// (a non-deliverable RCPT TO gets 550).
func TestSend_RecipientRejected550_Errors(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{implicitTLS: true, advertiseAuth: true, rejectRcpt: true}, sink)

	s := smtp.New(addr, false, insecureTLS())
	err := s.Send(context.Background(), testUser, testPass, testFrom,
		[]string{"nobody@example.net"}, []byte("Subject: x\r\n\r\nhi\r\n"))
	if err == nil {
		t.Fatal("Send returned nil after a 550 RCPT rejection (RFC 5321 §3.3)")
	}
	if !strings.Contains(err.Error(), "RCPT") {
		t.Errorf("error %q does not identify the RCPT failure", err)
	}
}

// Server drops the connection right after the greeting → Send MUST error,
// not hang or silently succeed. (Generic SMTP robustness; no body can be
// delivered over a dead socket — RFC 5321 §3.3 transaction never completes.)
func TestSend_ConnectionDropped_Errors(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{implicitTLS: true, dropAfterGreet: true}, sink)

	s := smtp.New(addr, false, insecureTLS())
	err := s.Send(context.Background(), testUser, testPass, testFrom,
		[]string{"bob@example.net"}, []byte("Subject: x\r\n\r\nhi\r\n"))
	if err == nil {
		t.Fatal("Send returned nil although the server dropped the connection")
	}
	if sink.snapshot().received {
		t.Error("server recorded a delivery on a dropped connection")
	}
}

// Context cancellation during dial → Send MUST error via ctx, not block.
func TestSend_ContextCancelled_Errors(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{implicitTLS: true, advertiseAuth: true}, sink)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled before dial

	s := smtp.New(addr, false, insecureTLS())
	err := s.Send(ctx, testUser, testPass, testFrom,
		[]string{"bob@example.net"}, []byte("Subject: x\r\n\r\nhi\r\n"))
	if err == nil {
		t.Fatal("Send returned nil with an already-cancelled context")
	}
}

// TLS cert mismatch without InsecureSkipVerify → Send MUST error. The mock's
// cert is self-signed and untrusted; honest verification has to reject it.
// (RFC 3207 §4.1: the client decides whether the channel is trustworthy and
// SHOULD abort if not.)
func TestSend_UntrustedCert_Errors(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{implicitTLS: true, advertiseAuth: true}, sink)

	// ServerName set, verification ON (no InsecureSkipVerify) → self-signed
	// cert from an unknown CA must fail the handshake.
	s := smtp.New(addr, false, &tls.Config{ServerName: "localhost", MinVersion: tls.VersionTLS12})
	err := s.Send(context.Background(), testUser, testPass, testFrom,
		[]string{"bob@example.net"}, []byte("Subject: x\r\n\r\nhi\r\n"))
	if err == nil {
		t.Fatal("Send accepted an untrusted self-signed cert (RFC 3207 §4.1)")
	}
	if sink.snapshot().received {
		t.Error("delivery completed despite an untrusted TLS cert")
	}
}

// Empty recipient list → the documented contract is ErrNoRecipients.
func TestSend_NoRecipients_ReturnsErrNoRecipients(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{implicitTLS: true, advertiseAuth: true}, sink)

	s := smtp.New(addr, false, insecureTLS())
	err := s.Send(context.Background(), testUser, testPass, testFrom, nil,
		[]byte("Subject: x\r\n\r\nhi\r\n"))
	if !errors.Is(err, smtp.ErrNoRecipients) {
		t.Fatalf("empty recipients: got %v, want ErrNoRecipients", err)
	}
	if sink.snapshot().received {
		t.Error("a message with no recipients was nonetheless transmitted")
	}
}

// Empty `from`: SMTP permits an empty reverse-path (MAIL FROM:<>) for bounce
// notifications (RFC 5321 §3.3, l.1522). Pin the ACTUAL contract: the client
// transmits MAIL FROM:<> and the mock accepts it, so Send succeeds and the
// captured reverse-path is empty. (This documents observed behaviour, not an
// RFC mandate that submission MUST allow it.)
func TestSend_EmptyFrom_TransmitsEmptyReversePath(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{implicitTLS: true, advertiseAuth: true}, sink)

	s := smtp.New(addr, false, insecureTLS())
	err := s.Send(context.Background(), testUser, testPass, "",
		[]string{"bob@example.net"}, []byte("Subject: x\r\n\r\nhi\r\n"))
	if err != nil {
		t.Fatalf("Send with empty from: %v", err)
	}
	snap := waitReceived(t, sink)
	if snap.from != "" {
		t.Errorf("empty from produced reverse-path %q, want empty (RFC 5321 §3.3 MAIL FROM:<>)", snap.from)
	}
}

// TestSend_StartTLS_NotAdvertised_Aborts pins the secure contract (FIXED): when
// STARTTLS is requested (New(addr,true,tls)) but the server does NOT advertise it
// — the classic MITM STARTTLS-stripping scenario — the client MUST abort and MUST
// NOT transmit the credential or message in the clear. RFC 3207 §4
// (docs/rfc/rfc3207-starttls.txt l.154-158): a client that cannot start the TLS
// handshake SHOULD abort the connection.
func TestSend_StartTLS_NotAdvertised_Aborts(t *testing.T) {
	sink := &smtpCapture{}
	addr := startMockSMTP(t, mockConfig{advertiseTLS: false, advertiseAuth: true}, sink)

	s := smtp.New(addr, true, insecureTLS())
	err := s.Send(context.Background(), testUser, testPass, testFrom,
		[]string{"bob@example.net"}, []byte("Subject: x\r\n\r\nhi\r\n"))

	if err == nil {
		t.Fatal("STARTTLS requested but not offered: Send must abort with an error, not downgrade to plaintext (RFC 3207 §4)")
	}
	// Nothing may have crossed the cleartext connection before the abort.
	snap := sink.snapshot()
	if snap.authSeen || snap.dataPlain || snap.received || len(snap.rcpt) > 0 {
		t.Errorf("client leaked on the cleartext connection (auth=%v dataPlain=%v received=%v rcpt=%v)",
			snap.authSeen, snap.dataPlain, snap.received, snap.rcpt)
	}
}
