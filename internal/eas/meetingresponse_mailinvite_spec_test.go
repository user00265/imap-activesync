package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for the MeetingResponse mail-invite arm ([MS-ASCMD]
// 2.2.1.11): a device responds to a meeting that arrived as an emailed invite.
// The daemon pulls the iCalendar out of the message, matches the calendar item by
// UID, sets PARTSTAT, and consumes the invite (moves it to Deleted Items). Both
// the happy path and red/blue negatives are covered.

// mailInviteHarness builds a harness with Mail (always on), Calendar, and a Trash
// folder (so consumed invites have somewhere to go). Returns the Inbox collection
// ID; it also resolves the Calendar folder so the folder hierarchy the daemon
// walks to match the invite by UID is populated.
func mailInviteHarness(t *testing.T) (h *harness, inbox string) {
	t.Helper()
	h = newHarness(t, harnessOpts{
		modules:   "  calendar: true\n",
		caldav:    true,
		mailboxes: []string{"Trash"},
	})
	_ = h.folderOfType("8") // populate the Calendar folder in the hierarchy
	return h, h.folderOfType("2")
}

// inviteMIME builds a multipart/alternative message carrying a text/calendar
// REQUEST for the given UID and summary, addressed to the test user.
func inviteMIME(uid, summary string) string {
	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\nMETHOD:REQUEST\r\n" +
		"BEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTAMP:20260601T000000Z\r\n" +
		"DTSTART:20260801T140000Z\r\nDTEND:20260801T150000Z\r\nSUMMARY:" + summary + "\r\n" +
		"ORGANIZER:mailto:boss@example.com\r\n" +
		"ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:" + testUser + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	return "From: boss@example.com\r\nTo: " + testUser + "\r\nSubject: Invitation: " + summary + "\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=\"b1\"\r\n\r\n" +
		"--b1\r\nContent-Type: text/plain\r\n\r\nYou are invited.\r\n" +
		"--b1\r\nContent-Type: text/calendar; method=REQUEST; charset=UTF-8\r\n\r\n" + ics +
		"--b1--\r\n"
}

// plainMIME builds an ordinary message with no text/calendar part.
func plainMIME(subject string) string {
	return "From: boss@example.com\r\nTo: " + testUser + "\r\nSubject: " + subject +
		"\r\nContent-Type: text/plain\r\n\r\nJust a note.\r\n"
}

// inboxServerID appends raw to INBOX and returns the EAS ServerId the daemon
// assigns the message (via an initial Sync of the Inbox collection).
func (h *harness) inboxServerID(inbox, raw string) string {
	h.t.Helper()
	h.imapAppend("INBOX", raw)
	key := h.prime(inbox)
	rc := h.syncCollection(inbox, key)
	add := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd)
	if add == nil {
		h.t.Fatal("Inbox Sync returned no message")
	}
	return add.ChildText(wbxml.TagAirSyncServerId)
}

// TestMeetingResponse_MailInviteAccept verifies accepting an emailed invite sets
// PARTSTAT ACCEPTED on the matching calendar item (matched by iCalendar UID) and
// consumes the invite out of the Inbox into Deleted Items.
func TestMeetingResponse_MailInviteAccept(t *testing.T) {
	h, inbox := mailInviteHarness(t)
	// The calendar already holds the meeting (delivered via CalDAV scheduling).
	h.cal.seedRaw("inv-1", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:inv-1@x\r\nDTSTAMP:20260601T000000Z\r\n"+
		"DTSTART:20260801T140000Z\r\nDTEND:20260801T150000Z\r\nSUMMARY:Invited mtg\r\n"+
		"ORGANIZER:mailto:boss@example.com\r\n"+
		"ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:"+testUser+"\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")

	sid := h.inboxServerID(inbox, inviteMIME("inv-1@x", "Invited mtg"))

	res := meetingResponse(h, inbox, sid, "1") // accept
	if got := res.ChildText(wbxml.TagMeetingResponseStatus); got != "1" {
		t.Fatalf("mail-invite accept Status = %q, want 1", got)
	}
	if got := h.cal.partStat("Invited mtg", testUser); got != "ACCEPTED" {
		t.Errorf("calendar item PARTSTAT = %q, want ACCEPTED (matched by UID)", got)
	}
	// The invite is consumed: gone from the Inbox, moved to Deleted Items.
	if n := len(h.imapMessages("INBOX")); n != 0 {
		t.Errorf("Inbox still holds %d message(s); invite was not consumed", n)
	}
	if n := len(h.imapMessages("Trash")); n != 1 {
		t.Errorf("Deleted Items holds %d message(s), want 1 (consumed invite)", n)
	}
}

// TestMeetingResponse_MailInviteNoCalendarPart verifies that an invite "response"
// referencing a message with no text/calendar part is rejected as an invalid
// request (Status 2) — there is no iCalendar to act on ([MS-ASCMD] 2.2.3.177.9).
func TestMeetingResponse_MailInviteNoCalendarPart(t *testing.T) {
	h, inbox := mailInviteHarness(t)
	sid := h.inboxServerID(inbox, plainMIME("Not an invite"))

	res := meetingResponse(h, inbox, sid, "1")
	if got := res.ChildText(wbxml.TagMeetingResponseStatus); got != "2" {
		t.Errorf("response to non-invite mail Status = %q, want 2 (invalid request)", got)
	}
}

// TestMeetingResponse_MailInviteUnknownUID verifies the spec-documented behavior
// when the invite's UID matches no calendar item: the response still succeeds
// (Status 1) — the invite is consumed, there is simply no calendar item to
// reference (CalendarId empty). See meetingresponse.go applyResponseByUID.
func TestMeetingResponse_MailInviteUnknownUID(t *testing.T) {
	h, inbox := mailInviteHarness(t)
	// No calendar item seeded; the invite references a UID nothing matches.
	sid := h.inboxServerID(inbox, inviteMIME("ghost@x", "Ghost mtg"))

	res := meetingResponse(h, inbox, sid, "1")
	if got := res.ChildText(wbxml.TagMeetingResponseStatus); got != "1" {
		t.Errorf("unknown-UID invite Status = %q, want 1 (consumed, no item)", got)
	}
	if got := res.ChildText(wbxml.TagMeetingResponseCalendarId); got != "" {
		t.Errorf("unknown-UID invite CalendarId = %q, want empty", got)
	}
}
