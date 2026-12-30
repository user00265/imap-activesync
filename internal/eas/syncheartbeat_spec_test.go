package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for long-poll Sync with HeartbeatInterval / Wait
// ([MS-ASCMD] §2.2.3.82 / §2.2.3.163): fast-return on pending changes, bounded
// heartbeat expiry, and rejection of out-of-range or malformed values.

func syncHeartbeatReq(collID, key, heartbeat, wait string) *wbxml.Element {
	coll := wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, key),
		wbxml.Text(wbxml.TagAirSyncCollectionId, collID),
	)
	root := wbxml.Node(wbxml.TagAirSyncSync,
		wbxml.Node(wbxml.TagAirSyncCollections, coll),
	)
	if heartbeat != "" {
		root.Append(wbxml.Text(wbxml.TagAirSyncHeartbeatInterval, heartbeat))
	}
	if wait != "" {
		root.Append(wbxml.Text(wbxml.TagAirSyncWait, wait))
	}
	return root
}

// TestSync_HeartbeatBoundsAndMalformedRejected verifies out-of-bounds
// HeartbeatInterval / Wait returns Status 14 with the clamped bound ([MS-ASCMD]
// §2.2.3.82) and non-positive or non-numeric values return Status 4 (protocol
// error).
func TestSync_HeartbeatBoundsAndMalformedRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{qresync: true, extraYAML: pingFastConfig})
	inbox := h.folderOfType("2")
	key := h.prime(inbox)

	// Above max_heartbeat (30s) -> Status 14 with HeartbeatInterval=30.
	over := h.post("Sync", syncHeartbeatReq(inbox, key, "9999", ""))
	if st := over.ChildText(wbxml.TagAirSyncStatus); st != "14" {
		t.Errorf("HeartbeatInterval above max Status = %q, want 14", st)
	}
	if bound := over.ChildText(wbxml.TagAirSyncHeartbeatInterval); bound != "30" {
		t.Errorf("HeartbeatInterval clamped bound = %q, want 30", bound)
	}

	// Wait above max (1 min = 60s > 30s) -> Status 14 with HeartbeatInterval=30.
	overWait := h.post("Sync", syncHeartbeatReq(inbox, key, "", "1"))
	if st := overWait.ChildText(wbxml.TagAirSyncStatus); st != "14" {
		t.Errorf("Wait above max Status = %q, want 14", st)
	}

	// Non-positive or garbage values -> Status 4 (protocol error).
	for _, bad := range []string{"0", "-5", "abc"} {
		r1 := h.post("Sync", syncHeartbeatReq(inbox, key, bad, ""))
		if st := r1.ChildText(wbxml.TagAirSyncStatus); st != "4" {
			t.Errorf("HeartbeatInterval=%q Status = %q, want 4", bad, st)
		}
		r2 := h.post("Sync", syncHeartbeatReq(inbox, key, "", bad))
		if st := r2.ChildText(wbxml.TagAirSyncStatus); st != "4" {
			t.Errorf("Wait=%q Status = %q, want 4", bad, st)
		}
	}
}

// TestSync_HeartbeatImmediateAndExpiry verifies that long-poll Sync returns
// immediately when changes are already pending, and returns a clean empty
// Status 1 response when the heartbeat expires with no changes.
func TestSync_HeartbeatImmediateAndExpiry(t *testing.T) {
	h := newHarness(t, harnessOpts{qresync: true, extraYAML: pingFastConfig})
	inbox := h.folderOfType("2")
	warmUpMonitor(t, h, inbox)

	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "pending", "body")
	key := h.prime(inbox)

	// Phase 1 fast-pass: pending message returns immediately without waiting.
	fast := h.post("Sync", syncHeartbeatReq(inbox, key, "10", ""))
	rc := fast.Child(wbxml.TagAirSyncCollections).Child(wbxml.TagAirSyncCollection)
	if st := rc.ChildText(wbxml.TagAirSyncStatus); st != "1" {
		t.Fatalf("fast-pass Status = %q, want 1", st)
	}
	if adds := cmdServerIDs(rc, wbxml.TagAirSyncAdd); len(adds) != 1 {
		t.Fatalf("fast-pass adds = %v, want 1", adds)
	}
	key = rc.ChildText(wbxml.TagAirSyncSyncKey)

	// Heartbeat expiry (1s) with no changes: returns Status 1 and same SyncKey.
	exp := h.post("Sync", syncHeartbeatReq(inbox, key, "1", ""))
	expRC := exp.Child(wbxml.TagAirSyncCollections).Child(wbxml.TagAirSyncCollection)
	if st := expRC.ChildText(wbxml.TagAirSyncStatus); st != "1" {
		t.Fatalf("expired long-poll Status = %q, want 1", st)
	}
	if gotKey := expRC.ChildText(wbxml.TagAirSyncSyncKey); gotKey != key {
		t.Errorf("expired long-poll key = %q, want unchanged %q", gotKey, key)
	}
	if cmds := expRC.Child(wbxml.TagAirSyncCommands); cmds != nil && len(cmds.Children) > 0 {
		t.Errorf("expired long-poll returned %d commands, want 0", len(cmds.Children))
	}
}
