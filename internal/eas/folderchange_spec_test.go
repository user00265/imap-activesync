package eas_test

import (
	"crypto/tls"
	"testing"

	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/eas/wbxml"
)

// Conformance for FolderCreate / FolderUpdate / FolderDelete ([MS-ASCMD] 2.2.1.3
// / 2.2.1.6 / 2.2.1.4). Each asserts the in-band Status AND the real backend
// effect (the IMAP mailbox was created / renamed / deleted), never a stub.

// folderSyncKey performs an initial FolderSync (key 0) and returns the response's
// SyncKey (the daemon's current hierarchy key).
func (h *harness) folderSyncKey() string {
	h.t.Helper()
	resp := h.post("FolderSync", wbxml.Node(wbxml.TagFolderHierarchyFolderSync,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, "0")))
	return resp.ChildText(wbxml.TagFolderHierarchySyncKey)
}

// imapMailboxExists reports whether a mailbox is present on the backend (via a
// fresh LIST), confirming a folder mutation actually reached IMAP.
func (h *harness) imapMailboxExists(name string) bool {
	h.t.Helper()
	c, err := imapclient.DialTLS(h.imapAddr, &imapclient.Options{
		TLSConfig: &tls.Config{InsecureSkipVerify: true}, // #nosec G402 -- test self-signed cert
	})
	if err != nil {
		h.t.Fatalf("imap dial: %v", err)
	}
	defer func() { _ = c.Logout().Wait() }()
	if err := c.Login(testUser, testPass).Wait(); err != nil {
		h.t.Fatalf("imap login: %v", err)
	}
	data, err := c.List("", "*", nil).Collect()
	if err != nil {
		h.t.Fatalf("imap list: %v", err)
	}
	for _, d := range data {
		if d.Mailbox == name {
			return true
		}
	}
	return false
}

func folderCreate(h *harness, key, parentID, name string) *wbxml.Element {
	return h.post("FolderCreate", wbxml.Node(wbxml.TagFolderHierarchyFolderCreate,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, key),
		wbxml.Text(wbxml.TagFolderHierarchyParentId, parentID),
		wbxml.Text(wbxml.TagFolderHierarchyDisplayName, name),
		wbxml.Text(wbxml.TagFolderHierarchyType, "12")))
}

// TestFolderCreate_CreatesBackendMailbox: a FolderCreate makes the IMAP mailbox,
// returns Status 1 with a bumped SyncKey and the new ServerId ([MS-ASCMD] 2.2.1.3).
func TestFolderCreate_CreatesBackendMailbox(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	key := h.folderSyncKey()

	resp := h.post("FolderCreate", wbxml.Node(wbxml.TagFolderHierarchyFolderCreate,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, key),
		wbxml.Text(wbxml.TagFolderHierarchyParentId, "0"),
		wbxml.Text(wbxml.TagFolderHierarchyDisplayName, "Projects"),
		wbxml.Text(wbxml.TagFolderHierarchyType, "12")))

	if st := resp.ChildText(wbxml.TagFolderHierarchyStatus); st != "1" {
		t.Fatalf("FolderCreate Status = %q, want 1", st)
	}
	if resp.ChildText(wbxml.TagFolderHierarchySyncKey) == key {
		t.Error("FolderCreate did not bump the SyncKey")
	}
	if resp.ChildText(wbxml.TagFolderHierarchyServerId) == "" {
		t.Error("FolderCreate returned no ServerId for the new folder")
	}
	if !h.imapMailboxExists("Projects") {
		t.Error("FolderCreate did not create the mailbox on the IMAP backend")
	}
}

// TestFolderCreate_StaleSyncKeyRejected: a FolderCreate with a non-current SyncKey
// is rejected with Status 9 and creates nothing ([MS-ASCMD] 2.2.3.177.3).
func TestFolderCreate_StaleSyncKeyRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	_ = h.folderSyncKey()

	resp := folderCreate(h, "999", "0", "ShouldNotExist")
	if st := resp.ChildText(wbxml.TagFolderHierarchyStatus); st != "9" {
		t.Errorf("stale-key FolderCreate Status = %q, want 9", st)
	}
	if h.imapMailboxExists("ShouldNotExist") {
		t.Error("a stale-key FolderCreate still created the mailbox")
	}
}

