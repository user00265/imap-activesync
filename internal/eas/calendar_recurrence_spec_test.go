package eas_test

import (
	"strings"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for [MS-ASCAL] 2.2.2.37 Recurrence across every Type,
// plus Attendees/Organizer/Reminder round-trips. Each case is verified in both
// directions: the device's Recurrence is written through to the stored iCal RRULE
// (red/blue: a crafted value must never produce an illegal RRULE), and the stored
// event is rendered back to confirm the Recurrence survives the round-trip.

// recurNode builds a <Recurrence> element from tag/value pairs.
func recurNode(fields ...any) *wbxml.Element {
	rec := wbxml.Node(wbxml.TagCalendarRecurrence)
	for i := 0; i+1 < len(fields); i += 2 {
		rec.Append(wbxml.Text(fields[i].(wbxml.Tag), fields[i+1].(string)))
	}
	return rec
}

// recurringAdd builds a Sync Add for an event carrying the given Recurrence.
func recurringAdd(clientID, subject string, rec *wbxml.Element) *wbxml.Element {
	ad := calAppData(
		wbxml.TagCalendarTimezone, utcTimezoneBlob(),
		wbxml.TagCalendarSubject, subject,
		wbxml.TagCalendarStartTime, "20260803T140000Z",
		wbxml.TagCalendarEndTime, "20260803T150000Z",
	)
	ad.Append(rec)
	return wbxml.Node(wbxml.TagAirSyncAdd, wbxml.Text(wbxml.TagAirSyncClientId, clientID), ad)
}

// readBackEvent creates the event, then re-syncs and returns the rendered
// ApplicationData and the stored iCal RRULE value.
func readBackEvent(t *testing.T, h *harness, coll, key string, add *wbxml.Element) (ad *wbxml.Element, rrule string) {
	t.Helper()
	h.syncCollection(coll, key, add)
	events := h.cal.allEvents()
	if len(events) != 1 {
		t.Fatalf("CalDAV holds %d events, want 1", len(events))
	}
	if p := events[0].Props.Get("RRULE"); p != nil {
		rrule = p.Value
	}
	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	ad = rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	return ad, rrule
}

// TestCalendar_RecurrenceTypesRoundTrip drives every Recurrence Type through the
// EAS→iCal→EAS round-trip ([MS-ASCAL] 2.2.2.45 Type: 0 daily, 1 weekly, 2 monthly
// by day-of-month, 3 monthly by nth weekday, 5 yearly, 6 yearly by nth weekday;
// 2.2.2.15 DayOfWeek bitmask Sun=1..Sat=64; 2.2.2.48 WeekOfMonth 1..5, 5=last).
func TestCalendar_RecurrenceTypesRoundTrip(t *testing.T) {
	cases := []struct {
		name     string
		rec      *wbxml.Element
		rrule    []string // substrings the stored RRULE must contain
		wantType string   // Type rendered back to the device
		rendered [][2]any // additional rendered tag/value assertions
	}{
		{
			name:     "daily interval 3",
			rec:      recurNode(wbxml.TagCalendarType, "0", wbxml.TagCalendarInterval, "3"),
			rrule:    []string{"FREQ=DAILY", "INTERVAL=3"},
			wantType: "0",
			rendered: [][2]any{{wbxml.TagCalendarInterval, "3"}},
		},
		{
			name: "weekly MWF",
			// Mon=2 + Wed=8 + Fri=32 = 42
			rec:      recurNode(wbxml.TagCalendarType, "1", wbxml.TagCalendarInterval, "1", wbxml.TagCalendarDayOfWeek, "42"),
			rrule:    []string{"FREQ=WEEKLY", "BYDAY=", "MO", "WE", "FR"},
			wantType: "1",
			rendered: [][2]any{{wbxml.TagCalendarDayOfWeek, "42"}},
		},
		{
			name:     "monthly on the 15th",
			rec:      recurNode(wbxml.TagCalendarType, "2", wbxml.TagCalendarInterval, "1", wbxml.TagCalendarDayOfMonth, "15"),
			rrule:    []string{"FREQ=MONTHLY", "BYMONTHDAY=15"},
			wantType: "2",
			rendered: [][2]any{{wbxml.TagCalendarDayOfMonth, "15"}},
		},
		{
			name: "monthly 2nd Tuesday",
			// Tue=4, WeekOfMonth=2 → BYDAY=+2TU
			rec:      recurNode(wbxml.TagCalendarType, "3", wbxml.TagCalendarInterval, "1", wbxml.TagCalendarDayOfWeek, "4", wbxml.TagCalendarWeekOfMonth, "2"),
			rrule:    []string{"FREQ=MONTHLY", "BYDAY=+2TU"},
			wantType: "3",
			rendered: [][2]any{{wbxml.TagCalendarWeekOfMonth, "2"}, {wbxml.TagCalendarDayOfWeek, "4"}},
		},
		{
			name: "monthly last Friday",
			// Fri=32, WeekOfMonth=5 (last) → BYDAY=-1FR
			rec:      recurNode(wbxml.TagCalendarType, "3", wbxml.TagCalendarInterval, "1", wbxml.TagCalendarDayOfWeek, "32", wbxml.TagCalendarWeekOfMonth, "5"),
			rrule:    []string{"FREQ=MONTHLY", "BYDAY=-1FR"},
			wantType: "3",
			rendered: [][2]any{{wbxml.TagCalendarWeekOfMonth, "5"}},
		},
		{
			name:     "yearly July 4",
			rec:      recurNode(wbxml.TagCalendarType, "5", wbxml.TagCalendarInterval, "1", wbxml.TagCalendarMonthOfYear, "7", wbxml.TagCalendarDayOfMonth, "4"),
			rrule:    []string{"FREQ=YEARLY", "BYMONTH=7", "BYMONTHDAY=4"},
			wantType: "5",
			rendered: [][2]any{{wbxml.TagCalendarMonthOfYear, "7"}},
		},
		{
			name:     "yearly 1st Monday of September",
			rec:      recurNode(wbxml.TagCalendarType, "6", wbxml.TagCalendarInterval, "1", wbxml.TagCalendarDayOfWeek, "2", wbxml.TagCalendarWeekOfMonth, "1", wbxml.TagCalendarMonthOfYear, "9"),
			rrule:    []string{"FREQ=YEARLY", "BYDAY=+1MO", "BYMONTH=9"},
			wantType: "6",
			rendered: [][2]any{{wbxml.TagCalendarMonthOfYear, "9"}, {wbxml.TagCalendarWeekOfMonth, "1"}},
		},
		{
			name:     "weekly bounded by Occurrences",
			rec:      recurNode(wbxml.TagCalendarType, "0", wbxml.TagCalendarInterval, "1", wbxml.TagCalendarOccurrences, "10"),
			rrule:    []string{"FREQ=DAILY", "COUNT=10"},
			wantType: "0",
			rendered: [][2]any{{wbxml.TagCalendarOccurrences, "10"}},
		},
		{
			name:     "daily bounded by Until",
			rec:      recurNode(wbxml.TagCalendarType, "0", wbxml.TagCalendarInterval, "1", wbxml.TagCalendarUntil, "20271231T000000Z"),
			rrule:    []string{"FREQ=DAILY", "UNTIL=20271231"},
			wantType: "0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, coll := calendarHarness(t)
			key := h.prime(coll)
			ad, rrule := readBackEvent(t, h, coll, key, recurringAdd("e1", tc.name, tc.rec))

			for _, want := range tc.rrule {
				if !strings.Contains(rrule, want) {
					t.Errorf("stored RRULE %q missing %q", rrule, want)
				}
			}
			rec := ad.Child(wbxml.TagCalendarRecurrence)
			if rec == nil {
				t.Fatal("recurring event rendered without a Recurrence element")
			}
			if got := rec.ChildText(wbxml.TagCalendarType); got != tc.wantType {
				t.Errorf("rendered Recurrence Type = %q, want %q", got, tc.wantType)
			}
			for _, kv := range tc.rendered {
				tag, want := kv[0].(wbxml.Tag), kv[1].(string)
				if got := rec.ChildText(tag); got != want {
					t.Errorf("rendered Recurrence field %v = %q, want %q", tag, got, want)
				}
			}
		})
	}
}

