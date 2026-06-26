package eas_test

import (
	"strings"
	"testing"

	"github.com/emersion/go-ical"

	"imap-activesync/internal/eas/wbxml"
)

// splitSeries separates a recurring event's components into the master (no
// RECURRENCE-ID) and the single override (has RECURRENCE-ID).
func splitSeries(comps []*ical.Component) (master, override *ical.Component) {
	for _, c := range comps {
		if c.Props.Get("RECURRENCE-ID") == nil {
			master = c
		} else {
			override = c
		}
	}
	return master, override
}

// attendeePartStat returns the PARTSTAT of the attendee whose address contains email.
func attendeePartStat(c *ical.Component, email string) string {
	for i := range c.Props["ATTENDEE"] {
		a := c.Props["ATTENDEE"][i]
		if strings.Contains(a.Value, email) {
			return a.Params.Get("PARTSTAT")
		}
	}
	return ""
}

// propVal returns an iCalendar component property's value, or "".
func propVal(c *ical.Component, name string) string {
	if p := c.Props.Get(name); p != nil {
		return p.Value
	}
	return ""
}

// exdateContains reports whether any EXDATE on the component contains the prefix.
func exdateContains(c *ical.Component, want string) bool {
	for _, p := range c.Props["EXDATE"] {
		if strings.Contains(p.Value, want) {
			return true
		}
	}
	return false
}

// Spec-driven conformance for MeetingResponse ([MS-ASCMD] 2.2.1.11) and its
// Status enumeration (2.2.3.177.9: 1 success, 2 invalid request).

// seedMeeting puts an event with the user as a NEEDS-ACTION attendee into the
// calendar and returns the EAS ServerId the daemon assigns it.
func seedMeeting(t *testing.T, h *harness, coll, uid, summary string) string {
	t.Helper()
	h.cal.seedRaw(uid, "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:"+uid+"\r\nDTSTAMP:20260601T000000Z\r\n"+
		"DTSTART:20260801T140000Z\r\nDTEND:20260801T150000Z\r\nSUMMARY:"+summary+"\r\n"+
		"ORGANIZER:mailto:boss@example.com\r\n"+
		"ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:"+testUser+"\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	for _, a := range rc.Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd) {
		if a.Child(wbxml.TagAirSyncApplicationData).ChildText(wbxml.TagCalendarSubject) == summary {
			return a.ChildText(wbxml.TagAirSyncServerId)
		}
	}
	t.Fatalf("seeded meeting %q not returned by Sync", summary)
	return ""
}

func meetingResponse(h *harness, coll, requestID, userResponse string) *wbxml.Element {
	root := wbxml.Node(wbxml.TagMeetingResponseMeetingResponse,
		wbxml.Node(wbxml.TagMeetingResponseRequest,
			wbxml.Text(wbxml.TagMeetingResponseUserResponse, userResponse),
			wbxml.Text(wbxml.TagMeetingResponseCollectionId, coll),
			wbxml.Text(wbxml.TagMeetingResponseRequestId, requestID)))
	return h.post("MeetingResponse", root).Child(wbxml.TagMeetingResponseResult)
}

// TestMeetingResponse_Accept verifies UserResponse 1 (accept) succeeds, returns a
// CalendarId, and sets the user's own PARTSTAT to ACCEPTED on the calendar item.
func TestMeetingResponse_Accept(t *testing.T) {
	h, coll := calendarHarness(t)
	sid := seedMeeting(t, h, coll, "m-accept@x", "Accept me")

	res := meetingResponse(h, coll, sid, "1")
	if got := res.ChildText(wbxml.TagMeetingResponseStatus); got != "1" {
		t.Fatalf("accept Status = %q, want 1", got)
	}
	if res.ChildText(wbxml.TagMeetingResponseCalendarId) != sid {
		t.Errorf("accept CalendarId = %q, want %q", res.ChildText(wbxml.TagMeetingResponseCalendarId), sid)
	}
	if got := h.cal.partStat("Accept me", testUser); got != "ACCEPTED" {
		t.Errorf("attendee PARTSTAT = %q, want ACCEPTED", got)
	}
}

// TestMeetingResponse_Tentative verifies UserResponse 2 sets PARTSTAT TENTATIVE.
func TestMeetingResponse_Tentative(t *testing.T) {
	h, coll := calendarHarness(t)
	sid := seedMeeting(t, h, coll, "m-tent@x", "Maybe me")

	res := meetingResponse(h, coll, sid, "2")
	if got := res.ChildText(wbxml.TagMeetingResponseStatus); got != "1" {
		t.Fatalf("tentative Status = %q, want 1", got)
	}
	if got := h.cal.partStat("Maybe me", testUser); got != "TENTATIVE" {
		t.Errorf("attendee PARTSTAT = %q, want TENTATIVE", got)
	}
}

