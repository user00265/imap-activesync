package eas_test

import (
	"strconv"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Additional spec-driven, black-box conformance for the Mailbox Search store
// ([MS-ASCMD] 2.2.1.16), focused on result windowing (Range), the
// airsyncbase:BodyPreference applied to results ([MS-ASAIRS] 2.2.2.7,
// [MS-ASCMD] 2.2.3.139), default (Inbox) collection resolution, and malformed
// Range handling. All assertions are taken from the spec or clear correctness,
// never from the implementation's own output.

// searchStoreOpts builds a Mailbox Search whose Store carries an optional
// Options element ([MS-ASCMD] 2.2.3.130 Options), per the Search request schema
// (Store > {Name, Query, Options}).
func searchStoreOpts(h *harness, query, opts *wbxml.Element) *wbxml.Element {
	store := wbxml.Node(wbxml.TagSearchStore, wbxml.Text(wbxml.TagSearchName, "Mailbox"))
	if query != nil {
		store.Append(wbxml.Node(wbxml.TagSearchQuery, query))
	}
	if opts != nil {
		store.Append(opts)
	}
	return h.post("Search", wbxml.Node(wbxml.TagSearchSearch, store))
}

// searchResultStore returns the Search > Response > Store element, failing if
// the envelope is malformed.
func searchResultStore(t *testing.T, resp *wbxml.Element) *wbxml.Element {
	t.Helper()
	r := resp.Child(wbxml.TagSearchResponse)
	if r == nil {
		t.Fatalf("Search response missing Response element (status=%q)", resp.ChildText(wbxml.TagSearchStatus))
	}
	st := r.Child(wbxml.TagSearchStore)
	if st == nil {
		t.Fatalf("Search Response missing Store element")
	}
	return st
}

// seedMultipartEmail appends a multipart/alternative message carrying both a
// text/plain and a text/html part, so the daemon can honor a Type-2 (HTML)
// BodyPreference on the results.
func seedMultipartEmail(h *harness, mailbox, subject, plain, html string) {
	const boundary = "BOUNDARY42"
	raw := "From: a@example.com\r\nTo: b@example.com\r\n" +
		"Subject: " + subject + "\r\n" +
		"Date: Mon, 01 Jun 2026 12:00:00 +0000\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/alternative; boundary=\"" + boundary + "\"\r\n\r\n" +
		"--" + boundary + "\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n\r\n" +
		plain + "\r\n" +
		"--" + boundary + "\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n\r\n" +
		html + "\r\n" +
		"--" + boundary + "--\r\n"
	h.imapAppend(mailbox, raw)
}

// TestSearch_MailboxWindowingLimitsResults verifies result windowing: a Mailbox
// Search whose Options carry Range 0-1 ([MS-ASCMD] 2.2.3.150 Range) returns at
// most two Results while Total reflects the full match count, and the response
// echoes a Range bounded to what was rendered ([MS-ASCMD] 2.2.1.16, the Search
// Store schema's Range/Total). Also exercises the default newest-first ordering
// of unranked IMAP results.
func TestSearch_MailboxWindowingLimitsResults(t *testing.T) {
	h, inbox := emailHarness(t)
	// Three matches; later appends carry higher UIDs.
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Report one", "quarterly report alpha")
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Report two", "quarterly report beta")
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Report three", "quarterly report gamma")

	q := wbxml.Node(wbxml.TagSearchAnd,
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagSearchFreeText, "quarterly"))
	opts := wbxml.Node(wbxml.TagSearchOptions, wbxml.Text(wbxml.TagSearchRange, "0-1"))
	resp := searchStoreOpts(h, q, opts)

	if got := resp.ChildText(wbxml.TagSearchStatus); got != "1" {
		t.Fatalf("Search Status = %q, want 1 (success)", got)
	}
	st := searchResultStore(t, resp)
	if got := st.ChildText(wbxml.TagSearchStatus); got != "1" {
		t.Errorf("Store Status = %q, want 1", got)
	}
	if total, _ := strconv.Atoi(st.ChildText(wbxml.TagSearchTotal)); total != 3 {
		t.Errorf("Total = %d, want 3 (full match count regardless of Range)", total)
	}
	results := st.ChildrenWith(wbxml.TagSearchResult)
	if len(results) != 2 {
		t.Fatalf("Range 0-1 returned %d Results, want 2 (windowed)", len(results))
	}
	// Per the Search schema, Range in the response reflects the indices rendered.
	if got := st.ChildText(wbxml.TagSearchRange); got != "0-1" {
		t.Errorf("response Range = %q, want 0-1", got)
	}
	// Unranked results are newest-first (highest UID first): the last-appended
	// "Report three" must precede "Report two"; "Report one" is outside the window.
	subjects := make([]string, 0, 2)
	for _, r := range results {
		subjects = append(subjects, r.Child(wbxml.TagSearchProperties).ChildText(wbxml.TagEmailSubject))
	}
	if subjects[0] != "Report three" || subjects[1] != "Report two" {
		t.Errorf("windowed subjects = %v, want [Report three, Report two] (newest first)", subjects)
	}
}

