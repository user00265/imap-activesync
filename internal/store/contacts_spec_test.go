package store_test

import (
	"testing"
	"time"

	"imap-activesync/internal/store"
)

// TestContacts_PrecedenceLookupAndGC verifies learned contact upsert source
// precedence (sent wins over received), case-insensitive lookup with limits,
// per-account isolation, stale reaping, and graceful handling of junk inputs.
func TestContacts_PrecedenceLookupAndGC(t *testing.T) {
	s := newStore(t)

	// Received contact inserts cleanly; mixed-case + whitespace email is normalized.
	if err := s.UpsertContact("alice", store.Contact{
		Email:       "  Bob@Example.COM ",
		DisplayName: "Bob From Header",
		Source:      store.ContactSourceReceived,
	}); err != nil {
		t.Fatalf("UpsertContact(received): %v", err)
	}

	// Sent contact overrides received display name and upgrades source.
	if err := s.UpsertContact("alice", store.Contact{
		Email:       "bob@example.com",
		DisplayName: "Bob Preferred",
		Source:      store.ContactSourceSent,
	}); err != nil {
		t.Fatalf("UpsertContact(sent): %v", err)
	}

	// A later received contact must NOT overwrite the higher-quality sent name.
	if err := s.UpsertContact("alice", store.Contact{
		Email:       "bob@example.com",
		DisplayName: "Downgraded Name",
		Source:      store.ContactSourceReceived,
	}); err != nil {
		t.Fatalf("UpsertContact(received after sent): %v", err)
	}

	// A sent contact with an empty name must preserve the existing sent name.
	if err := s.UpsertContact("alice", store.Contact{
		Email:  "bob@example.com",
		Source: store.ContactSourceSent,
	}); err != nil {
		t.Fatalf("UpsertContact(empty sent name): %v", err)
	}

	// Account isolation: carol's contacts must not bleed into alice's lookups.
	if err := s.UpsertContact("carol", store.Contact{
		Email:       "bob@example.com",
		DisplayName: "Carol's Bob",
		Source:      store.ContactSourceSent,
	}); err != nil {
		t.Fatalf("UpsertContact(carol): %v", err)
	}

	got, err := s.LookupContacts("alice", "PREFERRED", 0)
	if err != nil {
		t.Fatalf("LookupContacts: %v", err)
	}
	if len(got) != 1 || got[0].Email != "bob@example.com" || got[0].DisplayName != "Bob Preferred" {
		t.Fatalf("LookupContacts(alice) = %+v, want Bob Preferred", got)
	}

	// Junk inputs: empty email and email without '@' are ignored without error.
	for _, bad := range []string{"", "   ", "not-an-email"} {
		if err := s.UpsertContact("alice", store.Contact{Email: bad, DisplayName: "Junk"}); err != nil {
			t.Errorf("UpsertContact(%q) returned error: %v", bad, err)
		}
	}
	if all, err := s.LookupContacts("alice", "", 0); err != nil || len(all) != 1 {
		t.Errorf("junk upserts polluted store: %+v (err=%v)", all, err)
	}

	// Limit caps returned rows.
	if err := s.UpsertContact("alice", store.Contact{Email: "second@example.com", DisplayName: "Second"}); err != nil {
		t.Fatal(err)
	}
	if limited, err := s.LookupContacts("alice", "", 1); err != nil || len(limited) != 1 {
		t.Errorf("LookupContacts(limit=1) = %d, want 1 (err=%v)", len(limited), err)
	}

	// GCStaleContacts keeps fresh contacts now, and reaps them once >365d old.
	if reaped, err := s.GCStaleContacts("alice", time.Now().UTC()); err != nil || reaped != 0 {
		t.Errorf("GCStaleContacts(now) = (%d, %v), want (0, nil)", reaped, err)
	}
	future := time.Now().UTC().Add(366 * 24 * time.Hour)
	if reaped, err := s.GCStaleContacts("alice", future); err != nil || reaped != 2 {
		t.Errorf("GCStaleContacts(+366d) = (%d, %v), want (2, nil)", reaped, err)
	}
	if remaining, err := s.LookupContacts("alice", "", 0); err != nil || len(remaining) != 0 {
		t.Errorf("alice contacts after GC = %+v, want empty", remaining)
	}
	// Carol's contacts must remain untouched.
	if carol, err := s.LookupContacts("carol", "", 0); err != nil || len(carol) != 1 {
		t.Errorf("carol contacts affected by alice GC: %+v", carol)
	}
	// GC on an unknown account is a clean no-op.
	if reaped, err := s.GCStaleContacts("nobody", future); err != nil || reaped != 0 {
		t.Errorf("GCStaleContacts(nobody) = (%d, %v), want (0, nil)", reaped, err)
	}
}
