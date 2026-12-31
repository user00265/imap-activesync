// Package store is the bbolt-backed persistence for EAS sync state: registered
// (device, account) pairs, the folder hierarchy sync key, per-collection sync
// keys, and per-item state used to compute Sync deltas. It also reaps stale
// devices/accounts so abandoned registrations don't accumulate.
//
// Keys are 0x00-joined component paths; no component (device id, account,
// collection id, server id) contains a NUL, so the joins are unambiguous and
// support prefix scans. Values are JSON. The on-disk layout is versioned via
// the meta bucket; evolve it forward rather than repurposing existing shapes.
package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.etcd.io/bbolt"

	"imap-activesync/internal/logger"
)

const schemaVersion = 1

// Bucket names.
var (
	bucketMeta        = []byte("meta")
	bucketAccounts    = []byte("accounts")
	bucketFolderHier  = []byte("folderhier")
	bucketCollections = []byte("collections")
	bucketItems       = []byte("items")
	bucketContacts    = []byte("contacts")
)

var allBuckets = [][]byte{bucketMeta, bucketAccounts, bucketFolderHier, bucketCollections, bucketItems, bucketContacts}

// AccountRef identifies a registered (device, account) pair — the unit of
// isolation. The same physical device with multiple accounts yields multiple
// refs sharing DeviceID.
type AccountRef struct {
	DeviceID string
	Account  string // user@domain.ext
}

// Account is the stored registration record for an AccountRef.
type Account struct {
	DeviceID        string    `json:"device_id"`
	DeviceType      string    `json:"device_type"`
	Account         string    `json:"account"`
	ProtocolVersion string    `json:"protocol_version"`
	PolicyKey       uint32    `json:"policy_key"`
	FirstSeen       time.Time `json:"first_seen"`
	LastSeen        time.Time `json:"last_seen"`
}

// Ref returns the AccountRef for this account.
func (a Account) Ref() AccountRef { return AccountRef{DeviceID: a.DeviceID, Account: a.Account} }

// Folder is one entry in an account's EAS folder hierarchy, mapped to an IMAP
// mailbox.
type Folder struct {
	ServerID    string `json:"server_id"`
	ParentID    string `json:"parent_id"`
	DisplayName string `json:"display_name"`
	Type        int    `json:"type"`
	Mailbox     string `json:"mailbox"`
}

// FolderHierarchy is the per-account folder list plus its FolderSync key.
// NextID is a strictly monotonic high-water mark so deleted folder ServerIDs
// are never recycled onto newly created folders.
type FolderHierarchy struct {
	SyncKey string   `json:"sync_key"`
	NextID  int      `json:"next_id,omitempty"`
	Folders []Folder `json:"folders"`
}

// Collection is the per-(account, collection) Sync state.
//
// Mail collections sync via the IMAP server's own change-tracking (CONDSTORE/
// QRESYNC, RFC 7162) and store only a compact cursor here — no per-message rows.
// HighestModSeq is the MODSEQ watermark; ModSeqCursorUID is the last UID sent
// when an incremental window splits a tied MODSEQ (0 when aligned on a MODSEQ
// boundary); HighestSentUID is the largest UID the device has been told about
// (so a CHANGEDSINCE result is split into adds vs. flag changes);
// BackfillCursorUID/BackfillDone track the newest-first initial paging;
// FilterDays records the device's sync window (a change forces a re-backfill).
// DAV collections ignore these and keep per-item rows.
type Collection struct {
	CollectionID      string   `json:"collection_id"`
	Mailbox           string   `json:"mailbox"`
	SyncKey           string   `json:"sync_key"`
	UIDValidity       uint32   `json:"uid_validity"`
	HighestModSeq     uint64   `json:"highest_mod_seq,omitempty"`
	ModSeqCursorUID   uint32   `json:"modseq_cursor_uid,omitempty"`
	HighestSentUID    uint32   `json:"highest_sent_uid,omitempty"`
	BackfillCursorUID uint32   `json:"backfill_cursor_uid,omitempty"`
	BackfillDone      bool     `json:"backfill_done,omitempty"`
	FilterDays        int      `json:"filter_days,omitempty"`
	SupportedFields   []string `json:"supported_fields,omitempty"`
	PendingDeletes    []uint32 `json:"pending_deletes,omitempty"`
}