// TestSearch_MailboxRangeSecondPage verifies a Range that selects a later page
// returns the remaining match and an echoed Range offset by the window start
// ([MS-ASCMD] 2.2.1.16 Range).
func TestSearch_MailboxRangeSecondPage(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Memo one", "shared memo alpha")
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Memo two", "shared memo beta")
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Memo three", "shared memo gamma")

	q := wbxml.Node(wbxml.TagSearchAnd,
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagSearchFreeText, "memo"))
	opts := wbxml.Node(wbxml.TagSearchOptions, wbxml.Text(wbxml.TagSearchRange, "2-2"))
	st := searchResultStore(t, searchStoreOpts(h, q, opts))

	if total, _ := strconv.Atoi(st.ChildText(wbxml.TagSearchTotal)); total != 3 {
		t.Errorf("Total = %d, want 3", total)
	}
	results := st.ChildrenWith(wbxml.TagSearchResult)
	if len(results) != 1 {
		t.Fatalf("Range 2-2 returned %d Results, want 1", len(results))
	}
	// Index 2 of newest-first order is the oldest match, "Memo one".
	if got := results[0].Child(wbxml.TagSearchProperties).ChildText(wbxml.TagEmailSubject); got != "Memo one" {
		t.Errorf("Range 2-2 subject = %q, want Memo one (oldest)", got)
	}
	if got := st.ChildText(wbxml.TagSearchRange); got != "2-2" {
		t.Errorf("response Range = %q, want 2-2", got)
	}
}

// TestSearch_BodyPreferenceHTMLType verifies the result honors an
// airsyncbase:BodyPreference of Type 2 (HTML): the returned Body carries Type 2
// and the HTML content ([MS-ASAIRS] 2.2.2.7 BodyPreference / 2.2.2.4 Body,
// referenced by [MS-ASCMD] 2.2.3.139 Properties).
func TestSearch_BodyPreferenceHTMLType(t *testing.T) {
	h, inbox := emailHarness(t)
	seedMultipartEmail(h, "INBOX", "Newsletter", "plain body text", "<p>html body text</p>")

	q := wbxml.Node(wbxml.TagSearchAnd,
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagSearchFreeText, "newsletter"))
	opts := wbxml.Node(wbxml.TagSearchOptions,
		wbxml.Node(wbxml.TagAirSyncBaseBodyPreference,
			wbxml.Text(wbxml.TagAirSyncBaseType, strconv.Itoa(2))))
	st := searchResultStore(t, searchStoreOpts(h, q, opts))

	props := st.Child(wbxml.TagSearchResult).Child(wbxml.TagSearchProperties)
	body := props.Child(wbxml.TagAirSyncBaseBody)
	if body == nil {
		t.Fatal("result Properties missing airsyncbase:Body")
	}
	if got := body.ChildText(wbxml.TagAirSyncBaseType); got != "2" {
		t.Errorf("Body Type = %q, want 2 (HTML, as requested)", got)
	}
	if got := body.ChildText(wbxml.TagAirSyncBaseData); got != "<p>html body text</p>" {
		t.Errorf("Body Data = %q, want the HTML part", got)
	}
}

// TestSearch_BodyPreferencePlainDefault verifies that with no BodyPreference the
// result Body defaults to Type 1 (plain text) per the daemon's documented
// default and [MS-ASAIRS] (plain is type 1).
func TestSearch_BodyPreferencePlainDefault(t *testing.T) {
	h, inbox := emailHarness(t)
	seedMultipartEmail(h, "INBOX", "Bulletin", "plain only content", "<p>html only content</p>")

	q := wbxml.Node(wbxml.TagSearchAnd,
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagSearchFreeText, "bulletin"))
	st := searchResultStore(t, searchStoreOpts(h, q, nil))

	body := st.Child(wbxml.TagSearchResult).Child(wbxml.TagSearchProperties).Child(wbxml.TagAirSyncBaseBody)
	if body == nil {
		t.Fatal("result Properties missing airsyncbase:Body")
	}
	if got := body.ChildText(wbxml.TagAirSyncBaseType); got != "1" {
		t.Errorf("default Body Type = %q, want 1 (plain text)", got)
	}
	if got := body.ChildText(wbxml.TagAirSyncBaseData); got != "plain only content" {
		t.Errorf("default Body Data = %q, want the plain part", got)
	}
}

