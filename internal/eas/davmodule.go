package eas

import (
	"context"
	"errors"
	"path"
	"sort"

	"imap-activesync/internal/dav"
	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/store"
)

// errModuleDisabled is returned when a DAV-backed module is requested but not
// enabled/configured for the account.
var errModuleDisabled = errors.New("eas: module not enabled for account")

// contactsEnabled reports whether the Contacts module is on for this account.
func (s *Server) contactsEnabled(req *Request) bool {
	return s.cfg.Modules.Contacts && req.Account.Backend.HasContacts()
}

// contactsBackend builds a CardDAV backend for the request, authenticating with
// the device's own credentials (like SendMail's SMTP submitter).
func (s *Server) contactsBackend(req *Request) (dav.Backend, error) {
	if !s.contactsEnabled(req) {
		return nil, errModuleDisabled
	}
	user, pass, _ := req.HTTP.BasicAuth()
	b := req.Account.Backend
	return s.newCardDAV(b.CardDAVURL, user, pass, b.TLSConfig())
}

// calendarEnabled reports whether the Calendar module is on for this account.
func (s *Server) calendarEnabled(req *Request) bool {
	return s.cfg.Modules.Calendar && req.Account.Backend.HasCalendar()
}

// calendarBackend builds a CalDAV backend for the request, authenticating with
// the device's own credentials.
func (s *Server) calendarBackend(req *Request) (dav.Backend, error) {
	if !s.calendarEnabled(req) {
		return nil, errModuleDisabled
	}
	return s.calDAVBackend(req)
}

// tasksEnabled reports whether the Reminders (Tasks) module is on for this
// account. Tasks share the CalDAV endpoint with Calendar.
func (s *Server) tasksEnabled(req *Request) bool {
	return s.cfg.Modules.Reminders && req.Account.Backend.HasCalendar()
}

// tasksBackend builds the CalDAV backend for Reminders (VTODO).
func (s *Server) tasksBackend(req *Request) (dav.Backend, error) {
	if !s.tasksEnabled(req) {
		return nil, errModuleDisabled
	}
	return s.calDAVBackend(req)
}

func (s *Server) calDAVBackend(req *Request) (dav.Backend, error) {
	user, pass, _ := req.HTTP.BasicAuth()
	b := req.Account.Backend
	return s.newCalDAV(b.CalDAVURL, user, pass, b.TLSConfig())
}

