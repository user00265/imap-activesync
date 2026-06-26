package eas_test

import (
	"strconv"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for cross-cutting Sync behavior ([MS-ASCMD] 2.2.1.21)
// and its Status enumeration (2.2.3.177.17): windowing, and the error paths for
// stale keys and unknown collections.

// TestSync_UnknownCollectionRejected verifies that syncing a CollectionId that is
// not in the hierarchy is rejected (not Status 1). The spec's recovery codes for
// a collection the client can no longer use are 8 (Object not found) or 12 (the
// folder hierarchy has changed → re-FolderSync).
func TestSync_UnknownCollectionRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	rc := h.syncCollection("does-not-exist", "0")
	switch got := rc.ChildText(wbxml.TagAirSyncStatus); got {
	case "8", "12":
	case "1":
		t.Errorf("Sync of unknown collection returned Status 1 (success); want an error (8 or 12)")
	default:
		t.Errorf("Sync of unknown collection Status = %q, want 8 or 12 ([MS-ASCMD] Status (Sync))", got)
	}
}

// TestSync_WindowSizeAndMoreAvailable verifies the server honors WindowSize and
// signals MoreAvailable when results are truncated ([MS-ASCMD] 2.2.3.205
// WindowSize, 2.2.3.115 MoreAvailable).
func TestSync_WindowSizeAndMoreAvailable(t *testing.T) {
	h, inbox := emailHarness(t)
	const total = 5
	for i := range total {
		seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "msg "+strconv.Itoa(i), "body")
	}
	key := h.prime(inbox)

	const window = 2
	coll := wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, key),
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagAirSyncWindowSize, strconv.Itoa(window)),
	)
	resp := h.post("Sync", wbxml.Node(wbxml.TagAirSyncSync, wbxml.Node(wbxml.TagAirSyncCollections, coll)))
	rc := resp.Child(wbxml.TagAirSyncCollections).Child(wbxml.TagAirSyncCollection)

	adds := rc.Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd)
	if len(adds) != window {
		t.Errorf("WindowSize %d: got %d Adds, want %d", window, len(adds), window)
	}
	if rc.Child(wbxml.TagAirSyncMoreAvailable) == nil {
		t.Errorf("results truncated by WindowSize but MoreAvailable not present ([MS-ASCMD] 2.2.3.115)")
	}
}

// TestSync_NoCollectionsIsProtocolError verifies that a Sync request with no
// Collections is rejected with a top-level Status 4 (Protocol error) per
// [MS-ASCMD] Status (Sync).
func TestSync_NoCollectionsIsProtocolError(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	resp := h.post("Sync", wbxml.Node(wbxml.TagAirSyncSync))
	if got := resp.ChildText(wbxml.TagAirSyncStatus); got != "4" {
		t.Errorf("Sync with no Collections: Status = %q, want 4 (Protocol error)", got)
	}
}

// TestSync_InitialPrimeReturnsNoData verifies the priming contract: a Sync with
// SyncKey 0 returns Status 1 and a new non-zero SyncKey but no item data
// ([MS-ASCMD] 2.2.2.20.2 / Synchronizing).
func TestSync_InitialPrimeReturnsNoData(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "present", "x")

	rc := h.syncCollection(inbox, "0")
	if got := rc.ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Fatalf("prime Status = %q, want 1", got)
	}
	if got := rc.ChildText(wbxml.TagAirSyncSyncKey); got == "0" || got == "" {
		t.Errorf("prime SyncKey = %q, want a new non-zero key", got)
	}
	if cmds := rc.Child(wbxml.TagAirSyncCommands); cmds != nil && len(cmds.Children) > 0 {
		t.Errorf("prime returned %d commands, want 0 (no data on initial sync)", len(cmds.Children))
	}
}
