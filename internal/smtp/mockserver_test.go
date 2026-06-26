package smtp_test

// This file is test-only mock infrastructure for the SMTP submission client.
// It stands up an in-process SMTP server that records exactly what the client
// transmits (AUTH credential, MAIL FROM / RCPT TO envelope, DATA body) so the
// spec tests can assert on the wire bytes rather than on production internals.
//
// It is a deliberately minimal sink, NOT a real MTA. It is written from the
// relevant RFCs (5321 envelope, 4954 AUTH, 3207 STARTTLS) and is independent of
// any other test package.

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
	"encoding/base64"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// smtpCapture records what a single SMTP submission carried. It is written by
// the mock's connection goroutine and read by the test goroutine via snapshot().
type smtpCapture struct {
	mu sync.Mutex

	received  bool   // DATA completed with the <CRLF>.<CRLF> terminator
	authRaw   []byte // exact decoded SASL initial-response (NUL-separated)
	authUser  string // authcid parsed out of the PLAIN response
	authPass  string // passwd parsed out of the PLAIN response
	authSeen  bool   // an AUTH command was issued at all
	startTLS  bool   // a STARTTLS handshake completed
	from      string // reverse-path inside MAIL FROM:<...>
	rcpt      []string
	data      []byte // de-dot-stuffed message body
	dataPlain bool   // DATA was sent before any TLS protection (leak detector)
}

// captureSnapshot is a lock-free copy of smtpCapture for race-free reads in
// the test goroutine.
type captureSnapshot struct {
	received  bool
	authRaw   []byte
	authUser  string
	authPass  string
	authSeen  bool
	startTLS  bool
	from      string
	rcpt      []string
	data      []byte
	dataPlain bool
}

func (c *smtpCapture) snapshot() captureSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return captureSnapshot{
		received:  c.received,
		authRaw:   append([]byte(nil), c.authRaw...),
		authUser:  c.authUser,
		authPass:  c.authPass,
		authSeen:  c.authSeen,
		startTLS:  c.startTLS,
		from:      c.from,
		rcpt:      append([]string(nil), c.rcpt...),
		data:      append([]byte(nil), c.data...),
		dataPlain: c.dataPlain,
	}
}

// mockConfig tunes the mock's behaviour so a single server implementation can
// drive both the good-data and the failure cases.
type mockConfig struct {
	implicitTLS    bool // listen with TLS already wrapped (port-465 style)
	advertiseTLS   bool // advertise STARTTLS in the EHLO response (plain listener)
	advertiseAuth  bool // advertise AUTH PLAIN in the EHLO response
	rejectAuth     bool // answer AUTH with 535 (RFC 4954 §6)
	rejectRcpt     bool // answer RCPT TO with 550 (RFC 5321 §3.3)
	dropAfterGreet bool // close the socket right after the 220 greeting
	cert           tls.Certificate
}

// startMockSMTP launches the mock and returns its "host:port" address.
func startMockSMTP(t *testing.T, cfg mockConfig, sink *smtpCapture) string {
	t.Helper()
	cfg.cert = selfSignedCert(t)

	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "localhost:0")
	if err != nil {
		t.Fatalf("mock listen: %v", err)
	}
	if cfg.implicitTLS {
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cfg.cert}})
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveMock(conn, cfg, sink)
		}
	}()
	return ln.Addr().String()
}