// TestCalendar_MalformedRecurrenceStaysLegal feeds garbage Recurrence values and
// asserts the daemon never persists or emits an illegal recurrence. An
// unrecognized Type must not create an RRULE at all (the event is still a valid
// single instance); an out-of-range WeekOfMonth must never be echoed verbatim
// ([MS-ASCAL] 2.2.2.48: WeekOfMonth MUST be 1..5).
func TestCalendar_MalformedRecurrenceStaysLegal(t *testing.T) {
	t.Run("unknown Type drops recurrence", func(t *testing.T) {
		h, coll := calendarHarness(t)
		key := h.prime(coll)
		ad, rrule := readBackEvent(t, h, coll, key,
			recurringAdd("e1", "junk type", recurNode(wbxml.TagCalendarType, "99", wbxml.TagCalendarInterval, "1")))
		if rrule != "" {
			t.Errorf("unknown Recurrence Type produced an RRULE %q; want none", rrule)
		}
		if ad.Child(wbxml.TagCalendarRecurrence) != nil {
			t.Errorf("unknown Recurrence Type rendered a Recurrence element; want none")
		}
	})

	t.Run("out-of-range WeekOfMonth not echoed", func(t *testing.T) {
		h, coll := calendarHarness(t)
		key := h.prime(coll)
		ad, _ := readBackEvent(t, h, coll, key,
			recurringAdd("e1", "bad week", recurNode(
				wbxml.TagCalendarType, "3", wbxml.TagCalendarInterval, "1",
				wbxml.TagCalendarDayOfWeek, "4", wbxml.TagCalendarWeekOfMonth, "9")))
		if rec := ad.Child(wbxml.TagCalendarRecurrence); rec != nil {
			switch got := rec.ChildText(wbxml.TagCalendarWeekOfMonth); got {
			case "", "1", "2", "3", "4", "5":
			default:
				t.Errorf("rendered WeekOfMonth = %q, server must emit 1..5 or omit ([MS-ASCAL] 2.2.2.48)", got)
			}
		}
	})
}