// davChanges computes Add/Change/Delete for a DAV-backed collection by diffing
// the backend's current object list (href+etag) against the stored item state —
// the DAV analog of the IMAP UID diff. `render` maps an object's raw bytes
// (vCard / iCalendar) to its EAS ApplicationData. Shared by Contacts and
// Calendar.
func (s *Server) davChanges(ctx context.Context, ref store.AccountRef, backend dav.Backend, collID, davPath string, window int, render func([]byte) *wbxml.Element, clientPuts, clientDeletes []store.Item) (*wbxml.Element, bool, []store.Item, []string, error) {
	metas, err := backend.List(ctx, davPath)
	if err != nil {
		return nil, false, nil, nil, err
	}

	storedByHref := make(map[string]store.Item)
	_ = s.store.ForEachItem(ref, collID, func(it store.Item) error {
		if it.Href != "" {
			storedByHref[it.Href] = it
		}
		return nil
	})
	// Overlay THIS Sync's client commands onto the stored baseline so the
	// server-change diff doesn't echo the device's own changes back. (The Mail
	// path gets this for free: client changes are already in IMAP before the
	// CHANGEDSINCE fetch. DAV's baseline is the store, so we apply the in-flight
	// client puts/deletes in memory — they're committed together below.)
	for _, d := range clientDeletes {
		delete(storedByHref, d.Href)
	}
	for _, p := range clientPuts {
		if p.Href != "" {
			storedByHref[p.Href] = p
		}
	}

	current := make(map[string]string, len(metas))
	var adds, changes []string
	for _, m := range metas {
		current[m.Path] = m.ETag
		prev, ok := storedByHref[m.Path]
		switch {
		case !ok:
			adds = append(adds, m.Path)
		case prev.ETag != m.ETag:
			changes = append(changes, m.Path)
		}
	}
	var deletes []store.Item
	for href, it := range storedByHref {
		if _, ok := current[href]; !ok {
			deletes = append(deletes, it)
		}
	}
	sort.Strings(adds)
	sort.Strings(changes)
	sort.Slice(deletes, func(i, j int) bool { return deletes[i].ServerID < deletes[j].ServerID })

	total := len(deletes) + len(changes) + len(adds)
	more := total > window
	budget := window
	commands := wbxml.Node(wbxml.TagAirSyncCommands)
	// Accumulate item-state writes; syncDav commits them with the new SyncKey.
	var outPuts []store.Item
	var outDeletes []string

	for _, it := range deletes {
		if budget <= 0 {
			break
		}
		commands.Append(wbxml.Node(wbxml.TagAirSyncDelete, wbxml.Text(wbxml.TagAirSyncServerId, it.ServerID)))
		outDeletes = append(outDeletes, it.ServerID)
		budget--
	}

	// Collect changes then adds (within the window) and fetch their bodies once.
	type pending struct {
		href   string
		change bool
	}
	var pend []pending
	for _, h := range changes {
		if budget <= 0 {
			break
		}
		pend = append(pend, pending{href: h, change: true})
		budget--
	}
	for _, h := range adds {
		if budget <= 0 {
			break
		}
		pend = append(pend, pending{href: h, change: false})
		budget--
	}
	if len(pend) > 0 {
		hrefs := make([]string, len(pend))
		for i, p := range pend {
			hrefs[i] = p.href
		}
		objs, err := backend.Fetch(ctx, davPath, hrefs)
		if err != nil {
			return nil, false, nil, nil, err
		}
		byHref := make(map[string]dav.Object, len(objs))
		for _, o := range objs {
			byHref[o.Path] = o
		}
		for _, p := range pend {
			o, ok := byHref[p.href]
			if !ok {
				continue
			}
			sid := davServerID(collID, p.href)
			tag := wbxml.TagAirSyncAdd
			if p.change {
				tag = wbxml.TagAirSyncChange
			}
			commands.Append(wbxml.Node(tag,
				wbxml.Text(wbxml.TagAirSyncServerId, sid),
				render(o.Data),
			))
			outPuts = append(outPuts, store.Item{ServerID: sid, Href: p.href, ETag: current[p.href]})
		}
	}
	return commands, more, outPuts, outDeletes, nil
}

// davServerID derives a stable EAS ServerId from a DAV object href.
func davServerID(collID, href string) string {
	return collID + ":" + path.Base(href)
}

