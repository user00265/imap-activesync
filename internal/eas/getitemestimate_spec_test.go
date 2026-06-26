package eas_test

import (
	"strconv"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for GetItemEstimate ([MS-ASCMD] 2.2.1.9): it estimates
// the number of items that would be synced for a collection at a given SyncKey.

func getItemEstimate(h *harness, collID, syncKey string) *wbxml.Element {
	req := wbxml.Node(wbxml.TagGetItemEstimateGetItemEstimate,
		wbxml.Node(wbxml.TagGetItemEstimateCollections,
			wbxml.Node(wbxml.TagGetItemEstimateCollection,
				wbxml.Text(wbxml.TagGetItemEstimateCollectionId, collID),
				wbxml.Text(wbxml.TagAirSyncSyncKey, syncKey))))
	return h.post("GetItemEstimate", req).Child(wbxml.TagGetItemEstimateResponse)
}

// TestGetItemEstimate_CountsPendingChanges verifies the Estimate equals the
// number of items pending sync after priming ([MS-ASCMD] 2.2.1.9; Status 1).
func TestGetItemEstimate_CountsPendingChanges(t *testing.T) {
	h, inbox := emailHarness(t)
	const n = 3
	for i := range n {
		seedEmail(h, "INBOX", "a@example.com", "b@example.com", "m"+strconv.Itoa(i), "x")
	}
	key := h.prime(inbox) // prime returns no data; n items are now "pending"

	resp := getItemEstimate(h, inbox, key)
	if got := resp.ChildText(wbxml.TagGetItemEstimateStatus); got != "1" {
		t.Fatalf("GetItemEstimate Status = %q, want 1", got)
	}
	coll := resp.Child(wbxml.TagGetItemEstimateCollection)
	if coll == nil {
		t.Fatal("GetItemEstimate response has no Collection")
	}
	if got := coll.ChildText(wbxml.TagGetItemEstimateEstimate); got != strconv.Itoa(n) {
		t.Errorf("Estimate = %q, want %d (pending items)", got, n)
	}
}

// TestGetItemEstimate_UnknownCollectionRejected verifies that estimating an
// unknown collection returns Status 2 (a collection was invalid) per [MS-ASCMD]
// Status (GetItemEstimate).
func TestGetItemEstimate_UnknownCollectionRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	resp := getItemEstimate(h, "no-such-collection", "1")
	if got := resp.ChildText(wbxml.TagGetItemEstimateStatus); got != "2" {
		// The Status may live on the Response or the per-Collection element.
		coll := resp.Child(wbxml.TagGetItemEstimateCollection)
		if coll == nil || coll.ChildText(wbxml.TagGetItemEstimateStatus) != "2" {
			t.Errorf("unknown-collection GetItemEstimate Status = %q, want 2", got)
		}
	}
}

// TestGetItemEstimate_InvalidSyncKeyRejected verifies a non-current SyncKey is
// rejected (Status 3 not-primed or 4 invalid-key — both signal a sync-state
// problem) rather than returning a bogus estimate.
func TestGetItemEstimate_InvalidSyncKeyRejected(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "x", "y")
	h.prime(inbox) // current key is now "1"

	resp := getItemEstimate(h, inbox, "999")
	got := resp.ChildText(wbxml.TagGetItemEstimateStatus)
	if got == "" {
		got = resp.Child(wbxml.TagGetItemEstimateCollection).ChildText(wbxml.TagGetItemEstimateStatus)
	}
	if got != "3" && got != "4" {
		t.Errorf("invalid-key GetItemEstimate Status = %q, want 3 or 4 (sync-state error)", got)
	}
}

// TestGetItemEstimate_ZeroWhenUpToDate verifies the Estimate is 0 once the
// collection has been fully synced (nothing pending).
func TestGetItemEstimate_ZeroWhenUpToDate(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "only", "x")
	key := h.prime(inbox)
	// Sync the pending item so the collection is up to date.
	rc := h.syncCollection(inbox, key)
	upToDateKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	resp := getItemEstimate(h, inbox, upToDateKey)
	coll := resp.Child(wbxml.TagGetItemEstimateCollection)
	if got := coll.ChildText(wbxml.TagGetItemEstimateEstimate); got != "0" {
		t.Errorf("Estimate when up to date = %q, want 0", got)
	}
}
