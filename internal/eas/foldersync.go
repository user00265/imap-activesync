package eas

import (
	"context"
	"strconv"
	"strings"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/account"
	"imap-activesync/internal/dav"
	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/eas/wire"
	"imap-activesync/internal/imap"
	"imap-activesync/internal/store"
)

// FolderSync status values ([MS-ASCMD] 2.2.3.177.5).
const (
	fsStatusSuccess    = 1
	fsStatusServer     = 6
	fsStatusInvalidKey = 9
	fsStatusFormat     = 10
)

// EAS folder types ([MS-ASCMD] FolderSync Type).
const (
	folderTypeInbox    = 2
	folderTypeDrafts   = 3
	folderTypeDeleted  = 4
	folderTypeSent     = 5
	folderTypeTasks    = 7
	folderTypeCalendar = 8
	folderTypeContacts = 9
	folderTypeNotes    = 10
	folderTypeUserMail = 12
)

// handleFolderSync maps the backend IMAP folder list into the EAS folder
// hierarchy ([MS-ASCMD] 2.2.1.5). SyncKey 0 returns the full hierarchy; a
// matching key returns the delta; a mismatched key returns status 9 so the
// client restarts from 0.
func (s *Server) handleFolderSync(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagFolderHierarchyFolderSync {
		return folderSyncStatus(fsStatusFormat), nil
	}
	reqKey := root.ChildText(wbxml.TagFolderHierarchySyncKey)
	if reqKey == "" {
		return folderSyncStatus(fsStatusFormat), nil
	}

	infos, err := s.listFolders(ctx, req.Account)
	if err != nil {
		// A refused credential surfaces here first — FolderSync is the gate every
		// device passes before any Sync. Propagate it so the transport answers 401
		// (re-auth) instead of FolderSync Status 6, which would loop the device
		// retrying a rejected password ([MS-ASHTTP] §3.1.5.2.1). Transient backend
		// trouble stays the spec's in-band "retry the FolderSync" Status 6.
		if imap.IsAuth(err) {
			return nil, err
		}
		req.Log.Error("foldersync: backend list failed", "err", err)
		return folderSyncStatus(fsStatusServer), nil
	}
	// Append DAV-backed module folders (Contacts, Calendar, Tasks) when enabled.
	infos = append(infos, s.davContactFolders(ctx, req)...)
	infos = append(infos, s.davCalendarFolders(ctx, req)...)
	infos = append(infos, s.davTaskFolders(ctx, req)...)

	stored, hasStored, err := s.store.GetFolderHierarchy(req.Account.Ref)
	if err != nil {
		// A store fault is a transient server error the client can recover from by
		// retrying — in-band Status 6, not an HTTP 500 that gives FolderSync no
		// recovery hint ([MS-ASCMD] 2.2.3.177.5).
		req.Log.Error("foldersync: reading stored hierarchy failed", "err", err)
		return folderSyncStatus(fsStatusServer), nil
	}

	switch {
	case reqKey == "0":
		// Preserve existing ServerIDs by mailbox even on a SyncKey 0 reset so
		// already-synced folders do not shift IDs onto other mailboxes, and keep
		// NextID strictly monotonic so deleted IDs are never recycled.
		folders, nextID := assignIDs(infos, stored)
		const newKey = "1"
		if err := s.store.PutFolderHierarchy(req.Account.Ref, store.FolderHierarchy{SyncKey: newKey, NextID: nextID, Folders: folders}); err != nil {
			req.Log.Error("foldersync: persisting hierarchy failed", "key", newKey, "err", err)
			return folderSyncStatus(fsStatusServer), nil
		}
		if hasStored {
			s.purgeRemovedFolders(req.Account.Ref, stored.Folders, folders)
		}
		// [MS-ASHTTP] §3.2.5.1: re-send version/command headers on SyncKey 0 so
		// the device learns the server's capabilities after a post-reset re-prime.
		if req.ResponseHeaders == nil {
			req.ResponseHeaders = make(map[string]string)
		}
		req.ResponseHeaders[wire.HeaderProtocolVersions] = wire.SupportedVersionsValue()
		req.ResponseHeaders[wire.HeaderProtocolCommands] = wire.SupportedCommandsValue()
		return folderSyncResponse(newKey, folders, nil, nil), nil

	case !hasStored || reqKey != stored.SyncKey:
		return folderSyncStatus(fsStatusInvalidKey), nil

	default:
		folders, nextID := assignIDs(infos, stored)
		adds, updates, deletes := diffFolders(stored.Folders, folders)
		if len(adds)+len(updates)+len(deletes) == 0 {
			return folderSyncResponse(stored.SyncKey, nil, nil, nil), nil
		}
		newKey := incKey(stored.SyncKey)
		if err := s.store.PutFolderHierarchy(req.Account.Ref, store.FolderHierarchy{SyncKey: newKey, NextID: nextID, Folders: folders}); err != nil {
			req.Log.Error("foldersync: persisting hierarchy delta failed", "key", newKey, "err", err)
			return folderSyncStatus(fsStatusServer), nil
		}
		s.purgeRemovedFolders(req.Account.Ref, stored.Folders, folders)
		return folderSyncResponse(newKey, adds, updates, deletes), nil
	}
}

