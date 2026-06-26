package eas_test

import (
	"strconv"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for Search ([MS-ASCMD] 2.2.1.16): the Mailbox store
// (free-text mail search) and the GAL store (Global Address List over contacts).

func searchStore(h *harness, name string, query *wbxml.Element) *wbxml.Element {
	store := wbxml.Node(wbxml.TagSearchStore, wbxml.Text(wbxml.TagSearchName, name))
	if query != nil {
		store.Append(wbxml.Node(wbxml.TagSearchQuery, query))
	}
	resp := h.post("Search", wbxml.Node(wbxml.TagSearchSearch, store))
	return resp
}

func mailboxSearch(h *harness, coll, freeText string) (total int, subjects []string) {
	q := wbxml.Node(wbxml.TagSearchAnd,
		wbxml.Text(wbxml.TagAirSyncCollectionId, coll),
		wbxml.Text(wbxml.TagSearchFreeText, freeText))
	resp := searchStore(h, "Mailbox", q)
	st := resp.Child(wbxml.TagSearchResponse).Child(wbxml.TagSearchStore)
	total, _ = strconv.Atoi(st.ChildText(wbxml.TagSearchTotal))
	for _, r := range st.ChildrenWith(wbxml.TagSearchResult) {
		subjects = append(subjects, r.Child(wbxml.TagSearchProperties).ChildText(wbxml.TagEmailSubject))
	}
	return total, subjects
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// TestSearch_MailboxFindsMatchingMessage verifies a Mailbox free-text search
// returns the matching message and not the non-matching one ([MS-ASCMD]
// 2.2.1.16, Store=Mailbox).
func TestSearch_MailboxFindsMatchingMessage(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Invoice 42", "please pay the invoice")
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Team lunch", "see you at noon")

	total, subjects := mailboxSearch(h, inbox, "invoice")
	if total != 1 || !contains(subjects, "Invoice 42") {
		t.Errorf("search 'invoice' = %d results %v, want 1 (Invoice 42)", total, subjects)
	}
}

// TestSearch_MailboxNoMatch verifies a query with no matches returns Total 0.
func TestSearch_MailboxNoMatch(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Hello", "world")

	total, _ := mailboxSearch(h, inbox, "nonexistentterm")
	if total != 0 {
		t.Errorf("search for absent term = %d results, want 0", total)
	}
}

// TestSearch_GALFindsContact verifies the GAL store searches the user's contacts
// and returns gal: properties for matches ([MS-ASCMD] 2.2.1.16, Store=GAL).
func TestSearch_GALFindsContact(t *testing.T) {
	h := newHarness(t, harnessOpts{modules: "  contacts: true\n", carddav: true})
	h.card.seed("alice", "FN:Alice Anderson\r\nN:Anderson;Alice;;;\r\nEMAIL:alice@example.com")
	h.card.seed("bob", "FN:Bob Brown\r\nN:Brown;Bob;;;\r\nEMAIL:bob@globex.com")

	resp := searchStore(h, "GAL", wbxml.Text(wbxml.TagSearchFreeText, "anderson"))
	st := resp.Child(wbxml.TagSearchResponse).Child(wbxml.TagSearchStore)
	total, _ := strconv.Atoi(st.ChildText(wbxml.TagSearchTotal))
	if total != 1 {
		t.Fatalf("GAL search 'anderson' Total = %d, want 1", total)
	}
	props := st.Child(wbxml.TagSearchResult).Child(wbxml.TagSearchProperties)
	if got := props.ChildText(wbxml.TagGalDisplayName); got != "Alice Anderson" {
		t.Errorf("gal:DisplayName = %q, want Alice Anderson", got)
	}
	if got := props.ChildText(wbxml.TagGalEmailAddress); got != "alice@example.com" {
		t.Errorf("gal:EmailAddress = %q, want alice@example.com", got)
	}
}

// TestSearch_EmptyQueryRejected verifies the negative path: a Search with no
// free-text query is an invalid-parameters failure. Per [MS-ASCMD] 2.2.3.177.13
// that is a Store-scoped Status 2 ("invalid search parameters → retry with
// different"), NOT a Search-level Status 3 (which would blame the server). The
// command itself was processed, so the Search-level Status stays 1.
func TestSearch_EmptyQueryRejected(t *testing.T) {
	h, _ := emailHarness(t)
	resp := searchStore(h, "Mailbox", wbxml.Text(wbxml.TagSearchFreeText, ""))
	store := resp.Child(wbxml.TagSearchResponse).Child(wbxml.TagSearchStore)
	if store == nil {
		t.Fatal("empty-query Search returned no Store element")
	}
	if got := store.ChildText(wbxml.TagSearchStatus); got != "2" {
		t.Errorf("empty-query Search Store Status = %q, want 2 (invalid search parameters)", got)
	}
}
