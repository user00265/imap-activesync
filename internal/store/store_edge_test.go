package store_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"imap-activesync/internal/logger"
	"imap-activesync/internal/store"
)

// --- SHIT DATA / EDGE: missing keys, empty stores ------------------------

// TestGetMissing_ReturnsZeroFalseNotError pins the contract that every getter
// on a missing key (and on an entirely empty store) yields (zero, false, nil) —
// "not found" is not an error and must never panic.
func TestGetMissing_ReturnsZeroFalseNotError(t *testing.T) {
	s := newStore(t)
	ref := store.AccountRef{DeviceID: "nobody", Account: "nobody@x"}

	if a, found, err := s.GetAccount(ref); found || err != nil || a != (store.Account{}) {
		t.Errorf("GetAccount(missing) = (%+v, %v, %v), want (zero,false,nil)", a, found, err)
	}
	if c, found, err := s.GetCollection(ref, "1"); found || err != nil || c.CollectionID != "" || c.SyncKey != "" {
		t.Errorf("GetCollection(missing) = (%+v, %v, %v), want (zero,false,nil)", c, found, err)
	}
	if it, found, err := s.GetItem(ref, "1", "X"); found || err != nil || it != (store.Item{}) {
		t.Errorf("GetItem(missing) = (%+v, %v, %v), want (zero,false,nil)", it, found, err)
	}
	fh, found, err := s.GetFolderHierarchy(ref)
	if found || err != nil || fh.SyncKey != "" || len(fh.Folders) != 0 {
		t.Errorf("GetFolderHierarchy(missing) = (%+v, %v, %v), want (zero,false,nil)", fh, found, err)
	}
}

// TestListAndForEachOnEmpty: enumerations over an empty store yield nothing and
// no error (and don't panic on a nil-ish result).
func TestListAndForEachOnEmpty(t *testing.T) {
	s := newStore(t)
	ref := store.AccountRef{DeviceID: "d", Account: "a@x"}

	if accs, err := s.ListAccounts(); err != nil || len(accs) != 0 {
		t.Errorf("ListAccounts(empty) = (%v, %v)", accs, err)
	}
	if cols, err := s.ListCollections(ref); err != nil || len(cols) != 0 {
		t.Errorf("ListCollections(empty) = (%v, %v)", cols, err)
	}
	called := false
	if err := s.ForEachItem(ref, "1", func(store.Item) error { called = true; return nil }); err != nil {
		t.Errorf("ForEachItem(empty): %v", err)
	}
	if called {
		t.Error("ForEachItem invoked callback on empty store")
	}
}

// TestDeleteMissing_NoErrorNoCollateral: deleting things that don't exist is a
// harmless no-op that leaves existing data alone.
func TestDeleteMissing_NoErrorNoCollateral(t *testing.T) {
	s := newStore(t)
	keep := store.AccountRef{DeviceID: "d", Account: "keep@x"}
	if err := s.PutAccount(sampleAccount(keep.DeviceID, keep.Account)); err != nil {
		t.Fatal(err)
	}
	if err := s.PutItem(keep, "1", store.Item{ServerID: "i"}); err != nil {
		t.Fatal(err)
	}

	ghost := store.AccountRef{DeviceID: "ghost", Account: "ghost@x"}
	if err := s.DeleteAccount(ghost); err != nil {
		t.Errorf("DeleteAccount(missing): %v", err)
	}
	if err := s.DeleteItem(keep, "1", "no-such-item"); err != nil {
		t.Errorf("DeleteItem(missing): %v", err)
	}
	if err := s.ClearItems(keep, "no-such-collection"); err != nil {
		t.Errorf("ClearItems(missing collection): %v", err)
	}

	if _, found, _ := s.GetAccount(keep); !found {
		t.Error("no-op deletes collaterally removed the kept account")
	}
	if _, found, _ := s.GetItem(keep, "1", "i"); !found {
		t.Error("no-op deletes collaterally removed the kept item")
	}
}

// --- SHIT DATA / EDGE: pathological keys ---------------------------------

