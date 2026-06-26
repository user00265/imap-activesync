package eas

import (
	"strings"
	"testing"
)

// TestReassembleParam_RFC2231 verifies attachment filename reassembly handles the
// RFC 2231 extended (charset/percent) and continued (*0*,*1*) parameter forms.
func TestReassembleParam_RFC2231(t *testing.T) {
	cases := []struct {
		name   string
		params map[string]string
		want   string
	}{
		{"plain", map[string]string{"filename": "a.txt"}, "a.txt"},
		{"extended utf-8 percent", map[string]string{"filename*": "UTF-8''caf%C3%A9.txt"}, "café.txt"},
		{"continued", map[string]string{"filename*0*": "UTF-8''long-", "filename*1*": "name.txt"}, "long-name.txt"},
		{"none", map[string]string{"charset": "utf-8"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := reassembleParam(tc.params, "filename"); got != tc.want {
				t.Errorf("reassembleParam = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestFoldICal verifies content lines are folded to ≤75 octets (RFC 5545 §3.1)
// without splitting a multi-byte UTF-8 rune, and that short lines are untouched.
func TestFoldICal(t *testing.T) {
	long := "SUMMARY:" + strings.Repeat("x", 200)
	in := "BEGIN:VEVENT\r\n" + long + "\r\nEND:VEVENT\r\n"
	out := string(foldICal([]byte(in)))

	for _, line := range strings.Split(out, "\r\n") {
		// A continuation line begins with a space; its octet budget includes that
		// space, so the raw line (incl. the leading space) must stay ≤75.
		if len(line) > 75 {
			t.Errorf("folded line exceeds 75 octets (%d): %q", len(line), line)
		}
	}
	// Unfolding (drop CRLF+space) must reproduce the original content.
	unfolded := strings.ReplaceAll(out, "\r\n ", "")
	if !strings.Contains(unfolded, long) {
		t.Error("unfolding the folded output did not reproduce the original SUMMARY")
	}

	// A multi-byte rune must never be split across a fold boundary: fold a line of
	// 100 euro signs (3 octets each) and confirm every segment is valid UTF-8.
	euro := "DESCRIPTION:" + strings.Repeat("€", 100)
	folded := string(foldICal([]byte(euro + "\r\n")))
	for _, seg := range strings.Split(folded, "\r\n ") {
		if !utf8ValidLine(seg) {
			t.Errorf("fold split a multi-byte rune: %q", seg)
		}
	}
}

func utf8ValidLine(s string) bool {
	// Strip a leading continuation space, then check UTF-8 validity of the rest.
	return strings.ToValidUTF8(strings.TrimPrefix(s, " "), "�") == strings.TrimPrefix(s, " ")
}