// serveMock speaks just enough SMTP to capture one submission.
func serveMock(conn net.Conn, cfg mockConfig, sink *smtpCapture) {
	defer func() { _ = conn.Close() }()

	// tlsActive tracks whether the byte stream is currently encrypted. For an
	// implicit-TLS listener it is true from the first byte; for a plain
	// listener it flips only after a successful STARTTLS handshake.
	tlsActive := cfg.implicitTLS

	br := bufio.NewReader(conn)
	wr := func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
	wr("220 mock.test ESMTP")

	if cfg.dropAfterGreet {
		return
	}

	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb := strings.ToUpper(line)

		switch {
		case strings.HasPrefix(verb, "EHLO"), strings.HasPrefix(verb, "HELO"):
			lines := []string{"250-mock.test"}
			if cfg.advertiseTLS && !tlsActive {
				lines = append(lines, "250-STARTTLS")
			}
			if cfg.advertiseAuth {
				lines = append(lines, "250-AUTH PLAIN")
			}
			// Re-tag the final line as a non-continuation reply.
			last := lines[len(lines)-1]
			lines[len(lines)-1] = strings.Replace(last, "250-", "250 ", 1)
			if len(lines) == 1 {
				lines[0] = "250 mock.test"
			}
			for _, l := range lines {
				wr(l)
			}

		case strings.HasPrefix(verb, "STARTTLS"):
			wr("220 Ready to start TLS")
			tconn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cfg.cert}})
			if err := tconn.HandshakeContext(context.Background()); err != nil {
				return
			}
			conn = tconn
			tlsActive = true
			br = bufio.NewReader(conn)
			wr = func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
			sink.mu.Lock()
			sink.startTLS = true
			sink.mu.Unlock()

		case strings.HasPrefix(verb, "AUTH PLAIN"):
			sink.mu.Lock()
			sink.authSeen = true
			sink.mu.Unlock()
			fields := strings.Fields(line)
			var token string
			if len(fields) >= 3 {
				token = fields[2]
			} else {
				wr("334 ")
				resp, _ := br.ReadString('\n')
				token = strings.TrimRight(resp, "\r\n")
			}
			if raw, e := base64.StdEncoding.DecodeString(token); e == nil {
				sink.mu.Lock()
				sink.authRaw = raw
				if parts := strings.Split(string(raw), "\x00"); len(parts) == 3 {
					sink.authUser, sink.authPass = parts[1], parts[2]
				}
				sink.mu.Unlock()
			}
			if cfg.rejectAuth {
				wr("535 5.7.8 Authentication credentials invalid")
			} else {
				wr("235 2.7.0 Authentication successful")
			}

		case strings.HasPrefix(verb, "MAIL FROM"):
			sink.mu.Lock()
			sink.from = angleAddr(line)
			sink.mu.Unlock()
			wr("250 OK")

		case strings.HasPrefix(verb, "RCPT TO"):
			if cfg.rejectRcpt {
				wr("550 5.1.1 No such user")
				continue
			}
			sink.mu.Lock()
			sink.rcpt = append(sink.rcpt, angleAddr(line))
			sink.mu.Unlock()
			wr("250 OK")

		case strings.HasPrefix(verb, "DATA"):
			wr("354 End data with <CRLF>.<CRLF>")
			var buf bytes.Buffer
			for {
				l, e := br.ReadString('\n')
				if e != nil {
					break
				}
				if l == ".\r\n" || l == ".\n" {
					break
				}
				if strings.HasPrefix(l, "..") { // undo dot-stuffing (RFC 5321 §4.5.2)
					l = l[1:]
				}
				buf.WriteString(l)
			}
			sink.mu.Lock()
			sink.data = buf.Bytes()
			sink.received = true
			if !tlsActive {
				sink.dataPlain = true
			}
			sink.mu.Unlock()
			wr("250 2.0.0 OK queued")

		case strings.HasPrefix(verb, "QUIT"):
			wr("221 Bye")
			return

		case strings.HasPrefix(verb, "RSET"), strings.HasPrefix(verb, "NOOP"):
			wr("250 OK")

		default:
			wr("250 OK")
		}
	}
}

// angleAddr extracts the address between < and > from a MAIL/RCPT command line.
func angleAddr(line string) string {
	i := strings.IndexByte(line, '<')
	j := strings.IndexByte(line, '>')
	if i >= 0 && j > i {
		return line[i+1 : j]
	}
	return ""
}

// selfSignedCert mints a throwaway localhost cert for the mock's TLS.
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
