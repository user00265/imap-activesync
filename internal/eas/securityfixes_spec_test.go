package eas_test

import (
	"strings"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// TestSendMail_EnvelopeFromIsAuthenticatedIdentity verifies a device cannot spoof
// the envelope sender: regardless of the From header in the submitted MIME, the
// SMTP MAIL FROM is the authenticated user ([MS-ASCMD] 2.2.1.17 — the sender is
// set on the server).
func TestSendMail_EnvelopeFromIsAuthenticatedIdentity(t *testing.T) {
	h := newHarness(t, harnessOpts{smtp: true})
	mime := "From: ceo@victim-corp.com\r\n" + // spoofed sender
		"To: bob@example.com\r\n" +
		"Subject: Wire transfer\r\n\r\nplease pay\r\n"
	req := wbxml.Node(wbxml.TagComposeMailSendMail,
		wbxml.Text(wbxml.TagComposeMailClientId, "s1"),
		wbxml.Opaque(wbxml.TagComposeMailMime, []byte(mime)))
	if resp, err := h.postRaw("SendMail", req); err != nil || resp != nil {
		t.Fatalf("SendMail: err=%v resp=%v (want empty success)", err, resp)
	}
	if got := h.smtp.snapshot().from; got != testUser {
		t.Errorf("SMTP MAIL FROM = %q, want the authenticated identity %q (not the spoofed From header)", got, testUser)
	}
}

// TestSendMail_ResentBccStripped verifies Resent-Bcc (blind-copy semantics, RFC
// 5322 §3.6.6) is removed from the transmitted message just like Bcc.
func TestSendMail_ResentBccStripped(t *testing.T) {
	h := newHarness(t, harnessOpts{smtp: true})
	mime := "From: test-user@example.com\r\n" +
		"To: alice@example.com\r\n" +
		"Resent-Bcc: secret@hidden.com\r\n" +
		"Subject: Hi\r\n\r\nbody\r\n"
	req := wbxml.Node(wbxml.TagComposeMailSendMail,
		wbxml.Text(wbxml.TagComposeMailClientId, "s1"),
		wbxml.Opaque(wbxml.TagComposeMailMime, []byte(mime)))
	if _, err := h.postRaw("SendMail", req); err != nil {
		t.Fatalf("SendMail: %v", err)
	}
	sink := h.smtp.snapshot()
	if strings.Contains(strings.ToLower(string(sink.data)), "resent-bcc") {
		t.Errorf("transmitted message still contains Resent-Bcc:\n%s", sink.data)
	}
	if strings.Contains(string(sink.data), "secret@hidden.com") {
		t.Error("blind Resent-Bcc recipient leaked into the transmitted message body")
	}
}
