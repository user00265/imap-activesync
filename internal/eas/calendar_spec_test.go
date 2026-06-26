package eas_test

import (
	"encoding/base64"
	"regexp"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for the Calendar class ([MS-ASCAL]). Backed by an
// in-memory CalDAV server.

// compactDateTimeRe matches [MS-ASDTYPE] 2.7.2 Compact DateTime (yyyyMMddTHHmmssZ).
var compactDateTimeRe = regexp.MustCompile(`^\d{8}T\d{6}Z$`)

// utcTimezoneBlob is the [MS-ASDTYPE] 2.7.6 TimeZone for UTC: 172 zero bytes
// (bias 0, no DST), base64-encoded.
func utcTimezoneBlob() string { return base64.StdEncoding.EncodeToString(make([]byte, 172)) }

func calendarHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t, harnessOpts{modules: "  calendar: true\n", caldav: true})
	// [MS-ASCMD] 2.2.3.186.2: a Calendar folder is advertised with Type 8.
	return h, h.folderOfType("8")
}

func calAppData(fields ...any) *wbxml.Element {
	ad := wbxml.Node(wbxml.TagAirSyncApplicationData)
	for i := 0; i+1 < len(fields); i += 2 {
		ad.Append(wbxml.Text(fields[i].(wbxml.Tag), fields[i+1].(string)))
	}
	return ad
}

// TestCalendar_FolderAdvertised verifies a Calendar folder (Type 8) is advertised
// when the module is enabled ([MS-ASCMD] 2.2.1.5, 2.2.3.186.2).
func TestCalendar_FolderAdvertised(t *testing.T) {
	h := newHarness(t, harnessOpts{modules: "  calendar: true\n", caldav: true})
	var found bool
	for _, f := range h.folderSync() {
		if f.typ == "8" {
			found = true
		}
	}
	if !found {
		t.Fatal("FolderSync advertised no Type-8 (Calendar) folder")
	}
}

// TestCalendar_CreateAndRoundTrip verifies a Sync Add creates an event (written
// to CalDAV) that round-trips with spec-conformant formats: StartTime, EndTime,
// and DtStamp are Compact DateTime ([MS-ASCAL] 2.2.2.*, [MS-ASDTYPE] 2.7.2), and
// BusyStatus is in 0..4 ([MS-ASCAL] 2.2.2.9).
func TestCalendar_CreateAndRoundTrip(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Planning",
			wbxml.TagCalendarStartTime, "20260801T140000Z",
			wbxml.TagCalendarEndTime, "20260801T150000Z",
			wbxml.TagCalendarBusyStatus, "2",
		),
	)
	rc := h.syncCollection(coll, key, add)

	ack := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd)
	if ack.ChildText(wbxml.TagAirSyncStatus) != "1" || ack.ChildText(wbxml.TagAirSyncServerId) == "" {
		t.Fatalf("Add not acknowledged with Status 1 + ServerId")
	}
	if n := h.cal.count(); n != 1 {
		t.Fatalf("CalDAV backend holds %d objects after Add, want 1", n)
	}

	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	ad := rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)

	if got := ad.ChildText(wbxml.TagCalendarSubject); got != "Planning" {
		t.Errorf("Subject = %q, want Planning", got)
	}
	if got := ad.ChildText(wbxml.TagCalendarStartTime); got != "20260801T140000Z" {
		t.Errorf("StartTime = %q, want 20260801T140000Z (round-trip)", got)
	}
	for _, name := range []struct {
		tag wbxml.Tag
		lbl string
	}{
		{wbxml.TagCalendarStartTime, "StartTime"},
		{wbxml.TagCalendarEndTime, "EndTime"},
		{wbxml.TagCalendarDtStamp, "DtStamp"},
	} {
		if got := ad.ChildText(name.tag); !compactDateTimeRe.MatchString(got) {
			t.Errorf("%s = %q, want Compact DateTime yyyyMMddTHHmmssZ ([MS-ASDTYPE] 2.7.2)", name.lbl, got)
		}
	}
	switch got := ad.ChildText(wbxml.TagCalendarBusyStatus); got {
	case "0", "1", "2", "3", "4":
	default:
		t.Errorf("BusyStatus = %q, want 0..4 ([MS-ASCAL] 2.2.2.9)", got)
	}
}

