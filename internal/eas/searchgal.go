package eas

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/emersion/go-vcard"

	"imap-activesync/internal/eas/wbxml"
)

// searchGAL serves a GAL-store Search ([MS-ASCMD] 2.2.1.16): a free-text lookup
// against the user's CardDAV address books (the EAS "Global Address List"). We
// fetch the contacts, match in memory, window the result, and return gal: results.
func (s *Server) searchGAL(ctx context.Context, req *Request, store *wbxml.Element) *wbxml.Element {
	freeText, _, _, _ := parseSearchQuery(store.Child(wbxml.TagSearchQuery))
	if strings.TrimSpace(freeText) == "" {
		req.Log.Debug("search gal: empty free-text query")
		return searchStoreStatus(searchStatusStoreInvalid)
	}
	rangeStart, rangeEnd := parseRange(store.Child(wbxml.TagSearchOptions))

	contacts, err := s.galContacts(ctx, req)
	if err != nil {
		req.Log.Error("search gal: fetch contacts failed", "err", err)
		return searchStoreStatus(searchStatusServer)
	}

	var matches []galContact
	for _, g := range contacts {
		if g.matches(freeText) {
			matches = append(matches, g)
		}
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].display < matches[j].display })
	total := len(matches)
	windowed := windowGAL(matches, rangeStart, rangeEnd)

	storeResp := wbxml.Node(wbxml.TagSearchStore,
		wbxml.Text(wbxml.TagSearchStatus, strconv.Itoa(searchStatusSuccess)),
	)
	for _, g := range windowed {
		storeResp.Append(wbxml.Node(wbxml.TagSearchResult, galProperties(g)))
	}
	if len(windowed) > 0 {
		storeResp.Append(wbxml.Text(wbxml.TagSearchRange, fmt.Sprintf("%d-%d", rangeStart, rangeStart+len(windowed)-1)))
	}
	storeResp.Append(wbxml.Text(wbxml.TagSearchTotal, strconv.Itoa(total)))
	return searchResult(storeResp)
}

// galContacts gathers every contact across the user's CardDAV address books. The
// GAL has no server-side text search through our backend, so we fetch and filter
// in memory — acceptable for an interactive, windowed lookup. Returns nothing
// (not an error) when Contacts is off.
func (s *Server) galContacts(ctx context.Context, req *Request) ([]galContact, error) {
	if !s.contactsEnabled(req) {
		return nil, nil
	}
	backend, err := s.contactsBackend(req)
	if err != nil {
		return nil, err
	}
	colls, err := backend.Collections(ctx)
	if err != nil {
		return nil, err
	}
	var out []galContact
	for _, c := range colls {
		metas, err := backend.List(ctx, c.Path)
		if err != nil {
			continue
		}
		hrefs := make([]string, 0, len(metas))
		for _, m := range metas {
			hrefs = append(hrefs, m.Path)
		}
		objs, err := backend.Fetch(ctx, c.Path, hrefs)
		if err != nil {
			continue
		}
		for _, o := range objs {
			if g, ok := vcardToGAL(o.Data); ok {
				out = append(out, g)
			}
		}
	}
	return out, nil
}

// galContact is the subset of a vCard surfaced by a GAL search.
type galContact struct {
	display, email, first, last, company, title string
	work, home, mobile                          string
}

func vcardToGAL(data []byte) (galContact, bool) {
	card, err := vcard.NewDecoder(bytes.NewReader(data)).Decode()
	if err != nil {
		return galContact{}, false
	}
	g := galContact{}
	if n := card.Name(); n != nil {
		g.first, g.last = n.GivenName, n.FamilyName
	}
	g.display = card.Value(vcard.FieldFormattedName)
	if g.display == "" {
		g.display = strings.TrimSpace(strings.Join(nonEmpty(g.first, g.last), " "))
	}
	if emails := card.Values(vcard.FieldEmail); len(emails) > 0 {
		g.email = emails[0]
	}
	g.work, g.home, g.mobile = phonesByType(card)
	if org := card.Value(vcard.FieldOrganization); org != "" {
		g.company = strings.TrimSpace(strings.Split(org, ";")[0])
	}
	g.title = card.Value(vcard.FieldTitle)
	if g.display == "" && g.email == "" {
		return galContact{}, false // nothing addressable
	}
	return g, true
}

// matches reports whether the contact satisfies the free-text query (a
// case-insensitive substring match across its identifying fields).
func (g galContact) matches(q string) bool {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return true
	}
	for _, field := range []string{g.display, g.email, g.first, g.last, g.company} {
		if strings.Contains(strings.ToLower(field), q) {
			return true
		}
	}
	return false
}

func galProperties(g galContact) *wbxml.Element {
	props := wbxml.Node(wbxml.TagSearchProperties)
	appendIf(props, wbxml.TagGalDisplayName, g.display)
	appendIf(props, wbxml.TagGalEmailAddress, g.email)
	appendIf(props, wbxml.TagGalFirstName, g.first)
	appendIf(props, wbxml.TagGalLastName, g.last)
	appendIf(props, wbxml.TagGalPhone, g.work)
	appendIf(props, wbxml.TagGalMobilePhone, g.mobile)
	appendIf(props, wbxml.TagGalHomePhone, g.home)
	appendIf(props, wbxml.TagGalCompany, g.company)
	appendIf(props, wbxml.TagGalTitle, g.title)
	return props
}

func windowGAL(in []galContact, start, end int) []galContact {
	if start < 0 || start >= len(in) {
		return nil
	}
	if end >= len(in) {
		end = len(in) - 1
	}
	if end < start {
		return nil
	}
	return in[start : end+1]
}
