package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for Find (EAS 16.1, [MS-ASCMD] 2.2.1.9): mailbox and
// GAL search, range windowing, and rejection/graceful handling of malformed and
// junk requests.

func findMailboxReq(collID, freeText, rng string) *wbxml.Element {
	query := wbxml.Node(wbxml.TagFindQuery,
		wbxml.Text(wbxml.TagFindFreeText, freeText))
	if collID != "" {
		query.Append(wbxml.Text(wbxml.TagAirSyncCollectionId, collID))
	}
	mb := wbxml.Node(wbxml.TagFindMailBoxSearchCriterion, query)
	if rng != "" {
		mb.Append(wbxml.Node(wbxml.TagFindOptions,
			wbxml.Text(wbxml.TagFindRange, rng)))
	}
	return wbxml.Node(wbxml.TagFindFind,
		wbxml.Node(wbxml.TagFindExecuteSearch, mb))
}

func findGALReq(freeText, rng string) *wbxml.Element {
	gal := wbxml.Node(wbxml.TagFindGalSearchCriterion,
		wbxml.Node(wbxml.TagFindQuery,
			wbxml.Text(wbxml.TagFindFreeText, freeText)))
	if rng != "" {
		gal.Append(wbxml.Node(wbxml.TagFindOptions,
			wbxml.Text(wbxml.TagFindRange, rng)))
	}
	return wbxml.Node(wbxml.TagFindFind,
		wbxml.Node(wbxml.TagFindExecuteSearch, gal))
}

// TestFind_MailboxSearchAndWindowing verifies Find over Mailbox returns Status
// 1, Total, Range, LongId, CollectionId, and Properties, and respects Range.
func TestFind_MailboxSearchAndWindowing(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "Alpha needle 1", "body one")
	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "Alpha needle 2", "body two")
	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "Unrelated", "nothing here")

	resp := h.post("Find", findMailboxReq(inbox, "needle", "0-0"))
	if st := resp.ChildText(wbxml.TagFindStatus); st != "1" {
		t.Fatalf("Find(mailbox) Status = %q, want 1", st)
	}
	body := resp.Child(wbxml.TagFindResponse)
	if body == nil {
		t.Fatal("Find response missing <Response>")
	}
	if total := body.ChildText(wbxml.TagFindTotal); total != "2" {
		t.Errorf("Find Total = %q, want 2", total)
	}
	results := body.ChildrenWith(wbxml.TagFindResult)
	if len(results) != 1 {
		t.Fatalf("Find windowed results = %d, want 1 (Range 0-0)", len(results))
	}
	if got := body.ChildText(wbxml.TagFindRange); got != "0-0" {
		t.Errorf("Find Range = %q, want 0-0", got)
	}
	if results[0].ChildText(wbxml.TagSearchLongId) == "" {
		t.Error("Find Result missing LongId")
	}
	if got := results[0].ChildText(wbxml.TagAirSyncCollectionId); got != inbox {
		t.Errorf("Find Result CollectionId = %q, want %q", got, inbox)
	}
	if props := results[0].Child(wbxml.TagFindProperties); props == nil || props.ChildText(wbxml.TagEmailSubject) == "" {
		t.Error("Find Result missing Properties/Subject")
	}

	// Defaulting CollectionId to empty searches INBOX cleanly.
	defResp := h.post("Find", findMailboxReq("", "needle", ""))
	if st := defResp.ChildText(wbxml.TagFindStatus); st != "1" {
		t.Fatalf("Find(default inbox) Status = %q, want 1", st)
	}
	if total := defResp.Child(wbxml.TagFindResponse).ChildText(wbxml.TagFindTotal); total != "2" {
		t.Errorf("Find(default inbox) Total = %q, want 2", total)
	}
}

