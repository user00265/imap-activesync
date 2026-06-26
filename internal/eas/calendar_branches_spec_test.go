package eas_test

import (
	"strings"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Branch-coverage conformance for [MS-ASCAL] Calendar translation. Each test
// drives only the public WBXML Sync surface (and seeds the inspectable CalDAV
// backend) to exercise a currently-untaken branch, asserting the spec-defined
// mapping rather than whatever the code happens to emit.

// seedCalEvent stores a single-VEVENT VCALENDAR under id with the given VEVENT
// property lines (between SUMMARY and END:VEVENT), for read-path tests.
func seedCalEvent(h *harness, id, props string) {
	h.cal.seedRaw(id, "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:"+id+"@x\r\nDTSTAMP:20260601T000000Z\r\n"+
		"DTSTART:20260801T140000Z\r\nDTEND:20260801T150000Z\r\n"+props+
		"END:VEVENT\r\nEND:VCALENDAR\r\n")
}

// syncAddData primes the collection and returns the ApplicationData of the
// single Add the server renders for a seeded event (read-path inspection).
func syncAddData(t *testing.T, h *harness, coll string) *wbxml.Element {
	t.Helper()
	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	add := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd)
	if add == nil {
		t.Fatal("no Add command for seeded event")
	}
	return add.Child(wbxml.TagAirSyncApplicationData)
}

// TestCalendar_BusyStatusFromTranspAndStatus covers busyStatus's Tentative and
// Transparent arms ([MS-ASCAL] 2.2.2.9 BusyStatus: 0 Free, 1 Tentative, 2 Busy):
// STATUS:TENTATIVE → 1; TRANSP:TRANSPARENT → 0.
func TestCalendar_BusyStatusFromTranspAndStatus(t *testing.T) {
	cases := []struct {
		name string
		prop string
		want string
	}{
		{"tentative status", "STATUS:TENTATIVE\r\n", "1"},
		{"transparent transp", "TRANSP:TRANSPARENT\r\n", "0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, coll := calendarHarness(t)
			seedCalEvent(h, "busy1", "SUMMARY:Busy probe\r\n"+tc.prop)
			ad := syncAddData(t, h, coll)
			if got := ad.ChildText(wbxml.TagCalendarBusyStatus); got != tc.want {
				t.Errorf("BusyStatus = %q, want %q ([MS-ASCAL] 2.2.2.9)", got, tc.want)
			}
		})
	}
}

// TestCalendar_SensitivityFromClass covers easSensitivity's PRIVATE and
// CONFIDENTIAL arms ([MS-ASCAL] 2.2.2.41 Sensitivity: 2 Private, 3 Confidential):
// CLASS:PRIVATE → 2; CLASS:CONFIDENTIAL → 3.
func TestCalendar_SensitivityFromClass(t *testing.T) {
	cases := []struct {
		class string
		want  string
	}{
		{"PRIVATE", "2"},
		{"CONFIDENTIAL", "3"},
	}
	for _, tc := range cases {
		t.Run(tc.class, func(t *testing.T) {
			h, coll := calendarHarness(t)
			seedCalEvent(h, "sens1", "SUMMARY:Sens probe\r\nCLASS:"+tc.class+"\r\n")
			ad := syncAddData(t, h, coll)
			if got := ad.ChildText(wbxml.TagCalendarSensitivity); got != tc.want {
				t.Errorf("CLASS:%s → Sensitivity = %q, want %q ([MS-ASCAL] 2.2.2.41)", tc.class, got, tc.want)
			}
		})
	}
}

