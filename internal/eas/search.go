package eas

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/store"
)

// Search status values ([MS-ASCMD] 2.2.3.177.13). The Search element scope only
// defines 1/3; the richer codes are Store-scoped children of the Store element.
const (
	searchStatusSuccess = 1
	searchStatusServer  = 3 // server error / misconfiguration (Search or Store scope)
	// Store-scoped:
	searchStatusStoreInvalid  = 2  // invalid/empty search parameters
	searchStatusStoreNotFound = 6  // requested collection/resource not found
	searchStatusStoreRangeEnd = 12 // requested range went past the end of results (warning)
)

// Search defaults.
const (
	searchDefaultEnd   = 99  // default Range end (0-99 → up to 100 results)
	searchPreviewBytes = 512 // body preview truncation in results
	searchMaxSpan      = 499 // hard cap on a requested Range span (≤500 results)
)

// handleSearch serves the Search command ([MS-ASCMD] 2.2.1.16) against the
// Mailbox store. It translates the free-text query into an IMAP SEARCH —
// leveraging the server's full-text index transparently (Dovecot FTS rides
// plain TEXT/BODY) and ESEARCH when advertised — then returns windowed results
// with inline email properties.
func (s *Server) handleSearch(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagSearchSearch {
		return searchBadRequest(), nil
	}
	storeEl := root.Child(wbxml.TagSearchStore)
	if storeEl == nil {
		return searchBadRequest(), nil
	}
	switch name := storeEl.ChildText(wbxml.TagSearchName); {
	case strings.EqualFold(name, "GAL"):
		return s.searchGAL(ctx, req, storeEl), nil
	case strings.EqualFold(name, "Mailbox"):
		return s.searchMailbox(ctx, req, storeEl), nil
	default:
		return searchBadRequest(), nil // only Mailbox and GAL are supported
	}
}

// searchMailbox serves a Mailbox-store Search: it translates the free-text query
// into an IMAP SEARCH — leveraging the server's full-text index transparently
// (Dovecot FTS rides plain TEXT/BODY) and ESEARCH when advertised — then returns
// windowed results with inline email/notes properties.
func (s *Server) searchMailbox(ctx context.Context, req *Request, store *wbxml.Element) *wbxml.Element {
	freeText, collID, since, before := parseSearchQuery(store.Child(wbxml.TagSearchQuery))
	if freeText == "" {
		req.Log.Debug("search: empty free-text query")
		return searchStoreStatus(searchStatusStoreInvalid)
	}
	opts := store.Child(wbxml.TagSearchOptions)
	rangeStart, rangeEnd := parseRange(opts)
	pref := parseSearchBodyPref(opts)

	mailbox := "INBOX"
	if collID != "" {
		mb, ok := s.mailboxForCollection(req.Account.Ref, collID)
		if !ok {
			req.Log.Debug("search: unknown collection in query", "collection", collID)
			return searchStoreStatus(searchStatusStoreNotFound)
		}
		mailbox = mb
	} else {
		collID = s.inboxCollection(req.Account.Ref) // label results with the INBOX collection
	}

	uids, ranked, err := s.imapSearch(ctx, req, mailbox, freeText, since, before)
	if err != nil {
		req.Log.Error("search: imap search failed", "mailbox", mailbox, "err", err)
		return searchStoreStatus(searchStatusServer)
	}
	total := len(uids)

	// Server-ranked (FUZZY RELEVANCY) order is kept as-is; otherwise newest first.
	if !ranked {
		sort.Slice(uids, func(i, j int) bool { return uids[i] > uids[j] })
	}
	// A range whose start is past the available results is the spec's end-of-range
	// warning (Status 12), not an empty success ([MS-ASCMD] 2.2.3.177.13).
	if total > 0 && rangeStart >= total {
		req.Log.Debug("search: requested range past end of results", "start", rangeStart, "total", total)
		store := wbxml.Node(wbxml.TagSearchStore,
			wbxml.Text(wbxml.TagSearchStatus, strconv.Itoa(searchStatusStoreRangeEnd)),
			wbxml.Text(wbxml.TagSearchTotal, strconv.Itoa(total)),
		)
		return searchResult(store)
	}
	windowed := windowUIDs(uids, rangeStart, rangeEnd)

	emails := map[goimap.UID]fetchedEmail{}
	if len(windowed) > 0 {
		emails, err = s.fetchEmails(ctx, req, mailbox, windowed, 0)
		if err != nil {
			req.Log.Error("search: fetch results failed", "err", err)
			return searchStoreStatus(searchStatusServer)
		}
	}

	class := s.collectionClass(req.Account.Ref, collID)
	className := "Email"
	if class == classNotes {
		className = "Notes"
	}
	storeResp := wbxml.Node(wbxml.TagSearchStore,
		wbxml.Text(wbxml.TagSearchStatus, strconv.Itoa(searchStatusSuccess)),
	)
	rendered := 0
	for _, uid := range windowed {
		em, ok := emails[uid]
		if !ok {
			continue
		}
		props := wbxml.Node(wbxml.TagSearchProperties)
		if class == classNotes {
			appendNoteProperties(props, em, pref)
		} else {
			appendEmailProperties(props, em, collID, pref)
		}
		storeResp.Append(wbxml.Node(wbxml.TagSearchResult,
			wbxml.Text(wbxml.TagAirSyncClass, className),
			wbxml.Text(wbxml.TagSearchLongId, serverID(collID, uid)),
			wbxml.Text(wbxml.TagAirSyncCollectionId, collID),
			props,
		))
		rendered++
	}
	if rendered > 0 {
		storeResp.Append(wbxml.Text(wbxml.TagSearchRange, fmt.Sprintf("%d-%d", rangeStart, rangeStart+rendered-1)))
	}
	storeResp.Append(wbxml.Text(wbxml.TagSearchTotal, strconv.Itoa(total)))

	return wbxml.Node(wbxml.TagSearchSearch,
		wbxml.Text(wbxml.TagSearchStatus, strconv.Itoa(searchStatusSuccess)),
		wbxml.Node(wbxml.TagSearchResponse, storeResp),
	)
}