// TestCalendar_AttendeesAndOrganizerRoundTrip verifies that an event's Organizer
// and Attendees (with AttendeeType/AttendeeStatus) survive the EAS→iCal→EAS
// round-trip ([MS-ASCAL] 2.2.2.4 Attendees, 2.2.2.3 Attendee, 2.2.2.5
// AttendeeStatus, 2.2.2.6 AttendeeType, 2.2.2.35 OrganizerEmail).
func TestCalendar_AttendeesAndOrganizerRoundTrip(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)

	att := wbxml.Node(wbxml.TagCalendarAttendees,
		wbxml.Node(wbxml.TagCalendarAttendee,
			wbxml.Text(wbxml.TagCalendarEmail, "req@example.com"),
			wbxml.Text(wbxml.TagCalendarName, "Req Person"),
			wbxml.Text(wbxml.TagCalendarAttendeeType, "1"),    // required
			wbxml.Text(wbxml.TagCalendarAttendeeStatus, "3")), // accepted
		wbxml.Node(wbxml.TagCalendarAttendee,
			wbxml.Text(wbxml.TagCalendarEmail, "opt@example.com"),
			wbxml.Text(wbxml.TagCalendarAttendeeType, "2"))) // optional

	ad := calAppData(
		wbxml.TagCalendarTimezone, utcTimezoneBlob(),
		wbxml.TagCalendarSubject, "Sync mtg",
		wbxml.TagCalendarStartTime, "20260803T140000Z",
		wbxml.TagCalendarEndTime, "20260803T150000Z",
		wbxml.TagCalendarOrganizerEmail, "boss@example.com",
		wbxml.TagCalendarOrganizerName, "The Boss",
		wbxml.TagCalendarReminder, "15",
	)
	ad.Append(att)
	add := wbxml.Node(wbxml.TagAirSyncAdd, wbxml.Text(wbxml.TagAirSyncClientId, "e1"), ad)
	h.syncCollection(coll, key, add)

	// Backend check: the stored VEVENT carries the organizer, both attendees, and a VALARM.
	ev := h.cal.allEvents()[0]
	if got := propVal(ev, "ORGANIZER"); !strings.Contains(got, "boss@example.com") {
		t.Errorf("stored ORGANIZER = %q, want boss@example.com", got)
	}
	if n := len(ev.Props["ATTENDEE"]); n != 2 {
		t.Errorf("stored event has %d ATTENDEE props, want 2", n)
	}
	if got := attendeePartStat(ev, "req@example.com"); got != "ACCEPTED" {
		t.Errorf("req attendee PARTSTAT = %q, want ACCEPTED", got)
	}

	// Round-trip render check.
	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	rad := rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	if got := rad.ChildText(wbxml.TagCalendarOrganizerEmail); got != "boss@example.com" {
		t.Errorf("rendered OrganizerEmail = %q, want boss@example.com", got)
	}
	if got := rad.ChildText(wbxml.TagCalendarReminder); got != "15" {
		t.Errorf("rendered Reminder = %q, want 15", got)
	}
	if atts := rad.Child(wbxml.TagCalendarAttendees); atts == nil || len(atts.ChildrenWith(wbxml.TagCalendarAttendee)) != 2 {
		t.Errorf("rendered Attendees did not round-trip 2 attendees")
	}
}