// TestCalendar_RecurrenceRoundTrips verifies a recurring event created with a
// weekly Recurrence is reported back with that Recurrence ([MS-ASCAL] 2.2.2.27
// Recurrence; Type 1 = weekly).
func TestCalendar_RecurrenceRoundTrips(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Standup",
			wbxml.TagCalendarStartTime, "20260803T090000Z",
			wbxml.TagCalendarEndTime, "20260803T093000Z",
		))
	// Append a weekly Recurrence (Type 1) to the ApplicationData.
	add.Child(wbxml.TagAirSyncApplicationData).Append(
		wbxml.Node(wbxml.TagCalendarRecurrence,
			wbxml.Text(wbxml.TagCalendarType, "1"),
			wbxml.Text(wbxml.TagCalendarInterval, "1"),
			wbxml.Text(wbxml.TagCalendarDayOfWeek, "2"))) // Monday
	h.syncCollection(coll, key, add)

	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	ad := rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	rec := ad.Child(wbxml.TagCalendarRecurrence)
	if rec == nil {
		t.Fatal("recurring event returned without a Recurrence element")
	}
	if got := rec.ChildText(wbxml.TagCalendarType); got != "1" {
		t.Errorf("Recurrence Type = %q, want 1 (weekly)", got)
	}
}

// TestCalendar_BusyStatusOutputStaysInRange verifies the server never returns an
// out-of-range BusyStatus even if a client sends one: BusyStatus 5 (invalid) must
// normalize to a value in 0..4 on read ([MS-ASCAL] 2.2.2.9: MUST be 0..4).
func TestCalendar_BusyStatusOutputStaysInRange(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Odd busy",
			wbxml.TagCalendarStartTime, "20260801T140000Z",
			wbxml.TagCalendarEndTime, "20260801T150000Z",
			wbxml.TagCalendarBusyStatus, "5", // out of range
		))
	h.syncCollection(coll, key, add)

	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	ad := rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	switch got := ad.ChildText(wbxml.TagCalendarBusyStatus); got {
	case "0", "1", "2", "3", "4":
	default:
		t.Errorf("BusyStatus = %q, server must emit 0..4 even for invalid input ([MS-ASCAL] 2.2.2.9)", got)
	}
}

// TestCalendar_MalformedFieldOutputStaysLegal feeds malformed/out-of-range field
// values and asserts the server never emits an illegal value: the output enum is
// in range (or the field is dropped), and a malformed StartTime does not surface
// verbatim. Echoing garbage on output would be a finding ([MS-ASCAL] 2.2.2.8
// BusyStatus 0..4, 2.2.2.* Sensitivity 0..3, StartTime Compact DateTime).
func TestCalendar_MalformedFieldOutputStaysLegal(t *testing.T) {
	legalBusy := map[string]bool{"0": true, "1": true, "2": true, "3": true, "4": true}
	legalSens := map[string]bool{"0": true, "1": true, "2": true, "3": true}
	cases := []struct {
		name  string
		tag   wbxml.Tag
		bad   string
		legal map[string]bool
	}{
		{"BusyStatus non-numeric", wbxml.TagCalendarBusyStatus, "abc", legalBusy},
		{"BusyStatus out of range", wbxml.TagCalendarBusyStatus, "99", legalBusy},
		{"Sensitivity out of range", wbxml.TagCalendarSensitivity, "9", legalSens},
		{"Sensitivity non-numeric", wbxml.TagCalendarSensitivity, "xyz", legalSens},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, coll := calendarHarness(t)
			key := h.prime(coll)
			add := wbxml.Node(wbxml.TagAirSyncAdd,
				wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
				calAppData(
					wbxml.TagCalendarTimezone, utcTimezoneBlob(),
					wbxml.TagCalendarSubject, "X",
					wbxml.TagCalendarStartTime, "20260801T140000Z",
					wbxml.TagCalendarEndTime, "20260801T150000Z",
					tc.tag, tc.bad,
				))
			h.syncCollection(coll, key, add)

			key2 := h.prime(coll)
			ad := h.syncCollection(coll, key2).Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).
				Child(wbxml.TagAirSyncApplicationData)
			if out := ad.ChildText(tc.tag); out != "" && !tc.legal[out] {
				t.Errorf("server emitted illegal %s=%q for malformed input %q", tc.name, out, tc.bad)
			}
		})
	}
}

