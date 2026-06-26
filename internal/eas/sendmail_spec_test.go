package eas_test

import (
	"bytes"
	"io"
	"net/mail"
	"sort"
	"strings"
	"testing"

	goimap "github.com/emersion/go-imap/v2"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for SendMail ([MS-ASCMD] 2.2.1.17): the daemon relays
// the device's MIME to the configured SMTP submission endpoint (RFC 5321/5322).
// These tests inspect what the SMTP server actually receives — the envelope and
// the transmitted message — so the bytes a remote server would get are valid and
// carry the expected data in the expected places.

func sameSet(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	g := append([]string(nil), got...)
	w := append([]string(nil), want...)
	sort.Strings(g)
	sort.Strings(w)
	for i := range g {
		if g[i] != w[i] {
			return false
		}
	}
	return true
}

// TestSendMail_TransmitsValidEnvelopeAndMessage verifies the full submission:
// auth uses the device credentials, the envelope is From → (To+Cc+Bcc), and the
// transmitted message is a valid email with To/Cc/Subject/body intact and the Bcc
// header removed (recipients delivered via the envelope only).
func TestSendMail_TransmitsValidEnvelopeAndMessage(t *testing.T) {
	h := newHarness(t, harnessOpts{smtp: true})

	mime := "From: test-user@example.com\r\n" +
		"To: Alice <alice@example.com>\r\n" +
		"Cc: carol@example.com\r\n" +
		"Bcc: secret@example.com\r\n" +
		"Subject: Lunch?\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		"Are you free at noon?\r\n"

	req := wbxml.Node(wbxml.TagComposeMailSendMail,
		wbxml.Text(wbxml.TagComposeMailClientId, "s1"),
		wbxml.Opaque(wbxml.TagComposeMailMime, []byte(mime)))
	resp, err := h.postRaw("SendMail", req)
	if err != nil {
		t.Fatalf("SendMail: %v", err)
	}
	// [MS-ASCMD] 2.2.1.17: SendMail success is an empty HTTP 200 (no WBXML body).
	if resp != nil {
		t.Errorf("SendMail success must be an empty response, got <%s>", resp.Tag.Name())
	}

	sink := h.smtp.snapshot()
	if !sink.received {
		t.Fatal("SMTP server received no message")
	}
	// The submission authenticates as the device's own account.
	if sink.authUser != testUser {
		t.Errorf("SMTP AUTH user = %q, want %q", sink.authUser, testUser)
	}
	// Envelope sender is the From address.
	if sink.from != "test-user@example.com" {
		t.Errorf("MAIL FROM = %q, want test-user@example.com", sink.from)
	}
	// Envelope recipients are To + Cc + Bcc (Bcc is delivered but hidden).
	wantRcpt := []string{"alice@example.com", "carol@example.com", "secret@example.com"}
	if !sameSet(sink.rcpt, wantRcpt) {
		t.Errorf("RCPT TO = %v, want %v (To+Cc+Bcc)", sink.rcpt, wantRcpt)
	}

	// The transmitted bytes must be a valid email with the data where expected.
	msg, err := mail.ReadMessage(bytes.NewReader(sink.data))
	if err != nil {
		t.Fatalf("transmitted message is not a valid RFC 5322 email: %v", err)
	}
	if got := msg.Header.Get("Subject"); got != "Lunch?" {
		t.Errorf("Subject header = %q, want Lunch?", got)
	}
	if to, _ := msg.Header.AddressList("To"); len(to) != 1 || to[0].Address != "alice@example.com" {
		t.Errorf("To header = %v, want [alice@example.com]", to)
	}
	if cc, _ := msg.Header.AddressList("Cc"); len(cc) != 1 || cc[0].Address != "carol@example.com" {
		t.Errorf("Cc header = %v, want [carol@example.com]", cc)
	}
	// Bcc MUST NOT appear in the transmitted headers (RFC 5322 §3.6.3: Bcc
	// recipients are delivered via the envelope but withheld from the message).
	if got := msg.Header.Get("Bcc"); got != "" {
		t.Errorf("Bcc header present in transmitted message (%q); it must be stripped", got)
	}
	body, _ := io.ReadAll(msg.Body)
	if !strings.Contains(string(body), "Are you free at noon?") {
		t.Errorf("transmitted body = %q, want it to contain the message text", string(body))
	}
}

// TestSendMail_SaveInSentItemsAppendsToSent verifies that SaveInSentItems causes
// the sent message to be APPENDed to the Sent folder, flagged \Seen ([MS-ASCMD]
// 2.2.3.157 SaveInSentItems).
func TestSendMail_SaveInSentItemsAppendsToSent(t *testing.T) {
	h := newHarness(t, harnessOpts{mailboxes: []string{"Sent"}, smtp: true})
	_ = h.folderOfType("5") // advertise + record the Sent folder (Type 5) in the hierarchy

	mime := "From: test-user@example.com\r\nTo: bob@example.com\r\nSubject: Saved copy\r\n\r\nkeep me\r\n"
	req := wbxml.Node(wbxml.TagComposeMailSendMail,
		wbxml.Text(wbxml.TagComposeMailClientId, "s1"),
		wbxml.Empty(wbxml.TagComposeMailSaveInSentItems),
		wbxml.Opaque(wbxml.TagComposeMailMime, []byte(mime)))
	if _, err := h.postRaw("SendMail", req); err != nil {
		t.Fatalf("SendMail: %v", err)
	}
	if !h.smtp.snapshot().received {
		t.Error("SendMail did not relay to SMTP")
	}

	sent := h.imapFlags("Sent")
	if len(sent) != 1 {
		t.Fatalf("Sent folder has %d messages, want 1 (the saved copy)", len(sent))
	}
	for _, flags := range sent {
		if !flagsContain(flags, goimap.FlagSeen) {
			t.Errorf("saved Sent copy flags = %v, want \\Seen ([MS-ASCMD] SaveInSentItems)", flags)
		}
	}
}

// TestSendMail_NoSubmissionEndpointReturnsStatus verifies the negative path: with
// no SMTP endpoint configured, SendMail fails in-band with a Status (rather than
// an empty success) ([MS-ASCMD] 2.2.1.17 Status).
func TestSendMail_NoSubmissionEndpointReturnsStatus(t *testing.T) {
	h := newHarness(t, harnessOpts{}) // no smtp_address configured

	mime := "From: test-user@example.com\r\nTo: bob@example.com\r\nSubject: x\r\n\r\nhi\r\n"
	req := wbxml.Node(wbxml.TagComposeMailSendMail,
		wbxml.Text(wbxml.TagComposeMailClientId, "s1"),
		wbxml.Opaque(wbxml.TagComposeMailMime, []byte(mime)))
	resp, err := h.postRaw("SendMail", req)
	if err != nil {
		t.Fatalf("SendMail: %v", err)
	}
	if resp == nil {
		t.Fatal("SendMail with no SMTP endpoint returned empty success; want a failure Status")
	}
	if got := resp.ChildText(wbxml.TagComposeMailStatus); got == "" {
		t.Errorf("SendMail failure carried no Status element")
	}
}