// TestFind_GALSearchReturnsMatches verifies Find over GAL matches CardDAV
// contacts and returns empty (Total 0, Status 1) for misses.
func TestFind_GALSearchReturnsMatches(t *testing.T) {
	h, coll := contactsHarness(t)
	key := h.prime(coll)
	_ = h.syncCollection(coll, key,
		wbxml.Node(wbxml.TagAirSyncAdd,
			wbxml.Text(wbxml.TagAirSyncClientId, "c1"),
			contactAppData(
				wbxml.TagContactsFirstName, "Alice",
				wbxml.TagContactsLastName, "Wonder",
				wbxml.TagContactsEmail1Address, "alice@example.com",
			)),
		wbxml.Node(wbxml.TagAirSyncAdd,
			wbxml.Text(wbxml.TagAirSyncClientId, "c2"),
			contactAppData(
				wbxml.TagContactsFirstName, "Bob",
				wbxml.TagContactsLastName, "Builder",
				wbxml.TagContactsEmail1Address, "bob@example.com",
			)),
	)

	resp := h.post("Find", findGALReq("alice", ""))
	if st := resp.ChildText(wbxml.TagFindStatus); st != "1" {
		t.Fatalf("Find(GAL) Status = %q, want 1", st)
	}
	body := resp.Child(wbxml.TagFindResponse)
	if total := body.ChildText(wbxml.TagFindTotal); total != "1" {
		t.Errorf("Find(GAL) Total = %q, want 1", total)
	}

	miss := h.post("Find", findGALReq("nobody-matches-this", ""))
	if st := miss.ChildText(wbxml.TagFindStatus); st != "1" {
		t.Fatalf("Find(GAL miss) Status = %q, want 1", st)
	}
	if total := miss.Child(wbxml.TagFindResponse).ChildText(wbxml.TagFindTotal); total != "0" {
		t.Errorf("Find(GAL miss) Total = %q, want 0", total)
	}
}

// TestFind_RejectsMalformedAndHandlesJunkRanges verifies the devil's-advocate
// paths: missing ExecuteSearch/Query/FreeText, unknown CollectionId, wrong root
// tag -> Status 2 ([MS-ASCMD] 2.2.3.177.6); junk/inverted/huge Ranges fall back
// gracefully without 500.
func TestFind_RejectsMalformedAndHandlesJunkRanges(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Target", "hello")

	rejects := []struct {
		name string
		req  *wbxml.Element
	}{
		{"wrong_root", wbxml.Node(wbxml.TagSearchSearch)},
		{"missing_execute_search", wbxml.Node(wbxml.TagFindFind)},
		{"empty_execute_search", wbxml.Node(wbxml.TagFindFind, wbxml.Node(wbxml.TagFindExecuteSearch))},
		{"missing_mailbox_query", wbxml.Node(wbxml.TagFindFind,
			wbxml.Node(wbxml.TagFindExecuteSearch, wbxml.Node(wbxml.TagFindMailBoxSearchCriterion)))},
		{"whitespace_freetext", findMailboxReq(inbox, "   \t\n ", "")},
		{"unknown_collection", findMailboxReq("99999", "Target", "")},
		{"missing_gal_query", wbxml.Node(wbxml.TagFindFind,
			wbxml.Node(wbxml.TagFindExecuteSearch, wbxml.Node(wbxml.TagFindGalSearchCriterion)))},
		{"empty_gal_freetext", findGALReq("   ", "")},
	}
	for _, tc := range rejects {
		t.Run(tc.name, func(t *testing.T) {
			resp := h.post("Find", tc.req)
			if st := resp.ChildText(wbxml.TagFindStatus); st != "2" {
				t.Errorf("Find(%s) Status = %q, want 2 (protocol error)", tc.name, st)
			}
		})
	}

	// Junk, inverted, negative, and huge Ranges must fall back gracefully (Status 1).
	for _, rng := range []string{"abc", "5-2", "-1-5", "0-999999999", "0-"} {
		resp := h.post("Find", findMailboxReq(inbox, "Target", rng))
		if st := resp.ChildText(wbxml.TagFindStatus); st != "1" {
			t.Errorf("Find(junk range %q) Status = %q, want 1", rng, st)
		}
	}
}
