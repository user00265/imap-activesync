package eas_test

import (
	"strings"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Branch-coverage conformance for the Tasks write path ([MS-ASTASK]). These
// target arms the happy-path suite leaves uncovered in applyTaskToTodo
// (Sensitivity, Body, Categories) and setTaskRecurrence (Type 2 monthly by
// DayOfMonth, Type 6 yearly nth weekday, the Occurrences arm, the Until arm).

// TestTasks_SensitivityBodyCategoriesApplied verifies a Sync Add carrying
// Sensitivity, a Body, and Categories writes each through to the stored VTODO and
// renders them back ([MS-ASTASK] 2.2.2.* Sensitivity/Categories; airsyncbase
// Body). Exercises applyTaskToTodo's Sensitivity, Body, and Categories arms.
func TestTasks_SensitivityBodyCategoriesApplied(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)

	cats := wbxml.Node(wbxml.TagTasksCategories,
		wbxml.Text(wbxml.TagTasksCategory, "Work"),
		wbxml.Text(wbxml.TagTasksCategory, "Urgent"))
	body := wbxml.Node(wbxml.TagAirSyncBaseBody,
		wbxml.Text(wbxml.TagAirSyncBaseType, "1"),
		wbxml.Text(wbxml.TagAirSyncBaseData, "Call the supplier"))
	app := taskAppData(
		wbxml.TagTasksSubject, "Order parts",
		wbxml.TagTasksComplete, "0",
		wbxml.TagTasksReminderSet, "0",
		wbxml.TagTasksSensitivity, "2", // [MS-ASTASK] 2.2.2.24: 2 = Private
	)
	app.Append(cats)
	app.Append(body)
	add := wbxml.Node(wbxml.TagAirSyncAdd, wbxml.Text(wbxml.TagAirSyncClientId, "t1"), app)
	h.syncCollection(coll, key, add)

	todos := h.cal.allTodos()
	if len(todos) != 1 {
		t.Fatalf("CalDAV holds %d VTODOs, want 1", len(todos))
	}
	todo := todos[0]
	// Sensitivity 2 (Private) maps to CLASS:PRIVATE.
	if got := propVal(todo, "CLASS"); !strings.EqualFold(got, "PRIVATE") {
		t.Errorf("stored CLASS = %q, want PRIVATE (Sensitivity 2)", got)
	}
	if got := propVal(todo, "DESCRIPTION"); got != "Call the supplier" {
		t.Errorf("stored DESCRIPTION = %q, want body text", got)
	}
	if got := propVal(todo, "CATEGORIES"); !strings.Contains(got, "Work") || !strings.Contains(got, "Urgent") {
		t.Errorf("stored CATEGORIES = %q, want Work and Urgent", got)
	}

	// Render-back: Categories and a non-zero Sensitivity survive the round-trip.
	key2 := h.prime(coll)
	ad := h.syncCollection(coll, key2).Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).
		Child(wbxml.TagAirSyncApplicationData)
	if got := ad.ChildText(wbxml.TagTasksSensitivity); got != "2" {
		t.Errorf("rendered Sensitivity = %q, want 2 (Private)", got)
	}
	rcats := ad.Child(wbxml.TagTasksCategories)
	if rcats == nil {
		t.Fatal("rendered task missing Categories")
	}
	cs := rcats.ChildrenWith(wbxml.TagTasksCategory)
	seen := make([]string, 0, len(cs))
	for _, c := range cs {
		seen = append(seen, c.Str())
	}
	joined := strings.Join(seen, ",")
	if !strings.Contains(joined, "Work") || !strings.Contains(joined, "Urgent") {
		t.Errorf("rendered Categories = %v, want Work and Urgent", seen)
	}
}

// TestTasks_RecurrenceMonthlyByDayOfMonth verifies Type 2 (monthly on a fixed
// day-of-month) writes a BYMONTHDAY RRULE ([MS-ASTASK] 2.2.2.* Type 2 +
// DayOfMonth). Exercises setTaskRecurrence's Type-2 arm.
func TestTasks_RecurrenceMonthlyByDayOfMonth(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)
	rec := taskRecurNode(
		wbxml.TagTasksType, "2",
		wbxml.TagTasksInterval, "1",
		wbxml.TagTasksDayOfMonth, "15")
	ad, rrule := addTaskAndReadBack(t, h, coll, key, rec)

	for _, want := range []string{"FREQ=MONTHLY", "BYMONTHDAY=15"} {
		if !strings.Contains(rrule, want) {
			t.Errorf("stored RRULE %q missing %q", rrule, want)
		}
	}
	r := ad.Child(wbxml.TagTasksRecurrence)
	if r == nil {
		t.Fatal("Type-2 recurring task rendered without a Recurrence element")
	}
	if got := r.ChildText(wbxml.TagTasksType); got != "2" {
		t.Errorf("rendered Recurrence Type = %q, want 2", got)
	}
	if got := r.ChildText(wbxml.TagTasksDayOfMonth); got != "15" {
		t.Errorf("rendered DayOfMonth = %q, want 15", got)
	}
}

