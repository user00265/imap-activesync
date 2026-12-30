package eas_test

import (
	"strconv"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for ResolveRecipients ([MS-ASCMD] 2.2.1.15): exact
// email resolution, partial name matching (single, ambiguous, capped, not
// found), learned-contact enrichment, and rejection/graceful handling of junk.

func resolveReq(maxAmbiguous string, tos ...string) *wbxml.Element {
	root := wbxml.Node(wbxml.TagResolveRecipientsResolveRecipients)
	for _, to := range tos {
		root.Append(wbxml.Text(wbxml.TagResolveRecipientsTo, to))
	}
	if maxAmbiguous != "" {
		root.Append(wbxml.Node(wbxml.TagResolveRecipientsOptions,
			wbxml.Text(wbxml.TagResolveRecipientsMaxAmbiguousRecipients, maxAmbiguous)))
	}
	return root
}

// TestResolveRecipients_ExactAmbiguousAndNotFound verifies Status 1 (resolved),
// Status 2 (ambiguous, capped by MaxAmbiguousRecipients), Status 3 (not found),
// and display-name enrichment from GAL and learned contacts.
func TestResolveRecipients_ExactAmbiguousAndNotFound(t *testing.T) {
	h, coll := contactsHarness(t)
	key := h.prime(coll)
	_ = h.syncCollection(coll, key,
		wbxml.Node(wbxml.TagAirSyncAdd,
			wbxml.Text(wbxml.TagAirSyncClientId, "a1"),
			contactAppData(
				wbxml.TagContactsFirstName, "Alice",
				wbxml.TagContactsLastName, "One",
				wbxml.TagContactsEmail1Address, "alice1@example.com",
			)),
		wbxml.Node(wbxml.TagAirSyncAdd,
			wbxml.Text(wbxml.TagAirSyncClientId, "a2"),
			contactAppData(
				wbxml.TagContactsFirstName, "Alice",
				wbxml.TagContactsLastName, "Two",
				wbxml.TagContactsEmail1Address, "alice2@example.com",
			)),
		wbxml.Node(wbxml.TagAirSyncAdd,
			wbxml.Text(wbxml.TagAirSyncClientId, "a3"),
			contactAppData(
				wbxml.TagContactsFirstName, "Alice",
				wbxml.TagContactsLastName, "Three",
				wbxml.TagContactsEmail1Address, "alice3@example.com",
			)),
		wbxml.Node(wbxml.TagAirSyncAdd,
			wbxml.Text(wbxml.TagAirSyncClientId, "b1"),
			contactAppData(
				wbxml.TagContactsFirstName, "Bob",
				wbxml.TagContactsLastName, "Unique",
				wbxml.TagContactsEmail1Address, "bob@example.com",
			)),
	)

	// Multi-To request exercising exact, single-partial, ambiguous (capped at 2),
	// unknown exact address (still resolved per EAS), and partial miss.
	resp := h.post("ResolveRecipients", resolveReq("2",
		"bob@example.com",
		"Bob Unique",
		"Alice",
		"stranger@outside.test",
		"nonexistent-person",
	))
	if st := resp.ChildText(wbxml.TagResolveRecipientsStatus); st != "1" {
		t.Fatalf("ResolveRecipients top Status = %q, want 1", st)
	}
	blocks := resp.ChildrenWith(wbxml.TagResolveRecipientsResponse)
	if len(blocks) != 5 {
		t.Fatalf("ResolveRecipients responses = %d, want 5", len(blocks))
	}

	// 0: exact email enriched with GAL display name.
	if st := blocks[0].ChildText(wbxml.TagResolveRecipientsStatus); st != "1" {
		t.Errorf("exact known email Status = %q, want 1", st)
	}
	if name := blocks[0].Child(wbxml.TagResolveRecipientsRecipient).ChildText(wbxml.TagResolveRecipientsDisplayName); name != "Bob Unique" {
		t.Errorf("exact known email DisplayName = %q, want Bob Unique", name)
	}

	// 1: unique partial name -> Status 1, 1 recipient.
	if st := blocks[1].ChildText(wbxml.TagResolveRecipientsStatus); st != "1" {
		t.Errorf("unique partial Status = %q, want 1", st)
	}
	if cnt := blocks[1].ChildText(wbxml.TagResolveRecipientsRecipientCount); cnt != "1" {
		t.Errorf("unique partial RecipientCount = %q, want 1", cnt)
	}

	// 2: ambiguous partial ("Alice" matches 3) capped by MaxAmbiguousRecipients=2 -> Status 2.
	if st := blocks[2].ChildText(wbxml.TagResolveRecipientsStatus); st != "2" {
		t.Errorf("ambiguous partial Status = %q, want 2", st)
	}
	if got := len(blocks[2].ChildrenWith(wbxml.TagResolveRecipientsRecipient)); got != 2 {
		t.Errorf("ambiguous recipients = %d, want 2 (capped)", got)
	}
	if cnt := blocks[2].ChildText(wbxml.TagResolveRecipientsRecipientCount); cnt != strconv.Itoa(2) {
		t.Errorf("ambiguous RecipientCount = %q, want 2", cnt)
	}

	// 3: unknown exact email -> Status 1 with bare address as display name.
	if st := blocks[3].ChildText(wbxml.TagResolveRecipientsStatus); st != "1" {
		t.Errorf("unknown exact email Status = %q, want 1", st)
	}
	if name := blocks[3].Child(wbxml.TagResolveRecipientsRecipient).ChildText(wbxml.TagResolveRecipientsDisplayName); name != "stranger@outside.test" {
		t.Errorf("unknown exact email DisplayName = %q, want bare address", name)
	}

	// 4: partial miss -> Status 3 (not found), no Recipient children.
	if st := blocks[4].ChildText(wbxml.TagResolveRecipientsStatus); st != "3" {
		t.Errorf("partial miss Status = %q, want 3", st)
	}
	if recs := blocks[4].ChildrenWith(wbxml.TagResolveRecipientsRecipient); len(recs) != 0 {
		t.Errorf("partial miss returned %d recipients, want 0", len(recs))
	}
}

// TestResolveRecipients_RejectsMalformedAndHandlesJunk verifies wrong root tag
// returns Status 5 ([MS-ASCMD] 2.2.3.177.12), and junk MaxAmbiguousRecipients
// or hostile query strings behave gracefully without HTTP 500.
func TestResolveRecipients_RejectsMalformedAndHandlesJunk(t *testing.T) {
	h := newHarness(t, harnessOpts{})

	badRoot := h.post("ResolveRecipients", wbxml.Node(wbxml.TagSearchSearch))
	if st := badRoot.ChildText(wbxml.TagResolveRecipientsStatus); st != "5" {
		t.Errorf("wrong root Status = %q, want 5 (protocol error)", st)
	}

	for _, maxVal := range []string{"0", "-10", "notanumber"} {
		resp := h.post("ResolveRecipients", resolveReq(maxVal, "", "'; DROP TABLE contacts; --", "\t\r\n"))
		if st := resp.ChildText(wbxml.TagResolveRecipientsStatus); st != "1" {
			t.Errorf("junk MaxAmbiguousRecipients=%q Status = %q, want 1", maxVal, st)
		}
		blocks := resp.ChildrenWith(wbxml.TagResolveRecipientsResponse)
		if len(blocks) != 3 {
			t.Fatalf("responses = %d, want 3", len(blocks))
		}
		for i, b := range blocks {
			if st := b.ChildText(wbxml.TagResolveRecipientsStatus); st != "3" {
				t.Errorf("junk query[%d] Status = %q, want 3 (not found)", i, st)
			}
		}
	}
}