// TestOddKeys_RoundTripAndIsolate feeds empty IDs, very long IDs, multibyte and
// punctuation-laden IDs through the full key path. Each must round-trip AND stay
// isolated from the others — proving the key encoding is unambiguous for hostile
// input. (NUL is deliberately excluded; the store documents NUL-free components
// as a precondition, and NUL would alias the separator.)
func TestOddKeys_RoundTripAndIsolate(t *testing.T) {
	s := newStore(t)
	longID := strings.Repeat("z", 4096)
	ids := []struct{ name, device, account, collection, server string }{
		{"empty-collection-and-server", "d", "a@x", "", ""},
		{"empty-device", "", "a@x", "c", "s"},
		{"very-long", "d", "a@x", longID, longID},
		{"unicode", "📱", "ünïcödé@dömäin.example", "コレクション", "serv✓er"},
		{"separators-as-data", "d", "a@x", "a:b:c", "x\ty z"},
		{"prefix-collision", "d", "a@x", "1", "10"}, // ensure "1" item ≠ "10" item scan-wise
	}

	for _, id := range ids {
		ref := store.AccountRef{DeviceID: id.device, Account: id.account}
		want := store.Item{ServerID: id.server, UID: 7, Href: id.name}
		if err := s.PutItem(ref, id.collection, want); err != nil {
			t.Fatalf("%s: PutItem: %v", id.name, err)
		}
	}
	for _, id := range ids {
		ref := store.AccountRef{DeviceID: id.device, Account: id.account}
		got, found, err := s.GetItem(ref, id.collection, id.server)
		if err != nil || !found {
			t.Errorf("%s: GetItem found=%v err=%v", id.name, found, err)
			continue
		}
		if got.Href != id.name {
			t.Errorf("%s: item identity leaked: got Href=%q want %q", id.name, got.Href, id.name)
		}
	}

	// Prefix-collision guard: collection "1" must not also enumerate items whose
	// collection starts with "1" (e.g. a hypothetical "10"). Verify ForEachItem
	// on collection "1" sees exactly the one item we stored there.
	ref := store.AccountRef{DeviceID: "d", Account: "a@x"}
	if err := s.PutItem(ref, "10", store.Item{ServerID: "s", Href: "in-ten"}); err != nil {
		t.Fatal(err)
	}
	var hrefs []string
	if err := s.ForEachItem(ref, "1", func(it store.Item) error { hrefs = append(hrefs, it.Href); return nil }); err != nil {
		t.Fatal(err)
	}
	for _, h := range hrefs {
		if h == "in-ten" {
			t.Errorf("ForEachItem(collection=1) leaked an item from collection 10: %v", hrefs)
		}
	}
}

// --- SHIT DATA / EDGE: bad open paths ------------------------------------

// TestOpen_BadPath: Open on an unusable path must return an error, not panic.
func TestOpen_BadPath(t *testing.T) {
	log := logger.New(logger.LevelError, "text")

	// A path whose parent directory does not exist cannot be created.
	missingParent := filepath.Join(t.TempDir(), "no-such-dir", "sync.db")
	if s, err := store.Open(missingParent, log); err == nil {
		_ = s.Close()
		t.Errorf("Open(%q) succeeded, want error", missingParent)
	}

	// A path that is a directory, not a file, cannot be opened as a bbolt DB.
	dir := t.TempDir()
	if s, err := store.Open(dir, log); err == nil {
		_ = s.Close()
		t.Errorf("Open(directory %q) succeeded, want error", dir)
	}
}

