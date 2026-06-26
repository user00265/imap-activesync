package eas_test

import (
	"testing"

	"github.com/emersion/go-ical"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for Tasks reminders, importance, and completion
// ([MS-ASTASK]). A reminder maps to a VTODO VALARM; importance maps to iCal
// PRIORITY; completion maps to STATUS/COMPLETED. These assert the stored VTODO
// (h.cal.allTodos / findComp) and the EAS round-trip — not implementation
// details.

// addTask Adds a task and returns (ServerId, post-Add SyncKey).
func addTask(t *testing.T, h *harness, coll, key string, fields ...any) (string, string) {
	t.Helper()
	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "t1"),
		taskAppData(fields...))
	rc := h.syncCollection(coll, key, add)
	ack := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd)
	if got := ack.ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Fatalf("Add Status = %q, want 1", got)
	}
	sid := ack.ChildText(wbxml.TagAirSyncServerId)
	if sid == "" {
		t.Fatal("Add returned empty ServerId")
	}
	return sid, rc.ChildText(wbxml.TagAirSyncSyncKey)
}

// freshTaskAD re-syncs from key 0 and returns the single task's ApplicationData.
func freshTaskAD(t *testing.T, h *harness, coll string) *wbxml.Element {
	t.Helper()
	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	if ad == nil {
		t.Fatal("re-sync returned no task ApplicationData")
	}
	return ad
}

// TestTasks_ReminderRoundTrip verifies that a task created with ReminderSet=1 and
// an absolute ReminderTime stores a VTODO VALARM ([MS-ASTASK] 2.2.2.22
// ReminderSet, 2.2.2.23 ReminderTime), and that the reminder round-trips back as
// ReminderSet=1 plus a dateTime ReminderTime ([MS-ASDTYPE] 2.3). This exercises
// applyTaskReminder (write) and reminderTime (read).
func TestTasks_ReminderRoundTrip(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)

	const reminder = "2026-07-05T16:30:00.000Z"
	addTask(t, h, coll, key,
		wbxml.TagTasksSubject, "Call dentist",
		wbxml.TagTasksComplete, "0",
		wbxml.TagTasksReminderSet, "1",
		wbxml.TagTasksReminderTime, reminder,
	)

	// The stored VTODO must carry a VALARM ([MS-ASTASK] 2.2.2.22: ReminderSet=1
	// means the task has a reminder; the bridge stores it as an iCal VALARM).
	todo, ok := h.cal.findComp("Call dentist")
	if !ok {
		t.Fatal("stored VTODO not found")
	}
	var hasAlarm bool
	for _, child := range todo.Children {
		if child.Name == ical.CompAlarm {
			hasAlarm = true
		}
	}
	if !hasAlarm {
		t.Error("stored VTODO has no VALARM for ReminderSet=1 ([MS-ASTASK] 2.2.2.22)")
	}

	// Round-trip: ReminderSet=1 and a dateTime ReminderTime equal to the input.
	ad := freshTaskAD(t, h, coll)
	if got := ad.ChildText(wbxml.TagTasksReminderSet); got != "1" {
		t.Errorf("ReminderSet = %q, want 1 ([MS-ASTASK] 2.2.2.22)", got)
	}
	rt := ad.ChildText(wbxml.TagTasksReminderTime)
	if !dateTimeRe.MatchString(rt) {
		t.Errorf("ReminderTime = %q, want dateTime ([MS-ASDTYPE] 2.3)", rt)
	}
	if rt != reminder {
		t.Errorf("ReminderTime = %q, want %q (absolute reminder must round-trip)", rt, reminder)
	}
}

// TestTasks_ReminderClearedRoundTrip verifies that changing a task to
// ReminderSet=0 removes the VALARM and round-trips as ReminderSet=0 with no
// ReminderTime ([MS-ASTASK] 2.2.2.22: ReminderSet=0 means no reminder).
func TestTasks_ReminderClearedRoundTrip(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)

	sid, newKey := addTask(t, h, coll, key,
		wbxml.TagTasksSubject, "Water plants",
		wbxml.TagTasksComplete, "0",
		wbxml.TagTasksReminderSet, "1",
		wbxml.TagTasksReminderTime, "2026-07-06T09:00:00.000Z",
	)

	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		taskAppData(wbxml.TagTasksReminderSet, "0"))
	h.syncCollection(coll, newKey, change)

	todo, ok := h.cal.findComp("Water plants")
	if !ok {
		t.Fatal("stored VTODO not found")
	}
	for _, child := range todo.Children {
		if child.Name == ical.CompAlarm {
			t.Error("VALARM still present after ReminderSet=0 ([MS-ASTASK] 2.2.2.22)")
		}
	}

	ad := freshTaskAD(t, h, coll)
	if got := ad.ChildText(wbxml.TagTasksReminderSet); got != "0" {
		t.Errorf("ReminderSet = %q, want 0 after clearing", got)
	}
	if got := ad.ChildText(wbxml.TagTasksReminderTime); got != "" {
		t.Errorf("ReminderTime = %q, want empty when ReminderSet=0", got)
	}
}