// TestFolderDelete_RemovesUserMailbox: deleting a user-created folder returns
// Status 1 and removes the backend mailbox ([MS-ASCMD] 2.2.1.4).
func TestFolderDelete_RemovesUserMailbox(t *testing.T) {
	h := newHarness(t, harnessOpts{mailboxes: []string{"Scratch"}})
	key := h.folderSyncKey()
	scratch := h.folderOfType("12") // the user-created "Scratch" mailbox

	resp := h.post("FolderDelete", wbxml.Node(wbxml.TagFolderHierarchyFolderDelete,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, key),
		wbxml.Text(wbxml.TagFolderHierarchyServerId, scratch)))

	if st := resp.ChildText(wbxml.TagFolderHierarchyStatus); st != "1" {
		t.Fatalf("FolderDelete Status = %q, want 1", st)
	}
	if h.imapMailboxExists("Scratch") {
		t.Error("FolderDelete did not remove the mailbox on the IMAP backend")
	}
}

// TestFolderDelete_SystemFolderProtected: deleting a special folder (the Inbox)
// is refused with Status 3, and the mailbox survives ([MS-ASCMD] 2.2.3.177.4).
func TestFolderDelete_SystemFolderProtected(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	key := h.folderSyncKey()
	inbox := h.folderOfType("2")

	resp := h.post("FolderDelete", wbxml.Node(wbxml.TagFolderHierarchyFolderDelete,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, key),
		wbxml.Text(wbxml.TagFolderHierarchyServerId, inbox)))

	if st := resp.ChildText(wbxml.TagFolderHierarchyStatus); st != "3" {
		t.Errorf("FolderDelete of the Inbox Status = %q, want 3 (special folder)", st)
	}
	if !h.imapMailboxExists("INBOX") {
		t.Error("FolderDelete removed the protected INBOX")
	}
}

// TestFolderUpdate_RenamesUserMailbox: renaming a user folder returns Status 1 and
// renames the backend mailbox ([MS-ASCMD] 2.2.1.6).
func TestFolderUpdate_RenamesUserMailbox(t *testing.T) {
	h := newHarness(t, harnessOpts{mailboxes: []string{"OldName"}})
	key := h.folderSyncKey()
	old := h.folderOfType("12")

	resp := h.post("FolderUpdate", wbxml.Node(wbxml.TagFolderHierarchyFolderUpdate,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, key),
		wbxml.Text(wbxml.TagFolderHierarchyServerId, old),
		wbxml.Text(wbxml.TagFolderHierarchyParentId, "0"),
		wbxml.Text(wbxml.TagFolderHierarchyDisplayName, "NewName")))

	if st := resp.ChildText(wbxml.TagFolderHierarchyStatus); st != "1" {
		t.Fatalf("FolderUpdate Status = %q, want 1", st)
	}
	if h.imapMailboxExists("OldName") || !h.imapMailboxExists("NewName") {
		t.Error("FolderUpdate did not rename the mailbox on the IMAP backend")
	}
}

// TestFolderUpdate_PreservesServerIDAcrossSync verifies that renaming a folder
// via FolderUpdate keeps its existing ServerId so subsequent Sync calls on that
// ServerId continue without Status 12 or re-priming ([MS-ASCMD] 2.2.1.6 /
// 2.2.3.166.5).
func TestFolderUpdate_PreservesServerIDAcrossSync(t *testing.T) {
	h := newHarness(t, harnessOpts{qresync: true, mailboxes: []string{"OldName"}})
	key := h.folderSyncKey()
	collID := h.folderOfType("12")

	seedEmail(h, "OldName", "a@example.com", "b@example.com", "first", "body1")
	syncKey, adds := h.drainBackfill(collID, h.prime(collID), 50)
	if len(adds) != 1 {
		t.Fatalf("initial backfill returned %d adds, want 1", len(adds))
	}

	resp := h.post("FolderUpdate", wbxml.Node(wbxml.TagFolderHierarchyFolderUpdate,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, key),
		wbxml.Text(wbxml.TagFolderHierarchyServerId, collID),
		wbxml.Text(wbxml.TagFolderHierarchyParentId, "0"),
		wbxml.Text(wbxml.TagFolderHierarchyDisplayName, "NewName")))
	if st := resp.ChildText(wbxml.TagFolderHierarchyStatus); st != "1" {
		t.Fatalf("FolderUpdate Status = %q, want 1", st)
	}

	// New mail in the renamed mailbox must sync under the original ServerId and SyncKey.
	seedEmail(h, "NewName", "c@example.com", "b@example.com", "second", "body2")
	rc := h.syncWindow(collID, syncKey, 50)
	if got := rc.ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Fatalf("post-rename Sync Status = %q, want 1", got)
	}
	newAdds := cmdServerIDs(rc, wbxml.TagAirSyncAdd)
	if len(newAdds) != 1 {
		t.Fatalf("post-rename Sync adds = %v, want 1 new message", newAdds)
	}
}