// Item is the last-synced state of one item, used to detect Add/Change/Delete
// on the next Sync. IMAP-backed items use UID/Read/Flagged; DAV-backed items
// (Contacts/Calendar) use Href/ETag.
type Item struct {
	ServerID string `json:"server_id"`
	UID      uint32 `json:"uid,omitempty"`
	Read     bool   `json:"read,omitempty"`
	Flagged  bool   `json:"flagged,omitempty"`
	Href     string `json:"href,omitempty"`
	ETag     string `json:"etag,omitempty"`
}

// Store is the bbolt database handle.
//
// DEFERRED IDEA — central serialized write-behind + coalescing layer:
// A future direction is to front bbolt with a single owner goroutine and an
// in-memory write queue: callers enqueue and return fast (write-behind), the owner
// drains and batch-commits, and a queued-but-unwritten write is COALESCED when a
// newer write to the same key supersedes it (e.g. a counter 3→4 drops the pending
// 3). It would also serve reads as an overlay (read-your-writes) for queued values.
//
// NOT done now, on purpose: the per-item fsync storm that motivated it is already
// solved — mail sync is stateless (QRESYNC) and CommitSync writes a whole Sync step
// in ONE transaction; the only per-request fsync left (the LastSeen bump) is
// coalesced in internal/account/manager.go (shouldPersistAccount). Revisit a full
// write-behind layer only if store traffic grows enough to justify its costs
// (durability crash-window from acking before fsync, the read overlay, coalescing
// correctness vs CommitSync's atomic multi-key batch, and back-pressure).
type Store struct {
	db  *bbolt.DB
	log *logger.Logger
}

// Open opens (creating if needed) the bbolt database at path and ensures the
// buckets and schema version exist.
func Open(path string, log *logger.Logger) (*Store, error) {
	db, err := bbolt.Open(path, 0o600, &bbolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	s := &Store{db: db, log: log}
	if err := s.init(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) init() error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		for _, name := range allBuckets {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return fmt.Errorf("store: bucket %s: %w", name, err)
			}
		}
		meta := tx.Bucket(bucketMeta)
		if meta.Get([]byte("schema")) == nil {
			return meta.Put([]byte("schema"), []byte(strconv.Itoa(schemaVersion)))
		}
		return nil
	})
}

// Close flushes and closes the database.
func (s *Store) Close() error { return s.db.Close() }

// --- Accounts -------------------------------------------------------------

// PutAccount inserts or updates an account, preserving FirstSeen on update and
// stamping LastSeen to now.
func (s *Store) PutAccount(a Account) error {
	now := time.Now().UTC()
	a.LastSeen = now
	return s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketAccounts)
		key := accountKey(a.Ref())
		if existing := b.Get(key); existing != nil {
			var prev Account
			if err := json.Unmarshal(existing, &prev); err == nil && !prev.FirstSeen.IsZero() {
				a.FirstSeen = prev.FirstSeen
			}
		}
		if a.FirstSeen.IsZero() {
			a.FirstSeen = now
		}
		return putJSON(b, key, a)
	})
}

// GetAccount returns the account for ref, and whether it exists.
func (s *Store) GetAccount(ref AccountRef) (Account, bool, error) {
	var a Account
	found, err := s.getJSON(bucketAccounts, accountKey(ref), &a)
	return a, found, err
}

// TouchAccount updates LastSeen for ref to t; it is a no-op if ref is unknown.
func (s *Store) TouchAccount(ref AccountRef, t time.Time) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketAccounts)
		key := accountKey(ref)
		raw := b.Get(key)
		if raw == nil {
			return nil
		}
		var a Account
		if err := json.Unmarshal(raw, &a); err != nil {
			return fmt.Errorf("store: decode account: %w", err)
		}
		a.LastSeen = t.UTC()
		return putJSON(b, key, a)
	})
}

// ListAccounts returns every registered account.
func (s *Store) ListAccounts() ([]Account, error) {
	var out []Account
	err := s.db.View(func(tx *bbolt.Tx) error {
		return tx.Bucket(bucketAccounts).ForEach(func(_, v []byte) error {
			var a Account
			if err := json.Unmarshal(v, &a); err != nil {
				return fmt.Errorf("store: decode account: %w", err)
			}
			out = append(out, a)
			return nil
		})
	})
	return out, err
}

