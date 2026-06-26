package imap

import (
	"bytes"
	"fmt"
	"strings"
	"sync"

	"imap-activesync/internal/logger"
)

// maxTraceLine bounds how many bytes of any one IMAP protocol line are logged, so
// a FETCH that streams a full message body doesn't dump the whole body (and its
// content) into the logs. Commands and response envelopes are far shorter.
const maxTraceLine = 1024

// imapTracer adapts go-imap's DebugWriter — which tees the raw read+write byte
// streams onto one io.Writer — into line-oriented TRACE records. It buffers
// partial lines, splits on LF, redacts credentials, truncates long lines, and
// guesses direction. It is only attached when the logger is at TRACE.
type imapTracer struct {
	log *logger.Logger
	mu  sync.Mutex
	buf []byte
	// inAuth is set from the moment a LOGIN/AUTHENTICATE command is logged until
	// its tagged completion, so credentials carried on continuation lines (IMAP
	// literals, multi-step SASL responses, XOAUTH2 bearer tokens) are redacted too.
	inAuth bool
}

func newIMAPTracer(log *logger.Logger) *imapTracer {
	return &imapTracer{log: log}
}

func (w *imapTracer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			// Guard against an unterminated giant line (a long literal) growing the
			// buffer without bound: flush what we have and start fresh.
			if len(w.buf) > 4*maxTraceLine {
				w.emit(w.buf)
				w.buf = w.buf[:0]
			}
			break
		}
		w.emit(w.buf[:i])
		w.buf = append(w.buf[:0], w.buf[i+1:]...)
	}
	return len(p), nil
}

func (w *imapTracer) emit(line []byte) {
	s := strings.TrimRight(string(line), "\r")
	if s == "" {
		return
	}
	dir := imapDirection(s)
	s, w.inAuth = redactAuth(s, dir, w.inAuth)
	if len(s) > maxTraceLine {
		s = s[:maxTraceLine] + fmt.Sprintf("…(+%d bytes)", len(line)-maxTraceLine)
	}
	w.log.Trace("imap wire", "dir", dir, "line", s)
}

// redactAuth removes credentials from a logged IMAP line and tracks whether we
// are inside a LOGIN/AUTHENTICATE exchange. Credentials appear not only as the
// argument of the command line but also on continuation lines — IMAP literals
// ("a1 LOGIN {5}" → the literal value on the next line) and multi-step SASL
// (server "+" → a base64 response, including XOAUTH2 bearer tokens). So once the
// command is seen, every client line is redacted until the server's TAGGED
// completion ends the exchange. Returns the line to log and the new in-auth state.
func redactAuth(s, dir string, inAuth bool) (string, bool) {
	if inAuth {
		if dir == "S" {
			// Only a tagged completion (<tag> OK/NO/BAD/BYE) ends it. A "+"
			// continuation prompt (even "+ OK") and "*" untagged data do not, and
			// carry no secret, so they pass through.
			if !strings.HasPrefix(s, "+") && !strings.HasPrefix(s, "*") {
				if f := strings.Fields(s); len(f) >= 2 {
					switch strings.ToUpper(f[1]) {
					case "OK", "NO", "BAD", "BYE":
						return s, false
					}
				}
			}
			return s, true
		}
		// A client line mid-exchange is an IMAP literal or SASL response: the secret.
		return "<redacted>", true
	}
	// Start of an auth exchange: the command's verb is the token after the tag.
	if dir == "C" {
		if f := strings.Fields(s); len(f) >= 2 {
			switch strings.ToUpper(f[1]) {
			case "LOGIN", "AUTHENTICATE":
				return f[0] + " " + strings.ToUpper(f[1]) + " <redacted>", true
			}
		}
	}
	return s, false
}

// imapDirection guesses whether a line was sent by the client ("C") or the server
// ("S"). Server lines are untagged ("*"), continuations ("+"), or a tagged
// completion (<tag> OK/NO/BAD/BYE/PREAUTH); everything else is a client command.
func imapDirection(s string) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return "C"
	}
	switch t[0] {
	case '*', '+':
		return "S"
	}
	if f := strings.Fields(t); len(f) >= 2 {
		switch strings.ToUpper(f[1]) {
		case "OK", "NO", "BAD", "BYE", "PREAUTH":
			return "S"
		}
	}
	return "C"
}
