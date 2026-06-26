package eas_test

import (
	"strings"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// TestEmail_NonUTF8CharsetDecoded verifies the read path decodes non-UTF-8 mail
// to UTF-8: an RFC 2047 encoded-word Subject in ISO-8859-1 and an ISO-8859-1
// text/plain body must reach the device as proper UTF-8 ("café"), not as a raw
// =?...?= token or mojibake. Regression guard for the missing charset
// registration (RFC 2047 / RFC 2045-2046; [MS-ASEMAIL]/[MS-ASAIRS]).
func TestEmail_NonUTF8CharsetDecoded(t *testing.T) {
	h, inbox := emailHarness(t)

	// Subject: "café" as a Q-encoded ISO-8859-1 word; body: "Café Lögïc" with the
	// accented letters as raw ISO-8859-1 (Latin-1) bytes.
	raw := "From: alice@example.com\r\n" +
		"To: bob@example.com\r\n" +
		"Subject: =?ISO-8859-1?Q?caf=E9?=\r\n" +
		"Date: Mon, 01 Jun 2026 12:00:00 +0000\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=ISO-8859-1\r\n" +
		"Content-Transfer-Encoding: 8bit\r\n\r\n" +
		"Caf\xe9 L\xf6g\xefc\r\n"
	h.imapAppend("INBOX", raw)

	key := h.prime(inbox)
	rc := h.syncWith(inbox, key, plainBodyPreference())
	ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)

	if got := ad.ChildText(wbxml.TagEmailSubject); got != "café" {
		t.Errorf("Subject = %q, want %q (RFC 2047 encoded-word must be decoded)", got, "café")
	}
	body := ad.Child(wbxml.TagAirSyncBaseBody)
	if body == nil {
		t.Fatal("no Body element returned")
	}
	if got := body.ChildText(wbxml.TagAirSyncBaseData); !strings.Contains(got, "Café Lögïc") {
		t.Errorf("Body = %q, want it to contain decoded UTF-8 %q", got, "Café Lögïc")
	}
}
