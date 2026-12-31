package eas_test

import (
	"bytes"
	"crypto/tls"
	"strconv"
	"testing"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/eas/wbxml"
)

// These tests validate the MODSEQ-cursor mail sync against RFC 7162 (CONDSTORE/
// QRESYNC) and [MS-ASCMD] Sync semantics. The in-memory IMAP server advertises
// and implements CONDSTORE+QRESYNC (HIGHESTMODSEQ, CHANGEDSINCE, VANISHED), so
// the daemon runs the production sync path — not the legacy diff fallback.

func qresyncHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t, harnessOpts{qresync: true})
	return h, h.folderOfType("2") // [MS-ASCMD] 2.2.3.186.2: Inbox is Type 2
}

// syncWindow issues a Sync for one collection with a WindowSize and returns the
// response Collection.
func (h *harness) syncWindow(collID, key string, window int) *wbxml.Element {
	h.t.Helper()
	return h.syncRawCollection(wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, key),
		wbxml.Text(wbxml.TagAirSyncCollectionId, collID),
		wbxml.Text(wbxml.TagAirSyncWindowSize, strconv.Itoa(window))))
}

// syncFilter is syncWindow plus an AirSync FilterType in the Options element.
func (h *harness) syncFilter(collID, key string, window, filterType int) *wbxml.Element {
	h.t.Helper()
	return h.syncRawCollection(wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, key),
		wbxml.Text(wbxml.TagAirSyncCollectionId, collID),
		wbxml.Text(wbxml.TagAirSyncWindowSize, strconv.Itoa(window)),
		wbxml.Node(wbxml.TagAirSyncOptions,
			wbxml.Text(wbxml.TagAirSyncFilterType, strconv.Itoa(filterType)))))
}

func cmdServerIDs(rc *wbxml.Element, tag wbxml.Tag) []string {
	cmds := rc.Child(wbxml.TagAirSyncCommands)
	if cmds == nil {
		return nil
	}
	var ids []string
	for _, c := range cmds.ChildrenWith(tag) {
		ids = append(ids, c.ChildText(wbxml.TagAirSyncServerId))
	}
	return ids
}

func changeReadValue(rc *wbxml.Element, serverID string) (string, bool) {
	cmds := rc.Child(wbxml.TagAirSyncCommands)
	if cmds == nil {
		return "", false
	}
	for _, c := range cmds.ChildrenWith(wbxml.TagAirSyncChange) {
		if c.ChildText(wbxml.TagAirSyncServerId) == serverID {
			ad := c.Child(wbxml.TagAirSyncApplicationData)
			if ad == nil {
				return "", false
			}
			return ad.ChildText(wbxml.TagEmailRead), true
		}
	}
	return "", false
}

// drainBackfill pages a collection from key to completion (no MoreAvailable),
// returning the final SyncKey and every Add ServerId seen across all pages.
func (h *harness) drainBackfill(collID, key string, window int) (string, []string) {
	h.t.Helper()
	var all []string
	for range 100 {
		rc := h.syncWindow(collID, key, window)
		if got := rc.ChildText(wbxml.TagAirSyncStatus); got != "1" {
			h.t.Fatalf("backfill page Status = %q, want 1", got)
		}
		all = append(all, cmdServerIDs(rc, wbxml.TagAirSyncAdd)...)
		key = rc.ChildText(wbxml.TagAirSyncSyncKey)
		if rc.Child(wbxml.TagAirSyncMoreAvailable) == nil {
			return key, all
		}
	}
	h.t.Fatal("backfill did not complete within 100 pages")
	return key, all
}

// imapClient opens a fresh authenticated IMAP connection to the backend.
func (h *harness) imapClient() *imapclient.Client {
	h.t.Helper()
	c, err := imapclient.DialTLS(h.imapAddr, &imapclient.Options{
		TLSConfig: &tls.Config{InsecureSkipVerify: true}, // #nosec G402 -- test self-signed cert
	})
	if err != nil {
		h.t.Fatalf("imap dial: %v", err)
	}
	if err := c.Login(testUser, testPass).Wait(); err != nil {
		h.t.Fatalf("imap login: %v", err)
	}
	return c
}