// relativeReminderVTODO is a VCALENDAR/VTODO whose VALARM uses a START-relative
// duration trigger (15 minutes before DTSTART), as a real CalDAV client would
// store it. DTSTART is 2026-07-08T14:00:00Z, so the resolved reminder is
// 2026-07-08T13:45:00Z.
const relativeReminderVTODO = "BEGIN:VCALENDAR\r\n" +
	"VERSION:2.0\r\n" +
	"PRODID:-//test//EN\r\n" +
	"BEGIN:VTODO\r\n" +
	"UID:rel-reminder-1\r\n" +
	"DTSTAMP:20260701T000000Z\r\n" +
	"DTSTART:20260708T140000Z\r\n" +
	"SUMMARY:Relative reminder\r\n" +
	"BEGIN:VALARM\r\n" +
	"ACTION:DISPLAY\r\n" +
	"DESCRIPTION:Reminder\r\n" +
	"TRIGGER:-PT15M\r\n" +
	"END:VALARM\r\n" +
	"END:VTODO\r\n" +
	"END:VCALENDAR\r\n"

// TestTasks_RelativeReminderResolvesToDateTime verifies that a foreign VTODO with
// a START-relative VALARM trigger is reported to the device as ReminderSet=1 with
// an absolute dateTime ReminderTime ([MS-ASTASK] 2.2.2.23: ReminderTime is a
// dateTime, not a duration). This exercises reminderTime's relative-trigger path.
func TestTasks_RelativeReminderResolvesToDateTime(t *testing.T) {
	h, coll := tasksHarness(t)
	h.cal.seedRaw("rel-reminder-1", relativeReminderVTODO)

	ad := freshTaskAD(t, h, coll)
	if got := ad.ChildText(wbxml.TagTasksSubject); got != "Relative reminder" {
		t.Fatalf("Subject = %q, want Relative reminder (seeded VTODO not synced)", got)
	}
	if got := ad.ChildText(wbxml.TagTasksReminderSet); got != "1" {
		t.Errorf("ReminderSet = %q, want 1 for a VTODO with a VALARM ([MS-ASTASK] 2.2.2.22)", got)
	}
	rt := ad.ChildText(wbxml.TagTasksReminderTime)
	if !dateTimeRe.MatchString(rt) {
		t.Errorf("ReminderTime = %q, want dateTime ([MS-ASTASK] 2.2.2.23, [MS-ASDTYPE] 2.3)", rt)
	}
	// DTSTART 14:00Z minus 15m trigger = 13:45Z.
	if want := "2026-07-08T13:45:00.000Z"; rt != want {
		t.Errorf("ReminderTime = %q, want %q (DTSTART minus 15m relative trigger)", rt, want)
	}
}

// TestTasks_ImportanceRoundTrip verifies the Importance enum round-trips for each
// legal value ([MS-ASTASK] 2.2.2.14: 0 low, 1 normal, 2 high). The bridge stores
// it as iCal PRIORITY, so this exercises priorityFromImportance (write) and
// importance (read).
func TestTasks_ImportanceRoundTrip(t *testing.T) {
	for _, want := range []string{"0", "1", "2"} {
		t.Run("Importance="+want, func(t *testing.T) {
			h, coll := tasksHarness(t)
			key := h.prime(coll)
			addTask(t, h, coll, key,
				wbxml.TagTasksSubject, "Imp "+want,
				wbxml.TagTasksComplete, "0",
				wbxml.TagTasksImportance, want,
			)
			ad := freshTaskAD(t, h, coll)
			if got := ad.ChildText(wbxml.TagTasksImportance); got != want {
				t.Errorf("Importance round-trip = %q, want %q ([MS-ASTASK] 2.2.2.14)", got, want)
			}
		})
	}
}

