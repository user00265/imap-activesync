package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for FolderSync ([MS-ASCMD] 2.2.1.5) and its Status
// enumeration (2.2.3.177.5). Covers the happy path plus the malformed and
// stale-key recovery paths.

func folderSyncRaw(h *harness, syncKey string, withKey bool) *wbxml.Element {
	root := wbxml.Node(wbxml.TagFolderHierarchyFolderSync)
	if withKey {
		root.Append(wbxml.Text(wbxml.TagFolderHierarchySyncKey, syncKey))
	}
	return h.post("FolderSync", root)
}

// TestFolderSync_InitialReturnsHierarchy verifies key 0 returns Status 1 and the
// full set of advertised folders, each with a ServerId and Type.
func TestFolderSync_InitialReturnsHierarchy(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	resp := folderSyncRaw(h, "0", true)
	if got := resp.ChildText(wbxml.TagFolderHierarchyStatus); got != "1" {
		t.Fatalf("FolderSync(0) Status = %q, want 1", got)
	}
	adds := resp.Child(wbxml.TagFolderHierarchyChanges).ChildrenWith(wbxml.TagFolderHierarchyAdd)
	if len(adds) == 0 {
		t.Fatal("FolderSync(0) returned no folders")
	}
	for _, a := range adds {
		if a.ChildText(wbxml.TagFolderHierarchyServerId) == "" {
			t.Error("advertised folder missing ServerId")
		}
		if a.ChildText(wbxml.TagFolderHierarchyType) == "" {
			t.Error("advertised folder missing Type")
		}
	}
}

// TestFolderSync_MatchingKeyReturnsEmptyDelta verifies that re-issuing FolderSync
// with the current key yields Status 1 and no further changes (stable hierarchy).
func TestFolderSync_MatchingKeyReturnsEmptyDelta(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	first := folderSyncRaw(h, "0", true)
	key := first.ChildText(wbxml.TagFolderHierarchySyncKey)

	second := folderSyncRaw(h, key, true)
	if got := second.ChildText(wbxml.TagFolderHierarchyStatus); got != "1" {
		t.Fatalf("FolderSync(delta) Status = %q, want 1", got)
	}
	if changes := second.Child(wbxml.TagFolderHierarchyChanges); changes != nil {
		if n := len(changes.ChildrenWith(wbxml.TagFolderHierarchyAdd)); n != 0 {
			t.Errorf("stable hierarchy delta returned %d Adds, want 0", n)
		}
	}
}

// TestFolderSync_DeltaReflectsNewFolder verifies the delta path with a real
// change: a mailbox created on the backend after the initial sync appears as an
// Add in the next FolderSync, and the SyncKey advances ([MS-ASCMD] 2.2.1.5).
func TestFolderSync_DeltaReflectsNewFolder(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	first := folderSyncRaw(h, "0", true)
	key := first.ChildText(wbxml.TagFolderHierarchySyncKey)

	if err := h.user.Create("Projects", nil); err != nil {
		t.Fatalf("create mailbox: %v", err)
	}

	delta := folderSyncRaw(h, key, true)
	if got := delta.ChildText(wbxml.TagFolderHierarchyStatus); got != "1" {
		t.Fatalf("delta Status = %q, want 1", got)
	}
	var found bool
	for _, a := range delta.Child(wbxml.TagFolderHierarchyChanges).ChildrenWith(wbxml.TagFolderHierarchyAdd) {
		if a.ChildText(wbxml.TagFolderHierarchyDisplayName) == "Projects" {
			found = true
		}
	}
	if !found {
		t.Error("FolderSync delta did not Add the newly created 'Projects' folder")
	}
	if delta.ChildText(wbxml.TagFolderHierarchySyncKey) == key {
		t.Error("SyncKey did not advance after a real hierarchy change")
	}
}

// TestFolderSync_MismatchedKeyRejected verifies a non-current SyncKey returns
// Status 9 (Synchronization key mismatch) per [MS-ASCMD] Status (FolderSync).
func TestFolderSync_MismatchedKeyRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	folderSyncRaw(h, "0", true) // advance to key 1
	resp := folderSyncRaw(h, "31337", true)
	if got := resp.ChildText(wbxml.TagFolderHierarchyStatus); got != "9" {
		t.Errorf("FolderSync(bad key) Status = %q, want 9 (key mismatch)", got)
	}
}