// searchResult builds the common Search response envelope from a populated Store.
func searchResult(storeResp *wbxml.Element) *wbxml.Element {
	return wbxml.Node(wbxml.TagSearchSearch,
		wbxml.Text(wbxml.TagSearchStatus, strconv.Itoa(searchStatusSuccess)),
		wbxml.Node(wbxml.TagSearchResponse, storeResp),
	)
}

// imapSearch runs a capability-aware UID SEARCH. Free-text terms become ANDed
// IMAP TEXT keys (headers + body), which transparently use the server's
// full-text index when present; ESEARCH (RETURN ALL) is used when advertised.
// When the server advertises SEARCH=FUZZY (RFC 6203) the query is sent fuzzy with
// RELEVANCY, and the returned order is preserved (ranked = true) so the most
// relevant matches surface first. Non-zero since/before values map to IMAP
// SINCE/BEFORE date criteria ([MS-ASCMD] Search GreaterThan/LessThan).
func (s *Server) imapSearch(ctx context.Context, req *Request, mailbox, freeText string, since, before time.Time) (uids []goimap.UID, ranked bool, err error) {
	err = req.Account.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		if _, e := cl.Select(mailbox, &goimap.SelectOptions{ReadOnly: true}).Wait(); e != nil {
			return e
		}
		// Capabilities can change after login; refresh if the cached set is empty.
		caps := cl.Caps()
		if len(caps) == 0 {
			if refreshed, e := cl.Capability().Wait(); e == nil {
				caps = refreshed
			}
		}

		criteria := &goimap.SearchCriteria{Text: tokenize(freeText)}
		if !since.IsZero() {
			criteria.Since = since
		}
		if !before.IsZero() {
			criteria.Before = before
		}
		var opts *goimap.SearchOptions
		esearch := caps.Has(goimap.CapESearch) || caps.Has(goimap.CapIMAP4rev2)
		if esearch {
			opts = &goimap.SearchOptions{ReturnAll: true}
		}
		// FUZZY needs ESEARCH-style RETURN to carry RELEVANCY scores.
		if esearch && caps.Has(goimap.CapSearchFuzzy) {
			criteria.Fuzzy = true
			opts.ReturnRelevancy = true
		}
		data, e := cl.UIDSearch(criteria, opts).Wait()
		if e != nil {
			return e
		}
		uids = uidsFromNumSet(data.All)
		if len(data.Relevancy) == len(uids) && len(uids) > 0 {
			sortByRelevancy(uids, data.Relevancy)
			ranked = true
		}
		return nil
	})
	return uids, ranked, err
}

// sortByRelevancy reorders uids by descending relevancy score (RFC 6203 scores
// are higher-is-more-relevant), keeping the score paired with its UID.
func sortByRelevancy(uids []goimap.UID, scores []uint32) {
	idx := make([]int, len(uids))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return scores[idx[a]] > scores[idx[b]] })
	ru := make([]goimap.UID, len(uids))
	for i, j := range idx {
		ru[i] = uids[j]
	}
	copy(uids, ru)
}