// TestCalendar_MalformedStartTimeNotEchoed verifies a non-parseable StartTime is
// not surfaced verbatim: the output StartTime is either a valid Compact DateTime
// or absent ([MS-ASDTYPE] 2.7.2), never the garbage input.
func TestCalendar_MalformedStartTimeNotEchoed(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)
	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "X",
			wbxml.TagCalendarStartTime, "not-a-date",
			wbxml.TagCalendarEndTime, "20260801T150000Z",
		))
	h.syncCollection(coll, key, add)

	key2 := h.prime(coll)
	ad := h.syncCollection(coll, key2).Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).
		Child(wbxml.TagAirSyncApplicationData)
	if out := ad.ChildText(wbxml.TagCalendarStartTime); out != "" && !compactDateTimeRe.MatchString(out) {
		t.Errorf("server emitted malformed StartTime=%q; want valid Compact DateTime or absent", out)
	}
}

// TestCalendar_ExceptionsRendered verifies that a recurring series with a modified
// override (RECURRENCE-ID) and a deleted occurrence (EXDATE) is reported with an
// Exceptions element: one Exception with Deleted=0 carrying the modified instance,
// one with Deleted=1 for the dropped instance ([MS-ASCAL] 2.2.2.22 Exceptions).
func TestCalendar_ExceptionsRendered(t *testing.T) {
	h, coll := calendarHarness(t)
	h.cal.seedRaw("rec1", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:rec1@x\r\nDTSTAMP:20260601T000000Z\r\nDTSTART:20260803T090000Z\r\nDTEND:20260803T093000Z\r\n"+
		"SUMMARY:Standup\r\nRRULE:FREQ=WEEKLY\r\nEXDATE:20260817T090000Z\r\nEND:VEVENT\r\n"+
		"BEGIN:VEVENT\r\nUID:rec1@x\r\nDTSTAMP:20260601T000000Z\r\nRECURRENCE-ID:20260810T090000Z\r\n"+
		"DTSTART:20260810T100000Z\r\nDTEND:20260810T103000Z\r\nSUMMARY:Standup moved\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")

	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	exs := ad.Child(wbxml.TagCalendarExceptions)
	if exs == nil {
		t.Fatal("recurring series with overrides/EXDATE returned no Exceptions element")
	}

	var modified, deleted *wbxml.Element
	for _, e := range exs.ChildrenWith(wbxml.TagCalendarException) {
		if e.ChildText(wbxml.TagCalendarDeleted) == "1" {
			deleted = e
		} else {
			modified = e
		}
	}
	if modified == nil {
		t.Fatal("no modified Exception (Deleted=0) present")
	}
	if got := modified.ChildText(wbxml.TagCalendarExceptionStartTime); got != "20260810T090000Z" {
		t.Errorf("modified ExceptionStartTime = %q, want 20260810T090000Z (the original instance start)", got)
	}
	if got := modified.ChildText(wbxml.TagCalendarStartTime); got != "20260810T100000Z" {
		t.Errorf("modified StartTime = %q, want 20260810T100000Z (the moved time)", got)
	}
	if got := modified.ChildText(wbxml.TagCalendarSubject); got != "Standup moved" {
		t.Errorf("modified Subject = %q, want 'Standup moved'", got)
	}
	if deleted == nil {
		t.Fatal("no deleted Exception (Deleted=1) present")
	}
	if got := deleted.ChildText(wbxml.TagCalendarExceptionStartTime); got != "20260817T090000Z" {
		t.Errorf("deleted ExceptionStartTime = %q, want 20260817T090000Z (the EXDATE)", got)
	}
}

