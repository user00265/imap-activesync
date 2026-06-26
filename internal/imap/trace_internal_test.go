package imap

import (
	"strings"
	"testing"
)

// TestRedactAuth_NeverLeaksCredentials drives the stateful redactor through the
// IMAP auth flows go-imap can emit and asserts no credential material survives —
// including on continuation lines (literals, multi-step SASL, XOAUTH2 bearer).
func TestRedactAuth_NeverLeaksCredentials(t *testing.T) {
	const (
		user   = "admin"
		pass   = "hunter2!"
		sasl   = "dXNlcgB1c2VyAHBhc3M="                             // base64 SASL PLAIN response
		xoauth = "dXNlcj1hQGIuY29tAWF1dGg9QmVhcmVyIHlhMjkudG9rZW4B" // XOAUTH2 w/ bearer
	)
	secrets := []string{user, pass, sasl, xoauth, "Bearer", "ya29.token"}

	sequences := [][]struct{ in, want string }{
		{ // single-line LOGIN with quoted args
			{`a1 LOGIN "admin" "hunter2!"`, "a1 LOGIN <redacted>"},
			{"a1 OK Logged in", "a1 OK Logged in"},
			{"a2 CAPABILITY", "a2 CAPABILITY"}, // exchange over → not redacted
		},
		{ // LOGIN with IMAP literals across lines
			{"a1 LOGIN {5}", "a1 LOGIN <redacted>"},
			{"+ OK", "+ OK"}, // continuation prompt, not a completion
			{"admin {8}", "<redacted>"},
			{"+ OK", "+ OK"},
			{"hunter2!", "<redacted>"},
			{"a1 OK Logged in", "a1 OK Logged in"},
		},
		{ // multi-step SASL PLAIN
			{"a2 AUTHENTICATE PLAIN", "a2 AUTHENTICATE <redacted>"},
			{"+", "+"},
			{sasl, "<redacted>"},
			{"a2 OK", "a2 OK"},
		},
		{ // SASL-IR XOAUTH2 bearer token on one line
			{"a3 AUTHENTICATE XOAUTH2 " + xoauth, "a3 AUTHENTICATE <redacted>"},
			{"a3 OK", "a3 OK"},
		},
	}

	for si, seq := range sequences {
		inAuth := false
		for i, st := range seq {
			got, next := redactAuth(st.in, imapDirection(st.in), inAuth)
			if got != st.want {
				t.Errorf("seq %d step %d: got %q, want %q", si, i, got, st.want)
			}
			for _, sec := range secrets {
				if len(sec) >= 4 && strings.Contains(got, sec) {
					t.Errorf("seq %d step %d: logged line %q leaks secret %q", si, i, got, sec)
				}
			}
			inAuth = next
		}
	}
}