// TestTasks_RecurrenceYearlyNthWeekday verifies Type 6 (yearly on the nth weekday
// of a month) writes BYMONTH + a positional BYDAY RRULE ([MS-ASTASK] 2.2.2.*
// Type 6 + MonthOfYear + WeekOfMonth + DayOfWeek). Exercises setTaskRecurrence's
// Type-6 arm.
func TestTasks_RecurrenceYearlyNthWeekday(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)
	rec := taskRecurNode(
		wbxml.TagTasksType, "6",
		wbxml.TagTasksInterval, "1",
		wbxml.TagTasksMonthOfYear, "11", // November
		wbxml.TagTasksWeekOfMonth, "4", // 4th
		wbxml.TagTasksDayOfWeek, "32") // Friday (bit 5)
	ad, rrule := addTaskAndReadBack(t, h, coll, key, rec)

	for _, want := range []string{"FREQ=YEARLY", "BYMONTH=11", "BYDAY=+4FR"} {
		if !strings.Contains(rrule, want) {
			t.Errorf("stored RRULE %q missing %q", rrule, want)
		}
	}
	r := ad.Child(wbxml.TagTasksRecurrence)
	if r == nil {
		t.Fatal("Type-6 recurring task rendered without a Recurrence element")
	}
	if got := r.ChildText(wbxml.TagTasksType); got != "6" {
		t.Errorf("rendered Recurrence Type = %q, want 6", got)
	}
	if got := r.ChildText(wbxml.TagTasksMonthOfYear); got != "11" {
		t.Errorf("rendered MonthOfYear = %q, want 11", got)
	}
}

// TestTasks_RecurrenceOccurrencesBounded verifies an Occurrences count writes a
// COUNT-bounded RRULE and renders Occurrences back ([MS-ASTASK] 2.2.2.*
// Occurrences). Exercises setTaskRecurrence's Occurrences arm.
func TestTasks_RecurrenceOccurrencesBounded(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)
	rec := taskRecurNode(
		wbxml.TagTasksType, "0", // daily
		wbxml.TagTasksInterval, "1",
		wbxml.TagTasksOccurrences, "5")
	ad, rrule := addTaskAndReadBack(t, h, coll, key, rec)

	if !strings.Contains(rrule, "COUNT=5") {
		t.Errorf("stored RRULE %q missing COUNT=5", rrule)
	}
	r := ad.Child(wbxml.TagTasksRecurrence)
	if r == nil {
		t.Fatal("count-bounded recurring task rendered without a Recurrence element")
	}
	if got := r.ChildText(wbxml.TagTasksOccurrences); got != "5" {
		t.Errorf("rendered Occurrences = %q, want 5", got)
	}
}

// TestTasks_RecurrenceUntilBounded verifies an Until date writes an UNTIL-bounded
// RRULE and renders Until back ([MS-ASTASK] 2.2.2.* Until). Exercises
// setTaskRecurrence's Until arm (taken only when Occurrences is absent).
func TestTasks_RecurrenceUntilBounded(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)
	rec := taskRecurNode(
		wbxml.TagTasksType, "1", // weekly
		wbxml.TagTasksInterval, "1",
		wbxml.TagTasksDayOfWeek, "2", // Monday
		wbxml.TagTasksUntil, "2026-12-31T00:00:00.000Z")
	ad, rrule := addTaskAndReadBack(t, h, coll, key, rec)

	if !strings.Contains(rrule, "UNTIL=20261231") {
		t.Errorf("stored RRULE %q missing UNTIL=20261231...", rrule)
	}
	if strings.Contains(rrule, "COUNT=") {
		t.Errorf("stored RRULE %q carries COUNT; an UNTIL-bounded rule must not", rrule)
	}
	r := ad.Child(wbxml.TagTasksRecurrence)
	if r == nil {
		t.Fatal("until-bounded recurring task rendered without a Recurrence element")
	}
	if got := r.ChildText(wbxml.TagTasksUntil); !dateTimeRe.MatchString(got) {
		t.Errorf("rendered Until = %q, want dateTime ([MS-ASDTYPE] 2.3)", got)
	}
}