// TestFolderUpdate_ReparentsChildAndRejectsJunk verifies that reparenting a
// child folder via FolderUpdate preserves its ServerId across subsequent Syncs,
// and that invalid FolderUpdate inputs are rejected with their spec Status codes
// ([MS-ASCMD] 2.2.3.177.6: 2=special, 4=not found, 5=parent not found,
// 9=sync key mismatch, 10=format).
func TestFolderUpdate_ReparentsChildAndRejectsJunk(t *testing.T) {
	h := newHarness(t, harnessOpts{qresync: true, mailboxes: []string{"ParentA", "ParentB", "ParentA/Child"}})
	first := h.post("FolderSync", wbxml.Node(wbxml.TagFolderHierarchyFolderSync,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, "0")))
	key := first.ChildText(wbxml.TagFolderHierarchySyncKey)

	var parentAID, parentBID, childID, inboxID string
	for _, a := range first.Child(wbxml.TagFolderHierarchyChanges).ChildrenWith(wbxml.TagFolderHierarchyAdd) {
		switch a.ChildText(wbxml.TagFolderHierarchyDisplayName) {
		case "ParentA":
			parentAID = a.ChildText(wbxml.TagFolderHierarchyServerId)
		case "ParentB":
			parentBID = a.ChildText(wbxml.TagFolderHierarchyServerId)
		case "Child":
			childID = a.ChildText(wbxml.TagFolderHierarchyServerId)
		case "INBOX":
			inboxID = a.ChildText(wbxml.TagFolderHierarchyServerId)
		}
	}
	if parentAID == "" || parentBID == "" || childID == "" || inboxID == "" {
		t.Fatalf("missing expected folders: parentA=%q parentB=%q child=%q inbox=%q", parentAID, parentBID, childID, inboxID)
	}

	// Sync Child before reparenting it under ParentB.
	seedEmail(h, "ParentA/Child", "a@example.com", "b@example.com", "before", "body")
	childKey, _ := h.drainBackfill(childID, h.prime(childID), 50)

	// Move Child from ParentA to ParentB via FolderUpdate.
	upd := h.post("FolderUpdate", wbxml.Node(wbxml.TagFolderHierarchyFolderUpdate,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, key),
		wbxml.Text(wbxml.TagFolderHierarchyServerId, childID),
		wbxml.Text(wbxml.TagFolderHierarchyParentId, parentBID),
		wbxml.Text(wbxml.TagFolderHierarchyDisplayName, "Child")))
	if st := upd.ChildText(wbxml.TagFolderHierarchyStatus); st != "1" {
		t.Fatalf("FolderUpdate(reparent Child) Status = %q, want 1", st)
	}
	key = upd.ChildText(wbxml.TagFolderHierarchySyncKey)

	// Child keeps its ServerId and continues syncing under ParentB/Child.
	seedEmail(h, "ParentB/Child", "c@example.com", "b@example.com", "after", "body")
	rc := h.syncWindow(childID, childKey, 50)
	if st := rc.ChildText(wbxml.TagAirSyncStatus); st != "1" {
		t.Fatalf("child post-reparent Sync Status = %q, want 1", st)
	}
	if adds := cmdServerIDs(rc, wbxml.TagAirSyncAdd); len(adds) != 1 {
		t.Errorf("child post-reparent Sync adds = %v, want 1", adds)
	}

	// Reject paths: junk/invalid requests must fail with spec status codes.
	rejects := []struct {
		name       string
		syncKey    string
		serverID   string
		parentID   string
		display    string
		wantStatus string
	}{
		{"missing_display", key, parentAID, "0", "", "10"},
		{"stale_key", "bogus-key", parentAID, "0", "X", "9"},
		{"unknown_folder", key, "99999", "0", "X", "4"},
		{"system_folder", key, inboxID, "0", "MyInbox", "2"},
		{"unknown_parent", key, parentAID, "99999", "X", "5"},
	}
	for _, tc := range rejects {
		t.Run(tc.name, func(t *testing.T) {
			r := h.post("FolderUpdate", wbxml.Node(wbxml.TagFolderHierarchyFolderUpdate,
				wbxml.Text(wbxml.TagFolderHierarchySyncKey, tc.syncKey),
				wbxml.Text(wbxml.TagFolderHierarchyServerId, tc.serverID),
				wbxml.Text(wbxml.TagFolderHierarchyParentId, tc.parentID),
				wbxml.Text(wbxml.TagFolderHierarchyDisplayName, tc.display)))
			if got := r.ChildText(wbxml.TagFolderHierarchyStatus); got != tc.wantStatus {
				t.Errorf("FolderUpdate(%s) Status = %q, want %s", tc.name, got, tc.wantStatus)
			}
		})
	}
}
