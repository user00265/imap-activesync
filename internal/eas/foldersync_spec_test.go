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