// folderInfo is a backend folder before EAS IDs are assigned.
type folderInfo struct {
	mailbox       string
	display       string
	parentMailbox string
	folderType    int
}

// davModuleFolders discovers a DAV module's collections and maps them to EAS
// folders of folderType. It returns nothing when the module is off/unconfigured
// or discovery fails — a transient DAV outage must not drop the user's mail
// folders.
func (s *Server) davModuleFolders(ctx context.Context, req *Request, enabled bool, backend func(*Request) (dav.Backend, error), folderType int, fallback, kind string, accept func(dav.Collection) bool) []folderInfo {
	if !enabled {
		return nil
	}
	be, err := backend(req)
	if err != nil {
		req.Log.Warn("foldersync: dav backend unavailable", "kind", kind, "err", err)
		return nil
	}
	colls, err := be.Collections(ctx)
	if err != nil {
		req.Log.Warn("foldersync: dav collections failed", "kind", kind, "err", err)
		return nil
	}
	out := make([]folderInfo, 0, len(colls))
	for _, c := range colls {
		if accept != nil && !accept(c) {
			continue
		}
		name := c.Name
		if name == "" {
			name = fallback
		}
		out = append(out, folderInfo{mailbox: c.Path, display: name, folderType: folderType})
	}
	return out
}

// davContactFolders advertises CardDAV address books as type-9 Contacts folders.
func (s *Server) davContactFolders(ctx context.Context, req *Request) []folderInfo {
	return s.davModuleFolders(ctx, req, s.contactsEnabled(req), s.contactsBackend, folderTypeContacts, "Contacts", "carddav", nil)
}

// davCalendarFolders advertises CalDAV calendars (collections that hold VEVENT)
// as type-8 Calendar folders.
func (s *Server) davCalendarFolders(ctx context.Context, req *Request) []folderInfo {
	return s.davModuleFolders(ctx, req, s.calendarEnabled(req), s.calendarBackend, folderTypeCalendar, "Calendar", "caldav", supportsComponent("VEVENT"))
}

// davTaskFolders advertises CalDAV task lists (collections that hold VTODO) as
// type-7 Tasks folders. Reminders live on the same CalDAV server as calendars,
// split by the supported-component-set.
func (s *Server) davTaskFolders(ctx context.Context, req *Request) []folderInfo {
	return s.davModuleFolders(ctx, req, s.tasksEnabled(req), s.tasksBackend, folderTypeTasks, "Tasks", "caldav-tasks", supportsComponent("VTODO"))
}

// supportsComponent matches a CalDAV collection that advertises the given
// component. A calendar with no declared set is treated as VEVENT-only (the
// common default) so it never doubles as a task list.
func supportsComponent(want string) func(dav.Collection) bool {
	return func(c dav.Collection) bool {
		if len(c.Components) == 0 {
			return want == "VEVENT"
		}
		for _, comp := range c.Components {
			if strings.EqualFold(comp, want) {
				return true
			}
		}
		return false
	}
}