// TestTasks_CompleteSetsDateCompleted verifies that marking Complete=1 stores
// STATUS:COMPLETED with a COMPLETED timestamp and round-trips as Complete=1 with
// a dateTime DateCompleted ([MS-ASTASK] 2.2.2.7 Complete, 2.2.2.9 DateCompleted).
func TestTasks_CompleteSetsDateCompleted(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)

	sid, newKey := addTask(t, h, coll, key,
		wbxml.TagTasksSubject, "Submit report",
		wbxml.TagTasksComplete, "0",
	)

	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		taskAppData(
			wbxml.TagTasksComplete, "1",
			wbxml.TagTasksDateCompleted, "2026-06-20T10:00:00.000Z",
		))
	h.syncCollection(coll, newKey, change)

	// Stored VTODO must be COMPLETED ([MS-ASTASK] 2.2.2.7).
	todo, ok := h.cal.findComp("Submit report")
	if !ok {
		t.Fatal("stored VTODO not found")
	}
	if got := todo.Props.Get(ical.PropStatus); got == nil || got.Value != "COMPLETED" {
		t.Errorf("VTODO STATUS = %v, want COMPLETED for Complete=1", got)
	}
	if todo.Props.Get(ical.PropCompleted) == nil {
		t.Error("VTODO has no COMPLETED timestamp ([MS-ASTASK] 2.2.2.9 DateCompleted)")
	}

	ad := freshTaskAD(t, h, coll)
	if got := ad.ChildText(wbxml.TagTasksComplete); got != "1" {
		t.Errorf("Complete = %q, want 1", got)
	}
	if got := ad.ChildText(wbxml.TagTasksDateCompleted); !dateTimeRe.MatchString(got) {
		t.Errorf("DateCompleted = %q, want dateTime ([MS-ASDTYPE] 2.3)", got)
	}
}

// TestTasks_ClearCompleteRemovesCompletion verifies that clearing Complete (1→0)
// drops STATUS:COMPLETED and the COMPLETED timestamp, round-tripping as
// Complete=0 with no DateCompleted ([MS-ASTASK] 2.2.2.7). This exercises
// setCompOrDel / applyComplete on the un-complete path.
func TestTasks_ClearCompleteRemovesCompletion(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)

	sid, newKey := addTask(t, h, coll, key,
		wbxml.TagTasksSubject, "Renew license",
		wbxml.TagTasksComplete, "1",
		wbxml.TagTasksDateCompleted, "2026-06-19T08:00:00.000Z",
	)

	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		taskAppData(wbxml.TagTasksComplete, "0"))
	h.syncCollection(coll, newKey, change)

	todo, ok := h.cal.findComp("Renew license")
	if !ok {
		t.Fatal("stored VTODO not found")
	}
	if p := todo.Props.Get(ical.PropStatus); p != nil && p.Value == "COMPLETED" {
		t.Error("VTODO still STATUS:COMPLETED after Complete=0")
	}
	if todo.Props.Get(ical.PropCompleted) != nil {
		t.Error("VTODO still has COMPLETED timestamp after Complete=0")
	}

	ad := freshTaskAD(t, h, coll)
	if got := ad.ChildText(wbxml.TagTasksComplete); got != "0" {
		t.Errorf("Complete = %q, want 0 after clearing", got)
	}
	if got := ad.ChildText(wbxml.TagTasksDateCompleted); got != "" {
		t.Errorf("DateCompleted = %q, want empty when Complete=0", got)
	}
}

// TestTasks_ClearSubjectDeletesSummary verifies setCompOrDel's deletion branch:
// changing Subject to empty removes the iCal SUMMARY rather than storing a blank
// one. Subject is the task's display name ([MS-ASTASK] 2.2.2.27 Subject).
func TestTasks_ClearSubjectDeletesSummary(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)

	sid, newKey := addTask(t, h, coll, key,
		wbxml.TagTasksSubject, "Temporary",
		wbxml.TagTasksComplete, "0",
	)
	if _, ok := h.cal.findComp("Temporary"); !ok {
		t.Fatal("precondition: VTODO with SUMMARY 'Temporary' not stored")
	}

	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		taskAppData(wbxml.TagTasksSubject, ""))
	h.syncCollection(coll, newKey, change)

	for _, todo := range h.cal.allTodos() {
		if p := todo.Props.Get(ical.PropSummary); p != nil && p.Value == "" {
			t.Error("VTODO stored an empty SUMMARY; setCompOrDel should delete it")
		}
	}
}
