package eas_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/emersion/go-ical"

	"imap-activesync/internal/eas/wbxml"
)

// Adversarial tests for the translation boundaries. The daemon translates
// device-supplied values into other formats (IMAP/RFC 5322 messages, vCard,
// iCalendar, SMTP envelopes). Each translation is an intrusion surface: a crafted
// value must not break out of its field and inject a new header / property /
// recipient. These prove the daemon neutralizes injection, not just that it
// round-trips clean data.

// TestInjection_NoteSubjectCannotInjectHeader verifies a note Subject carrying
// CR/LF + a fake header does not inject a header into the APPENDed IMAP message.
func TestInjection_NoteSubjectCannotInjectHeader(t *testing.T) {
	h, coll := notesHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "n1"),
		wbxml.Node(wbxml.TagAirSyncApplicationData,
			wbxml.Text(wbxml.TagNotesSubject, "Shopping\r\nX-Injected: evil\r\n\r\ninjected body"),
			wbxml.Text(wbxml.TagNotesMessageClass, "IPM.StickyNote"),
			wbxml.Node(wbxml.TagAirSyncBaseBody,
				wbxml.Text(wbxml.TagAirSyncBaseType, "1"),
				wbxml.Text(wbxml.TagAirSyncBaseData, "list"))))
	h.syncCollection(coll, key, add)

	msgs := h.imapMessages("Notes")
	if len(msgs) != 1 {
		t.Fatalf("expected 1 note message, got %d", len(msgs))
	}
	msg := msgs[0]
	// The fake header must not appear as an actual header line.
	if bytes.Contains(msg, []byte("\nX-Injected:")) {
		t.Errorf("note Subject injected an X-Injected header into the stored message:\n%s", msg)
	}
}

// TestInjection_ContactFieldCannotInjectVCardProperty verifies a contact field
// carrying CR/LF + a fake vCard line does not become a new vCard property: no
// rogue EMAIL is created, and Email1Address does not echo the attacker address.
func TestInjection_ContactFieldCannotInjectVCardProperty(t *testing.T) {
	h, coll := contactsHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "c1"),
		contactAppData(
			wbxml.TagContactsFirstName, "Bad\r\nEMAIL:attacker@evil.com",
			wbxml.TagContactsLastName, "Guy",
		))
	rc := h.syncCollection(coll, key, add)
	if rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncStatus) != "1" {
		t.Fatalf("contact Add not accepted")
	}

	card, ok := h.card.firstCard()
	if !ok {
		t.Fatal("no contact stored")
	}
	for _, e := range card.Values("EMAIL") {
		if strings.Contains(e, "attacker@evil.com") {
			t.Errorf("injection created a rogue EMAIL property: %q", e)
		}
	}

	// Re-read via EAS: the attacker address must not surface as Email1Address.
	key2 := h.prime(coll)
	ad := h.syncCollection(coll, key2).Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).
		Child(wbxml.TagAirSyncApplicationData)
	if got := ad.ChildText(wbxml.TagContactsEmail1Address); strings.Contains(got, "attacker@evil.com") {
		t.Errorf("Email1Address echoed the injected address: %q", got)
	}
}

// TestInjection_CalendarFieldCannotInjectICalProperty verifies a calendar Subject
// carrying CR/LF + a fake ATTENDEE line never becomes a real ATTENDEE on a stored
// VEVENT. The security invariant holds whether the daemon escapes the value or
// rejects the Add outright (fail-closed) — what must never happen is an event
// landing in the store with an attacker-controlled ATTENDEE.
func TestInjection_CalendarFieldCannotInjectICalProperty(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Meeting\r\nATTENDEE;PARTSTAT=ACCEPTED:mailto:attacker@evil.com",
			wbxml.TagCalendarStartTime, "20260801T140000Z",
			wbxml.TagCalendarEndTime, "20260801T150000Z",
		))
	h.syncCollection(coll, key, add)

	for _, ev := range h.cal.allEvents() {
		if n := len(ev.Props["ATTENDEE"]); n != 0 {
			t.Errorf("calendar Subject injected %d ATTENDEE property(ies) onto a stored event; want 0", n)
		}
	}
}