// parseSearchQuery extracts the free-text terms, an optional CollectionId, and
// optional date-range bounds (GreaterThan → since, LessThan → before) from the
// Search Query element, descending through And/Or wrappers.
//
// Date values follow EAS compact-date format (RFC 3339 / ISO 8601) as the
// content of a <Value> child; <DateReceived/> marks the field being filtered.
func parseSearchQuery(q *wbxml.Element) (freeText, collID string, since, before time.Time) {
	if q == nil {
		return
	}
	var walk func(e *wbxml.Element)
	walk = func(e *wbxml.Element) {
		for _, c := range e.Children {
			switch c.Tag {
			case wbxml.TagSearchFreeText:
				if freeText == "" {
					freeText = c.Str()
				}
			case wbxml.TagAirSyncCollectionId:
				if collID == "" {
					collID = c.Str()
				}
			case wbxml.TagSearchGreaterThan:
				// <GreaterThan><DateReceived/><Value>…</Value></GreaterThan>
				if since.IsZero() {
					if v := c.ChildText(wbxml.TagSearchValue); v != "" {
						if t, err := time.Parse(time.RFC3339, v); err == nil {
							since = t
						}
					}
				}
			case wbxml.TagSearchLessThan:
				// <LessThan><DateReceived/><Value>…</Value></LessThan>
				if before.IsZero() {
					if v := c.ChildText(wbxml.TagSearchValue); v != "" {
						if t, err := time.Parse(time.RFC3339, v); err == nil {
							before = t
						}
					}
				}
			default:
				walk(c)
			}
		}
	}
	walk(q)
	return
}

func parseRange(opts *wbxml.Element) (start, end int) {
	if opts == nil {
		return 0, searchDefaultEnd
	}
	r := opts.ChildText(wbxml.TagSearchRange)
	if r == "" {
		return 0, searchDefaultEnd
	}
	a, b, ok := strings.Cut(r, "-")
	if !ok {
		return 0, searchDefaultEnd
	}
	start, err1 := strconv.Atoi(strings.TrimSpace(a))
	end, err2 := strconv.Atoi(strings.TrimSpace(b))
	if err1 != nil || err2 != nil || start < 0 || end < start {
		return 0, searchDefaultEnd
	}
	// Cap the span so a client cannot request an unbounded result set with a
	// valid-but-huge Range (e.g. "0-9999999"). [MS-ASCMD] 2.2.1.16 does not bound
	// Range, so the server bounds it.
	if end-start > searchMaxSpan {
		end = start + searchMaxSpan
	}
	return start, end
}

func parseSearchBodyPref(opts *wbxml.Element) bodyPref {
	pref := bodyPref{typ: bodyTypePlain, truncation: searchPreviewBytes}
	if opts == nil {
		return pref
	}
	bp := opts.Child(wbxml.TagAirSyncBaseBodyPreference)
	if bp == nil {
		return pref
	}
	if t, err := strconv.Atoi(bp.ChildText(wbxml.TagAirSyncBaseType)); err == nil && t != 0 {
		pref.typ = t
	}
	if tr, err := strconv.Atoi(bp.ChildText(wbxml.TagAirSyncBaseTruncationSize)); err == nil && tr != 0 {
		pref.truncation = tr
	}
	return pref
}

func (s *Server) inboxCollection(ref store.AccountRef) string {
	fh, ok, err := s.store.GetFolderHierarchy(ref)
	if err != nil || !ok {
		return ""
	}
	for _, f := range fh.Folders {
		if f.Type == folderTypeInbox {
			return f.ServerID
		}
	}
	return ""
}

func windowUIDs(uids []goimap.UID, start, end int) []goimap.UID {
	if start < 0 || start >= len(uids) {
		return nil
	}
	if end >= len(uids) {
		end = len(uids) - 1
	}
	if end < start {
		return nil
	}
	return uids[start : end+1]
}

func tokenize(s string) []string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return []string{s}
	}
	return fields
}

func uidsFromNumSet(ns goimap.NumSet) []goimap.UID {
	us, ok := ns.(goimap.UIDSet)
	if !ok {
		return nil
	}
	nums, ok := us.Nums()
	if !ok {
		return nil
	}
	return nums
}

// searchBadRequest is a Search-element-scoped failure. That scope only defines
// Status 1/3, so a malformed/unsupported Search envelope (missing or unknown
// Store) is reported as 3.
func searchBadRequest() *wbxml.Element {
	return wbxml.Node(wbxml.TagSearchSearch,
		wbxml.Text(wbxml.TagSearchStatus, strconv.Itoa(searchStatusServer)),
	)
}

// searchStoreStatus builds a Search response whose Store carries a non-success
// Store-scoped Status ([MS-ASCMD] 2.2.3.177.13): 2 invalid params, 3 server
// error, 6 not found, 12 range-past-end.
func searchStoreStatus(code int) *wbxml.Element {
	return searchResult(wbxml.Node(wbxml.TagSearchStore,
		wbxml.Text(wbxml.TagSearchStatus, strconv.Itoa(code))))
}
