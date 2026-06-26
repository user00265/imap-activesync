package eas_test

import (
	"testing"

	goimap "github.com/emersion/go-imap/v2"

	"imap-activesync/internal/eas/wbxml"
)

// TestSync_PerItemErrorDoesNotAbortCollection verifies the IMAP mail path now
// reports client-command failures per item (Item scope, [MS-ASCMD] 2.2.3.177.17)
// instead of aborting the whole collection: a valid Change and an unsupported Add
// in the same request must both be handled — the Change applied to the backend,
// the Add reported with its own Status — and the collection stays Status 1.
func TestSync_PerItemErrorDoesNotAbortCollection(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "keep me", "body")

	key := h.prime(inbox)
	rc := h.syncCollection(inbox, key)
	add := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd)
	sid := add.ChildText(wbxml.TagAirSyncServerId)
	k := rc.ChildText(wbxml.TagAirSyncSyncKey)

	uid := func() uint32 {
		for u := range h.imapFlags("INBOX") {
			return u
		}
		t.Fatal("INBOX has no messages")
		return 0
	}()

	// One valid Change (mark read) + one unsupported Add (mail collections don't
	// accept client Adds) in the same Sync.
	goodChange := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		wbxml.Node(wbxml.TagAirSyncApplicationData, wbxml.Text(wbxml.TagEmailRead, "1")))
	badAdd := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "client-add-1"),
		wbxml.Node(wbxml.TagAirSyncApplicationData, wbxml.Text(wbxml.TagEmailSubject, "nope")))

	resp := h.syncCollection(inbox, k, goodChange, badAdd)

	// The collection itself succeeded — one bad item did not poison the batch.
	if st := resp.ChildText(wbxml.TagAirSyncStatus); st != "1" {
		t.Errorf("collection Status = %q, want 1 (a per-item failure must not abort the collection)", st)
	}

	// The unsupported Add was reported per item (not silently dropped), echoing the
	// ClientId with a non-success Status.
	responses := resp.Child(wbxml.TagAirSyncResponses)
	if responses == nil {
		t.Fatal("Sync carried no Responses element for the failed Add")
	}
	var addResp *wbxml.Element
	for _, a := range responses.ChildrenWith(wbxml.TagAirSyncAdd) {
		if a.ChildText(wbxml.TagAirSyncClientId) == "client-add-1" {
			addResp = a
		}
	}
	if addResp == nil {
		t.Fatal("no per-item Add response for the unsupported client Add")
	}
	if st := addResp.ChildText(wbxml.TagAirSyncStatus); st != "6" {
		t.Errorf("unsupported Add Status = %q, want 6 (conversion/can't create)", st)
	}

	// The valid Change in the same batch was still applied to the backend.
	if !flagsContain(h.imapFlags("INBOX")[uid], goimap.FlagSeen) {
		t.Error("the valid Change was not applied — the bad Add aborted the batch (regression)")
	}
}