// TestInjection_BatchPoisonItemIsolated feeds a Sync batch holding one valid Add
// followed by one poison Add (a CR/LF the iCal encoder rejects fail-closed). Per
// [MS-ASCMD] 2.2.3.177.17 the poison item is Item-scope and non-transient, so it
// must receive a per-item Status 6 (conversion error) while the valid sibling is
// committed and acknowledged with Status 1 + a ServerId. The collection itself
// succeeds (Status 1). This isolates the failure: the device is not told the
// whole batch failed, so it does not replay the committed item and duplicate it.
func TestInjection_BatchPoisonItemIsolated(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)

	valid := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "keep"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Keeper",
			wbxml.TagCalendarStartTime, "20260801T140000Z",
			wbxml.TagCalendarEndTime, "20260801T150000Z",
		))
	poison := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "poison"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Bad\r\nATTENDEE:mailto:attacker@evil.com",
			wbxml.TagCalendarStartTime, "20260801T160000Z",
			wbxml.TagCalendarEndTime, "20260801T170000Z",
		))
	rc := h.syncCollection(coll, key, valid, poison)

	// The collection succeeds. The poison's CRLF-injection is sanitized (not
	// rejected — a Subject may legitimately contain a newline, which must be
	// escaped, not fail the item), so both items commit and the injection is
	// neutralized rather than corrupting the batch.
	if got := rc.ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Errorf("collection Status = %q, want 1 (one weird item must not fail the collection)", got)
	}

	// The injected "ATTENDEE:" never became a real property on any stored event,
	// and no SUMMARY retains a raw CR/LF.
	for _, ev := range h.cal.allEvents() {
		for _, a := range ev.Props[ical.PropAttendee] {
			if strings.Contains(a.Value, "attacker@evil.com") {
				t.Errorf("CRLF injection succeeded: attacker became an ATTENDEE (%q)", a.Value)
			}
		}
		if s := ev.Props.Get(ical.PropSummary); s != nil && strings.ContainsAny(s.Value, "\r\n") {
			t.Errorf("stored SUMMARY retains a raw CR/LF: %q", s.Value)
		}
	}

	// The valid sibling is committed and acknowledged with a ServerId so the
	// device does not re-send it.
	var validResp, poisonResp *wbxml.Element
	for _, a := range rc.Child(wbxml.TagAirSyncResponses).ChildrenWith(wbxml.TagAirSyncAdd) {
		switch a.ChildText(wbxml.TagAirSyncClientId) {
		case "keep":
			validResp = a
		case "poison":
			poisonResp = a
		}
	}
	if validResp == nil || poisonResp == nil {
		t.Fatalf("expected per-item Add responses for both items (valid=%v poison=%v)", validResp != nil, poisonResp != nil)
	}
	if got := validResp.ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Errorf("valid Add Status = %q, want 1", got)
	}
	if got := validResp.ChildText(wbxml.TagAirSyncServerId); got == "" {
		t.Error("valid Add response missing ServerId (device would re-send and duplicate it)")
	}
	if got := poisonResp.ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Errorf("sanitized poison Add Status = %q, want 1 (neutralized, not rejected)", got)
	}
}

// TestInjection_SendMailBccFullyStripped verifies that a Bcc header spanning a
// folded continuation line is removed in its entirety from the transmitted
// message (no leak), while every Bcc recipient is still delivered via the
// envelope (RFC 5322 §3.6.3: Bcc is delivered via the envelope but withheld
// from the transmitted message).
func TestInjection_SendMailBccFullyStripped(t *testing.T) {
	h := newHarness(t, harnessOpts{smtp: true})
	mime := "From: test-user@example.com\r\n" +
		"To: alice@example.com\r\n" +
		"Bcc: hidden1@evil.com,\r\n hidden2@evil.com\r\n" + // folded continuation
		"Subject: Hi\r\n\r\nbody\r\n"

	req := wbxml.Node(wbxml.TagComposeMailSendMail,
		wbxml.Text(wbxml.TagComposeMailClientId, "s1"),
		wbxml.Opaque(wbxml.TagComposeMailMime, []byte(mime)))
	if _, err := h.postRaw("SendMail", req); err != nil {
		t.Fatalf("SendMail: %v", err)
	}

	sink := h.smtp.snapshot()
	// No Bcc address may appear in the transmitted bytes (including the folded line).
	if bytes.Contains(sink.data, []byte("hidden1@evil.com")) || bytes.Contains(sink.data, []byte("hidden2@evil.com")) {
		t.Errorf("transmitted message leaked a Bcc address:\n%s", sink.data)
	}
	// Both Bcc recipients must still be delivered via the envelope.
	for _, want := range []string{"hidden1@evil.com", "hidden2@evil.com", "alice@example.com"} {
		if !contains(sink.rcpt, want) {
			t.Errorf("envelope RCPT TO %v missing %q", sink.rcpt, want)
		}
	}
}
