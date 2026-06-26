package eas_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/emersion/go-ical"

	"imap-activesync/internal/eas/wbxml"
)

// TestSync_BackendPutFailureIsolatedPerItem closes the DAV batch-atomicity
// open-question: a *transient backend* failure (not a malformed item) on one Add
// must not abort the batch or strand a committed sibling. The committed sibling
// gets Status 1 + a ServerId (so the device never re-sends it), the failed item
// gets a per-item Status 5 (server error, [MS-ASCMD] 2.2.3.177.17 — the device
// retries just that item, whose Put never committed, so no duplicate results),
// and the collection itself succeeds (Status 1).
func TestSync_BackendPutFailureIsolatedPerItem(t *testing.T) {
	h, coll := calendarHarness(t)
	// The backend rejects the write of any event whose summary contains "Boom",
	// simulating a transient per-object failure partway through the batch.
	h.cal.putFails = func(cal *ical.Calendar) bool {
		for _, c := range cal.Children {
			if p := c.Props.Get("SUMMARY"); p != nil && strings.Contains(p.Value, "Boom") {
				return true
			}
		}
		return false
	}
	key := h.prime(coll)

	keep := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "keep"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Keeper",
			wbxml.TagCalendarStartTime, "20260801T140000Z",
			wbxml.TagCalendarEndTime, "20260801T150000Z",
		))
	boom := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "boom"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Boom",
			wbxml.TagCalendarStartTime, "20260801T160000Z",
			wbxml.TagCalendarEndTime, "20260801T170000Z",
		))
	rc := h.syncCollection(coll, key, keep, boom)

	if got := rc.ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Errorf("collection Status = %q, want 1 (a transient per-item failure must not fail the collection)", got)
	}
	// Exactly the committed item is persisted; the failed Put left nothing behind.
	if n := len(h.cal.allEvents()); n != 1 {
		t.Fatalf("stored %d events, want exactly 1 (the committed sibling only)", n)
	}

	var keepResp, boomResp *wbxml.Element
	for _, a := range rc.Child(wbxml.TagAirSyncResponses).ChildrenWith(wbxml.TagAirSyncAdd) {
		switch a.ChildText(wbxml.TagAirSyncClientId) {
		case "keep":
			keepResp = a
		case "boom":
			boomResp = a
		}
	}
	if keepResp == nil || boomResp == nil {
		t.Fatalf("expected per-item Add responses for both items (keep=%v boom=%v)", keepResp != nil, boomResp != nil)
	}
	if got := keepResp.ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Errorf("committed item Status = %q, want 1", got)
	}
	if keepResp.ChildText(wbxml.TagAirSyncServerId) == "" {
		t.Error("committed item has no ServerId — the device would re-send and duplicate it")
	}
	if got := boomResp.ChildText(wbxml.TagAirSyncStatus); got != "5" {
		t.Errorf("backend-failed item Status = %q, want 5 (server error)", got)
	}
	if boomResp.ChildText(wbxml.TagAirSyncServerId) != "" {
		t.Error("backend-failed item must not carry a ServerId")
	}
}

// TestSync_DavDeltaCommitsItemsAndKeyTogether pins the DAV atomic-commit
// invariant: a delta Sync that surfaces N server-side adds must persist the N
// item rows AND the advanced SyncKey in one commit — never the key ahead of the
// items. The observable contract is read-your-writes on the very next sync: at
// the advanced key the server must see the items as its committed baseline and
// re-emit NOTHING. If the key advanced but the item rows were lost, that next
// sync would re-add all N (the device would loop on duplicates).
func TestSync_DavDeltaCommitsItemsAndKeyTogether(t *testing.T) {
	h, coll := calendarHarness(t)
	// Prime against an empty backend: the baseline is empty, so the seeded
	// events below show up as a genuine delta (exercising the CommitSync path,
	// not the prime path).
	key := h.prime(coll)

	const n = 3
	for i := range n {
		seedCalEvent(h, "delta"+strconv.Itoa(i), "SUMMARY:Delta "+strconv.Itoa(i)+"\r\n")
	}

	rc := h.syncCollection(coll, key)
	adds := rc.Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd)
	if len(adds) != n {
		t.Fatalf("first delta sync emitted %d Add commands, want %d (the multi-item delta under test)", len(adds), n)
	}
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)
	if newKey == "" || newKey == key {
		t.Fatalf("SyncKey did not advance after the delta (got %q, was %q)", newKey, key)
	}

	// Read-your-writes: at the advanced key the committed items are the baseline,
	// so the server emits no Commands element at all (or an empty one).
	rc2 := h.syncCollection(coll, newKey)
	if cmds := rc2.Child(wbxml.TagAirSyncCommands); cmds != nil {
		if again := cmds.ChildrenWith(wbxml.TagAirSyncAdd); len(again) != 0 {
			t.Fatalf("re-sync at the advanced key re-emitted %d Add commands — the item rows were not committed with the key", len(again))
		}
	}
}