// TestFolderSync_MalformedRejected verifies a FolderSync request missing the
// required SyncKey is rejected with Status 10 (Incorrectly formatted request).
func TestFolderSync_MalformedRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	resp := folderSyncRaw(h, "", false)
	if got := resp.ChildText(wbxml.TagFolderHierarchyStatus); got != "10" {
		t.Errorf("FolderSync(no SyncKey) Status = %q, want 10 (incorrectly formatted)", got)
	}
}

// TestFolderSync_DeletedFolderIDNotReused verifies that deleting a synced folder
// purges its collection state and that a subsequently added folder receives a
// fresh, non-recycled ServerId ([MS-ASCMD] 2.2.3.166.4: server-unique identifier).
func TestFolderSync_DeletedFolderIDNotReused(t *testing.T) {
	h := newHarness(t, harnessOpts{qresync: true, mailboxes: []string{"OldFolder"}})
	first := folderSyncRaw(h, "0", true)
	key := first.ChildText(wbxml.TagFolderHierarchySyncKey)

	var oldID string
	for _, a := range first.Child(wbxml.TagFolderHierarchyChanges).ChildrenWith(wbxml.TagFolderHierarchyAdd) {
		if a.ChildText(wbxml.TagFolderHierarchyDisplayName) == "OldFolder" {
			oldID = a.ChildText(wbxml.TagFolderHierarchyServerId)
		}
	}
	if oldID == "" {
		t.Fatal("OldFolder not advertised in initial FolderSync")
	}

	// Sync OldFolder so it has persisted collection state.
	seedEmail(h, "OldFolder", "a@example.com", "b@example.com", "old msg", "body")
	oldKey := h.prime(oldID)
	h.drainBackfill(oldID, oldKey, 50)

	// Delete OldFolder on the backend and sync the hierarchy delta.
	if err := h.user.Delete("OldFolder"); err != nil {
		t.Fatalf("delete OldFolder: %v", err)
	}
	delDelta := folderSyncRaw(h, key, true)
	if got := delDelta.ChildText(wbxml.TagFolderHierarchyStatus); got != "1" {
		t.Fatalf("delete delta Status = %q, want 1", got)
	}
	key = delDelta.ChildText(wbxml.TagFolderHierarchySyncKey)

	// A Partial Sync after folder deletion must not keep referencing the deleted
	// collection (which would emit Status 12 forever).
	partial := h.post("Sync", wbxml.Node(wbxml.TagAirSyncSync, wbxml.Empty(wbxml.TagAirSyncPartial)))
	if colls := partial.Child(wbxml.TagAirSyncCollections); colls != nil {
		for _, c := range colls.ChildrenWith(wbxml.TagAirSyncCollection) {
			if c.ChildText(wbxml.TagAirSyncCollectionId) == oldID {
				t.Errorf("Partial Sync still included deleted collection %q (status %q)",
					oldID, c.ChildText(wbxml.TagAirSyncStatus))
			}
		}
	}

	// Create NewFolder and verify it gets a distinct ServerId, never recycling oldID.
	if err := h.user.Create("NewFolder", nil); err != nil {
		t.Fatalf("create NewFolder: %v", err)
	}
	addDelta := folderSyncRaw(h, key, true)
	if got := addDelta.ChildText(wbxml.TagFolderHierarchyStatus); got != "1" {
		t.Fatalf("add delta Status = %q, want 1", got)
	}
	var newID string
	for _, a := range addDelta.Child(wbxml.TagFolderHierarchyChanges).ChildrenWith(wbxml.TagFolderHierarchyAdd) {
		if a.ChildText(wbxml.TagFolderHierarchyDisplayName) == "NewFolder" {
			newID = a.ChildText(wbxml.TagFolderHierarchyServerId)
		}
	}
	if newID == "" {
		t.Fatal("NewFolder not advertised in delta FolderSync")
	}
	if newID == oldID {
		t.Errorf("NewFolder recycled deleted folder ServerId %q", oldID)
	}
}