func (s *Server) listFolders(ctx context.Context, h *account.Handle) ([]folderInfo, error) {
	var list []*goimap.ListData
	err := h.Do(ctx, func(_ context.Context, c *imapclient.Client) error {
		data, e := c.List("", "*", &goimap.ListOptions{ReturnSpecialUse: true}).Collect()
		if e != nil {
			return e
		}
		list = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	return mapFolders(list, s.cfg.Modules.Notes), nil
}

// mapFolders converts IMAP folders to EAS folder info. When the Notes module is
// off, a Notes folder is omitted entirely (the graceful "module not present").
func mapFolders(list []*goimap.ListData, notesEnabled bool) []folderInfo {
	out := make([]folderInfo, 0, len(list))
	for _, ld := range list {
		if hasAttr(ld.Attrs, goimap.MailboxAttrNonExistent) || hasAttr(ld.Attrs, goimap.MailboxAttrNoSelect) {
			continue
		}
		display := ld.Mailbox
		parent := ""
		if ld.Delim != 0 {
			d := string(ld.Delim)
			if i := strings.LastIndex(ld.Mailbox, d); i >= 0 {
				display = ld.Mailbox[i+len(d):]
				parent = ld.Mailbox[:i]
			}
		}
		ft := folderType(ld.Mailbox, display, ld.Attrs)
		if ft == folderTypeNotes && !notesEnabled {
			continue // Notes module off → don't advertise the folder
		}
		out = append(out, folderInfo{
			mailbox:       ld.Mailbox,
			display:       display,
			parentMailbox: parent,
			folderType:    ft,
		})
	}
	return out
}

// folderType classifies a mailbox using INBOX, then SPECIAL-USE attributes,
// then a common-name fallback for servers that do not advertise SPECIAL-USE.
func folderType(mailbox, display string, attrs []goimap.MailboxAttr) int {
	if strings.EqualFold(mailbox, "INBOX") {
		return folderTypeInbox
	}
	switch {
	case hasAttr(attrs, goimap.MailboxAttrSent):
		return folderTypeSent
	case hasAttr(attrs, goimap.MailboxAttrDrafts):
		return folderTypeDrafts
	case hasAttr(attrs, goimap.MailboxAttrTrash):
		return folderTypeDeleted
	case hasAttr(attrs, goimap.MailboxAttrJunk), hasAttr(attrs, goimap.MailboxAttrArchive):
		return folderTypeUserMail
	}
	switch strings.ToLower(display) {
	case "sent", "sent items", "sent messages":
		return folderTypeSent
	case "drafts":
		return folderTypeDrafts
	case "trash", "deleted", "deleted items", "bin":
		return folderTypeDeleted
	case "junk", "spam", "junk e-mail", "junk email":
		return folderTypeUserMail
	case "notes":
		return folderTypeNotes
	default:
		return folderTypeUserMail
	}
}

func hasAttr(attrs []goimap.MailboxAttr, want goimap.MailboxAttr) bool {
	for _, a := range attrs {
		if a == want {
			return true
		}
	}
	return false
}

// assignIDs gives each folder a stable ServerId (reusing prior IDs by mailbox),
// allocates strictly monotonic IDs for new folders (never reusing a deleted
// folder's ID), and resolves ParentId from the mailbox hierarchy.
func assignIDs(infos []folderInfo, prev store.FolderHierarchy) ([]store.Folder, int) {
	idByMailbox := make(map[string]string, len(infos))
	maxID := prev.NextID
	for _, f := range prev.Folders {
		idByMailbox[f.Mailbox] = f.ServerID
		if n, err := strconv.Atoi(f.ServerID); err == nil && n > maxID {
			maxID = n
		}
	}

	out := make([]store.Folder, len(infos))
	for i, info := range infos {
		id, ok := idByMailbox[info.mailbox]
		if !ok {
			maxID++
			id = strconv.Itoa(maxID)
			idByMailbox[info.mailbox] = id
		}
		out[i] = store.Folder{
			ServerID:    id,
			DisplayName: info.display,
			Type:        info.folderType,
			Mailbox:     info.mailbox,
		}
	}
	for i := range out {
		parent := "0"
		if pm := infos[i].parentMailbox; pm != "" {
			if pid, ok := idByMailbox[pm]; ok {
				parent = pid
			}
		}
		out[i].ParentID = parent
	}
	return out, maxID
}

// purgeRemovedFolders clears persisted collection state, items, sync response
// caches, and ping loop counters for any ServerID present in prev but absent
// from cur.
func (s *Server) purgeRemovedFolders(ref store.AccountRef, prev, cur []store.Folder) {
	live := make(map[string]struct{}, len(cur))
	for _, f := range cur {
		live[f.ServerID] = struct{}{}
	}
	for _, f := range prev {
		if _, ok := live[f.ServerID]; ok {
			continue
		}
		_ = s.store.DeleteCollection(ref, f.ServerID)
		s.clearSyncCache(ref, f.ServerID)
		s.resetPingLoop(ref, f.ServerID)
	}
}

// diffFolders computes Add/Update/Delete sets between the previous and current
// hierarchies, keyed by mailbox.
func diffFolders(prev, cur []store.Folder) (adds, updates, deletes []store.Folder) {
	prevByMailbox := make(map[string]store.Folder, len(prev))
	for _, f := range prev {
		prevByMailbox[f.Mailbox] = f
	}
	curByMailbox := make(map[string]store.Folder, len(cur))
	for _, f := range cur {
		curByMailbox[f.Mailbox] = f
		p, ok := prevByMailbox[f.Mailbox]
		switch {
		case !ok:
			adds = append(adds, f)
		case p.DisplayName != f.DisplayName || p.Type != f.Type || p.ParentID != f.ParentID:
			updates = append(updates, f)
		}
	}
	for _, f := range prev {
		if _, ok := curByMailbox[f.Mailbox]; !ok {
			deletes = append(deletes, f)
		}
	}
	return adds, updates, deletes
}

func folderSyncResponse(syncKey string, adds, updates, deletes []store.Folder) *wbxml.Element {
	changes := wbxml.Node(wbxml.TagFolderHierarchyChanges,
		wbxml.Text(wbxml.TagFolderHierarchyCount, strconv.Itoa(len(adds)+len(updates)+len(deletes))),
	)
	for _, f := range adds {
		changes.Append(folderChange(wbxml.TagFolderHierarchyAdd, f))
	}
	for _, f := range updates {
		changes.Append(folderChange(wbxml.TagFolderHierarchyUpdate, f))
	}
	for _, f := range deletes {
		changes.Append(wbxml.Node(wbxml.TagFolderHierarchyDelete,
			wbxml.Text(wbxml.TagFolderHierarchyServerId, f.ServerID),
		))
	}
	return wbxml.Node(wbxml.TagFolderHierarchyFolderSync,
		wbxml.Text(wbxml.TagFolderHierarchyStatus, strconv.Itoa(fsStatusSuccess)),
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, syncKey),
		changes,
	)
}

func folderChange(tag wbxml.Tag, f store.Folder) *wbxml.Element {
	return wbxml.Node(tag,
		wbxml.Text(wbxml.TagFolderHierarchyServerId, f.ServerID),
		wbxml.Text(wbxml.TagFolderHierarchyParentId, f.ParentID),
		wbxml.Text(wbxml.TagFolderHierarchyDisplayName, f.DisplayName),
		wbxml.Text(wbxml.TagFolderHierarchyType, strconv.Itoa(f.Type)),
	)
}

func folderSyncStatus(code int) *wbxml.Element {
	return wbxml.Node(wbxml.TagFolderHierarchyFolderSync,
		wbxml.Text(wbxml.TagFolderHierarchyStatus, strconv.Itoa(code)),
	)
}

func incKey(k string) string {
	n, err := strconv.Atoi(k)
	if err != nil {
		return "1"
	}
	return strconv.Itoa(n + 1)
}