// syncDav drives Sync for any DAV-backed collection (Contacts, Calendar, Tasks):
// initial priming, then the device's own Add/Change/Delete applied first,
// followed by the ETag-diff of server changes. `render`/`encode`/`merge` are the
// class-specific object translators; `davPath` is the DAV collection path.
func (s *Server) syncDav(
	ctx context.Context, req *Request, c *wbxml.Element, collID, davPath string,
	backendFn func(*Request) (dav.Backend, error),
	render func([]byte) *wbxml.Element,
	encode func(*wbxml.Element) ([]byte, error),
	merge func([]byte, *wbxml.Element, []string) ([]byte, error),
) *wbxml.Element {
	ref := req.Account.Ref
	syncKey := c.ChildText(wbxml.TagAirSyncSyncKey)
	window := parseWindowSize(c)

	// Extract the optional <Supported> field list ([MS-ASCMD] 2.2.3.182). If
	// present it is persisted with the collection so future Syncs without a
	// <Supported> block still honour the declaration.
	sentSupported := parseSupportedFields(c)

	if syncKey == "0" {
		_ = s.store.ClearItems(ref, collID)
		_ = s.store.PutCollection(ref, store.Collection{
			CollectionID:    collID,
			Mailbox:         davPath,
			SyncKey:         "1",
			SupportedFields: sentSupported,
		})
		return collResponse(collID, "1")
	}

	stored, has, err := s.store.GetCollection(ref, collID)
	if err != nil || !has || (stored.Mailbox != "" && stored.Mailbox != davPath) || syncKey != stored.SyncKey {
		return collStatus(collID, "0", syncStatusInvalidKey)
	}

	// A new <Supported> block supersedes the stored one; otherwise carry forward
	// whatever was stored from an earlier Sync.
	if len(sentSupported) > 0 {
		stored.SupportedFields = sentSupported
	}
	supported := stored.SupportedFields

	backend, err := backendFn(req)
	if err != nil {
		return collStatus(collID, stored.SyncKey, syncStatusServer)
	}

	// Apply the device's own changes first, then diff so the server changes
	// don't echo them back — the same ordering as the Mail path. Per-item failures
	// are reported in `responses`; the batch never aborts as a unit. Item-state
	// writes are accumulated (not persisted inline) and the client commands are
	// overlaid onto the diff baseline below so the diff still suppresses echoes.
	responses, clientProcessed, clientPuts, clientDeletes := s.applyDavCommands(ctx, ref, backend, collID, davPath, c, encode, merge, supported)

	commands, more, serverPuts, serverDeletes, err := s.davChanges(ctx, ref, backend, collID, davPath, window, render, clientPuts, clientDeletes)
	if err != nil {
		req.Log.Error("sync dav: changes failed", "collection", collID, "err", err)
		return collStatus(collID, stored.SyncKey, syncStatusServer)
	}

	hasCommands := commands != nil && len(commands.Children) > 0
	if !clientProcessed && !hasCommands {
		return collResponse(collID, stored.SyncKey)
	}

	// Commit all item-state changes (client + server) and the new SyncKey in ONE
	// transaction — like Mail's CommitSync — so a crash can't leave the key ahead
	// of the item state, and the windowed writes cost one fsync, not N.
	stored.SyncKey = incKey(stored.SyncKey)
	puts := make([]store.Item, 0, len(clientPuts)+len(serverPuts))
	puts = append(puts, clientPuts...)
	puts = append(puts, serverPuts...)
	deletes := make([]string, 0, len(serverDeletes)+len(clientDeletes))
	deletes = append(deletes, serverDeletes...)
	for _, d := range clientDeletes {
		deletes = append(deletes, d.ServerID)
	}
	_ = s.store.CommitSync(ref, stored, puts, deletes)
	return collResponseFull(collID, stored.SyncKey, responses, commands, more)
}

// parseSupportedFields extracts the <Supported> child tag names from a Sync
// Collection element ([MS-ASCMD] 2.2.3.182). Returns nil when absent.
func parseSupportedFields(c *wbxml.Element) []string {
	sup := c.Child(wbxml.TagAirSyncSupported)
	if sup == nil || len(sup.Children) == 0 {
		return nil
	}
	fields := make([]string, 0, len(sup.Children))
	for _, ch := range sup.Children {
		if name := ch.Tag.Name(); name != "" {
			fields = append(fields, name)
		}
	}
	return fields
}