// imapStoreSeen marks a message \Seen on the backend (a server-side flag change).
func (h *harness) imapStoreSeen(mailbox string, uid uint32) {
	h.t.Helper()
	c := h.imapClient()
	defer func() { _ = c.Logout().Wait() }()
	if _, err := c.Select(mailbox, nil).Wait(); err != nil {
		h.t.Fatalf("select %q: %v", mailbox, err)
	}
	if _, err := c.Store(goimap.UIDSetNum(goimap.UID(uid)),
		&goimap.StoreFlags{Op: goimap.StoreFlagsAdd, Flags: []goimap.Flag{goimap.FlagSeen}}, nil).Collect(); err != nil {
		h.t.Fatalf("store \\Seen uid %d: %v", uid, err)
	}
}

// imapExpunge permanently removes a message from INBOX on the backend (a
// server-side delete).
func (h *harness) imapExpunge(uid uint32) {
	h.t.Helper()
	c := h.imapClient()
	defer func() { _ = c.Logout().Wait() }()
	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		h.t.Fatalf("select INBOX: %v", err)
	}
	if _, err := c.Store(goimap.UIDSetNum(goimap.UID(uid)),
		&goimap.StoreFlags{Op: goimap.StoreFlagsAdd, Flags: []goimap.Flag{goimap.FlagDeleted}}, nil).Collect(); err != nil {
		h.t.Fatalf("store \\Deleted uid %d: %v", uid, err)
	}
	if _, err := c.Expunge().Collect(); err != nil {
		h.t.Fatalf("expunge: %v", err)
	}
}

// imapAppendAt appends a message to INBOX with a specific INTERNALDATE (for
// FilterType tests, which select on received date).
func (h *harness) imapAppendAt(raw string, t time.Time) {
	h.t.Helper()
	if _, err := h.user.Append("INBOX", bytes.NewReader([]byte(raw)), &goimap.AppendOptions{Time: t}); err != nil {
		h.t.Fatalf("imap append: %v", err)
	}
}

// TestSync_QResync_BackfillPagesNewestFirst verifies the initial backfill pages
// the mailbox in WindowSize chunks newest-first with MoreAvailable, and that
// every message is delivered exactly once across the pages ([MS-ASCMD] 2.2.3.115
// MoreAvailable; RFC 7162 cursor model).
func TestSync_QResync_BackfillPagesNewestFirst(t *testing.T) {
	h, inbox := qresyncHarness(t)
	for i := range 5 {
		seedEmail(h, "INBOX", "a@example.com", "b@example.com", "m"+strconv.Itoa(i), "body")
	}
	key := h.prime(inbox)

	first := h.syncWindow(inbox, key, 2)
	if got := first.ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Fatalf("first page Status = %q, want 1", got)
	}
	if first.Child(wbxml.TagAirSyncMoreAvailable) == nil {
		t.Fatal("first page must carry MoreAvailable (5 msgs, window 2)")
	}
	firstAdds := cmdServerIDs(first, wbxml.TagAirSyncAdd)
	if len(firstAdds) != 2 {
		t.Fatalf("first page returned %d adds, want 2", len(firstAdds))
	}
	// Newest-first: the first page must carry the two highest UIDs (5,4).
	if firstAdds[0] != inbox+":5" || firstAdds[1] != inbox+":4" {
		t.Errorf("first page adds = %v, want newest-first [%s:5 %s:4]", firstAdds, inbox, inbox)
	}

	key, rest := h.drainBackfill(inbox, first.ChildText(wbxml.TagAirSyncSyncKey), 2)
	all := make([]string, 0, len(firstAdds)+len(rest))
	all = append(all, firstAdds...)
	all = append(all, rest...)
	if len(all) != 5 {
		t.Fatalf("backfill delivered %d adds total, want 5 (%v)", len(all), all)
	}
	seen := map[string]bool{}
	for _, id := range all {
		if seen[id] {
			t.Errorf("duplicate add %q across backfill pages", id)
		}
		seen[id] = true
	}
	for u := 1; u <= 5; u++ {
		if !seen[inbox+":"+strconv.Itoa(u)] {
			t.Errorf("backfill missing %s:%d", inbox, u)
		}
	}

	// Backfill complete: a further Sync reports nothing and keeps the key.
	idle := h.syncWindow(inbox, key, 2)
	if cmds := idle.Child(wbxml.TagAirSyncCommands); cmds != nil && len(cmds.Children) > 0 {
		t.Errorf("post-backfill idle Sync returned commands: %d", len(cmds.Children))
	}
	if got := idle.ChildText(wbxml.TagAirSyncSyncKey); got != key {
		t.Errorf("idle Sync advanced key %q → %q with no changes", key, got)
	}
}