// TestMeetingResponse_DeclineRemovesItem verifies UserResponse 3 (decline)
// succeeds and removes the whole-series meeting from the calendar.
func TestMeetingResponse_DeclineRemovesItem(t *testing.T) {
	h, coll := calendarHarness(t)
	sid := seedMeeting(t, h, coll, "m-decline@x", "Decline me")
	if h.cal.count() != 1 {
		t.Fatalf("precondition: want 1 calendar object")
	}

	res := meetingResponse(h, coll, sid, "3")
	if got := res.ChildText(wbxml.TagMeetingResponseStatus); got != "1" {
		t.Fatalf("decline Status = %q, want 1", got)
	}
	if _, present := h.cal.findComp("Decline me"); present {
		t.Error("declined whole-series meeting still present in calendar")
	}
}

// TestMeetingResponse_InstanceAcceptLeavesSeriesUntouched verifies that an
// InstanceId-scoped accept affects only that occurrence — its override carries the
// new PARTSTAT while the series master's PARTSTAT is unchanged ([MS-ASCMD]
// 2.2.1.11, InstanceId).
func TestMeetingResponse_InstanceAcceptLeavesSeriesUntouched(t *testing.T) {
	h, coll := calendarHarness(t)
	// A weekly recurring meeting with the user as a NEEDS-ACTION attendee.
	h.cal.seedRaw("series", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:series@x\r\nDTSTAMP:20260601T000000Z\r\nDTSTART:20260803T090000Z\r\nDTEND:20260803T093000Z\r\n"+
		"SUMMARY:Weekly sync\r\nRRULE:FREQ=WEEKLY\r\nORGANIZER:mailto:boss@example.com\r\n"+
		"ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:"+testUser+"\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	sid := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)

	root := wbxml.Node(wbxml.TagMeetingResponseMeetingResponse,
		wbxml.Node(wbxml.TagMeetingResponseRequest,
			wbxml.Text(wbxml.TagMeetingResponseUserResponse, "1"),
			wbxml.Text(wbxml.TagMeetingResponseCollectionId, coll),
			wbxml.Text(wbxml.TagMeetingResponseRequestId, sid),
			wbxml.Text(wbxml.TagMeetingResponseInstanceId, "20260810T090000Z")))
	res := h.post("MeetingResponse", root).Child(wbxml.TagMeetingResponseResult)
	if got := res.ChildText(wbxml.TagMeetingResponseStatus); got != "1" {
		t.Fatalf("instance accept Status = %q, want 1", got)
	}

	// The series master must remain NEEDS-ACTION; only the override is ACCEPTED.
	master, override := splitSeries(h.cal.componentsByUID("series@x"))
	if master == nil || override == nil {
		t.Fatalf("expected master + one override after instance accept (got master=%v override=%v)", master != nil, override != nil)
	}
	if got := attendeePartStat(master, testUser); got != "NEEDS-ACTION" {
		t.Errorf("series master PARTSTAT = %q, want NEEDS-ACTION (untouched)", got)
	}
	if got := attendeePartStat(override, testUser); got != "ACCEPTED" {
		t.Errorf("override PARTSTAT = %q, want ACCEPTED", got)
	}
}

// TestMeetingResponse_InstanceDeclineExdatesOccurrence verifies that an
// InstanceId-scoped decline drops only that one occurrence from the series by
// adding an EXDATE to the master, leaving the master PARTSTAT untouched
// ([MS-ASCMD] 2.2.1.11, InstanceId; decline of a single occurrence).
func TestMeetingResponse_InstanceDeclineExdatesOccurrence(t *testing.T) {
	h, coll := calendarHarness(t)
	h.cal.seedRaw("series", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:series@x\r\nDTSTAMP:20260601T000000Z\r\nDTSTART:20260803T090000Z\r\nDTEND:20260803T093000Z\r\n"+
		"SUMMARY:Weekly sync\r\nRRULE:FREQ=WEEKLY\r\nORGANIZER:mailto:boss@example.com\r\n"+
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
	if !exdateContains(master, "20260810") {
		t.Errorf("declined occurrence not dropped: master has no EXDATE for 20260810")
	}
	if got := attendeePartStat(master, testUser); got != "NEEDS-ACTION" {
		t.Errorf("series master PARTSTAT = %q, want NEEDS-ACTION (untouched by single-instance decline)", got)
	}
}

// TestMeetingResponse_InvalidUserResponseRejected verifies that an out-of-range
// UserResponse (valid values are 1, 2, 3 per [MS-ASCMD] 2.2.3.194) is rejected
// with Status 2 (Invalid meeting request).
func TestMeetingResponse_InvalidUserResponseRejected(t *testing.T) {
	h, coll := calendarHarness(t)
	sid := seedMeeting(t, h, coll, "m-bad@x", "Bad response")

	res := meetingResponse(h, coll, sid, "9")
	if got := res.ChildText(wbxml.TagMeetingResponseStatus); got != "2" {
		t.Errorf("invalid UserResponse Status = %q, want 2 (invalid request)", got)
	}
}