// TestCalendar_SensitivityWrite covers classFromSensitivity's Private and
// Confidential arms (write path): a Sync Add carrying Sensitivity 2/3 stores the
// matching iCalendar CLASS ([MS-ASCAL] 2.2.2.41 ↔ RFC 5545 CLASS).
func TestCalendar_SensitivityWrite(t *testing.T) {
	cases := []struct {
		sens string
		want string
	}{
		{"2", "PRIVATE"},
		{"3", "CONFIDENTIAL"},
	}
	for _, tc := range cases {
		t.Run("sensitivity "+tc.sens, func(t *testing.T) {
			h, coll := calendarHarness(t)
			key := h.prime(coll)
			add := wbxml.Node(wbxml.TagAirSyncAdd,
				wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
				calAppData(
					wbxml.TagCalendarTimezone, utcTimezoneBlob(),
					wbxml.TagCalendarSubject, "Classify",
					wbxml.TagCalendarStartTime, "20260801T140000Z",
					wbxml.TagCalendarEndTime, "20260801T150000Z",
					wbxml.TagCalendarSensitivity, tc.sens,
				))
			h.syncCollection(coll, key, add)

			ev, ok := h.cal.findComp("Classify")
			if !ok {
				t.Fatal("event not stored")
			}
			if got := propVal(ev, "CLASS"); got != tc.want {
				t.Errorf("Sensitivity %s → CLASS = %q, want %q", tc.sens, got, tc.want)
			}
		})
	}
}

// TestCalendar_AttendeeStatusFromPartStat covers attendeeStatus's TENTATIVE,
// DECLINED and NEEDS-ACTION arms ([MS-ASCAL] 2.2.2.5 AttendeeStatus: 2 Tentative,
// 4 Declined, 5 Not Responded). The seeded PARTSTAT must render to the matching
// AttendeeStatus.
func TestCalendar_AttendeeStatusFromPartStat(t *testing.T) {
	cases := []struct {
		partstat string
		email    string
		want     string
	}{
		{"TENTATIVE", "tent@example.com", "2"},
		{"DECLINED", "dec@example.com", "4"},
		{"NEEDS-ACTION", "na@example.com", "5"},
	}
	for _, tc := range cases {
		t.Run(tc.partstat, func(t *testing.T) {
			h, coll := calendarHarness(t)
			seedCalEvent(h, "att1", "SUMMARY:Att probe\r\n"+
				"ATTENDEE;PARTSTAT="+tc.partstat+":mailto:"+tc.email+"\r\n")
			ad := syncAddData(t, h, coll)
			atts := ad.Child(wbxml.TagCalendarAttendees)
			if atts == nil {
				t.Fatal("no Attendees element rendered")
			}
			var got string
			for _, a := range atts.ChildrenWith(wbxml.TagCalendarAttendee) {
				if a.ChildText(wbxml.TagCalendarEmail) == tc.email {
					got = a.ChildText(wbxml.TagCalendarAttendeeStatus)
				}
			}
			if got != tc.want {
				t.Errorf("PARTSTAT=%s → AttendeeStatus = %q, want %q ([MS-ASCAL] 2.2.2.5)", tc.partstat, got, tc.want)
			}
		})
	}
}

// TestCalendar_AttendeeStatusWrite covers partStatFromStatus's Tentative,
// Declined and Not-Responded arms (write path): a Sync Add carrying AttendeeStatus
// 2/4/5 stores the matching iCalendar PARTSTAT ([MS-ASCAL] 2.2.2.5 ↔ RFC 5545
// PARTSTAT).
func TestCalendar_AttendeeStatusWrite(t *testing.T) {
	cases := []struct {
		status string
		email  string
		want   string
	}{
		{"2", "wtent@example.com", "TENTATIVE"},
		{"4", "wdec@example.com", "DECLINED"},
		{"5", "wna@example.com", "NEEDS-ACTION"},
	}
	for _, tc := range cases {
		t.Run("status "+tc.status, func(t *testing.T) {
			h, coll := calendarHarness(t)
			key := h.prime(coll)
			att := wbxml.Node(wbxml.TagCalendarAttendees,
				wbxml.Node(wbxml.TagCalendarAttendee,
					wbxml.Text(wbxml.TagCalendarEmail, tc.email),
					wbxml.Text(wbxml.TagCalendarName, "X"),
					wbxml.Text(wbxml.TagCalendarAttendeeType, "1"),
					wbxml.Text(wbxml.TagCalendarAttendeeStatus, tc.status)))
			ad := calAppData(
				wbxml.TagCalendarTimezone, utcTimezoneBlob(),
				wbxml.TagCalendarSubject, "Partstat",
				wbxml.TagCalendarStartTime, "20260801T140000Z",
				wbxml.TagCalendarEndTime, "20260801T150000Z",
			)
			ad.Append(att)
			h.syncCollection(coll, key, wbxml.Node(wbxml.TagAirSyncAdd,
				wbxml.Text(wbxml.TagAirSyncClientId, "e1"), ad))

			ev, ok := h.cal.findComp("Partstat")
			if !ok {
				t.Fatal("event not stored")
			}
			if got := attendeePartStat(ev, tc.email); got != tc.want {
				t.Errorf("AttendeeStatus %s → PARTSTAT = %q, want %q", tc.status, got, tc.want)
			}
		})
	}
}