// DeleteAccount removes an account and all of its sync state.
func (s *Store) DeleteAccount(ref AccountRef) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		return deleteAccountTx(tx, ref)
	})
}

// GCStale deletes every account whose LastSeen is before olderThan, along with
// all of its sync state, and returns how many were removed.
func (s *Store) GCStale(olderThan time.Time) (int, error) {
	var stale []AccountRef
	err := s.db.View(func(tx *bbolt.Tx) error {
		return tx.Bucket(bucketAccounts).ForEach(func(_, v []byte) error {
			var a Account
			if err := json.Unmarshal(v, &a); err != nil {
				return fmt.Errorf("store: decode account: %w", err)
			}
			if a.LastSeen.Before(olderThan) {
				stale = append(stale, a.Ref())
			}
			return nil
		})
	})
	if err != nil {
		return 0, err
	}
	if len(stale) == 0 {
		return 0, nil
	}
	err = s.db.Update(func(tx *bbolt.Tx) error {
		for _, ref := range stale {
			if err := deleteAccountTx(tx, ref); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if s.log != nil {
		s.log.Notice("reaped stale accounts", "count", len(stale), "older_than", olderThan)
	}
	return len(stale), nil
}

func deleteAccountTx(tx *bbolt.Tx, ref AccountRef) error {
	if err := tx.Bucket(bucketAccounts).Delete(accountKey(ref)); err != nil {
		return err
	}
	if err := tx.Bucket(bucketFolderHier).Delete(accountKey(ref)); err != nil {
		return err
	}
	prefix := accountPrefix(ref)
	if err := deletePrefix(tx.Bucket(bucketCollections), prefix); err != nil {
		return err
	}
	return deletePrefix(tx.Bucket(bucketItems), prefix)
}

// --- Folder hierarchy -----------------------------------------------------

// PutFolderHierarchy stores the folder hierarchy and its sync key for ref.
func (s *Store) PutFolderHierarchy(ref AccountRef, fh FolderHierarchy) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		return putJSON(tx.Bucket(bucketFolderHier), accountKey(ref), fh)
	})
}

// GetFolderHierarchy returns the folder hierarchy for ref, and whether it
// exists.
func (s *Store) GetFolderHierarchy(ref AccountRef) (FolderHierarchy, bool, error) {
	var fh FolderHierarchy
	found, err := s.getJSON(bucketFolderHier, accountKey(ref), &fh)
	return fh, found, err
}

// --- Collections ----------------------------------------------------------

// PutCollection stores per-collection Sync state.
func (s *Store) PutCollection(ref AccountRef, c Collection) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		return putJSON(tx.Bucket(bucketCollections), collectionKey(ref, c.CollectionID), c)
	})
}

// GetCollection returns the Sync state for one collection, and whether it
// exists.
func (s *Store) GetCollection(ref AccountRef, collectionID string) (Collection, bool, error) {
	var c Collection
	found, err := s.getJSON(bucketCollections, collectionKey(ref, collectionID), &c)
	return c, found, err
}

// ListCollections returns every collection state for ref.
func (s *Store) ListCollections(ref AccountRef) ([]Collection, error) {
	var out []Collection
	err := s.db.View(func(tx *bbolt.Tx) error {
		return forEachPrefix(tx.Bucket(bucketCollections), accountPrefix(ref), func(_, v []byte) error {
			var c Collection
			if err := json.Unmarshal(v, &c); err != nil {
				return fmt.Errorf("store: decode collection: %w", err)
			}
			out = append(out, c)
			return nil
		})
	})
	return out, err
}

// DeleteCollection removes a collection's Sync state and all of its stored
// items in one transaction (used when a folder is removed from the hierarchy).
func (s *Store) DeleteCollection(ref AccountRef, collectionID string) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		if err := tx.Bucket(bucketCollections).Delete(collectionKey(ref, collectionID)); err != nil {
			return err
		}
		return deletePrefix(tx.Bucket(bucketItems), itemPrefix(ref, collectionID))
	})
}

// --- Items ----------------------------------------------------------------

// PutItem stores the last-synced state of one message.
func (s *Store) PutItem(ref AccountRef, collectionID string, it Item) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		return putJSON(tx.Bucket(bucketItems), itemKey(ref, collectionID, it.ServerID), it)
	})
}

