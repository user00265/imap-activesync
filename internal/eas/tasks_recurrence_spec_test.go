package eas_test

import (
	"strings"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for [MS-ASTASK] 2.2.2.* Recurrence: every Type is
// written through to the stored VTODO RRULE and rendered back. Same red/blue
// stance as Calendar — a malformed Type must never persist an illegal RRULE.

// taskRecurNode builds a Tasks <Recurrence> element from tag/value pairs.
func taskRecurNode(fields ...any) *wbxml.Element {
	rec := wbxml.Node(wbxml.TagTasksRecurrence)
	for i := 0; i+1 < len(fields); i += 2 {
		rec.Append(wbxml.Text(fields[i].(wbxml.Tag), fields[i+1].(string)))
	}
	return rec
}

// addTaskAndReadBack creates a task carrying rec, then re-syncs and returns the
// rendered ApplicationData plus the stored VTODO RRULE value.
func addTaskAndReadBack(t *testing.T, h *harness, coll, key string, rec *wbxml.Element) (ad *wbxml.Element, rrule string) {
	t.Helper()
	app := taskAppData(
		wbxml.TagTasksSubject, "Recurring chore",
		wbxml.TagTasksComplete, "0",
		wbxml.TagTasksReminderSet, "0",
	)
	app.Append(rec)
	add := wbxml.Node(wbxml.TagAirSyncAdd, wbxml.Text(wbxml.TagAirSyncClientId, "t1"), app)
	h.syncCollection(coll, key, add)

	todos := h.cal.allTodos()
	if len(todos) != 1 {
		t.Fatalf("CalDAV holds %d VTODOs, want 1", len(todos))
	}
	if p := todos[0].Props.Get("RRULE"); p != nil {
		rrule = p.Value
	}
	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	ad = rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	return ad, rrule
}

// TestTasks_RecurrenceTypesRoundTrip drives each Tasks Recurrence Type through
// the EAS→iCal→EAS round-trip ([MS-ASTASK] 2.2.2.* Type: 0 daily, 1 weekly, 3
// monthly nth weekday, 5 yearly; DayOfWeek bitmask, WeekOfMonth 1..5/5=last).
func TestTasks_RecurrenceTypesRoundTrip(t *testing.T) {
	cases := []struct {
		name     string
		rec      *wbxml.Element
		rrule    []string
		wantType string
	}{
		{
			name:     "daily interval 2",
			rec:      taskRecurNode(wbxml.TagTasksType, "0", wbxml.TagTasksInterval, "2"),
			rrule:    []string{"FREQ=DAILY", "INTERVAL=2"},
			wantType: "0",
		},
		{
			name:     "weekly on Monday",
			rec:      taskRecurNode(wbxml.TagTasksType, "1", wbxml.TagTasksInterval, "1", wbxml.TagTasksDayOfWeek, "2"),
			rrule:    []string{"FREQ=WEEKLY", "BYDAY=", "MO"},
			wantType: "1",
		},
		{
			name:     "monthly 3rd Wednesday",
			rec:      taskRecurNode(wbxml.TagTasksType, "3", wbxml.TagTasksInterval, "1", wbxml.TagTasksDayOfWeek, "8", wbxml.TagTasksWeekOfMonth, "3"),
			rrule:    []string{"FREQ=MONTHLY", "BYDAY=+3WE"},
			wantType: "3",
		},
		{
			name:     "monthly last weekday-of-month last Friday",
			rec:      taskRecurNode(wbxml.TagTasksType, "3", wbxml.TagTasksInterval, "1", wbxml.TagTasksDayOfWeek, "32", wbxml.TagTasksWeekOfMonth, "5"),
			rrule:    []string{"FREQ=MONTHLY", "BYDAY=-1FR"},
			wantType: "3",
		},
		{
			name:     "yearly in March on the 1st",
			rec:      taskRecurNode(wbxml.TagTasksType, "5", wbxml.TagTasksInterval, "1", wbxml.TagTasksMonthOfYear, "3", wbxml.TagTasksDayOfMonth, "1"),
			rrule:    []string{"FREQ=YEARLY", "BYMONTH=3", "BYMONTHDAY=1"},
			wantType: "5",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, coll := tasksHarness(t)
			key := h.prime(coll)
			ad, rrule := addTaskAndReadBack(t, h, coll, key, tc.rec)

			for _, want := range tc.rrule {
				if !strings.Contains(rrule, want) {
					t.Errorf("stored VTODO RRULE %q missing %q", rrule, want)
				}
			}
			rec := ad.Child(wbxml.TagTasksRecurrence)
			if rec == nil {
				t.Fatal("recurring task rendered without a Recurrence element")
			}
			if got := rec.ChildText(wbxml.TagTasksType); got != tc.wantType {
				t.Errorf("rendered Recurrence Type = %q, want %q", got, tc.wantType)
			}
		})
	}
}

// TestTasks_MalformedRecurrenceDropped verifies an unrecognized Tasks Recurrence
// Type produces no RRULE (the task remains a valid non-recurring VTODO) rather
// than an illegal recurrence.
func TestTasks_MalformedRecurrenceDropped(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)
	ad, rrule := addTaskAndReadBack(t, h, coll, key,
		taskRecurNode(wbxml.TagTasksType, "42", wbxml.TagTasksInterval, "1"))
	if rrule != "" {
		t.Errorf("unknown Tasks Recurrence Type produced RRULE %q; want none", rrule)
	}
	if ad.Child(wbxml.TagTasksRecurrence) != nil {
		t.Errorf("unknown Tasks Recurrence Type rendered a Recurrence element; want none")
	}
}