// TestSync_QResync_IncrementalAddsNewMail verifies that mail arriving after the
// backfill is reported as an Add on the next Sync (CHANGEDSINCE returns the new
// UID, which exceeds the high-water mark).
func TestSync_QResync_IncrementalAddsNewMail(t *testing.T) {
	h, inbox := qresyncHarness(t)
	for i := range 3 {
		seedEmail(h, "INBOX", "a@example.com", "b@example.com", "m"+strconv.Itoa(i), "body")
	}
	key, _ := h.drainBackfill(inbox, h.prime(inbox), 50)

	seedEmail(h, "INBOX", "c@example.com", "b@example.com", "new", "fresh")
	rc := h.syncWindow(inbox, key, 50)
	adds := cmdServerIDs(rc, wbxml.TagAirSyncAdd)
	if len(adds) != 1 || adds[0] != inbox+":4" {
		t.Fatalf("incremental adds = %v, want [%s:4]", adds, inbox)
	}
	if rc.ChildText(wbxml.TagAirSyncSyncKey) == key {
		t.Error("key did not advance for an incremental add")
	}
}

// TestSync_QResync_IncrementalFlagChange verifies a server-side read-state change
// is reported as a Change with Read=1 ([MS-ASEMAIL] Read; RFC 7162 CHANGEDSINCE
// returns the message because its MODSEQ advanced).
func TestSync_QResync_IncrementalFlagChange(t *testing.T) {
	h, inbox := qresyncHarness(t)
	for i := range 3 {
		seedEmail(h, "INBOX", "a@example.com", "b@example.com", "m"+strconv.Itoa(i), "body")
	}
	key, _ := h.drainBackfill(inbox, h.prime(inbox), 50)

	h.imapStoreSeen("INBOX", 2)
	rc := h.syncWindow(inbox, key, 50)
	changes := cmdServerIDs(rc, wbxml.TagAirSyncChange)
	if len(changes) != 1 || changes[0] != inbox+":2" {
		t.Fatalf("incremental changes = %v, want [%s:2]", changes, inbox)
	}
	if read, ok := changeReadValue(rc, inbox+":2"); !ok || read != "1" {
		t.Errorf("change Read = %q (present=%v), want \"1\"", read, ok)
	}
	if ids := cmdServerIDs(rc, wbxml.TagAirSyncAdd); len(ids) != 0 {
		t.Errorf("flag change must not produce adds, got %v", ids)
	}
}

// TestSync_QResync_IncrementalDelete verifies a server-side expunge is reported
// as a Delete, sourced from the QRESYNC VANISHED (EARLIER) response (RFC 7162
// §3.2.6).
func TestSync_QResync_IncrementalDelete(t *testing.T) {
	h, inbox := qresyncHarness(t)
	for i := range 3 {
		seedEmail(h, "INBOX", "a@example.com", "b@example.com", "m"+strconv.Itoa(i), "body")
	}
	key, _ := h.drainBackfill(inbox, h.prime(inbox), 50)

	h.imapExpunge(2)
	rc := h.syncWindow(inbox, key, 50)
	deletes := cmdServerIDs(rc, wbxml.TagAirSyncDelete)
	if len(deletes) != 1 || deletes[0] != inbox+":2" {
		t.Fatalf("incremental deletes = %v, want [%s:2]", deletes, inbox)
	}
}

// TestSync_QResync_FilterTypeBoundsBackfill verifies the device's FilterType
// limits the backfill to messages within the window ([MS-ASCMD] 2.2.3.78.2):
// older mail is not synced.
func TestSync_QResync_FilterTypeBoundsBackfill(t *testing.T) {
	h, inbox := qresyncHarness(t)
	old := time.Now().AddDate(0, 0, -90)
	recent := time.Now().AddDate(0, 0, -2)
	msg := func(subj string) string {
		return "From: a@example.com\r\nTo: b@example.com\r\nSubject: " + subj +
			"\r\nDate: Mon, 01 Jun 2026 12:00:00 +0000\r\n" +
			"Content-Type: text/plain; charset=utf-8\r\n\r\nbody\r\n"
	}
	h.imapAppendAt(msg("old1"), old)    // uid 1
	h.imapAppendAt(msg("old2"), old)    // uid 2
	h.imapAppendAt(msg("new1"), recent) // uid 3
	h.imapAppendAt(msg("new2"), recent) // uid 4

	key := h.prime(inbox)
	// FilterType 5 = 1 month (30 days): only the recent two should backfill.
	rc := h.syncFilter(inbox, key, 50, 5)
	adds := cmdServerIDs(rc, wbxml.TagAirSyncAdd)
	if len(adds) != 2 {
		t.Fatalf("filtered backfill returned %d adds, want 2 (%v)", len(adds), adds)
	}
	got := map[string]bool{adds[0]: true, adds[1]: true}
	if !got[inbox+":3"] || !got[inbox+":4"] {
		t.Errorf("filtered backfill adds = %v, want the recent [%s:3 %s:4]", adds, inbox, inbox)
	}
	if got[inbox+":1"] || got[inbox+":2"] {
		t.Errorf("filtered backfill leaked old mail: %v", adds)
	}
}