// TestCalendar_CategoriesRendered covers collectCategories' split loop: a seeded
// event with CATEGORIES is rendered with a Categories element listing each value
// ([MS-ASCAL] 2.2.2.11 Categories / 2.2.2.12 Category).
func TestCalendar_CategoriesRendered(t *testing.T) {
	h, coll := calendarHarness(t)
	seedCalEvent(h, "cat1", "SUMMARY:Cat probe\r\nCATEGORIES:Work,Personal\r\n")
	ad := syncAddData(t, h, coll)
	cats := ad.Child(wbxml.TagCalendarCategories)
	if cats == nil {
		t.Fatal("no Categories element rendered for event with CATEGORIES")
	}
	elems := cats.ChildrenWith(wbxml.TagCalendarCategory)
	got := make([]string, 0, len(elems))
	for _, c := range elems {
		got = append(got, c.Str())
	}
	want := map[string]bool{"Work": true, "Personal": true}
	if len(got) != 2 {
		t.Fatalf("rendered %d Category elements (%v), want 2", len(got), got)
	}
	for _, g := range got {
		if !want[g] {
			t.Errorf("unexpected Category %q, want one of Work/Personal", g)
		}
	}
}

// TestCalendar_MailAddrWithoutScheme covers mailAddr's no-scheme branch: a
// CAL-ADDRESS that lacks a "mailto:" prefix is surfaced verbatim as the
// OrganizerEmail ([MS-ASCAL] 2.2.2.35 OrganizerEmail; RFC 5545 ORGANIZER may be a
// bare address). The mailto: arm is also asserted as a control.
func TestCalendar_MailAddrWithoutScheme(t *testing.T) {
	cases := []struct {
		name string
		org  string
		want string
	}{
		{"bare address", "ORGANIZER:plain@example.com\r\n", "plain@example.com"},
		{"mailto scheme", "ORGANIZER:mailto:scheme@example.com\r\n", "scheme@example.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, coll := calendarHarness(t)
			seedCalEvent(h, "org1", "SUMMARY:Org probe\r\n"+tc.org)
			ad := syncAddData(t, h, coll)
			if got := ad.ChildText(wbxml.TagCalendarOrganizerEmail); got != tc.want {
				t.Errorf("OrganizerEmail = %q, want %q (mailto stripped, bare kept)", got, tc.want)
			}
		})
	}
}

