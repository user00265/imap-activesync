package eas

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	goimap "github.com/emersion/go-imap/v2"

	"imap-activesync/internal/eas/wbxml"
)

// Find status values ([MS-ASCMD] 2.2.3.177.6).
const (
	findStatusSuccess  = 1
	findStatusProtocol = 2
)

// handleFind serves the Find command (EAS 16.1, [MS-ASCMD] 2.2.1.9). It dispatches
// to mailbox search (via imapSearch + fetchEmails) or GAL search (via galContacts)
// depending on which criterion block is present.
func (s *Server) handleFind(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagFindFind {
		return findGlobalStatus(), nil
	}
	exec := root.Child(wbxml.TagFindExecuteSearch)
	if exec == nil {
		return findGlobalStatus(), nil
	}

	if mb := exec.Child(wbxml.TagFindMailBoxSearchCriterion); mb != nil {
		return s.findMailbox(ctx, req, mb), nil
	}
	if gal := exec.Child(wbxml.TagFindGalSearchCriterion); gal != nil {
		return s.findGAL(ctx, req, gal), nil
	}
	return findGlobalStatus(), nil
}

// findMailbox handles the MailBoxSearchCriterion branch of Find.
func (s *Server) findMailbox(ctx context.Context, req *Request, mb *wbxml.Element) *wbxml.Element {
	query := mb.Child(wbxml.TagFindQuery)
	if query == nil {
		return findGlobalStatus()
	}
	freeText := query.ChildText(wbxml.TagFindFreeText)
	if strings.TrimSpace(freeText) == "" {
		return findGlobalStatus()
	}
	collID := query.ChildText(wbxml.TagAirSyncCollectionId)
	rangeStart, rangeEnd := parseFindRange(mb.Child(wbxml.TagFindOptions))
	pref := parseFindBodyPref(mb.Child(wbxml.TagFindOptions))

	mailbox := "INBOX"
	if collID != "" {
		mb2, ok := s.mailboxForCollection(req.Account.Ref, collID)
		if !ok {
			req.Log.Debug("find: unknown collection in query", "collection", collID)
			return findGlobalStatus()
		}
		mailbox = mb2
	} else {
		collID = s.inboxCollection(req.Account.Ref)
	}

	uids, ranked, err := s.imapSearch(ctx, req, mailbox, freeText, time.Time{}, time.Time{})
	if err != nil {
		req.Log.Error("find: imap search failed", "mailbox", mailbox, "err", err)
		return findGlobalStatus()
	}
	total := len(uids)

	if !ranked {
		sort.Slice(uids, func(i, j int) bool { return uids[i] > uids[j] })
	}
	windowed := windowUIDs(uids, rangeStart, rangeEnd)

	var emails map[goimap.UID]fetchedEmail
	if len(windowed) > 0 {
		emails, err = s.fetchEmails(ctx, req, mailbox, windowed, 0)
		if err != nil {
			req.Log.Error("find: fetch results failed", "err", err)
			return findGlobalStatus()
		}
	}

	class := s.collectionClass(req.Account.Ref, collID)
	className := "Email"
	if class == classNotes {
		className = "Notes"
	}

	resp := wbxml.Node(wbxml.TagFindResponse,
		wbxml.Text(wbxml.TagFindTotal, strconv.Itoa(total)),
	)
	rendered := 0
	for _, uid := range windowed {
		em, ok := emails[uid]
		if !ok {
			continue
		}
		props := wbxml.Node(wbxml.TagFindProperties)
		if class == classNotes {
			appendNoteProperties(props, em, pref)
		} else {
			appendEmailProperties(props, em, collID, pref)
		}
		resp.Append(wbxml.Node(wbxml.TagFindResult,
			wbxml.Text(wbxml.TagAirSyncClass, className),
			wbxml.Text(wbxml.TagSearchLongId, serverID(collID, uid)),
			wbxml.Text(wbxml.TagAirSyncCollectionId, collID),
			props,
		))
		rendered++
	}
	if rendered > 0 {
		resp.Append(wbxml.Text(wbxml.TagFindRange, fmt.Sprintf("%d-%d", rangeStart, rangeStart+rendered-1)))
	}
	return wbxml.Node(wbxml.TagFindFind,
		wbxml.Text(wbxml.TagFindStatus, strconv.Itoa(findStatusSuccess)),
		resp,
	)
}

// findGAL handles the GALSearchCriterion branch of Find.
func (s *Server) findGAL(ctx context.Context, req *Request, gal *wbxml.Element) *wbxml.Element {
	query := gal.Child(wbxml.TagFindQuery)
	if query == nil {
		return findGlobalStatus()
	}
	freeText := query.ChildText(wbxml.TagFindFreeText)
	if strings.TrimSpace(freeText) == "" {
		return findGlobalStatus()
	}
	rangeStart, rangeEnd := parseFindRange(gal.Child(wbxml.TagFindOptions))

	contacts, err := s.galContacts(ctx, req)
	if err != nil {
		req.Log.Error("find gal: fetch contacts failed", "err", err)
		return findGlobalStatus()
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

	resp := wbxml.Node(wbxml.TagFindResponse,
		wbxml.Text(wbxml.TagFindTotal, strconv.Itoa(total)),
	)
	for _, g := range windowed {
		props := galProperties(g)
		props.Tag = wbxml.TagFindProperties
		resp.Append(wbxml.Node(wbxml.TagFindResult, props))
	}
	if len(windowed) > 0 {
		resp.Append(wbxml.Text(wbxml.TagFindRange, fmt.Sprintf("%d-%d", rangeStart, rangeStart+len(windowed)-1)))
	}
	return wbxml.Node(wbxml.TagFindFind,
		wbxml.Text(wbxml.TagFindStatus, strconv.Itoa(findStatusSuccess)),
		resp,
	)
}

func parseFindRange(opts *wbxml.Element) (start, end int) {
	if opts == nil {
		return 0, searchDefaultEnd
	}
	r := opts.ChildText(wbxml.TagFindRange)
	if r == "" {
		return 0, searchDefaultEnd
	}
	a, b, ok := strings.Cut(r, "-")
	if !ok {
		return 0, searchDefaultEnd
	}
	s, err1 := strconv.Atoi(strings.TrimSpace(a))
	e, err2 := strconv.Atoi(strings.TrimSpace(b))
	if err1 != nil || err2 != nil || s < 0 || e < s {
		return 0, searchDefaultEnd
	}
	if e-s > searchMaxSpan {
		e = s + searchMaxSpan
	}
	return s, e
}

func parseFindBodyPref(opts *wbxml.Element) bodyPref {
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

func findGlobalStatus() *wbxml.Element {
	return wbxml.Node(wbxml.TagFindFind, wbxml.Text(wbxml.TagFindStatus, strconv.Itoa(findStatusProtocol)))
}