// TestSync_QResync_TiedModSeqPaginationPreservesAllFlagChanges verifies that
// when a single IMAP STORE assigns the same MODSEQ to more messages than fit in
// WindowSize, paginating across windows delivers every Read flag change without
// dropping siblings (RFC 7162 §3.1.4.1: CHANGEDSINCE is strictly >).
func TestSync_QResync_TiedModSeqPaginationPreservesAllFlagChanges(t *testing.T) {
	h, inbox := qresyncHarness(t)
	for i := range 6 {
		seedEmail(h, "INBOX", "a@example.com", "b@example.com", "m"+strconv.Itoa(i), "body")
	}
	key, _ := h.drainBackfill(inbox, h.prime(inbox), 50)

	// Mark all 6 messages \Seen in one IMAP STORE so they share one MODSEQ.
	c := h.imapClient()
	defer func() { _ = c.Logout().Wait() }()
	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatalf("select INBOX: %v", err)
	}
	var allUIDs goimap.UIDSet
	allUIDs.AddRange(1, 6)
	if _, err := c.Store(allUIDs, &goimap.StoreFlags{
		Op:    goimap.StoreFlagsAdd,
		Flags: []goimap.Flag{goimap.FlagSeen},
	}, nil).Collect(); err != nil {
		t.Fatalf("batch store \\Seen: %v", err)
	}

	gotChanges := map[string]int{}
	for range 20 {
		rc := h.syncWindow(inbox, key, 2)
		if st := rc.ChildText(wbxml.TagAirSyncStatus); st != "1" {
			t.Fatalf("Sync Status = %q, want 1", st)
		}
		for _, sid := range cmdServerIDs(rc, wbxml.TagAirSyncChange) {
			read, ok := changeReadValue(rc, sid)
			if !ok || read != "1" {
				t.Errorf("change %q Read = %q (ok=%v), want 1", sid, read, ok)
			}
			gotChanges[sid]++
		}
		key = rc.ChildText(wbxml.TagAirSyncSyncKey)
		if rc.Child(wbxml.TagAirSyncMoreAvailable) == nil {
			break
		}
	}
	for u := 1; u <= 6; u++ {
		sid := inbox + ":" + strconv.Itoa(u)
		if gotChanges[sid] != 1 {
			t.Errorf("change %q delivered %d times, want 1 (all=%v)", sid, gotChanges[sid], gotChanges)
		}
	}
}

