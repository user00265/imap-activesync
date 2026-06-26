package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// syncRawCollection issues a Sync with a fully custom <Collection> and returns the
// response <Collection>.
func (h *harness) syncRawCollection(coll *wbxml.Element) *wbxml.Element {
	h.t.Helper()
	resp := h.post("Sync", wbxml.Node(wbxml.TagAirSyncSync,
		wbxml.Node(wbxml.TagAirSyncCollections, coll)))
	return resp.Child(wbxml.TagAirSyncCollections).Child(wbxml.TagAirSyncCollection)
}

// TestSync_GetChangesZeroSuppressesServerChanges verifies [MS-ASCMD] 2.2.3.84: a
// Sync with GetChanges=0 must NOT return server-side Add/Change/Delete commands,
// even when the mailbox has new messages.
func TestSync_GetChangesZeroSuppressesServerChanges(t *testing.T) {
	h, inbox := emailHarness(t)
	key := h.prime(inbox)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "New mail", "body")

	coll := wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, key),
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagAirSyncGetChanges, "0"))
	rc := h.syncRawCollection(coll)

	if cmds := rc.Child(wbxml.TagAirSyncCommands); cmds != nil && len(cmds.Children) > 0 {
		t.Errorf("GetChanges=0 returned %d server Commands, want none", len(cmds.Children))
	}
}

// TestSync_GetChangesAtKeyZeroIsStatus4 verifies that GetChanges=1 with SyncKey 0
// is a protocol error → Status 4 ([MS-ASCMD] 2.2.3.84).
func TestSync_GetChangesAtKeyZeroIsStatus4(t *testing.T) {
	h, inbox := emailHarness(t)

	coll := wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, "0"),
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagAirSyncGetChanges, "1"))
	rc := h.syncRawCollection(coll)

	if got := rc.ChildText(wbxml.TagAirSyncStatus); got != "4" {
		t.Errorf("GetChanges=1 at SyncKey 0 Status = %q, want 4 (protocol error)", got)
	}
}
