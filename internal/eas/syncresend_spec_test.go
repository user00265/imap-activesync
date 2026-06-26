package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// TestSync_RepeatedKeyResendsNotReprime reproduces the live failure: a device
// paging a large folder (windowed Sync with MoreAvailable) repeats the SyncKey it
// was just answered — because a second connection lags one step. The server MUST
// re-send the same batch (idempotent), NOT return Status 3 (invalid key), which
// would force a re-prime and loop the folder forever. Small folders never hit
// this because they fit in one window.
func TestSync_RepeatedKeyResendsNotReprime(t *testing.T) {
	h, inbox := emailHarness(t)
	for range 5 {
		seedEmail(h, "INBOX", "a@example.com", "b@example.com", "msg", "body")
	}
	key := h.prime(inbox)

	// First windowed page (WindowSize 2 → 2 adds + MoreAvailable, key advances).
	first := h.syncRawCollection(wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, key),
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagAirSyncWindowSize, "2")))

	if first.ChildText(wbxml.TagAirSyncStatus) != "1" {
		t.Fatalf("first page Status = %q, want 1", first.ChildText(wbxml.TagAirSyncStatus))
	}
	if first.Child(wbxml.TagAirSyncMoreAvailable) == nil {
		t.Fatal("first page should carry MoreAvailable (5 msgs, window 2)")
	}
	newKey := first.ChildText(wbxml.TagAirSyncSyncKey)
	firstAdds := len(first.Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd))
	if firstAdds != 2 {
		t.Fatalf("first page returned %d adds, want 2 (windowed)", firstAdds)
	}

	// The lagging connection repeats the ORIGINAL key (it never saw newKey). This
	// is what was triggering the re-prime loop.
	repeat := h.syncRawCollection(wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, key), // same key as `first`, not newKey
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagAirSyncWindowSize, "2")))

	if got := repeat.ChildText(wbxml.TagAirSyncStatus); got == "3" {
		t.Fatal("repeated SyncKey returned Status 3 (invalid → re-prime) — the loop bug")
	}
	// Must be the SAME response: same new key, same window of adds.
	if got := repeat.ChildText(wbxml.TagAirSyncSyncKey); got != newKey {
		t.Errorf("repeated-key response key = %q, want the cached %q (idempotent re-send)", got, newKey)
	}
	if got := len(repeat.Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd)); got != firstAdds {
		t.Errorf("repeated-key response returned %d adds, want the same %d", got, firstAdds)
	}

	// And advancing to the new key still works — paging continues, no reset.
	next := h.syncRawCollection(wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, newKey),
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagAirSyncWindowSize, "2")))
	if got := next.ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Errorf("advancing to new key Status = %q, want 1 (paging continues)", got)
	}
	if next.ChildText(wbxml.TagAirSyncSyncKey) == newKey {
		t.Error("advancing to new key did not advance the key — paging stalled")
	}
}

// TestSync_RepeatedKeyResendsAfterTwoAdvances pins the case a single-entry cache
// can't serve: the device advances two steps (key1→key2→key3), then a lagging
// connection re-asks key1. The server MUST re-send key1's batch idempotently, not
// Status 3 — so the response history has to hold more than the most recent entry
// ([MS-ASCMD] 2.2.3.181.4; real Exchange keeps several).
func TestSync_RepeatedKeyResendsAfterTwoAdvances(t *testing.T) {
	h, inbox := emailHarness(t)
	for range 6 {
		seedEmail(h, "INBOX", "a@example.com", "b@example.com", "msg", "body")
	}
	page := func(key string) *wbxml.Element {
		return h.syncRawCollection(wbxml.Node(wbxml.TagAirSyncCollection,
			wbxml.Text(wbxml.TagAirSyncSyncKey, key),
			wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
			wbxml.Text(wbxml.TagAirSyncWindowSize, "2")))
	}
	k1 := h.prime(inbox)
	p1 := page(k1) // key1 → key2, 2 adds
	k2 := p1.ChildText(wbxml.TagAirSyncSyncKey)
	page(k2) // key2 → key3, advances the cache past key1

	// Lagging connection re-asks the ORIGINAL key1, two steps back.
	again := page(k1)
	if got := again.ChildText(wbxml.TagAirSyncStatus); got == "3" {
		t.Fatal("repeated key two steps back returned Status 3 — single-entry cache regression")
	}
	if got := again.ChildText(wbxml.TagAirSyncSyncKey); got != k2 {
		t.Errorf("re-sent key = %q, want the cached %q", got, k2)
	}
	wantAdds := len(p1.Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd))
	if got := len(again.Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd)); got != wantAdds {
		t.Errorf("re-sent %d adds, want the same %d", got, wantAdds)
	}
}