// TestSync_QResync_DeleteOverflowDoesNotDropItems verifies that when VANISHED
// deletes meet or exceed WindowSize alongside pending new mail, the new mail is
// not dropped by advancing HighestModSeq past unsent items.
func TestSync_QResync_DeleteOverflowDoesNotDropItems(t *testing.T) {
	h, inbox := qresyncHarness(t)
	for i := range 5 {
		seedEmail(h, "INBOX", "a@example.com", "b@example.com", "m"+strconv.Itoa(i), "body")
	}
	key, _ := h.drainBackfill(inbox, h.prime(inbox), 50)

	// Expunge 3 messages (exceeding WindowSize=2) and append 2 new messages.
	h.imapExpunge(1)
	h.imapExpunge(2)
	h.imapExpunge(3)
	seedEmail(h, "INBOX", "c@example.com", "b@example.com", "new1", "body")
	seedEmail(h, "INBOX", "c@example.com", "b@example.com", "new2", "body")

	gotDeletes := map[string]bool{}
	gotAdds := map[string]bool{}
	for range 20 {
		rc := h.syncWindow(inbox, key, 2)
		if st := rc.ChildText(wbxml.TagAirSyncStatus); st != "1" {
			t.Fatalf("Sync Status = %q, want 1", st)
		}
		deletes := cmdServerIDs(rc, wbxml.TagAirSyncDelete)
		adds := cmdServerIDs(rc, wbxml.TagAirSyncAdd)
		changes := cmdServerIDs(rc, wbxml.TagAirSyncChange)
		if total := len(deletes) + len(adds) + len(changes); total > 2 {
			t.Errorf("page returned %d commands (deletes=%d adds=%d changes=%d), exceeds WindowSize 2",
				total, len(deletes), len(adds), len(changes))
		}
		for _, sid := range deletes {
			gotDeletes[sid] = true
		}
		for _, sid := range adds {
			gotAdds[sid] = true
		}
		key = rc.ChildText(wbxml.TagAirSyncSyncKey)
		if rc.Child(wbxml.TagAirSyncMoreAvailable) == nil {
			break
		}
	}
	for u := 1; u <= 3; u++ {
		if !gotDeletes[inbox+":"+strconv.Itoa(u)] {
			t.Errorf("missing delete for %s:%d (got %v)", inbox, u, gotDeletes)
		}
	}
	for u := 6; u <= 7; u++ {
		if !gotAdds[inbox+":"+strconv.Itoa(u)] {
			t.Errorf("missing add for %s:%d (got %v)", inbox, u, gotAdds)
		}
	}
}

// TestSync_QResync_PartialSyncPreservesFilterType verifies that a Partial Sync
// (which omits <Options>/<FilterType>) preserves the collection's stored
// FilterDays instead of resetting the cursor and re-backfilling older messages.
func TestSync_QResync_PartialSyncPreservesFilterType(t *testing.T) {
	h, inbox := qresyncHarness(t)
	old := time.Now().AddDate(0, 0, -90)
	recent := time.Now().AddDate(0, 0, -2)
	msg := func(subj string) string {
		return "From: a@example.com\r\nTo: b@example.com\r\nSubject: " + subj +
			"\r\nDate: Mon, 01 Jun 2026 12:00:00 +0000\r\n" +
			"Content-Type: text/plain; charset=utf-8\r\n\r\nbody\r\n"
	}
	h.imapAppendAt(msg("old1"), old)    // uid 1
	h.imapAppendAt(msg("new1"), recent) // uid 2

	rc := h.syncFilter(inbox, h.prime(inbox), 50, 5) // 30 days
	if adds := cmdServerIDs(rc, wbxml.TagAirSyncAdd); len(adds) != 1 || adds[0] != inbox+":2" {
		t.Fatalf("initial filtered adds = %v, want [%s:2]", adds, inbox)
	}

	// Partial Sync omits <Options>: must NOT reset FilterDays or re-backfill old1.
	partial := h.post("Sync", wbxml.Node(wbxml.TagAirSyncSync, wbxml.Empty(wbxml.TagAirSyncPartial)))
	colls := partial.Child(wbxml.TagAirSyncCollections)
	if colls == nil {
		t.Fatal("Partial Sync returned no Collections")
	}
	for _, c := range colls.ChildrenWith(wbxml.TagAirSyncCollection) {
		if c.ChildText(wbxml.TagAirSyncCollectionId) != inbox {
			continue
		}
		if adds := cmdServerIDs(c, wbxml.TagAirSyncAdd); len(adds) != 0 {
			t.Errorf("Partial Sync re-backfilled %v after filtered sync", adds)
		}
	}

	// Explicitly clearing the filter with FilterType=0 (or an unrecognized enum
	// value, which falls back to 0) must reset the cursor and backfill old1.
	key := rc.ChildText(wbxml.TagAirSyncSyncKey)
	cleared := h.syncRawCollection(wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, key),
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagAirSyncWindowSize, "50"),
		wbxml.Node(wbxml.TagAirSyncOptions,
			wbxml.Text(wbxml.TagAirSyncFilterType, "0"))))
	if st := cleared.ChildText(wbxml.TagAirSyncStatus); st != "1" {
		t.Fatalf("FilterType=0 Sync Status = %q, want 1", st)
	}
	clearedAdds := map[string]bool{}
	for _, sid := range cmdServerIDs(cleared, wbxml.TagAirSyncAdd) {
		clearedAdds[sid] = true
	}
	if !clearedAdds[inbox+":1"] {
		t.Errorf("explicit FilterType=0 did not backfill older message %s:1 (got %v)", inbox, clearedAdds)
	}

	// Junk FilterType value must not fail with HTTP 500 or Status 4; it falls
	// back gracefully to 0 (no filter).
	junk := h.syncRawCollection(wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, cleared.ChildText(wbxml.TagAirSyncSyncKey)),
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagAirSyncWindowSize, "50"),
		wbxml.Node(wbxml.TagAirSyncOptions,
			wbxml.Text(wbxml.TagAirSyncFilterType, "garbage"))))
	if st := junk.ChildText(wbxml.TagAirSyncStatus); st != "1" {
		t.Errorf("junk FilterType Status = %q, want 1 (graceful fallback)", st)
	}
}

