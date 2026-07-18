package store

import (
	"encoding/json"
	"strings"
	"time"

	"go.etcd.io/bbolt"
)

// contactMaxAge is the time after which an uncontacted entry is reaped.
const contactMaxAge = 365 * 24 * time.Hour

// Contact source quality: sent-derived names are more authoritative than
// received-derived names because the user deliberately chose the display name.
const (
	ContactSourceReceived = 0 // learned from incoming From header
	ContactSourceSent     = 1 // learned from outgoing To/Cc/Bcc header
)

// Contact is a learned address-book entry populated passively from the user's
// mail stream. The same address seen on multiple devices shares one entry
// (keyed by account, not by device).
type Contact struct {
	Email       string    `json:"email"`
	DisplayName string    `json:"display_name,omitempty"`
	Source      int       `json:"source"` // ContactSourceReceived or ContactSourceSent
	LastSeen    time.Time `json:"last_seen"`
}

// UpsertContact inserts or refreshes a learned contact for the given account
// login. LastSeen is always updated. DisplayName is overwritten only when the
// incoming source is at least as authoritative as the stored one (sent wins
// over received; within the same source level, a non-empty new name wins).
func (s *Store) UpsertContact(account string, c Contact) error {
	c.Email = strings.ToLower(strings.TrimSpace(c.Email))
	if c.Email == "" || !strings.ContainsRune(c.Email, '@') {
		return nil
	}
	c.LastSeen = time.Now().UTC()
	return s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketContacts)
		key := contactKey(account, c.Email)
		if raw := b.Get(key); raw != nil {
			var prev Contact
			if err := json.Unmarshal(raw, &prev); err == nil {
				// Preserve the higher-quality name: sent overrides received; within
				// the same source, keep the existing name if the new one is empty.
				if c.Source < prev.Source || (c.Source == prev.Source && c.DisplayName == "") {
					c.DisplayName = prev.DisplayName
				}
				if c.Source < prev.Source {
					c.Source = prev.Source
				}
			}
		}
		return putJSON(b, key, c)
	})
}

// LookupContacts searches the contact store for account. query is matched
// case-insensitively as a substring against both the email address and the
// display name. Returns up to limit entries (0 = all matches).
func (s *Store) LookupContacts(account, query string, limit int) ([]Contact, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []Contact
	err := s.db.View(func(tx *bbolt.Tx) error {
		prefix := contactPrefix(account)
		return forEachPrefix(tx.Bucket(bucketContacts), prefix, func(_, v []byte) error {
			if limit > 0 && len(out) >= limit {
				return nil
			}
			var c Contact
			if json.Unmarshal(v, &c) == nil {
				if q == "" || contactMatches(c, q) {
					out = append(out, c)
				}
			}
			return nil
		})
	})
	return out, err
}

// GCStaleContacts deletes contacts for account whose LastSeen is older than
// contactMaxAge before now. Returns the number removed.
func (s *Store) GCStaleContacts(account string, now time.Time) (int, error) {
	cutoff := now.UTC().Add(-contactMaxAge)
	var stale [][]byte
	err := s.db.View(func(tx *bbolt.Tx) error {
		prefix := contactPrefix(account)
		return forEachPrefix(tx.Bucket(bucketContacts), prefix, func(k, v []byte) error {
			var c Contact
			if err := json.Unmarshal(v, &c); err != nil || c.LastSeen.Before(cutoff) {
				cp := make([]byte, len(k))
				copy(cp, k)
				stale = append(stale, cp)
			}
			return nil
		})
	})
	if err != nil || len(stale) == 0 {
		return 0, err
	}
	err = s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket(bucketContacts)
		for _, k := range stale {
			if err := b.Delete(k); err != nil {
				return err
			}
		}
		return nil
	})
	return len(stale), err
}

func contactMatches(c Contact, q string) bool {
	return strings.Contains(strings.ToLower(c.Email), q) ||
		strings.Contains(strings.ToLower(c.DisplayName), q)
}

func contactKey(account, email string) []byte {
	return []byte(account + sep + strings.ToLower(email))
}

func contactPrefix(account string) []byte {
	return []byte(account + sep)
}
