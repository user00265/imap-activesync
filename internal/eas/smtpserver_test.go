package eas_test

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"net"
	"strings"
	"sync"
	"testing"
)

// smtpCapture records what a single SMTP submission carried: the auth, the
// envelope (MAIL FROM / RCPT TO), and the transmitted message (DATA). Tests use
// it to verify the message the daemon actually puts on the wire — what a remote
// server (or another mailbox on the same server) would receive.
type smtpCapture struct {
	mu       sync.Mutex
	received bool
	authUser string
	authPass string
	from     string
	rcpt     []string
	data     []byte
}

func (c *smtpCapture) snapshot() smtpCapture {
	c.mu.Lock()
	defer c.mu.Unlock()
	return smtpCapture{
		received: c.received,
		authUser: c.authUser,
		authPass: c.authPass,
		from:     c.from,
		rcpt:     append([]string(nil), c.rcpt...),
		data:     append([]byte(nil), c.data...),
	}
}

// startSMTPServer runs a minimal implicit-TLS SMTP server (port-465 style) that
// accepts EHLO/AUTH PLAIN/MAIL/RCPT/DATA and records the submission. It is a test
// sink, not a real MTA.
func startSMTPServer(t *testing.T, sink *smtpCapture) string {
	t.Helper()
	cert := selfSignedCert(t)
	ln, err := tls.Listen("tcp", "localhost:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatalf("smtp listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveSMTP(conn, sink)
		}
	}()
	return ln.Addr().String()
}

func serveSMTP(conn net.Conn, sink *smtpCapture) {
	defer func() { _ = conn.Close() }()
	br := bufio.NewReader(conn)
	wr := func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
	wr("220 mock.test ESMTP")
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(verb, "EHLO"), strings.HasPrefix(verb, "HELO"):
			wr("250-mock.test")
			wr("250 AUTH PLAIN")
		case strings.HasPrefix(verb, "AUTH PLAIN"):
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
				if parts := strings.Split(string(raw), "\x00"); len(parts) == 3 {
					sink.mu.Lock()
					sink.authUser, sink.authPass = parts[1], parts[2]
					sink.mu.Unlock()
				}
			}
			wr("235 2.7.0 Authentication successful")
		case strings.HasPrefix(verb, "MAIL FROM"):
			sink.mu.Lock()
			sink.from = angleAddr(line)
			sink.mu.Unlock()
			wr("250 OK")
		case strings.HasPrefix(verb, "RCPT TO"):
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
				if strings.HasPrefix(l, "..") { // undo dot-stuffing
					l = l[1:]
				}
				buf.WriteString(l)
			}
			sink.mu.Lock()
			sink.data = buf.Bytes()
			sink.received = true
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

// angleAddr extracts the address inside <...> from a MAIL/RCPT command line.
func angleAddr(line string) string {
	i := strings.IndexByte(line, '<')
	j := strings.IndexByte(line, '>')
	if i >= 0 && j > i {
		return line[i+1 : j]
	}
	return ""
}