// TestSync_QResync_ConcurrentExpungeDuringTiedModSeq verifies that an expunge
// arriving while the client is mid-pagination of a tied MODSEQ is not missed
// once the tied MODSEQ finishes draining (RFC 7162 §3.2.6 VANISHED).
func TestSync_QResync_ConcurrentExpungeDuringTiedModSeq(t *testing.T) {
	h, inbox := qresyncHarness(t)
	for i := range 6 {
		seedEmail(h, "INBOX", "a@example.com", "b@example.com", "m"+strconv.Itoa(i), "body")
	}
	key, _ := h.drainBackfill(inbox, h.prime(inbox), 50)

	// Mark all 6 messages \Seen in one IMAP STORE so they share one MODSEQ.
	c := h.imapClient()
	defer func() { _ = c.Logout().Wait() }()
	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatalf("select INBOX: %v", err)
	}
	var allUIDs goimap.UIDSet
	allUIDs.AddRange(1, 6)
	if _, err := c.Store(allUIDs, &goimap.StoreFlags{
		Op:    goimap.StoreFlagsAdd,
		Flags: []goimap.Flag{goimap.FlagSeen},
	}, nil).Collect(); err != nil {
		t.Fatalf("batch store \\Seen: %v", err)
	}

	// Page 1 of the tied MODSEQ (2 of 6).
	p1 := h.syncWindow(inbox, key, 2)
	if p1.Child(wbxml.TagAirSyncMoreAvailable) == nil {
		t.Fatal("page 1 must carry MoreAvailable")
	}
	key = p1.ChildText(wbxml.TagAirSyncSyncKey)

	// Expunge UID 1 on the backend while tied-MODSEQ pagination is in progress.
	h.imapExpunge(1)

	gotDeletes := map[string]bool{}
	gotChanges := map[string]bool{}
	for _, sid := range cmdServerIDs(p1, wbxml.TagAirSyncChange) {
		gotChanges[sid] = true
	}
	for range 20 {
		rc := h.syncWindow(inbox, key, 2)
		if st := rc.ChildText(wbxml.TagAirSyncStatus); st != "1" {
			t.Fatalf("Sync Status = %q, want 1", st)
		}
		for _, sid := range cmdServerIDs(rc, wbxml.TagAirSyncChange) {
			gotChanges[sid] = true
		}
		for _, sid := range cmdServerIDs(rc, wbxml.TagAirSyncDelete) {
			gotDeletes[sid] = true
		}
		key = rc.ChildText(wbxml.TagAirSyncSyncKey)
		if rc.Child(wbxml.TagAirSyncMoreAvailable) == nil {
			break
		}
	}
	if !gotDeletes[inbox+":1"] {
		t.Errorf("concurrent expunge %s:1 was missed during tied-MODSEQ pagination (deletes=%v)", inbox, gotDeletes)
	}
	for u := 2; u <= 6; u++ {
		if !gotChanges[inbox+":"+strconv.Itoa(u)] {
			t.Errorf("missing change for %s:%d (changes=%v)", inbox, u, gotChanges)
		}
	}
}

