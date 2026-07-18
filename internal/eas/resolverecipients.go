package eas

import (
	"context"
	"strconv"
	"strings"

	"imap-activesync/internal/eas/wbxml"
)

// ResolveRecipients status values ([MS-ASCMD] 2.2.3.177.12).
const (
	rrStatusSuccess  = 1
	rrStatusProtocol = 5

	rrPerStatusResolved  = 1 // single match
	rrPerStatusAmbiguous = 2 // multiple partial matches
	rrPerStatusNotFound  = 3 // no matches

	rrTypeSmtp = 1 // Recipient.Type: plain SMTP address

	rrDefaultMaxAmbiguous = 20
)

// handleResolveRecipients serves the ResolveRecipients command ([MS-ASCMD]
// 2.2.1.15). For each <To> value the server resolves the recipient against the
// account's learned contact store and (if available) the CardDAV GAL, returning
// a display name and confirmed email address. Free/busy and S/MIME certificates
// are not supported; the client handles their absence gracefully.
func (s *Server) handleResolveRecipients(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagResolveRecipientsResolveRecipients {
		return rrGlobalStatus(rrStatusProtocol), nil
	}

	maxAmbiguous := rrDefaultMaxAmbiguous
	if opts := root.Child(wbxml.TagResolveRecipientsOptions); opts != nil {
		if v, err := strconv.Atoi(opts.ChildText(wbxml.TagResolveRecipientsMaxAmbiguousRecipients)); err == nil && v > 0 {
			maxAmbiguous = v
		}
	}

	// Fetch GAL contacts once; reused for every <To> in this request.
	gal, _ := s.galContacts(ctx, req)

	out := wbxml.Node(wbxml.TagResolveRecipientsResolveRecipients,
		wbxml.Text(wbxml.TagResolveRecipientsStatus, strconv.Itoa(rrStatusSuccess)),
	)
	for _, el := range root.ChildrenWith(wbxml.TagResolveRecipientsTo) {
		out.Append(s.resolveOneRecipient(req, el.Str(), maxAmbiguous, gal))
	}
	return out, nil
}

// resolveOneRecipient builds the <Response> block for a single <To> query.
func (s *Server) resolveOneRecipient(req *Request, query string, maxAmbiguous int, gal []galContact) *wbxml.Element {
	resp := wbxml.Node(wbxml.TagResolveRecipientsResponse,
		wbxml.Text(wbxml.TagResolveRecipientsTo, query),
	)

	if strings.ContainsRune(query, '@') {
		// Full email address: always report as resolved (Status 1). The client
		// needs confirmation to proceed; we enrich with a display name if known.
		name := s.rrLookupName(req, query, gal)
		if name == "" {
			name = query // bare address when no name on record
		}
		resp.Append(wbxml.Text(wbxml.TagResolveRecipientsStatus, strconv.Itoa(rrPerStatusResolved)))
		resp.Append(wbxml.Text(wbxml.TagResolveRecipientsRecipientCount, "1"))
		resp.Append(rrRecipient(name, query))
		return resp
	}

	// Partial name query: search contacts + GAL.
	matches := s.rrSearch(req, query, gal, maxAmbiguous+1)
	switch {
	case len(matches) == 0:
		resp.Append(wbxml.Text(wbxml.TagResolveRecipientsStatus, strconv.Itoa(rrPerStatusNotFound)))
	case len(matches) == 1:
		resp.Append(wbxml.Text(wbxml.TagResolveRecipientsStatus, strconv.Itoa(rrPerStatusResolved)))
		resp.Append(wbxml.Text(wbxml.TagResolveRecipientsRecipientCount, "1"))
		resp.Append(rrRecipient(matches[0].name, matches[0].email))
	default:
		if len(matches) > maxAmbiguous {
			matches = matches[:maxAmbiguous]
		}
		resp.Append(wbxml.Text(wbxml.TagResolveRecipientsStatus, strconv.Itoa(rrPerStatusAmbiguous)))
		resp.Append(wbxml.Text(wbxml.TagResolveRecipientsRecipientCount, strconv.Itoa(len(matches))))
		for _, m := range matches {
			resp.Append(rrRecipient(m.name, m.email))
		}
	}
	return resp
}

type rrMatch struct{ name, email string }

// rrLookupName finds the best known display name for an exact email address,
// preferring the GAL (authoritative directory) over the learned contact store.
func (s *Server) rrLookupName(req *Request, email string, gal []galContact) string {
	for _, g := range gal {
		if strings.EqualFold(g.email, email) {
			return g.display
		}
	}
	contacts, _ := s.store.LookupContacts(req.Account.Ref.Account, strings.ToLower(email), 1)
	if len(contacts) > 0 {
		return contacts[0].DisplayName
	}
	return ""
}

// rrSearch performs a substring search against GAL then the learned contact
// store, deduplicating by email. Returns up to limit results.
func (s *Server) rrSearch(req *Request, query string, gal []galContact, limit int) []rrMatch {
	seen := make(map[string]bool)
	var out []rrMatch

	for _, g := range gal {
		if len(out) >= limit {
			break
		}
		if g.matches(query) {
			key := strings.ToLower(g.email)
			if !seen[key] {
				seen[key] = true
				out = append(out, rrMatch{name: g.display, email: g.email})
			}
		}
	}

	if len(out) < limit {
		learned, _ := s.store.LookupContacts(req.Account.Ref.Account, strings.ToLower(query), limit-len(out))
		for _, c := range learned {
			if !seen[c.Email] {
				seen[c.Email] = true
				name := c.DisplayName
				if name == "" {
					name = c.Email
				}
				out = append(out, rrMatch{name: name, email: c.Email})
			}
		}
	}
	return out
}

func rrRecipient(name, email string) *wbxml.Element {
	return wbxml.Node(wbxml.TagResolveRecipientsRecipient,
		wbxml.Text(wbxml.TagResolveRecipientsType, strconv.Itoa(rrTypeSmtp)),
		wbxml.Text(wbxml.TagResolveRecipientsDisplayName, name),
		wbxml.Text(wbxml.TagResolveRecipientsEmailAddress, email),
	)
}

func rrGlobalStatus(code int) *wbxml.Element {
	return wbxml.Node(wbxml.TagResolveRecipientsResolveRecipients,
		wbxml.Text(wbxml.TagResolveRecipientsStatus, strconv.Itoa(code)),
	)
}
