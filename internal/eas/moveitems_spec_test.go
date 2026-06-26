package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for MoveItems edge cases ([MS-ASCMD] 2.2.1.12 and its
// Status enumeration: 3 Success, 4 Source and destination are the same).

func seedAndGetServerID(t *testing.T, h *harness, inbox, subject string) string {
	t.Helper()
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", subject, "body")
	key := h.prime(inbox)
	rc := h.syncCollection(inbox, key)
	return rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
}

func moveItems(h *harness, srcMsg, srcFld, dstFld string) *wbxml.Element {
	move := wbxml.Node(wbxml.TagMoveMoveItems,
		wbxml.Node(wbxml.TagMoveMove,
			wbxml.Text(wbxml.TagMoveSrcMsgId, srcMsg),
			wbxml.Text(wbxml.TagMoveSrcFldId, srcFld),
			wbxml.Text(wbxml.TagMoveDstFldId, dstFld)))
	return h.post("MoveItems", move).Child(wbxml.TagMoveResponse)
}

// TestMoveItems_SameSourceAndDestinationRejected verifies that moving an item to
// the folder it already lives in returns Status 4 (Source and destination are the
// same) per [MS-ASCMD] Status (MoveItems).
func TestMoveItems_SameSourceAndDestinationRejected(t *testing.T) {
	h, inbox := emailHarness(t)
	sid := seedAndGetServerID(t, h, inbox, "Stay put")

	r := moveItems(h, sid, inbox, inbox)
	if got := r.ChildText(wbxml.TagMoveStatus); got != "4" {
		t.Errorf("same src/dst MoveItems Status = %q, want 4 (source and destination the same)", got)
	}
}

// TestMoveItems_InvalidSourceRejected verifies a move from a folder not in the
// hierarchy returns Status 1 (invalid source) ([MS-ASCMD] Status (MoveItems)).
func TestMoveItems_InvalidSourceRejected(t *testing.T) {
	h, inbox := emailHarness(t)
	r := moveItems(h, "no-such-coll:1", "no-such-coll", inbox)
	if got := r.ChildText(wbxml.TagMoveStatus); got != "1" {
		t.Errorf("invalid-source MoveItems Status = %q, want 1", got)
	}
}

// TestMoveItems_InvalidDestinationRejected verifies a move to a folder not in the
// hierarchy returns Status 2 (invalid destination) ([MS-ASCMD] Status (MoveItems)).
func TestMoveItems_InvalidDestinationRejected(t *testing.T) {
	h, inbox := emailHarness(t)
	sid := seedAndGetServerID(t, h, inbox, "Movable")
	r := moveItems(h, sid, inbox, "no-such-destination")
	if got := r.ChildText(wbxml.TagMoveStatus); got != "2" {
		t.Errorf("invalid-destination MoveItems Status = %q, want 2", got)
	}
}

// TestMoveItems_SuccessReportsNewServerID verifies a successful move returns
// Status 3 and a DstMsgId for the relocated item ([MS-ASCMD] 2.2.1.12).
func TestMoveItems_SuccessReportsNewServerID(t *testing.T) {
	h, inbox := emailHarness(t)
	archive := h.folderOfType("12")
	sid := seedAndGetServerID(t, h, inbox, "Relocate")
	h.prime(archive)

	r := moveItems(h, sid, inbox, archive)
	if got := r.ChildText(wbxml.TagMoveStatus); got != "3" {
		t.Fatalf("move Status = %q, want 3 (Success)", got)
	}
	if r.ChildText(wbxml.TagMoveDstMsgId) == "" {
		t.Error("successful move returned no DstMsgId ([MS-ASCMD] 2.2.3.58)")
	}
}