// TestFolderSync_ResetPreservesServerIDs verifies that a FolderSync(SyncKey=0)
// after folders are added/removed preserves the ServerIds of surviving folders
// rather than shifting IDs across mailboxes ([MS-ASCMD] 2.2.1.5 / 2.2.3.166.4).
func TestFolderSync_ResetPreservesServerIDs(t *testing.T) {
	h := newHarness(t, harnessOpts{mailboxes: []string{"Alpha", "Beta"}})
	first := folderSyncRaw(h, "0", true)
	idsBefore := map[string]string{}
	for _, a := range first.Child(wbxml.TagFolderHierarchyChanges).ChildrenWith(wbxml.TagFolderHierarchyAdd) {
		idsBefore[a.ChildText(wbxml.TagFolderHierarchyDisplayName)] = a.ChildText(wbxml.TagFolderHierarchyServerId)
	}
	if idsBefore["INBOX"] == "" || idsBefore["Alpha"] == "" || idsBefore["Beta"] == "" {
		t.Fatalf("missing expected folders in initial FolderSync: %v", idsBefore)
	}

	if err := h.user.Delete("Alpha"); err != nil {
		t.Fatalf("delete Alpha: %v", err)
	}
	if err := h.user.Create("Gamma", nil); err != nil {
		t.Fatalf("create Gamma: %v", err)
	}

	reset := folderSyncRaw(h, "0", true)
	if got := reset.ChildText(wbxml.TagFolderHierarchyStatus); got != "1" {
		t.Fatalf("FolderSync(0) reset Status = %q, want 1", got)
	}
	idsAfter := map[string]string{}
	for _, a := range reset.Child(wbxml.TagFolderHierarchyChanges).ChildrenWith(wbxml.TagFolderHierarchyAdd) {
		idsAfter[a.ChildText(wbxml.TagFolderHierarchyDisplayName)] = a.ChildText(wbxml.TagFolderHierarchyServerId)
	}
	if idsAfter["INBOX"] != idsBefore["INBOX"] {
		t.Errorf("INBOX ServerId shifted on FolderSync(0): %q -> %q", idsBefore["INBOX"], idsAfter["INBOX"])
	}
	if idsAfter["Beta"] != idsBefore["Beta"] {
		t.Errorf("Beta ServerId shifted on FolderSync(0): %q -> %q", idsBefore["Beta"], idsAfter["Beta"])
	}
	if idsAfter["Gamma"] == "" || idsAfter["Gamma"] == idsBefore["Alpha"] {
		t.Errorf("Gamma ServerId = %q, must be non-empty and not recycle deleted Alpha ID %q",
			idsAfter["Gamma"], idsBefore["Alpha"])
	}
}

// TestFolderSync_DeletedFolderSyncRejectedAndJunkKeysRejected verifies that
// explicitly Syncing a deleted CollectionId returns Status 12 (hierarchy out of
// date, [MS-ASCMD] 2.2.3.177.17) and that junk FolderSync SyncKeys return
// Status 9 (key mismatch, [MS-ASCMD] 2.2.3.177.5) cleanly.
func TestFolderSync_DeletedFolderSyncRejectedAndJunkKeysRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{mailboxes: []string{"Temp"}})
	first := folderSyncRaw(h, "0", true)
	key := first.ChildText(wbxml.TagFolderHierarchySyncKey)

	var tempID string
	for _, a := range first.Child(wbxml.TagFolderHierarchyChanges).ChildrenWith(wbxml.TagFolderHierarchyAdd) {
		if a.ChildText(wbxml.TagFolderHierarchyDisplayName) == "Temp" {
			tempID = a.ChildText(wbxml.TagFolderHierarchyServerId)
		}
	}
	if tempID == "" {
		t.Fatal("Temp not advertised")
	}

	if err := h.user.Delete("Temp"); err != nil {
		t.Fatalf("delete Temp: %v", err)
	}
	_ = folderSyncRaw(h, key, true)

	// Explicit Sync targeting the deleted CollectionId must return Status 12.
	rc := h.syncRawCollection(wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, "0"),
		wbxml.Text(wbxml.TagAirSyncCollectionId, tempID)))
	if st := rc.ChildText(wbxml.TagAirSyncStatus); st != "12" {
		t.Errorf("Sync(deleted collection %q) Status = %q, want 12 (hierarchy changed)", tempID, st)
	}

	// Junk SyncKeys must return Status 9, never 500 or 1.
	for _, junk := range []string{"abc", "-1", "../../etc", "999999999999999999999999"} {
		resp := folderSyncRaw(h, junk, true)
		if got := resp.ChildText(wbxml.TagFolderHierarchyStatus); got != "9" {
			t.Errorf("FolderSync(junk key %q) Status = %q, want 9", junk, got)
		}
	}
}