// TestSync_QResync_DeleteOnlyOverflowPaginatesWithoutPanic verifies that when
// VANISHED deletes exceed WindowSize with zero adds or flag changes, Sync does
// not panic on a negative slice bound, enforces WindowSize on every page, and
// delivers every delete via MoreAvailable ([MS-ASCMD] 2.2.3.199, 2.2.3.116).
func TestSync_QResync_DeleteOnlyOverflowPaginatesWithoutPanic(t *testing.T) {
	h, inbox := qresyncHarness(t)
	for i := range 6 {
		seedEmail(h, "INBOX", "a@example.com", "b@example.com", "m"+strconv.Itoa(i), "body")
	}
	key, _ := h.drainBackfill(inbox, h.prime(inbox), 50)

	for u := uint32(1); u <= 5; u++ {
		h.imapExpunge(u)
	}

	gotDeletes := map[string]int{}
	pages := 0
	for range 20 {
		pages++
		rc := h.syncWindow(inbox, key, 2)
		if st := rc.ChildText(wbxml.TagAirSyncStatus); st != "1" {
			t.Fatalf("Sync page %d Status = %q, want 1", pages, st)
		}
		deletes := cmdServerIDs(rc, wbxml.TagAirSyncDelete)
		adds := cmdServerIDs(rc, wbxml.TagAirSyncAdd)
		changes := cmdServerIDs(rc, wbxml.TagAirSyncChange)
		if total := len(deletes) + len(adds) + len(changes); total > 2 {
			t.Errorf("page %d returned %d commands, exceeds WindowSize 2", pages, total)
		}
		for _, sid := range deletes {
			gotDeletes[sid]++
		}
		key = rc.ChildText(wbxml.TagAirSyncSyncKey)
		if rc.Child(wbxml.TagAirSyncMoreAvailable) == nil {
			break
		}
	}
	if pages < 3 {
		t.Errorf("expected at least 3 pages for 5 deletes with WindowSize 2, got %d", pages)
	}
	for u := 1; u <= 5; u++ {
		sid := inbox + ":" + strconv.Itoa(u)
		if gotDeletes[sid] != 1 {
			t.Errorf("delete %q delivered %d times, want 1 (all=%v)", sid, gotDeletes[sid], gotDeletes)
		}
	}

	// Follow-up Sync after draining PendingDeletes must be idle and keep the key.
	idle := h.syncWindow(inbox, key, 2)
	if cmds := idle.Child(wbxml.TagAirSyncCommands); cmds != nil && len(cmds.Children) > 0 {
		t.Errorf("post-drain idle Sync returned %d commands", len(cmds.Children))
	}
	if got := idle.ChildText(wbxml.TagAirSyncSyncKey); got != key {
		t.Errorf("idle Sync advanced key %q → %q with no changes", key, got)
	}
}

// TestSync_QResync_IncrementalIgnoresPreFilterUIDs verifies that expunges and
// flag changes on messages older than BackfillCursorUID (outside FilterType) do
// not emit Delete or Change commands for UIDs the device never received.
func TestSync_QResync_IncrementalIgnoresPreFilterUIDs(t *testing.T) {
	h, inbox := qresyncHarness(t)
	old := time.Now().AddDate(0, 0, -90)
	recent := time.Now().AddDate(0, 0, -2)
	msg := func(subj string) string {
		return "From: a@example.com\r\nTo: b@example.com\r\nSubject: " + subj +
			"\r\nDate: Mon, 01 Jun 2026 12:00:00 +0000\r\n" +
			"Content-Type: text/plain; charset=utf-8\r\n\r\nbody\r\n"
	}
	h.imapAppendAt(msg("old1"), old)    // uid 1
	h.imapAppendAt(msg("old2"), old)    // uid 2
	h.imapAppendAt(msg("new1"), recent) // uid 3
	h.imapAppendAt(msg("new2"), recent) // uid 4

	rc := h.syncFilter(inbox, h.prime(inbox), 50, 5) // 30 days → only uid 3, 4
	key := rc.ChildText(wbxml.TagAirSyncSyncKey)

	// Expunge uid 1 and mark uid 2 \Seen — both are below BackfillCursorUID (3).
	h.imapExpunge(1)
	h.imapStoreSeen("INBOX", 2)

	delta := h.syncWindow(inbox, key, 50)
	if st := delta.ChildText(wbxml.TagAirSyncStatus); st != "1" {
		t.Fatalf("delta Sync Status = %q, want 1", st)
	}
	if deletes := cmdServerIDs(delta, wbxml.TagAirSyncDelete); len(deletes) != 0 {
		t.Errorf("pre-filter expunge leaked Deletes: %v", deletes)
	}
	if changes := cmdServerIDs(delta, wbxml.TagAirSyncChange); len(changes) != 0 {
		t.Errorf("pre-filter flag change leaked Changes: %v", changes)
	}
}
