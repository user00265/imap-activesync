package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Conformance for the status-code mappings corrected after the spec audit: each
// asserts the cited [MS-ASCMD] value for a condition that was previously reported
// with the wrong code. Failures are driven by faulting the real backend (deleting
// the target IMAP mailbox after it is recorded in the hierarchy), never by
// stubbing the daemon.

// TestMoveItems_BackendFailureIsTransientRetry: a backend MOVE failure is a
// transient server condition → Status 7 ("retry"), not Status 5 (which means the
// request was structurally wrong) ([MS-ASCMD] 2.2.3.177.10).
func TestMoveItems_BackendFailureIsTransientRetry(t *testing.T) {
	h, inbox := emailHarness(t)
	archive := h.folderOfType("12") // the "Archive" mailbox, recorded in the hierarchy
	h.prime(archive)
	sid := seedAndGetServerID(t, h, inbox, "Relocate me")

	// Remove the destination mailbox on the backend AFTER it was recorded: the
	// daemon still resolves the collection from its hierarchy, but the IMAP MOVE
	// has no target and fails.
	if err := h.user.Delete("Archive"); err != nil {
		t.Fatalf("delete Archive mailbox: %v", err)
	}

	r := moveItems(h, sid, inbox, archive)
	if got := r.ChildText(wbxml.TagMoveStatus); got != "7" {
		t.Errorf("backend-failed MoveItems Status = %q, want 7 (transient, retry)", got)
	}
}

// TestMoveItems_MultipleDstFldIdRejected: more than one DstFldId in a single Move
// is the documented cause of Status 5 ([MS-ASCMD] 2.2.3.177.10).
func TestMoveItems_MultipleDstFldIdRejected(t *testing.T) {
	h, inbox := emailHarness(t)
	archive := h.folderOfType("12")
	sid := seedAndGetServerID(t, h, inbox, "Ambiguous")

	move := wbxml.Node(wbxml.TagMoveMoveItems,
		wbxml.Node(wbxml.TagMoveMove,
			wbxml.Text(wbxml.TagMoveSrcMsgId, sid),
			wbxml.Text(wbxml.TagMoveSrcFldId, inbox),
			wbxml.Text(wbxml.TagMoveDstFldId, archive),
			wbxml.Text(wbxml.TagMoveDstFldId, inbox))) // two destinations
	r := h.post("MoveItems", move).Child(wbxml.TagMoveResponse)
	if got := r.ChildText(wbxml.TagMoveStatus); got != "5" {
		t.Errorf("multi-DstFldId MoveItems Status = %q, want 5", got)
	}
}

// TestGetItemEstimate_BackendFailureIsRetrySync: a transient backend fetch failure
// must NOT be reported as Status 2 (invalid collection → pointless FolderSync);
// Status 4 directs the client to retry via Sync ([MS-ASCMD] 2.2.3.177.7).
func TestGetItemEstimate_BackendFailureIsRetrySync(t *testing.T) {
	h, inbox := emailHarness(t)
	key := h.prime(inbox)

	if err := h.user.Delete("INBOX"); err != nil {
		t.Fatalf("delete INBOX mailbox: %v", err)
	}

	resp := getItemEstimate(h, inbox, key)
	got := resp.ChildText(wbxml.TagGetItemEstimateStatus)
	if got == "" {
		got = resp.Child(wbxml.TagGetItemEstimateCollection).ChildText(wbxml.TagGetItemEstimateStatus)
	}
	if got != "4" {
		t.Errorf("backend-failed GetItemEstimate Status = %q, want 4 (retry via Sync), not 2 (invalid collection)", got)
	}
}

// TestSearch_UnknownCollectionIsNotFound: a query naming a collection absent from
// the hierarchy is a Store-scoped Status 6 (not found), not Status 3 (server
// error) ([MS-ASCMD] 2.2.3.177.13).
func TestSearch_UnknownCollectionIsNotFound(t *testing.T) {
	h, _ := emailHarness(t)
	q := wbxml.Node(wbxml.TagSearchAnd,
		wbxml.Text(wbxml.TagAirSyncCollectionId, "no-such-collection"),
		wbxml.Text(wbxml.TagSearchFreeText, "anything"))
	resp := searchStoreOpts(h, q, nil)
	st := searchResultStore(t, resp)
	if got := st.ChildText(wbxml.TagSearchStatus); got != "6" {
		t.Errorf("unknown-collection Search Store Status = %q, want 6 (not found)", got)
	}
}

// TestSearch_RangePastEndIsWarning: a Range whose start is past the last result is
// the spec's end-of-range warning → Store Status 12, not an empty Status 1
// success ([MS-ASCMD] 2.2.3.177.13).
func TestSearch_RangePastEndIsWarning(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "alpha", "needle one")
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "beta", "needle two")

	q := wbxml.Node(wbxml.TagSearchAnd,
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagSearchFreeText, "needle"))
	// Two matches exist (indices 0-1); asking for 5-10 is entirely past the end.
	opts := wbxml.Node(wbxml.TagSearchOptions, wbxml.Text(wbxml.TagSearchRange, "5-10"))
	resp := searchStoreOpts(h, q, opts)
	st := searchResultStore(t, resp)
	if got := st.ChildText(wbxml.TagSearchStatus); got != "12" {
		t.Errorf("range-past-end Search Store Status = %q, want 12 (end-of-range warning)", got)
	}
}