// TestCalendar_ChangeClearsField covers setOrDel's delete branch: a Change that
// sends an empty Location DisplayName removes the stored LOCATION (ghosting omits;
// an empty value clears). RFC 5545: a property with no value is not emitted.
func TestCalendar_ChangeClearsField(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Clearable",
			wbxml.TagCalendarStartTime, "20260801T140000Z",
			wbxml.TagCalendarEndTime, "20260801T150000Z",
		))
	add.Child(wbxml.TagAirSyncApplicationData).Append(
		wbxml.Node(wbxml.TagAirSyncBaseLocation,
			wbxml.Text(wbxml.TagAirSyncBaseDisplayName, "Room 1")))
	rc := h.syncCollection(coll, key, add)
	sid := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	if ev, ok := h.cal.findComp("Clearable"); !ok || propVal(ev, "LOCATION") != "Room 1" {
		t.Fatalf("precondition: LOCATION not stored as Room 1")
	}

	// Change with an empty Location DisplayName clears LOCATION.
	chgAD := wbxml.Node(wbxml.TagAirSyncApplicationData,
		wbxml.Node(wbxml.TagAirSyncBaseLocation,
			wbxml.Text(wbxml.TagAirSyncBaseDisplayName, "")))
	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid), chgAD)
	h.syncCollection(coll, newKey, change)

	ev, ok := h.cal.findComp("Clearable")
	if !ok {
		t.Fatal("event vanished after Change")
	}
	if got := propVal(ev, "LOCATION"); got != "" {
		t.Errorf("LOCATION = %q after clearing Change, want it removed", got)
	}
}

// TestCalendar_MergeNoMasterCreatesEvent covers mergeCalendar's "no master event"
// branch: a Change targeting a stored VCALENDAR that contains no VEVENT must
// create one from the Change's ApplicationData (rather than silently dropping the
// edit).
func TestCalendar_MergeNoMasterCreatesEvent(t *testing.T) {
	h, coll := calendarHarness(t)
	// Seed a valid VCALENDAR that holds no VEVENT (only a VTODO), so masterEvent
	// returns nil on the Change path.
	h.cal.seedRaw("empty", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VTODO\r\nUID:empty@x\r\nDTSTAMP:20260601T000000Z\r\nSUMMARY:placeholder\r\nEND:VTODO\r\n"+
		"END:VCALENDAR\r\n")

	// Prime, then sync to learn the ServerId the daemon assigns the object.
	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	add := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd)
	if add == nil {
		t.Fatal("empty calendar object was not advertised as an Add")
	}
	sid := add.ChildText(wbxml.TagAirSyncServerId)
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Materialized",
			wbxml.TagCalendarStartTime, "20260801T140000Z",
			wbxml.TagCalendarEndTime, "20260801T150000Z",
		))
	h.syncCollection(coll, newKey, change)

	ev, ok := h.cal.findComp("Materialized")
	if !ok {
		t.Fatal("Change to a VEVENT-less object did not create a VEVENT")
	}
	if got := propVal(ev, "DTSTART"); !strings.HasPrefix(got, "20260801T140000") {
		t.Errorf("created VEVENT DTSTART = %q, want the 20260801T140000 start", got)
	}
}