// applyDavCommands writes the device's Add/Change/Delete commands to a DAV
// backend and updates stored item state, shared by Contacts and Calendar. `encode`
// builds a new object from an Add's ApplicationData; `merge` overlays a Change's
// ApplicationData onto the fetched object (ghosting omitted fields). Add returns a
// ClientId→ServerId mapping in Responses; Change/Delete succeed silently
// ([MS-ASCMD]).
func (s *Server) applyDavCommands(
	ctx context.Context, ref store.AccountRef, backend dav.Backend, collID, davPath string, c *wbxml.Element,
	encode func(*wbxml.Element) ([]byte, error),
	merge func([]byte, *wbxml.Element, []string) ([]byte, error),
	supported []string,
) (*wbxml.Element, bool, []store.Item, []store.Item) {
	cmds := c.Child(wbxml.TagAirSyncCommands)
	if cmds == nil || len(cmds.Children) == 0 {
		return nil, false, nil, nil
	}
	dlog := s.log.With("account", ref.Account) // account-scoped (no request in this helper)
	// Per-item application ([MS-ASCMD] 2.2.3.177.17: Status is a per-Add/Change
	// item). No single item's failure aborts the batch — that is what guarantees a
	// committed sibling is never stranded under a collection-level failure, which
	// the device would retry and so duplicate the sibling. A malformed item is
	// Item-scope and non-transient → per-item Status 6 (conversion error). A
	// backend/server error is transient → per-item Status 5 (server error); the
	// device retries only that item, whose own Put never committed, so the retry
	// creates it exactly once. A failed Delete has no Responses slot ([MS-ASCMD]
	// Responses carries only Add/Change/Fetch), so it is logged and skipped — the
	// undeleted item simply reappears as an Add on the next sync (self-correcting).
	responses := wbxml.Node(wbxml.TagAirSyncResponses)
	processed := false
	// Accumulate item-state writes instead of persisting inline; syncDav commits
	// them with the new SyncKey in one transaction (atomic, one fsync).
	var puts, deletes []store.Item
	for _, cmd := range cmds.Children {
		switch cmd.Tag {
		case wbxml.TagAirSyncAdd:
			ad := cmd.Child(wbxml.TagAirSyncApplicationData)
			if ad == nil {
				continue
			}
			clientID := cmd.ChildText(wbxml.TagAirSyncClientId)
			data, err := encode(ad)
			if err != nil {
				responses.Append(addError(clientID, syncStatusConversion))
				processed = true
				continue
			}
			obj, err := backend.Put(ctx, davPath, data)
			if err != nil {
				dlog.Error("sync dav: add put failed", "collection", collID, "err", err)
				responses.Append(addError(clientID, syncStatusServer))
				processed = true
				continue
			}
			sid := davServerID(collID, obj.Path)
			puts = append(puts, store.Item{ServerID: sid, Href: obj.Path, ETag: obj.ETag})
			responses.Append(addResponse(clientID, sid))
			processed = true
		case wbxml.TagAirSyncChange:
			ad := cmd.Child(wbxml.TagAirSyncApplicationData)
			serverID := cmd.ChildText(wbxml.TagAirSyncServerId)
			it, ok, _ := s.store.GetItem(ref, collID, serverID)
			if !ok || it.Href == "" || ad == nil {
				continue
			}
			existing, err := backend.Fetch(ctx, davPath, []string{it.Href})
			if err != nil {
				dlog.Error("sync dav: change fetch failed", "collection", collID, "err", err)
				responses.Append(changeError(serverID, syncStatusServer))
				processed = true
				continue
			}
			if len(existing) == 0 {
				continue
			}
			data, err := merge(existing[0].Data, ad, supported)
			if err != nil {
				responses.Append(changeError(serverID, syncStatusConversion))
				processed = true
				continue
			}
			obj, err := backend.Update(ctx, it.Href, data)
			if err != nil {
				dlog.Error("sync dav: change update failed", "collection", collID, "err", err)
				responses.Append(changeError(serverID, syncStatusServer))
				processed = true
				continue
			}
			it.ETag = obj.ETag
			puts = append(puts, it)
			processed = true
		case wbxml.TagAirSyncDelete:
			it, ok, _ := s.store.GetItem(ref, collID, cmd.ChildText(wbxml.TagAirSyncServerId))
			if !ok || it.Href == "" {
				continue
			}
			if err := backend.Delete(ctx, it.Href); err != nil {
				dlog.Error("sync dav: delete failed", "collection", collID, "err", err)
				continue
			}
			deletes = append(deletes, it)
			processed = true
		}
	}
	if len(responses.Children) == 0 {
		return nil, processed, puts, deletes
	}
	return responses, true, puts, deletes
}