// TestCalendar_ExceptionsWritten verifies the write path: a Change carrying an
// Exceptions set produces an override VEVENT (RECURRENCE-ID + the modified
// instance) and an EXDATE on the master for the deleted occurrence ([MS-ASCAL]
// 2.2.2.22 Exceptions).
func TestCalendar_ExceptionsWritten(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)

	// Create a weekly recurring event.
	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Series",
			wbxml.TagCalendarStartTime, "20260803T090000Z",
			wbxml.TagCalendarEndTime, "20260803T093000Z",
		))
	add.Child(wbxml.TagAirSyncApplicationData).Append(
		wbxml.Node(wbxml.TagCalendarRecurrence,
			wbxml.Text(wbxml.TagCalendarType, "1"),
			wbxml.Text(wbxml.TagCalendarInterval, "1"),
			wbxml.Text(wbxml.TagCalendarDayOfWeek, "2")))
	rc := h.syncCollection(coll, key, add)
	sid := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	// Change with an Exceptions set: one modified instance, one deleted instance.
	exceptions := wbxml.Node(wbxml.TagCalendarExceptions,
		wbxml.Node(wbxml.TagCalendarException, // modified
			wbxml.Text(wbxml.TagCalendarExceptionStartTime, "20260810T090000Z"),
			wbxml.Text(wbxml.TagCalendarStartTime, "20260810T100000Z"),
			wbxml.Text(wbxml.TagCalendarEndTime, "20260810T103000Z"),
			wbxml.Text(wbxml.TagCalendarSubject, "Moved")),
		wbxml.Node(wbxml.TagCalendarException, // deleted
			wbxml.Text(wbxml.TagCalendarDeleted, "1"),
			wbxml.Text(wbxml.TagCalendarExceptionStartTime, "20260817T090000Z")))
	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		wbxml.Node(wbxml.TagAirSyncApplicationData, exceptions))
	h.syncCollection(coll, newKey, change)

	master, override := splitSeries(h.cal.allEvents())
	if master == nil || override == nil {
		t.Fatalf("after Exceptions write: want master + override (master=%v override=%v)", master != nil, override != nil)
	}
	// The override carries the modified instance.
	if got := propVal(override, "SUMMARY"); got != "Moved" {
		t.Errorf("override SUMMARY = %q, want Moved", got)
	}
	if propVal(override, "RECURRENCE-ID") == "" {
		t.Error("override has no RECURRENCE-ID")
	}
	if got := propVal(override, "DTSTART"); got != "20260810T100000Z" {
		t.Errorf("override DTSTART = %q, want 20260810T100000Z (moved)", got)
	}
	// The master records the deleted occurrence as an EXDATE.
	if !exdateContains(master, "20260817") {
		t.Errorf("master EXDATE = %q, want it to include 20260817 (the deleted occurrence)", propVal(master, "EXDATE"))
	}
}

// TestCalendar_DeleteRemovesObject verifies a Sync Delete removes the event from
// the CalDAV backend ([MS-ASCMD] 2.2.3.25).
func TestCalendar_DeleteRemovesObject(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Temp event",
			wbxml.TagCalendarStartTime, "20260801T140000Z",
			wbxml.TagCalendarEndTime, "20260801T150000Z",
		))
	rc := h.syncCollection(coll, key, add)
	sid := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	if h.cal.count() != 1 {
		t.Fatalf("precondition: want 1 event after Add")
	}
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	del := wbxml.Node(wbxml.TagAirSyncDelete, wbxml.Text(wbxml.TagAirSyncServerId, sid))
	h.syncCollection(coll, newKey, del)
	if h.cal.count() != 0 {
		t.Errorf("after Delete, CalDAV holds %d objects, want 0", h.cal.count())
	}
}

// TestCalendar_AllDayEventRoundTrips verifies an all-day event is created and
// reported with AllDayEvent=1 ([MS-ASCAL] 2.2.2.1 AllDayEvent).
func TestCalendar_AllDayEventRoundTrips(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Holiday",
			wbxml.TagCalendarAllDayEvent, "1",
			wbxml.TagCalendarStartTime, "20260801T000000Z",
			wbxml.TagCalendarEndTime, "20260802T000000Z",
		))
	h.syncCollection(coll, key, add)

	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	ad := rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	if got := ad.ChildText(wbxml.TagCalendarAllDayEvent); got != "1" {
		t.Errorf("AllDayEvent = %q, want 1 ([MS-ASCAL] 2.2.2.1)", got)
	}
}

// TestCalendar_ChangeGhostsOmittedFields verifies ghosting on Calendar Change
// ([MS-ASCMD] 2.2.3.179): a Change carrying only Subject preserves StartTime and
// BusyStatus.
func TestCalendar_ChangeGhostsOmittedFields(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Planning",
			wbxml.TagCalendarStartTime, "20260801T140000Z",
			wbxml.TagCalendarEndTime, "20260801T150000Z",
			wbxml.TagCalendarBusyStatus, "2",
		),
	)
	rc := h.syncCollection(coll, key, add)
	sid := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		calAppData(wbxml.TagCalendarSubject, "Planning v2"),
	)
	h.syncCollection(coll, newKey, change)

	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	ad := rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)

	if got := ad.ChildText(wbxml.TagCalendarSubject); got != "Planning v2" {
		t.Errorf("Subject = %q, want Planning v2 (changed)", got)
	}
	if got := ad.ChildText(wbxml.TagCalendarStartTime); got != "20260801T140000Z" {
		t.Errorf("StartTime = %q, want preserved 20260801T140000Z (ghosted)", got)
	}
	if got := ad.ChildText(wbxml.TagCalendarBusyStatus); got != "2" {
		t.Errorf("BusyStatus = %q, want preserved 2 (ghosted)", got)
	}
}