// TestOpen_NilLogger: a nil logger must be tolerated end-to-end. GCStale guards
// s.log != nil; exercise the path that would dereference it.
func TestOpen_NilLogger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sync.db")
	s, err := store.Open(path, nil)
	if err != nil {
		t.Fatalf("Open with nil logger: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	ref := store.AccountRef{DeviceID: "d", Account: "a@x"}
	if err := s.PutAccount(sampleAccount(ref.DeviceID, ref.Account)); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchAccount(ref, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n, err := s.GCStale(time.Now()); err != nil || n != 1 {
		t.Fatalf("GCStale with nil logger: n=%d err=%v", n, err)
	}
}

// TestOpen_TimesOutWhenLocked: bbolt takes an exclusive file lock. A second Open
// of the same path while the first holds it must fail (via the 5s timeout)
// rather than block forever or corrupt — confirms single-writer safety.
func TestOpen_TimesOutWhenLocked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sync.db")
	log := logger.New(logger.LevelError, "text")

	s1, err := store.Open(path, log)
	if err != nil {
		t.Fatalf("Open #1: %v", err)
	}
	defer func() { _ = s1.Close() }()

	done := make(chan error, 1)
	go func() {
		s2, err := store.Open(path, log)
		if err == nil {
			_ = s2.Close()
		}
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Error("second Open of a locked DB succeeded; expected a lock-timeout error")
		}
	case <-time.After(20 * time.Second): // generous: bbolt's own timeout is 5s
		t.Error("second Open neither returned nor timed out; possible deadlock")
	}
}

// --- CONCURRENCY ----------------------------------------------------------

// TestConcurrentPutGet hammers the store from several goroutines doing
// interleaved Put/Get/List across distinct and shared refs. Under -race this
// surfaces data races; functionally, every write must be observable and no read
// may see a torn/garbage value. bbolt serializes writers, so this asserts the
// store wrapper adds no unsafe shared state.
func TestConcurrentPutGet(t *testing.T) {
	s := newStore(t)

	const workers = 8
	const perWorker = 50

	var wg sync.WaitGroup
	errs := make(chan error, workers*perWorker)

	for w := range workers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			ref := store.AccountRef{
				DeviceID: fmt.Sprintf("dev-%d", w%3), // some shared devices
				Account:  fmt.Sprintf("user%d@x", w),
			}
			if err := s.PutAccount(sampleAccount(ref.DeviceID, ref.Account)); err != nil {
				errs <- err
				return
			}
			for i := range perWorker {
				col := fmt.Sprintf("c%d", i%4)
				it := store.Item{ServerID: fmt.Sprintf("s%d", i), UID: uint32(i)}
				if err := s.PutItem(ref, col, it); err != nil {
					errs <- err
					return
				}
				if got, found, err := s.GetItem(ref, col, it.ServerID); err != nil {
					errs <- err
					return
				} else if found && got.UID != it.UID {
					errs <- fmt.Errorf("torn read: got UID %d want %d", got.UID, it.UID)
					return
				}
				if _, err := s.ListCollections(ref); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}

	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent op failed: %v", err)
		}
	}

	// Sanity: every worker's account is present and exactly `workers` exist.
	accs, err := s.ListAccounts()
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	if len(accs) != workers {
		t.Errorf("after concurrent Puts, %d accounts, want %d", len(accs), workers)
	}
}

// TestConcurrentGCWhileWriting runs GCStale concurrently with writers to ensure
// the reap path doesn't race with concurrent Puts (writers are serialized by
// bbolt; this asserts no panic/corruption and a consistent final state).
func TestConcurrentGCWhileWriting(t *testing.T) {
	s := newStore(t)

	// Seed a fresh, always-kept account.
	keep := store.AccountRef{DeviceID: "keep", Account: "keep@x"}
	if err := s.PutAccount(sampleAccount(keep.DeviceID, keep.Account)); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var writerWG, gcWG sync.WaitGroup

	// Writer: continuously refreshes `keep` so it never goes stale. Runs until
	// signalled via stop.
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = s.TouchAccount(keep, time.Now())
			}
		}
	}()

	// GC runner: a bounded burst of reaps concurrent with the writer.
	gcWG.Add(1)
	go func() {
		defer gcWG.Done()
		for range 100 {
			if _, err := s.GCStale(time.Now().Add(-time.Hour)); err != nil {
				t.Errorf("GCStale: %v", err)
				return
			}
		}
	}()

	gcWG.Wait()     // bounded GC burst finishes first
	close(stop)     // then tell the writer to stop
	writerWG.Wait() // and reap the writer goroutine

	if _, found, err := s.GetAccount(keep); err != nil || !found {
		t.Errorf("continuously-touched account was reaped or errored: found=%v err=%v", found, err)
	}
}