// TestCalendar_AllDayExceptionsWrite covers setPropDate's and setRecurrenceID's
// all-day branches: when the recurring master is all-day, a deleted Exception is
// stored as a DATE-valued EXDATE and a modified Exception's RECURRENCE-ID is a
// DATE ([MS-ASCAL] 2.2.2.21 Exception, all-day semantics; RFC 5545 VALUE=DATE).
func TestCalendar_AllDayExceptionsWrite(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)

	// Create an all-day weekly recurring event.
	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "AllDaySeries",
			wbxml.TagCalendarAllDayEvent, "1",
			wbxml.TagCalendarStartTime, "20260803T000000Z",
			wbxml.TagCalendarEndTime, "20260804T000000Z",
		))
	add.Child(wbxml.TagAirSyncApplicationData).Append(
		wbxml.Node(wbxml.TagCalendarRecurrence,
			wbxml.Text(wbxml.TagCalendarType, "1"),
			wbxml.Text(wbxml.TagCalendarInterval, "1"),
			wbxml.Text(wbxml.TagCalendarDayOfWeek, "2")))
	rc := h.syncCollection(coll, key, add)
	sid := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	// A Change carrying a modified and a deleted all-day Exception.
	exceptions := wbxml.Node(wbxml.TagCalendarExceptions,
		wbxml.Node(wbxml.TagCalendarException, // modified
			wbxml.Text(wbxml.TagCalendarExceptionStartTime, "20260810T000000Z"),
			wbxml.Text(wbxml.TagCalendarAllDayEvent, "1"),
			wbxml.Text(wbxml.TagCalendarStartTime, "20260811T000000Z"),
			wbxml.Text(wbxml.TagCalendarEndTime, "20260812T000000Z"),
			wbxml.Text(wbxml.TagCalendarSubject, "MovedAllDay")),
		wbxml.Node(wbxml.TagCalendarException, // deleted
			wbxml.Text(wbxml.TagCalendarDeleted, "1"),
			wbxml.Text(wbxml.TagCalendarExceptionStartTime, "20260817T000000Z")))
	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		wbxml.Node(wbxml.TagAirSyncApplicationData, exceptions))
	h.syncCollection(coll, newKey, change)

	master, override := splitSeries(h.cal.allEvents())
	if master == nil || override == nil {
		t.Fatalf("want master + override after all-day Exceptions write (master=%v override=%v)", master != nil, override != nil)
	}
	// setRecurrenceID all-day branch: RECURRENCE-ID is a bare DATE (no time/Z).
	rid := override.Props.Get("RECURRENCE-ID")
	if rid == nil {
		t.Fatal("override has no RECURRENCE-ID")
	}
	if strings.Contains(rid.Value, "T") || strings.Contains(rid.Value, "Z") {
		t.Errorf("RECURRENCE-ID = %q, want a DATE value (no time) for an all-day exception", rid.Value)
	}
	if !strings.HasPrefix(rid.Value, "20260810") {
		t.Errorf("RECURRENCE-ID = %q, want the original 20260810 instance date", rid.Value)
	}
	// setPropDate all-day branch: EXDATE is a bare DATE.
	exd := master.Props.Get("EXDATE")
	if exd == nil {
		t.Fatal("master has no EXDATE")
	}
	if strings.Contains(exd.Value, "T") || strings.Contains(exd.Value, "Z") {
		t.Errorf("EXDATE = %q, want a DATE value (no time) for an all-day deleted occurrence", exd.Value)
	}
	if !exdateContains(master, "20260817") {
		t.Errorf("EXDATE = %q, want it to include 20260817", exd.Value)
	}
}

// TestCalendar_OnlyOverridesUsesFirstAsMaster covers masterEvent's fallback: a
// stored VCALENDAR whose only VEVENT carries a RECURRENCE-ID (no plain master)
// still renders an event — masterEvent falls back to the first component rather
// than dropping the object ([MS-ASCAL] 2.2.2: the collection item must surface).
func TestCalendar_OnlyOverridesUsesFirstAsMaster(t *testing.T) {
	h, coll := calendarHarness(t)
	h.cal.seedRaw("orphan", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:orphan@x\r\nDTSTAMP:20260601T000000Z\r\n"+
		"RECURRENCE-ID:20260810T090000Z\r\nDTSTART:20260810T100000Z\r\nDTEND:20260810T103000Z\r\n"+
		"SUMMARY:OrphanOverride\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
	// The object holds exactly one component, all under UID orphan@x.
	if comps := h.cal.componentsByUID("orphan@x"); len(comps) != 1 {
		t.Fatalf("componentsByUID(orphan@x) returned %d components, want 1", len(comps))
	}
	ad := syncAddData(t, h, coll)
	if got := ad.ChildText(wbxml.TagCalendarSubject); got != "OrphanOverride" {
		t.Errorf("Subject = %q, want OrphanOverride (orphan override used as master)", got)
	}
	if got := ad.ChildText(wbxml.TagCalendarStartTime); got != "20260810T100000Z" {
		t.Errorf("StartTime = %q, want 20260810T100000Z", got)
	}
}
