package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Branch-coverage conformance for the MeetingResponse helpers ([MS-ASCMD]
// 2.2.1.11). These target the specific arms the happy-path suite leaves
// uncovered: EXDATE dedup, instance response onto a pre-existing override, the
// add-an-ATTENDEE arm, and a singlepart text/calendar invite walk.

// TestMeetingResponse_InstanceDeclineDedupsExdate verifies that declining an
// occurrence that already carries an EXDATE on the master does not append a
// duplicate EXDATE — addExdate is idempotent ([MS-ASCMD] 2.2.1.11, single
// occurrence decline). Exercises addExdate's "already present" early return.
func TestMeetingResponse_InstanceDeclineDedupsExdate(t *testing.T) {
	h, coll := calendarHarness(t)
	// Weekly series that already excludes 2026-08-10 via an EXDATE.
	h.cal.seedRaw("series", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:series@x\r\nDTSTAMP:20260601T000000Z\r\nDTSTART:20260803T090000Z\r\nDTEND:20260803T093000Z\r\n"+
		"SUMMARY:Weekly sync\r\nRRULE:FREQ=WEEKLY\r\nEXDATE:20260810T090000Z\r\nORGANIZER:mailto:boss@example.com\r\n"+
		"ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:"+testUser+"\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	sid := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)

	root := wbxml.Node(wbxml.TagMeetingResponseMeetingResponse,
		wbxml.Node(wbxml.TagMeetingResponseRequest,
			wbxml.Text(wbxml.TagMeetingResponseUserResponse, "3"), // decline
			wbxml.Text(wbxml.TagMeetingResponseCollectionId, coll),
			wbxml.Text(wbxml.TagMeetingResponseRequestId, sid),
			wbxml.Text(wbxml.TagMeetingResponseInstanceId, "20260810T090000Z")))
	res := h.post("MeetingResponse", root).Child(wbxml.TagMeetingResponseResult)
	if got := res.ChildText(wbxml.TagMeetingResponseStatus); got != "1" {
		t.Fatalf("instance decline Status = %q, want 1", got)
	}

	master, _ := splitSeries(h.cal.componentsByUID("series@x"))
	if master == nil {
		t.Fatal("series master missing after instance decline")
	}
	// The occurrence was already excluded; addExdate must not add a second EXDATE.
	var n int
	for _, p := range master.Props["EXDATE"] {
		if p.Value == "20260810T090000Z" || (len(p.Value) >= 8 && p.Value[:8] == "20260810") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("EXDATE for 20260810 appears %d time(s) after re-decline, want exactly 1 (dedup)", n)
	}
}

// TestMeetingResponse_InstanceAcceptOnExistingOverride verifies that an
// InstanceId-scoped accept reuses an already-present override VEVENT (matched by
// UID + RECURRENCE-ID) rather than cloning a second one: PARTSTAT is set on the
// existing override and no duplicate override is created ([MS-ASCMD] 2.2.1.11,
// InstanceId). Exercises applyInstancePartStat's "found existing override" arm.
func TestMeetingResponse_InstanceAcceptOnExistingOverride(t *testing.T) {
	h, coll := calendarHarness(t)
	// A series whose 2026-08-10 occurrence already has an override (e.g. moved time).
	h.cal.seedRaw("series", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:series@x\r\nDTSTAMP:20260601T000000Z\r\nDTSTART:20260803T090000Z\r\nDTEND:20260803T093000Z\r\n"+
		"SUMMARY:Weekly sync\r\nRRULE:FREQ=WEEKLY\r\nORGANIZER:mailto:boss@example.com\r\n"+
		"ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:"+testUser+"\r\nEND:VEVENT\r\n"+
		"BEGIN:VEVENT\r\nUID:series@x\r\nDTSTAMP:20260601T000000Z\r\nRECURRENCE-ID:20260810T090000Z\r\n"+
		"DTSTART:20260810T100000Z\r\nDTEND:20260810T103000Z\r\nSUMMARY:Weekly sync\r\n"+
		"ORGANIZER:mailto:boss@example.com\r\n"+
		"ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:"+testUser+"\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	sid := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)

	root := wbxml.Node(wbxml.TagMeetingResponseMeetingResponse,
		wbxml.Node(wbxml.TagMeetingResponseRequest,
			wbxml.Text(wbxml.TagMeetingResponseUserResponse, "2"), // tentative
			wbxml.Text(wbxml.TagMeetingResponseCollectionId, coll),
			wbxml.Text(wbxml.TagMeetingResponseRequestId, sid),
			wbxml.Text(wbxml.TagMeetingResponseInstanceId, "20260810T090000Z")))
	res := h.post("MeetingResponse", root).Child(wbxml.TagMeetingResponseResult)
	if got := res.ChildText(wbxml.TagMeetingResponseStatus); got != "1" {
		t.Fatalf("instance accept-onto-override Status = %q, want 1", got)
	}

	comps := h.cal.componentsByUID("series@x")
	master, override := splitSeries(comps)
	if master == nil || override == nil {
		t.Fatalf("expected master + override (got master=%v override=%v)", master != nil, override != nil)
	}
	// Exactly one override must exist — the pre-existing one was reused, not cloned.
	var overrides int
	for _, c := range comps {
		if c.Props.Get("RECURRENCE-ID") != nil {
			overrides++
		}
	}
	if overrides != 1 {
		t.Errorf("override VEVENT count = %d, want 1 (existing override reused, not cloned)", overrides)
	}
	if got := attendeePartStat(override, testUser); got != "TENTATIVE" {
		t.Errorf("existing override PARTSTAT = %q, want TENTATIVE", got)
	}
	if got := attendeePartStat(master, testUser); got != "NEEDS-ACTION" {
		t.Errorf("series master PARTSTAT = %q, want NEEDS-ACTION (untouched)", got)
	}
}

// TestMeetingResponse_AcceptAddsMissingAttendee verifies that accepting a meeting
// on which the responding user is not yet listed as an ATTENDEE adds an ATTENDEE
// line carrying the PARTSTAT, rather than silently dropping the response
// ([MS-ASCMD] 2.2.1.11). Exercises applyPartStat's "no matching attendee → add
// one" arm.
func TestMeetingResponse_AcceptAddsMissingAttendee(t *testing.T) {
	h, coll := calendarHarness(t)
	// Event with a different attendee only; the test user is not on the invite.
	h.cal.seedRaw("noattendee", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:noattendee@x\r\nDTSTAMP:20260601T000000Z\r\n"+
		"DTSTART:20260801T140000Z\r\nDTEND:20260801T150000Z\r\nSUMMARY:No me yet\r\n"+
		"ORGANIZER:mailto:boss@example.com\r\n"+
		"ATTENDEE;PARTSTAT=ACCEPTED:mailto:someone@example.com\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	sid := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)

	res := meetingResponse(h, coll, sid, "1") // accept
	if got := res.ChildText(wbxml.TagMeetingResponseStatus); got != "1" {
		t.Fatalf("accept Status = %q, want 1", got)
	}
	// A new ATTENDEE line for the user must now exist, carrying ACCEPTED.
	if got := h.cal.partStat("No me yet", testUser); got != "ACCEPTED" {
		t.Errorf("added attendee PARTSTAT = %q, want ACCEPTED (attendee line added for responder)", got)
	}
	// The pre-existing attendee must be left intact.
	if got := h.cal.partStat("No me yet", "someone@example.com"); got != "ACCEPTED" {
		t.Errorf("pre-existing attendee PARTSTAT = %q, want ACCEPTED (untouched)", got)
	}
}

// singlePartInviteMIME builds a top-level (non-multipart) text/calendar message —
// a REQUEST delivered as a bare iCalendar body, exercising walkForCalendar's
// non-multipart leaf path.
func singlePartInviteMIME(uid, summary string) string {
	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\nMETHOD:REQUEST\r\n" +
		"BEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTAMP:20260601T000000Z\r\n" +
		"DTSTART:20260801T140000Z\r\nDTEND:20260801T150000Z\r\nSUMMARY:" + summary + "\r\n" +
		"ORGANIZER:mailto:boss@example.com\r\n" +
		"ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:" + testUser + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	return "From: boss@example.com\r\nTo: " + testUser + "\r\nSubject: Invitation: " + summary + "\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: text/calendar; method=REQUEST; charset=UTF-8\r\n\r\n" + ics
}

// TestMeetingResponse_SinglePartCalendarInvite verifies the daemon extracts the
// iCalendar from a bare (non-multipart) text/calendar invite, matches the
// calendar item by UID, sets PARTSTAT, and consumes the invite ([MS-ASCMD]
// 2.2.1.11). Exercises extractICalendar/walkForCalendar's single-part leaf.
func TestMeetingResponse_SinglePartCalendarInvite(t *testing.T) {
	h, inbox := mailInviteHarness(t)
	h.cal.seedRaw("sp-1", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:sp-1@x\r\nDTSTAMP:20260601T000000Z\r\n"+
		"DTSTART:20260801T140000Z\r\nDTEND:20260801T150000Z\r\nSUMMARY:Bare invite\r\n"+
		"ORGANIZER:mailto:boss@example.com\r\n"+
		"ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:"+testUser+"\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")

	sid := h.inboxServerID(inbox, singlePartInviteMIME("sp-1@x", "Bare invite"))

	res := meetingResponse(h, inbox, sid, "2") // tentative
	if got := res.ChildText(wbxml.TagMeetingResponseStatus); got != "1" {
		t.Fatalf("single-part invite Status = %q, want 1", got)
	}
	if got := h.cal.partStat("Bare invite", testUser); got != "TENTATIVE" {
		t.Errorf("calendar item PARTSTAT = %q, want TENTATIVE (matched by UID from bare text/calendar)", got)
	}
	if n := len(h.imapMessages("INBOX")); n != 0 {
		t.Errorf("Inbox still holds %d message(s); single-part invite not consumed", n)
	}
}
