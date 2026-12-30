package eas

import (
	"os"
	"strings"
	"testing"
)

// loadTestEmail reads a MIME email fixture from testdata/.
func loadTestEmail(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name) //nolint:gosec
	if err != nil {
		t.Fatalf("loadTestEmail(%q): %v", name, err)
	}
	return raw
}

// TestPreview_MarketingHTML verifies that a marketing HTML email (head-embedded
// CSS, display:none preheader, table-based layout) produces a clean preview:
// no CSS selectors or braces, no preheader invisible-padding text, and the
// actual email body text is present.
func TestPreview_MarketingHTML(t *testing.T) {
	raw := loadTestEmail(t, "marketing_html.eml")
	got := scrubbedText(raw)

	leaks := []string{
		"data-link-type",                    // CSS selector
		"!important",                        // CSS value modifier
		"{",                                 // CSS brace
		"display:none",                      // CSS property
		"display: none",                     // CSS property (spaced)
		"@media",                            // CSS at-rule
		"font-family",                       // CSS property
		"Lorem ipsum dolor sit amet.&nbsp;", // preheader with entities still present
	}
	for _, bad := range leaks {
		if strings.Contains(got, bad) {
			t.Errorf("preview contains unwanted content %q\nfull preview: %s", bad, got)
		}
	}

	want := []string{"Lorem Ipsum", "Dolor sit amet", "Read Now"}
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("preview missing expected content %q\nfull preview: %s", w, got)
		}
	}
}

// TestPreview_BrokenHeaders verifies that a mailing-list email with a spurious
// blank line mid-header-block (which causes the MIME parser to misclassify the
// remaining headers as body content) does not leak MIME headers into the preview.
//
// The fixture has a blank line after "Return-Path:", so the parser treats
// "From: ...\r\nMIME-Version: ...\r\nContent-Type: text/html\r\n\r\n<html>..."
// as the body. stripMIMEHeaders + looksHTML re-routes through htmlToText.
func TestPreview_BrokenHeaders(t *testing.T) {
	raw := loadTestEmail(t, "broken_headers.eml")
	got := scrubbedText(raw)

	headerLeaks := []string{
		"Return-Path",
		"MIME-Version",
		"Content-Type",
		"Content-Transfer-Encoding",
		"charset=UTF-8",
	}
	for _, bad := range headerLeaks {
		if strings.Contains(got, bad) {
			t.Errorf("preview leaked MIME header %q\nfull preview: %s", bad, got)
		}
	}

	if !strings.Contains(got, "Lorem ipsum") {
		t.Errorf("preview missing email body content\nfull preview: %s", got)
	}
}

// TestHTMLToText_NoCSSLeak verifies that a full HTML document with head-embedded
// CSS never leaks style rules as text.
func TestHTMLToText_NoCSSLeak(t *testing.T) {
	in := `<!DOCTYPE html>
<html><head>
  <style>
    a[data-link-type] { color: inherit !important; text-decoration: none !important; }
    @media only screen and (max-width:600px) { .container { width:100% !important; } }
  </style>
</head><body>
  <span style="display:none !important; max-height:0; overflow:hidden;">
    Hidden preheader text&nbsp;&zwnj;&nbsp;&zwnj;&nbsp;
  </span>
  <p>Visible body text goes here.</p>
</body></html>`

	got := htmlToText(in)

	if strings.Contains(got, "data-link-type") || strings.Contains(got, "{") || strings.Contains(got, "@media") {
		t.Errorf("CSS leaked into output: %q", got)
	}
	if strings.Contains(got, "Hidden preheader") {
		t.Errorf("display:none preheader text leaked into output: %q", got)
	}
	if !strings.Contains(got, "Visible body text") {
		t.Errorf("body content missing from output: %q", got)
	}
}

// TestHTMLToText_StyleInBody verifies that <style> blocks inside <body> are
// also suppressed (some mailers embed them there rather than in <head>).
func TestHTMLToText_StyleInBody(t *testing.T) {
	in := `<html><body>
<style>a { color: red !important; }</style>
<p>Real content</p>
</body></html>`

	got := htmlToText(in)
	if strings.Contains(got, "color: red") {
		t.Errorf("in-body <style> leaked: %q", got)
	}
	if !strings.Contains(got, "Real content") {
		t.Errorf("body content missing: %q", got)
	}
}

// TestStripMIMEHeaders verifies the RFC 2822 header-block detector.
func TestStripMIMEHeaders(t *testing.T) {
	cases := []struct {
		name  string
		in    string
		strip bool // whether headers should be stripped
		want  string
	}{
		{
			name:  "return-path header block",
			in:    "Return-Path: <list@example.com>\r\nFrom: Sender\r\n\r\nBody here.",
			strip: true,
			want:  "Body here.",
		},
		{
			name:  "mime-version header block",
			in:    "MIME-Version: 1.0\r\nContent-Type: text/html\r\n\r\n<html>",
			strip: true,
			want:  "<html>",
		},
		{
			name:  "from header block (broken mailer mid-header blank line)",
			in:    "From: Sender <sender@example.com>\r\nMIME-Version: 1.0\r\n\r\nBody here.",
			strip: true,
			want:  "Body here.",
		},
		{
			name:  "normal plain text unchanged",
			in:    "Hello from a friend.\n\nHow are you?",
			strip: false,
			want:  "Hello from a friend.\n\nHow are you?",
		},
		{
			name:  "from-the-desk salutation unchanged",
			in:    "From the desk of Alice:\n\nPlease review the document.",
			strip: false,
			want:  "From the desk of Alice:\n\nPlease review the document.",
		},
		{
			name:  "unterminated header block returns empty instead of leaking",
			in:    "Return-Path: <bounce@example.com>\r\nReceived: from mx.example.com\r\nDKIM-Signature: v=1; a=rsa-sha256;",
			strip: true,
			want:  "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := stripMIMEHeaders(tc.in)
			if tc.strip && got == tc.in {
				t.Errorf("expected headers to be stripped, got unchanged: %q", got)
			}
			if !tc.strip && got != tc.in {
				t.Errorf("expected text unchanged, got: %q", got)
			}
			if tc.want == "" && got != "" {
				t.Errorf("want empty result, got: %q", got)
			} else if tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("want %q in result, got: %q", tc.want, got)
			}
		})
	}
}

// TestPreview_TruncatedHeaderOnlyNeverLeaks verifies that a raw slice truncated
// mid-header (no blank line before EOF) produces an empty preview rather than
// surfacing "Return-Path: ..." as the message summary.
func TestPreview_TruncatedHeaderOnlyNeverLeaks(t *testing.T) {
	raw := []byte("Return-Path: <bounce@example.com>\r\n" +
		"Delivered-To: user@example.com\r\n" +
		"Received: from mail.example.com by mx.example.com\r\n" +
		"DKIM-Signature: v=1; a=rsa-sha256; d=example.com; s=sel1;")
	if got := scrubbedText(raw); got != "" {
		t.Errorf("scrubbedText(truncated header-only) = %q, want empty", got)
	}
}
