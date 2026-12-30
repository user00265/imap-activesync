// Package store_test is a black-box, behavior-driven test suite for the
// bbolt-backed sync-state store. There is no external spec to derive from;
// instead these tests pin the store's durability, isolation, and cascade
// invariants — the properties that make a persistent store correct and safe to
// rely on. The mentality is red/blue: good data must round-trip AND survive a
// reopen; bad/edge data must be handled without corruption or panic.
package store_test

import (
	"path/filepath"
	"testing"
	"time"

	"imap-activesync/internal/logger"
	"imap-activesync/internal/store"
)

// newStore opens a fresh store on a throwaway temp file. The logger is real
// (silenced to ERROR-and-above so test output stays clean) so GCStale's
// s.log.Notice path is exercised rather than nil-guarded away.
func newStore(t *testing.T) *store.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sync.db")
	s, err := store.Open(path, logger.New(logger.LevelError, "text"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// sampleAccount returns a fully-populated Account so round-trip tests can assert
// every field survives encode/decode.
func sampleAccount(deviceID, account string) store.Account {
	return store.Account{
		DeviceID:        deviceID,
		DeviceType:      "iPhone",
		Account:         account,
		ProtocolVersion: "16.1",
		PolicyKey:       0xDEADBEEF,
		// FirstSeen/LastSeen are stamped by PutAccount, not asserted on input.
	}
}

// --- GOOD DATA: round-trip + durability ----------------------------------

func TestPutGetAccount_RoundTripsEveryField(t *testing.T) {
	s := newStore(t)
	in := sampleAccount("dev-A", "alice@example.com")

	if err := s.PutAccount(in); err != nil {
		t.Fatalf("PutAccount: %v", err)
	}
	got, found, err := s.GetAccount(in.Ref())
	if err != nil {
		t.Fatalf("GetAccount: %v", err)
	}
	if !found {
		t.Fatal("GetAccount: account not found after Put")
	}

	if got.DeviceID != in.DeviceID ||
		got.DeviceType != in.DeviceType ||
		got.Account != in.Account ||
		got.ProtocolVersion != in.ProtocolVersion ||
		got.PolicyKey != in.PolicyKey {
		t.Fatalf("field mismatch:\n got=%+v\n want=%+v", got, in)
	}
	if got.FirstSeen.IsZero() {
		t.Error("FirstSeen was not stamped on insert")
	}
	if got.LastSeen.IsZero() {
		t.Error("LastSeen was not stamped on insert")
	}
}

// TestDurability_SurvivesReopen is the whole point of bbolt: a write must
// outlive the process. We Put, Close, re-Open the SAME path, and demand the
// data back. A test that only Put-then-Get on a live handle would pass even if
// nothing ever reached disk, so this drops and reacquires the handle.
func TestDurability_SurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sync.db")
	log := logger.New(logger.LevelError, "text")

	ref := store.AccountRef{DeviceID: "dev-A", Account: "alice@example.com"}

	// First lifetime: write a full graph (account + hierarchy + collection +
	// item) then close cleanly.
	{
		s, err := store.Open(path, log)
		if err != nil {
			t.Fatalf("Open #1: %v", err)
		}
		if err := s.PutAccount(sampleAccount(ref.DeviceID, ref.Account)); err != nil {
			t.Fatalf("PutAccount: %v", err)
		}
		fh := store.FolderHierarchy{
			SyncKey: "fh-7",
			Folders: []store.Folder{{ServerID: "1", DisplayName: "Inbox", Type: 2, Mailbox: "INBOX"}},
		}
		if err := s.PutFolderHierarchy(ref, fh); err != nil {
			t.Fatalf("PutFolderHierarchy: %v", err)
		}
		if err := s.PutCollection(ref, store.Collection{CollectionID: "1", Mailbox: "INBOX", SyncKey: "c-3", UIDValidity: 42}); err != nil {
			t.Fatalf("PutCollection: %v", err)
		}
		if err := s.PutItem(ref, "1", store.Item{ServerID: "1:100", UID: 100, Read: true, Flagged: true}); err != nil {
			t.Fatalf("PutItem: %v", err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close #1: %v", err)
		}
	}

	// Second lifetime: a brand-new handle on the same file must see all of it.
	s, err := store.Open(path, log)
	if err != nil {
		t.Fatalf("Open #2: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	acc, found, err := s.GetAccount(ref)
	if err != nil || !found {
		t.Fatalf("account lost across reopen: found=%v err=%v", found, err)
	}
	if acc.PolicyKey != 0xDEADBEEF || acc.ProtocolVersion != "16.1" {
		t.Errorf("account fields corrupted across reopen: %+v", acc)
	}

	fh, found, err := s.GetFolderHierarchy(ref)
	if err != nil || !found {
		t.Fatalf("hierarchy lost across reopen: found=%v err=%v", found, err)
	}
	if fh.SyncKey != "fh-7" || len(fh.Folders) != 1 || fh.Folders[0].Mailbox != "INBOX" {
		t.Errorf("hierarchy corrupted across reopen: %+v", fh)
	}

	col, found, err := s.GetCollection(ref, "1")
	if err != nil || !found {
		t.Fatalf("collection lost across reopen: found=%v err=%v", found, err)
	}
	if col.SyncKey != "c-3" || col.UIDValidity != 42 {
		t.Errorf("collection corrupted across reopen: %+v", col)
	}

	it, found, err := s.GetItem(ref, "1", "1:100")
	if err != nil || !found {
		t.Fatalf("item lost across reopen: found=%v err=%v", found, err)
	}
	if it.UID != 100 || !it.Read || !it.Flagged {
		t.Errorf("item corrupted across reopen: %+v", it)
	}
}

// TestPutAccount_PreservesFirstSeenStampsLastSeen pins the documented update
// semantics: FirstSeen is sticky across re-Puts, LastSeen advances.
func TestPutAccount_PreservesFirstSeenStampsLastSeen(t *testing.T) {
	s := newStore(t)
	in := sampleAccount("dev-A", "alice@example.com")

	if err := s.PutAccount(in); err != nil {
		t.Fatalf("PutAccount #1: %v", err)
	}
	first, _, _ := s.GetAccount(in.Ref())

	time.Sleep(2 * time.Millisecond) // ensure a distinct LastSeen
	if err := s.PutAccount(in); err != nil {
		t.Fatalf("PutAccount #2: %v", err)
	}
	second, _, _ := s.GetAccount(in.Ref())

	if !second.FirstSeen.Equal(first.FirstSeen) {
		t.Errorf("FirstSeen changed on update: %v -> %v", first.FirstSeen, second.FirstSeen)
	}
	if !second.LastSeen.After(first.LastSeen) {
		t.Errorf("LastSeen did not advance on update: %v -> %v", first.LastSeen, second.LastSeen)
	}
}

func TestTouchAccount_UpdatesLastSeen(t *testing.T) {
	s := newStore(t)
	in := sampleAccount("dev-A", "alice@example.com")
	if err := s.PutAccount(in); err != nil {
		t.Fatalf("PutAccount: %v", err)
	}

	want := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := s.TouchAccount(in.Ref(), want); err != nil {
		t.Fatalf("TouchAccount: %v", err)
	}
	got, _, _ := s.GetAccount(in.Ref())
	if !got.LastSeen.Equal(want) {
		t.Errorf("LastSeen not updated by Touch: got %v want %v", got.LastSeen, want)
	}
	// Touch must not disturb FirstSeen.
	if got.FirstSeen.IsZero() {
		t.Error("Touch clobbered FirstSeen")
	}
}

func TestTouchAccount_UnknownRefIsNoOp(t *testing.T) {
	s := newStore(t)
	err := s.TouchAccount(store.AccountRef{DeviceID: "ghost", Account: "nobody@x"}, time.Now())
	if err != nil {
		t.Fatalf("TouchAccount on unknown ref errored: %v", err)
	}
	if _, found, _ := s.GetAccount(store.AccountRef{DeviceID: "ghost", Account: "nobody@x"}); found {
		t.Error("Touch created an account out of thin air")
	}
}

func TestListAccounts_ReturnsAll(t *testing.T) {
	s := newStore(t)
	want := map[store.AccountRef]bool{}
	for _, r := range []store.AccountRef{
		{DeviceID: "dev-A", Account: "alice@example.com"},
		{DeviceID: "dev-B", Account: "bob@example.com"},
		{DeviceID: "dev-A", Account: "carol@example.com"},
	} {
		if err := s.PutAccount(sampleAccount(r.DeviceID, r.Account)); err != nil {
			t.Fatalf("PutAccount %v: %v", r, err)
		}
		want[r] = true
	}

	got, err := s.ListAccounts()
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("ListAccounts returned %d, want %d", len(got), len(want))
	}
	for _, a := range got {
		if !want[a.Ref()] {
			t.Errorf("ListAccounts returned unexpected ref %v", a.Ref())
		}
		delete(want, a.Ref())
	}
	if len(want) != 0 {
		t.Errorf("ListAccounts missing refs: %v", want)
	}
}

func TestDeleteAccount_RemovesOneLeavesOthers(t *testing.T) {
	s := newStore(t)
	keep := store.AccountRef{DeviceID: "dev-B", Account: "bob@example.com"}
	drop := store.AccountRef{DeviceID: "dev-A", Account: "alice@example.com"}
	for _, r := range []store.AccountRef{keep, drop} {
		if err := s.PutAccount(sampleAccount(r.DeviceID, r.Account)); err != nil {
			t.Fatalf("PutAccount %v: %v", r, err)
		}
	}

	if err := s.DeleteAccount(drop); err != nil {
		t.Fatalf("DeleteAccount: %v", err)
	}
	if _, found, _ := s.GetAccount(drop); found {
		t.Error("deleted account still present")
	}
	if _, found, _ := s.GetAccount(keep); !found {
		t.Error("DeleteAccount took out an innocent bystander")
	}
}

// --- GOOD DATA: hierarchy / collection / item CRUD -----------------------

func TestFolderHierarchy_RoundTrip(t *testing.T) {
	s := newStore(t)
	ref := store.AccountRef{DeviceID: "dev-A", Account: "alice@example.com"}
	in := store.FolderHierarchy{
		SyncKey: "9",
		Folders: []store.Folder{
			{ServerID: "1", ParentID: "0", DisplayName: "Inbox", Type: 2, Mailbox: "INBOX"},
			{ServerID: "2", ParentID: "0", DisplayName: "Sent", Type: 5, Mailbox: "Sent"},
		},
	}
	if err := s.PutFolderHierarchy(ref, in); err != nil {
		t.Fatalf("PutFolderHierarchy: %v", err)
	}
	got, found, err := s.GetFolderHierarchy(ref)
	if err != nil || !found {
		t.Fatalf("GetFolderHierarchy: found=%v err=%v", found, err)
	}
	if got.SyncKey != in.SyncKey || len(got.Folders) != 2 {
		t.Fatalf("hierarchy mismatch: %+v", got)
	}
	if got.Folders[1].DisplayName != "Sent" || got.Folders[1].Type != 5 {
		t.Errorf("folder field mismatch: %+v", got.Folders[1])
	}
}

func TestCollections_ScopedPerAccount(t *testing.T) {
	s := newStore(t)
	a := store.AccountRef{DeviceID: "dev-A", Account: "alice@example.com"}
	b := store.AccountRef{DeviceID: "dev-A", Account: "bob@example.com"}

	if err := s.PutCollection(a, store.Collection{CollectionID: "1", Mailbox: "INBOX", SyncKey: "a1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutCollection(a, store.Collection{CollectionID: "2", Mailbox: "Sent", SyncKey: "a2"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutCollection(b, store.Collection{CollectionID: "1", Mailbox: "INBOX", SyncKey: "b1"}); err != nil {
		t.Fatal(err)
	}

	la, err := s.ListCollections(a)
	if err != nil {
		t.Fatalf("ListCollections(a): %v", err)
	}
	if len(la) != 2 {
		t.Fatalf("ListCollections(a) = %d, want 2: %+v", len(la), la)
	}
	lb, err := s.ListCollections(b)
	if err != nil {
		t.Fatalf("ListCollections(b): %v", err)
	}
	if len(lb) != 1 || lb[0].SyncKey != "b1" {
		t.Fatalf("ListCollections(b) wrong: %+v", lb)
	}

	// Same CollectionID under two accounts must be distinct records, not a
	// shared/overwritten one — proves the account dimension is in the key.
	ca, _, _ := s.GetCollection(a, "1")
	cb, _, _ := s.GetCollection(b, "1")
	if ca.SyncKey != "a1" || cb.SyncKey != "b1" {
		t.Errorf("collection cross-account leak: a=%q b=%q", ca.SyncKey, cb.SyncKey)
	}
}

func TestItems_ScopedPerAccountAndCollection(t *testing.T) {
	s := newStore(t)
	a := store.AccountRef{DeviceID: "dev-A", Account: "alice@example.com"}
	b := store.AccountRef{DeviceID: "dev-B", Account: "alice@example.com"} // same account, different device

	// Identical serverID in different (ref, collection) scopes.
	if err := s.PutItem(a, "1", store.Item{ServerID: "X", UID: 10, Read: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutItem(a, "2", store.Item{ServerID: "X", UID: 20}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutItem(b, "1", store.Item{ServerID: "X", UID: 30}); err != nil {
		t.Fatal(err)
	}

	check := func(ref store.AccountRef, col, sid string, wantUID uint32) {
		t.Helper()
		it, found, err := s.GetItem(ref, col, sid)
		if err != nil || !found {
			t.Fatalf("GetItem(%v,%s,%s): found=%v err=%v", ref, col, sid, found, err)
		}
		if it.UID != wantUID {
			t.Errorf("GetItem(%v,%s,%s).UID = %d, want %d (scope leak)", ref, col, sid, it.UID, wantUID)
		}
	}
	check(a, "1", "X", 10)
	check(a, "2", "X", 20)
	check(b, "1", "X", 30)

	// ForEachItem must enumerate exactly one collection's items.
	var count int
	if err := s.ForEachItem(a, "1", func(store.Item) error { count++; return nil }); err != nil {
		t.Fatalf("ForEachItem: %v", err)
	}
	if count != 1 {
		t.Errorf("ForEachItem(a,1) saw %d items, want 1", count)
	}
}

func TestDeleteItem_RemovesOnlyTarget(t *testing.T) {
	s := newStore(t)
	ref := store.AccountRef{DeviceID: "dev-A", Account: "alice@example.com"}
	if err := s.PutItem(ref, "1", store.Item{ServerID: "keep", UID: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutItem(ref, "1", store.Item{ServerID: "drop", UID: 2}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteItem(ref, "1", "drop"); err != nil {
		t.Fatalf("DeleteItem: %v", err)
	}
	if _, found, _ := s.GetItem(ref, "1", "drop"); found {
		t.Error("DeleteItem left the target behind")
	}
	if _, found, _ := s.GetItem(ref, "1", "keep"); !found {
		t.Error("DeleteItem removed a sibling")
	}
}

func TestClearItems_ScopedToCollection(t *testing.T) {
	s := newStore(t)
	ref := store.AccountRef{DeviceID: "dev-A", Account: "alice@example.com"}
	if err := s.PutItem(ref, "1", store.Item{ServerID: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutItem(ref, "1", store.Item{ServerID: "b"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutItem(ref, "2", store.Item{ServerID: "c"}); err != nil {
		t.Fatal(err)
	}

	if err := s.ClearItems(ref, "1"); err != nil {
		t.Fatalf("ClearItems: %v", err)
	}

	var c1 int
	_ = s.ForEachItem(ref, "1", func(store.Item) error { c1++; return nil })
	if c1 != 0 {
		t.Errorf("ClearItems left %d items in collection 1", c1)
	}
	if _, found, _ := s.GetItem(ref, "2", "c"); !found {
		t.Error("ClearItems wiped a different collection")
	}
}

func TestDeleteCollection_RemovesCollectionAndItems(t *testing.T) {
	s := newStore(t)
	ref := store.AccountRef{DeviceID: "dev-A", Account: "alice@example.com"}
	if err := s.PutCollection(ref, store.Collection{CollectionID: "1", Mailbox: "Old", SyncKey: "5"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutCollection(ref, store.Collection{CollectionID: "2", Mailbox: "Keep", SyncKey: "3"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutItem(ref, "1", store.Item{ServerID: "1:10"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutItem(ref, "2", store.Item{ServerID: "2:20"}); err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteCollection(ref, "1"); err != nil {
		t.Fatalf("DeleteCollection: %v", err)
	}
	if _, found, _ := s.GetCollection(ref, "1"); found {
		t.Error("DeleteCollection left collection 1 in store")
	}
	var c1 int
	_ = s.ForEachItem(ref, "1", func(store.Item) error { c1++; return nil })
	if c1 != 0 {
		t.Errorf("DeleteCollection left %d items in collection 1", c1)
	}
	if _, found, _ := s.GetCollection(ref, "2"); !found {
		t.Error("DeleteCollection removed sibling collection 2")
	}
	if _, found, _ := s.GetItem(ref, "2", "2:20"); !found {
		t.Error("DeleteCollection removed sibling collection 2 items")
	}
}

// --- ISOLATION: same account, different device ---------------------------

// TestAccountIsolation_SameAccountDifferentDevice pins that DeviceID is part of
// the identity: registering alice@example.com on two devices yields two
// independent records whose state does not bleed across.
func TestAccountIsolation_SameAccountDifferentDevice(t *testing.T) {
	s := newStore(t)
	d1 := store.AccountRef{DeviceID: "phone", Account: "alice@example.com"}
	d2 := store.AccountRef{DeviceID: "tablet", Account: "alice@example.com"}

	a1 := sampleAccount(d1.DeviceID, d1.Account)
	a1.PolicyKey = 111
	a2 := sampleAccount(d2.DeviceID, d2.Account)
	a2.PolicyKey = 222
	if err := s.PutAccount(a1); err != nil {
		t.Fatal(err)
	}
	if err := s.PutAccount(a2); err != nil {
		t.Fatal(err)
	}

	g1, _, _ := s.GetAccount(d1)
	g2, _, _ := s.GetAccount(d2)
	if g1.PolicyKey != 111 || g2.PolicyKey != 222 {
		t.Fatalf("device records bled together: d1=%d d2=%d", g1.PolicyKey, g2.PolicyKey)
	}

	// Deleting one device's registration must leave the other intact, including
	// its dependent sync state.
	if err := s.PutCollection(d2, store.Collection{CollectionID: "1", SyncKey: "keep"}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAccount(d1); err != nil {
		t.Fatalf("DeleteAccount(d1): %v", err)
	}
	if _, found, _ := s.GetAccount(d2); !found {
		t.Error("deleting one device removed the other device's account")
	}
	if c, found, _ := s.GetCollection(d2, "1"); !found || c.SyncKey != "keep" {
		t.Error("deleting one device removed the other device's collection")
	}
}

// --- GC: staleness reaping + cascade -------------------------------------

// TestGCStale_ReapsOldKeepsFresh pins the cutoff semantics and the return count.
func TestGCStale_ReapsOldKeepsFresh(t *testing.T) {
	s := newStore(t)
	old1 := store.AccountRef{DeviceID: "d1", Account: "old1@x"}
	old2 := store.AccountRef{DeviceID: "d2", Account: "old2@x"}
	fresh := store.AccountRef{DeviceID: "d3", Account: "fresh@x"}

	for _, r := range []store.AccountRef{old1, old2, fresh} {
		if err := s.PutAccount(sampleAccount(r.DeviceID, r.Account)); err != nil {
			t.Fatal(err)
		}
	}
	// Backdate the two "old" accounts well before the cutoff; leave fresh at now.
	past := time.Now().Add(-48 * time.Hour)
	if err := s.TouchAccount(old1, past); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchAccount(old2, past); err != nil {
		t.Fatal(err)
	}

	cutoff := time.Now().Add(-1 * time.Hour)
	n, err := s.GCStale(cutoff)
	if err != nil {
		t.Fatalf("GCStale: %v", err)
	}
	if n != 2 {
		t.Errorf("GCStale reaped %d, want 2", n)
	}
	if _, found, _ := s.GetAccount(old1); found {
		t.Error("old1 survived GC")
	}
	if _, found, _ := s.GetAccount(old2); found {
		t.Error("old2 survived GC")
	}
	if _, found, _ := s.GetAccount(fresh); !found {
		t.Error("fresh account was wrongly reaped")
	}
}

// TestGCStale_CascadesNoOrphans is the integrity invariant: reaping an account
// must take its entire dependent graph (hierarchy, collections, items) with it,
// while leaving a co-resident fresh account's graph completely untouched. An
// orphaned collection/item after GC is a real bug.
func TestGCStale_CascadesNoOrphans(t *testing.T) {
	s := newStore(t)
	stale := store.AccountRef{DeviceID: "old", Account: "stale@x"}
	fresh := store.AccountRef{DeviceID: "new", Account: "fresh@x"}

	for _, r := range []store.AccountRef{stale, fresh} {
		if err := s.PutAccount(sampleAccount(r.DeviceID, r.Account)); err != nil {
			t.Fatal(err)
		}
		if err := s.PutFolderHierarchy(r, store.FolderHierarchy{SyncKey: "k", Folders: []store.Folder{{ServerID: "1"}}}); err != nil {
			t.Fatal(err)
		}
		if err := s.PutCollection(r, store.Collection{CollectionID: "1", SyncKey: "k"}); err != nil {
			t.Fatal(err)
		}
		if err := s.PutCollection(r, store.Collection{CollectionID: "2", SyncKey: "k"}); err != nil {
			t.Fatal(err)
		}
		if err := s.PutItem(r, "1", store.Item{ServerID: "i1"}); err != nil {
			t.Fatal(err)
		}
		if err := s.PutItem(r, "1", store.Item{ServerID: "i2"}); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.TouchAccount(stale, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}

	n, err := s.GCStale(time.Now().Add(-1 * time.Hour))
	if err != nil {
		t.Fatalf("GCStale: %v", err)
	}
	if n != 1 {
		t.Fatalf("GCStale reaped %d, want 1", n)
	}

	// Stale account's whole graph must be gone — no orphans.
	if fh, found, _ := s.GetFolderHierarchy(stale); found {
		t.Errorf("orphaned hierarchy after GC: %+v", fh)
	}
	if cols, _ := s.ListCollections(stale); len(cols) != 0 {
		t.Errorf("orphaned collections after GC: %+v", cols)
	}
	var staleItems int
	_ = s.ForEachItem(stale, "1", func(store.Item) error { staleItems++; return nil })
	if staleItems != 0 {
		t.Errorf("orphaned items after GC: %d", staleItems)
	}

	// Fresh account's graph must be fully intact.
	if _, found, _ := s.GetFolderHierarchy(fresh); !found {
		t.Error("GC collateral: fresh hierarchy gone")
	}
	if cols, _ := s.ListCollections(fresh); len(cols) != 2 {
		t.Errorf("GC collateral: fresh collections = %d, want 2", len(cols))
	}
	var freshItems int
	_ = s.ForEachItem(fresh, "1", func(store.Item) error { freshItems++; return nil })
	if freshItems != 2 {
		t.Errorf("GC collateral: fresh items = %d, want 2", freshItems)
	}
}

// TestGCStale_BoundaryIsStrictlyBefore: an account whose LastSeen == cutoff is
// NOT stale (the code uses Before, a strict inequality). Pin that boundary so a
// future refactor to <= is caught.
func TestGCStale_BoundaryIsStrictlyBefore(t *testing.T) {
	s := newStore(t)
	ref := store.AccountRef{DeviceID: "d", Account: "edge@x"}
	if err := s.PutAccount(sampleAccount(ref.DeviceID, ref.Account)); err != nil {
		t.Fatal(err)
	}
	cutoff := time.Now().Add(-1 * time.Hour).UTC()
	if err := s.TouchAccount(ref, cutoff); err != nil { // exactly on the boundary
		t.Fatal(err)
	}
	n, err := s.GCStale(cutoff)
	if err != nil {
		t.Fatalf("GCStale: %v", err)
	}
	if n != 0 {
		t.Errorf("account exactly at cutoff was reaped (n=%d); Before should be strict", n)
	}
	if _, found, _ := s.GetAccount(ref); !found {
		t.Error("boundary account wrongly removed")
	}
}

func TestGCStale_EmptyStore(t *testing.T) {
	s := newStore(t)
	n, err := s.GCStale(time.Now())
	if err != nil {
		t.Fatalf("GCStale on empty store: %v", err)
	}
	if n != 0 {
		t.Errorf("GCStale on empty store reaped %d, want 0", n)
	}
}
