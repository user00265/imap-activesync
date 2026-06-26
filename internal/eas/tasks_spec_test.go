package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for the Tasks class ([MS-ASTASK]). Reminders (VTODO)
// live on the same CalDAV server as Calendar, distinguished by component set.

func tasksHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t, harnessOpts{modules: "  reminders: true\n", caldav: true})
	// [MS-ASCMD] 2.2.3.186.2: a Tasks folder is advertised with Type 7.
	return h, h.folderOfType("7")
}

func taskAppData(fields ...any) *wbxml.Element {
	ad := wbxml.Node(wbxml.TagAirSyncApplicationData)
	for i := 0; i+1 < len(fields); i += 2 {
		ad.Append(wbxml.Text(fields[i].(wbxml.Tag), fields[i+1].(string)))
	}
	return ad
}

// TestTasks_FolderAdvertised verifies a Tasks folder (Type 7) is advertised when
// Reminders is enabled ([MS-ASCMD] 2.2.1.5, 2.2.3.186.2).
func TestTasks_FolderAdvertised(t *testing.T) {
	h := newHarness(t, harnessOpts{modules: "  reminders: true\n", caldav: true})
	var found bool
	for _, f := range h.folderSync() {
		if f.typ == "7" {
			found = true
		}
	}
	if !found {
		t.Fatal("FolderSync advertised no Type-7 (Tasks) folder")
	}
}

// TestTasks_CreateAndRoundTrip verifies a Sync Add creates a task (written to
// CalDAV) that round-trips with spec-conformant formats: Importance and Complete
// are in their unsignedByte ranges, and UtcDueDate/DueDate are dateTime
// ([MS-ASTASK] 2.2.2.* → [MS-ASDTYPE] 2.3).
func TestTasks_CreateAndRoundTrip(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "t1"),
		taskAppData(
			wbxml.TagTasksSubject, "Buy milk",
			wbxml.TagTasksImportance, "1",
			wbxml.TagTasksUtcDueDate, "2026-07-05T17:00:00.000Z",
			wbxml.TagTasksDueDate, "2026-07-05T17:00:00.000Z",
			wbxml.TagTasksComplete, "0",
			wbxml.TagTasksReminderSet, "0",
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

	if got := ad.ChildText(wbxml.TagTasksSubject); got != "Buy milk" {
		t.Errorf("Subject = %q, want Buy milk", got)
	}
	// [MS-ASTASK] 2.2.2.14 Importance: unsignedByte.
	switch got := ad.ChildText(wbxml.TagTasksImportance); got {
	case "0", "1", "2":
	default:
		t.Errorf("Importance = %q, want 0..2 ([MS-ASTASK] Importance, unsignedByte)", got)
	}
	// [MS-ASTASK] 2.2.2.7 Complete: unsignedByte, 0 or 1.
	switch got := ad.ChildText(wbxml.TagTasksComplete); got {
	case "0", "1":
	default:
		t.Errorf("Complete = %q, want 0 or 1 ([MS-ASTASK] 2.2.2.7)", got)
	}
	// [MS-ASTASK]: UtcDueDate / DueDate are dateTime ([MS-ASDTYPE] 2.3).
	if got := ad.ChildText(wbxml.TagTasksUtcDueDate); !dateTimeRe.MatchString(got) {
		t.Errorf("UtcDueDate = %q, want dateTime YYYY-MM-DDTHH:MM:SS[.MSS]Z ([MS-ASDTYPE] 2.3)", got)
	}
	if got := ad.ChildText(wbxml.TagTasksDueDate); got != "" && !dateTimeRe.MatchString(got) {
		t.Errorf("DueDate = %q, want dateTime ([MS-ASDTYPE] 2.3)", got)
	}
}

// TestTasks_CompleteIsRequired verifies the required Complete element is always
// present in a synced task ([MS-ASTASK] 2.2.2.7: Complete is a required element).
func TestTasks_CompleteIsRequired(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)

	// Create a task without sending Complete; the server must still report it.
	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "t1"),
		taskAppData(wbxml.TagTasksSubject, "Minimal task"))
	h.syncCollection(coll, key, add)

	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	ad := rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	switch got := ad.ChildText(wbxml.TagTasksComplete); got {
	case "0", "1":
	default:
		t.Errorf("Complete = %q, want required 0 or 1 ([MS-ASTASK] 2.2.2.7)", got)
	}
}