// TestSearch_BodyPreferenceTruncation verifies a small TruncationSize truncates
// the result Body and flags it Truncated ([MS-ASAIRS] 2.2.2.40.2
// TruncationSize / 2.2.2.39 Truncated).
func TestSearch_BodyPreferenceTruncation(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Longmail",
		"truncate AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA tail")

	q := wbxml.Node(wbxml.TagSearchAnd,
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagSearchFreeText, "truncate"))
	opts := wbxml.Node(wbxml.TagSearchOptions,
		wbxml.Node(wbxml.TagAirSyncBaseBodyPreference,
			wbxml.Text(wbxml.TagAirSyncBaseType, strconv.Itoa(1)),
			wbxml.Text(wbxml.TagAirSyncBaseTruncationSize, strconv.Itoa(8))))
	st := searchResultStore(t, searchStoreOpts(h, q, opts))

	body := st.Child(wbxml.TagSearchResult).Child(wbxml.TagSearchProperties).Child(wbxml.TagAirSyncBaseBody)
	if body == nil {
		t.Fatal("result Properties missing airsyncbase:Body")
	}
	if got := body.ChildText(wbxml.TagAirSyncBaseTruncated); got != "1" {
		t.Errorf("Body Truncated = %q, want 1 (body exceeds TruncationSize 8)", got)
	}
	if got := body.ChildText(wbxml.TagAirSyncBaseData); len(got) > 8 {
		t.Errorf("Body Data length = %d (%q), want <= 8 (TruncationSize)", len(got), got)
	}
}

// TestSearch_DefaultsToInboxCollection verifies that a Mailbox Search with no
// CollectionId in the Query resolves to the Inbox: results are returned and each
// Result is labeled with the Inbox's CollectionId ([MS-ASCMD] 2.2.1.16 — absent
// a folder constraint the Mailbox store searches the default Inbox).
func TestSearch_DefaultsToInboxCollection(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Welcome", "default folder probe term")

	// No CollectionId — only FreeText.
	st := searchResultStore(t, searchStoreOpts(h, wbxml.Text(wbxml.TagSearchFreeText, "probe"), nil))

	if got := st.ChildText(wbxml.TagSearchStatus); got != "1" {
		t.Fatalf("Store Status = %q, want 1", got)
	}
	results := st.ChildrenWith(wbxml.TagSearchResult)
	if len(results) != 1 {
		t.Fatalf("default-collection Search returned %d Results, want 1", len(results))
	}
	if got := results[0].ChildText(wbxml.TagAirSyncCollectionId); got != inbox {
		t.Errorf("Result CollectionId = %q, want the Inbox %q", got, inbox)
	}
}

// TestSearch_MalformedRangeFallsBackToDefault verifies that a syntactically
// invalid Range does not fault the request: the daemon ignores it and returns a
// successful (Status 1) result set rather than crashing or erroring
// ([MS-ASCMD] Search — a malformed Range is not a fatal protocol error here).
func TestSearch_MalformedRangeFallsBackToDefault(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Alpha", "fallback search corpus")
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Beta", "fallback search corpus")

	for _, bad := range []string{"notarange", "5-2", "-1-3", ""} {
		q := wbxml.Node(wbxml.TagSearchAnd,
			wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
			wbxml.Text(wbxml.TagSearchFreeText, "fallback"))
		opts := wbxml.Node(wbxml.TagSearchOptions, wbxml.Text(wbxml.TagSearchRange, bad))
		resp := searchStoreOpts(h, q, opts)
		if got := resp.ChildText(wbxml.TagSearchStatus); got != "1" {
			t.Errorf("Range %q: Status = %q, want 1 (malformed Range ignored)", bad, got)
			continue
		}
		st := searchResultStore(t, resp)
		if total, _ := strconv.Atoi(st.ChildText(wbxml.TagSearchTotal)); total != 2 {
			t.Errorf("Range %q: Total = %d, want 2 (default window covers all)", bad, total)
		}
		if n := len(st.ChildrenWith(wbxml.TagSearchResult)); n != 2 {
			t.Errorf("Range %q: returned %d Results, want 2", bad, n)
		}
	}
}

// TestSearch_HugeValidRangeClamped verifies a valid-but-huge Range is clamped to
// a bounded window rather than requesting an unbounded result set ([MS-ASCMD]
// 2.2.1.16 does not bound Range, so the server does): the search succeeds and
// returns only the available matches, no crash.
func TestSearch_HugeValidRangeClamped(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "alpha", "needle one")
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "beta", "needle two")

	q := wbxml.Node(wbxml.TagSearchAnd,
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Text(wbxml.TagSearchFreeText, "needle"))
	opts := wbxml.Node(wbxml.TagSearchOptions, wbxml.Text(wbxml.TagSearchRange, "0-9999999"))
	resp := searchStoreOpts(h, q, opts)

	if got := resp.ChildText(wbxml.TagSearchStatus); got != "1" {
		t.Fatalf("Search Status = %q, want 1", got)
	}
	st := searchResultStore(t, resp)
	if n := len(st.ChildrenWith(wbxml.TagSearchResult)); n != 2 {
		t.Errorf("huge-range search returned %d results, want 2 (bounded, no crash)", n)
	}
}