// GetItem returns one item's stored state, and whether it exists.
func (s *Store) GetItem(ref AccountRef, collectionID, serverID string) (Item, bool, error) {
	var it Item
	found, err := s.getJSON(bucketItems, itemKey(ref, collectionID, serverID), &it)
	return it, found, err
}

// DeleteItem removes one item's stored state.
func (s *Store) DeleteItem(ref AccountRef, collectionID, serverID string) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		return tx.Bucket(bucketItems).Delete(itemKey(ref, collectionID, serverID))
	})
}

// CommitSync persists one Sync step's whole result — every item add/change, every
// delete, and the collection's new sync key — in a SINGLE bbolt transaction.
//
// Each db.Update fsyncs on commit; committing a windowed Sync's ~WindowSize item
// writes individually means one fsync per item, which on storage with a slow
// fsync turns a sub-second batch into seconds (the per-item PutItem loop did
// exactly this). Folding them into one transaction is both far faster (one fsync)
// and atomic: the items a sync key accounts for advance together with the key, so
// a crash mid-commit can never leave the key ahead of the item state.
func (s *Store) CommitSync(ref AccountRef, coll Collection, puts []Item, deletes []string) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		items := tx.Bucket(bucketItems)
		for _, sid := range deletes {
			if err := items.Delete(itemKey(ref, coll.CollectionID, sid)); err != nil {
				return err
			}
		}
		for _, it := range puts {
			if err := putJSON(items, itemKey(ref, coll.CollectionID, it.ServerID), it); err != nil {
				return err
			}
		}
		return putJSON(tx.Bucket(bucketCollections), collectionKey(ref, coll.CollectionID), coll)
	})
}

// ClearItems removes all stored item state for one collection (used when a
// collection is re-primed or its UIDVALIDITY changed).
func (s *Store) ClearItems(ref AccountRef, collectionID string) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		return deletePrefix(tx.Bucket(bucketItems), itemPrefix(ref, collectionID))
	})
}

// ForEachItem calls fn for every stored item in one collection.
func (s *Store) ForEachItem(ref AccountRef, collectionID string, fn func(Item) error) error {
	return s.db.View(func(tx *bbolt.Tx) error {
		return forEachPrefix(tx.Bucket(bucketItems), itemPrefix(ref, collectionID), func(_, v []byte) error {
			var it Item
			if err := json.Unmarshal(v, &it); err != nil {
				return fmt.Errorf("store: decode item: %w", err)
			}
			return fn(it)
		})
	})
}

// --- helpers --------------------------------------------------------------

const sep = "\x00"

func accountKey(ref AccountRef) []byte {
	return []byte(ref.DeviceID + sep + ref.Account)
}

func accountPrefix(ref AccountRef) []byte {
	return []byte(ref.DeviceID + sep + ref.Account + sep)
}

func collectionKey(ref AccountRef, collectionID string) []byte {
	return []byte(strings.Join([]string{ref.DeviceID, ref.Account, collectionID}, sep))
}

func itemKey(ref AccountRef, collectionID, serverID string) []byte {
	return []byte(strings.Join([]string{ref.DeviceID, ref.Account, collectionID, serverID}, sep))
}

func itemPrefix(ref AccountRef, collectionID string) []byte {
	return []byte(strings.Join([]string{ref.DeviceID, ref.Account, collectionID, ""}, sep))
}

func (s *Store) getJSON(bucket, key []byte, out any) (bool, error) {
	found := false
	err := s.db.View(func(tx *bbolt.Tx) error {
		raw := tx.Bucket(bucket).Get(key)
		if raw == nil {
			return nil
		}
		found = true
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("store: decode %s: %w", bucket, err)
		}
		return nil
	})
	return found, err
}

func putJSON(b *bbolt.Bucket, key []byte, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("store: encode: %w", err)
	}
	return b.Put(key, raw)
}

func forEachPrefix(b *bbolt.Bucket, prefix []byte, fn func(k, v []byte) error) error {
	c := b.Cursor()
	for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
		if err := fn(k, v); err != nil {
			return err
		}
	}
	return nil
}

func deletePrefix(b *bbolt.Bucket, prefix []byte) error {
	c := b.Cursor()
	for k, _ := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, _ = c.Next() {
		if err := c.Delete(); err != nil {
			return err
		}
	}
	return nil
}