// TestTasks_LocalAndUtcDatesConsistent locks the documented local-vs-UTC behavior
// ([MS-ASTASK] StartDate 2.2.2.26 local / UtcStartDate 2.2.2.32 UTC). The bridge
// resolves every iCal time to an absolute UTC instant and has no device-local
// zone, so the local and UTC fields carry the same value. Both must be emitted,
// both valid dateTime, and equal — a future divergence must be a conscious change.
func TestTasks_LocalAndUtcDatesConsistent(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "t1"),
		taskAppData(
			wbxml.TagTasksSubject, "Plan",
			wbxml.TagTasksUtcStartDate, "2026-07-05T00:00:00.000Z",
			wbxml.TagTasksStartDate, "2026-07-05T00:00:00.000Z",
			wbxml.TagTasksUtcDueDate, "2026-07-10T00:00:00.000Z",
			wbxml.TagTasksDueDate, "2026-07-10T00:00:00.000Z",
			wbxml.TagTasksComplete, "0",
			wbxml.TagTasksReminderSet, "0",
		))
	h.syncCollection(coll, key, add)

	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	ad := rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)

	pairs := []struct {
		utc, local wbxml.Tag
		label      string
	}{
		{wbxml.TagTasksUtcStartDate, wbxml.TagTasksStartDate, "Start"},
		{wbxml.TagTasksUtcDueDate, wbxml.TagTasksDueDate, "Due"},
	}
	for _, p := range pairs {
		utc, local := ad.ChildText(p.utc), ad.ChildText(p.local)
		if !dateTimeRe.MatchString(utc) {
			t.Errorf("Utc%sDate = %q, want dateTime ([MS-ASDTYPE] 2.3)", p.label, utc)
		}
		if !dateTimeRe.MatchString(local) {
			t.Errorf("%sDate = %q, want dateTime ([MS-ASDTYPE] 2.3)", p.label, local)
		}
		if utc != local {
			t.Errorf("%s local/UTC diverged: local=%q utc=%q (bridge has no device zone; want equal)", p.label, local, utc)
		}
	}
}

// TestTasks_DeleteRemovesObject verifies a Sync Delete removes the task from the
// CalDAV backend ([MS-ASCMD] 2.2.3.25).
func TestTasks_DeleteRemovesObject(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "t1"),
		taskAppData(wbxml.TagTasksSubject, "Temp task", wbxml.TagTasksComplete, "0"))
	rc := h.syncCollection(coll, key, add)
	sid := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	if h.cal.count() != 1 {
		t.Fatalf("precondition: want 1 task after Add")
	}
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	del := wbxml.Node(wbxml.TagAirSyncDelete, wbxml.Text(wbxml.TagAirSyncServerId, sid))
	h.syncCollection(coll, newKey, del)
	if h.cal.count() != 0 {
		t.Errorf("after Delete, CalDAV holds %d objects, want 0", h.cal.count())
	}
}

// TestTasks_MalformedFieldOutputStaysLegal feeds out-of-range / non-numeric
// Importance and Complete and asserts the server output stays in the spec's
// unsignedByte ranges (or the field is dropped) — never the garbage echoed
// ([MS-ASTASK] Importance, 2.2.2.7 Complete).
func TestTasks_MalformedFieldOutputStaysLegal(t *testing.T) {
	cases := []struct {
		name  string
		tag   wbxml.Tag
		legal map[string]bool
		pairs []any
	}{
		{"Importance non-numeric", wbxml.TagTasksImportance, map[string]bool{"0": true, "1": true, "2": true},
			[]any{wbxml.TagTasksSubject, "X", wbxml.TagTasksComplete, "0", wbxml.TagTasksImportance, "abc"}},
		{"Importance out of range", wbxml.TagTasksImportance, map[string]bool{"0": true, "1": true, "2": true},
			[]any{wbxml.TagTasksSubject, "X", wbxml.TagTasksComplete, "0", wbxml.TagTasksImportance, "99"}},
		{"Complete out of range", wbxml.TagTasksComplete, map[string]bool{"0": true, "1": true},
			[]any{wbxml.TagTasksSubject, "X", wbxml.TagTasksComplete, "7"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, coll := tasksHarness(t)
			key := h.prime(coll)
			add := wbxml.Node(wbxml.TagAirSyncAdd, wbxml.Text(wbxml.TagAirSyncClientId, "t1"), taskAppData(tc.pairs...))
			h.syncCollection(coll, key, add)

			key2 := h.prime(coll)
			ad := h.syncCollection(coll, key2).Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).
				Child(wbxml.TagAirSyncApplicationData)
			if out := ad.ChildText(tc.tag); out != "" && !tc.legal[out] {
				t.Errorf("server emitted illegal %s=%q for malformed input", tc.name, out)
			}
		})
	}
}

// TestTasks_ChangeGhostsOmittedFields verifies ghosting on a Tasks Change
// ([MS-ASCMD] 2.2.3.179): marking Complete preserves Subject.
func TestTasks_ChangeGhostsOmittedFields(t *testing.T) {
	h, coll := tasksHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "t1"),
		taskAppData(
			wbxml.TagTasksSubject, "Buy milk",
			wbxml.TagTasksImportance, "1",
			wbxml.TagTasksComplete, "0",
			wbxml.TagTasksReminderSet, "0",
		),
	)
	rc := h.syncCollection(coll, key, add)
	sid := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		taskAppData(wbxml.TagTasksComplete, "1"),
	)
	h.syncCollection(coll, newKey, change)

	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	ad := rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)

	if got := ad.ChildText(wbxml.TagTasksComplete); got != "1" {
		t.Errorf("Complete = %q, want 1 (changed)", got)
	}
	if got := ad.ChildText(wbxml.TagTasksSubject); got != "Buy milk" {
		t.Errorf("Subject = %q, want Buy milk preserved (ghosted, [MS-ASCMD] 2.2.3.179)", got)
	}
}
