package eas

import (
	"context"
	"strconv"
	"strings"

	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/account"
	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/imap"
	"imap-activesync/internal/store"
)

// Folder-mutation status values, shared across FolderCreate / FolderUpdate /
// FolderDelete ([MS-ASCMD] 2.2.3.177.3 / .6 / .4). Not every value is valid for
// every command (e.g. FolderDelete has no "parent" concept); each handler emits
// only the ones its spec table defines.
const (
	folderChgSuccess        = 1
	folderChgExists         = 2  // a folder with that name already exists
	folderChgSpecial        = 3  // the folder (or parent) is a special/system folder
	folderChgNotFound       = 4  // the specified folder does not exist
	folderChgParentNotFound = 5  // the specified parent folder does not exist
	folderChgServer         = 6  // server error → retry FolderSync
	folderChgSyncKey        = 9  // synchronization key mismatch/invalid
	folderChgFormat         = 10 // incorrectly formatted request
)

// handleFolderCreate creates a child mailbox under a parent ([MS-ASCMD] 2.2.1.3):
// IMAP CREATE, then a hierarchy resync that assigns the new folder its ServerId.
func (s *Server) handleFolderCreate(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagFolderHierarchyFolderCreate {
		return folderChgResp(wbxml.TagFolderHierarchyFolderCreate, folderChgFormat, "", ""), nil
	}
	syncKey := root.ChildText(wbxml.TagFolderHierarchySyncKey)
	parentID := root.ChildText(wbxml.TagFolderHierarchyParentId)
	displayName := root.ChildText(wbxml.TagFolderHierarchyDisplayName)
	if syncKey == "" || displayName == "" {
		return folderChgResp(wbxml.TagFolderHierarchyFolderCreate, folderChgFormat, "", ""), nil
	}

	stored, status := s.loadHierarchyForChange(req, syncKey)
	if status != folderChgSuccess {
		return folderChgResp(wbxml.TagFolderHierarchyFolderCreate, status, "", ""), nil
	}
	parentMailbox, ok := parentMailboxFor(stored, parentID)
	if !ok {
		return folderChgResp(wbxml.TagFolderHierarchyFolderCreate, folderChgParentNotFound, "", ""), nil
	}
	newMailbox := displayName
	if parentMailbox != "" {
		newMailbox = parentMailbox + s.hierarchyDelimiter(ctx, req.Account) + displayName
	}

	if err := req.Account.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		return cl.Create(newMailbox, nil).Wait()
	}); err != nil {
		if imap.IsAuth(err) {
			return nil, err
		}
		st := folderChgServer
		if imap.IsAlreadyExists(err) {
			st = folderChgExists
		}
		req.Log.Warn("foldercreate: backend create failed", "mailbox", newMailbox, "status", st, "err", err)
		return folderChgResp(wbxml.TagFolderHierarchyFolderCreate, st, "", ""), nil
	}

	newHier, err := s.rebuildHierarchy(ctx, req, stored)
	if err != nil {
		req.Log.Error("foldercreate: rebuilding hierarchy failed", "err", err)
		return folderChgResp(wbxml.TagFolderHierarchyFolderCreate, folderChgServer, "", ""), nil
	}
	req.Log.Notice("folder created", "mailbox", newMailbox, "parent", parentID)
	return folderChgResp(wbxml.TagFolderHierarchyFolderCreate, folderChgSuccess, newHier.SyncKey, serverIDForMailbox(newHier, newMailbox)), nil
}

// handleFolderUpdate renames and/or reparents a folder ([MS-ASCMD] 2.2.1.6) via
// IMAP RENAME.
func (s *Server) handleFolderUpdate(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagFolderHierarchyFolderUpdate {
		return folderChgResp(wbxml.TagFolderHierarchyFolderUpdate, folderChgFormat, "", ""), nil
	}
	syncKey := root.ChildText(wbxml.TagFolderHierarchySyncKey)
	serverID := root.ChildText(wbxml.TagFolderHierarchyServerId)
	parentID := root.ChildText(wbxml.TagFolderHierarchyParentId)
	displayName := root.ChildText(wbxml.TagFolderHierarchyDisplayName)
	if syncKey == "" || serverID == "" || displayName == "" {
		return folderChgResp(wbxml.TagFolderHierarchyFolderUpdate, folderChgFormat, "", ""), nil
	}

	stored, status := s.loadHierarchyForChange(req, syncKey)
	if status != folderChgSuccess {
		return folderChgResp(wbxml.TagFolderHierarchyFolderUpdate, status, "", ""), nil
	}
	folder, ok := folderByID(stored, serverID)
	if !ok {
		return folderChgResp(wbxml.TagFolderHierarchyFolderUpdate, folderChgNotFound, "", ""), nil
	}
	if isSpecialFolder(folder.Type) {
		// For FolderUpdate, "the specified folder is a special folder" is Status 2
		// (shared with name-already-exists), NOT 3 — 3 is the Recipient information
		// folder specifically ([MS-ASCMD] 2.2.3.177.6).
		return folderChgResp(wbxml.TagFolderHierarchyFolderUpdate, folderChgExists, "", ""), nil
	}
	parentMailbox, ok := parentMailboxFor(stored, parentID)
	if !ok {
		return folderChgResp(wbxml.TagFolderHierarchyFolderUpdate, folderChgParentNotFound, "", ""), nil
	}
	delim := s.hierarchyDelimiter(ctx, req.Account)
	newMailbox := displayName
	if parentMailbox != "" {
		newMailbox = parentMailbox + delim + displayName
	}

	if err := req.Account.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		return cl.Rename(folder.Mailbox, newMailbox, nil).Wait()
	}); err != nil {
		if imap.IsAuth(err) {
			return nil, err
		}
		st := folderChgServer
		if imap.IsAlreadyExists(err) {
			st = folderChgExists
		}
		req.Log.Warn("folderupdate: backend rename failed", "from", folder.Mailbox, "to", newMailbox, "status", st, "err", err)
		return folderChgResp(wbxml.TagFolderHierarchyFolderUpdate, st, "", ""), nil
	}

	// [MS-ASCMD] 2.2.1.6 / 2.2.3.166.5: FolderUpdate renames/moves a folder in
	// place without changing its ServerId. Rebuild the hierarchy while mapping
	// the renamed mailbox (and any child mailboxes the IMAP server cascaded) to
	// their existing ServerIds, then update their stored collection Mailbox fields.
	newHier, renamedColls, err := s.rebuildHierarchyAfterRename(ctx, req, stored, folder.Mailbox, newMailbox, delim)
	if err != nil {
		req.Log.Error("folderupdate: rebuilding hierarchy failed", "err", err)
		return folderChgResp(wbxml.TagFolderHierarchyFolderUpdate, folderChgServer, "", ""), nil
	}
	for sid, mb := range renamedColls {
		if coll, has, cerr := s.store.GetCollection(req.Account.Ref, sid); cerr == nil && has {
			coll.Mailbox = mb
			_ = s.store.PutCollection(req.Account.Ref, coll)
		}
	}
	req.Log.Notice("folder updated", "from", folder.Mailbox, "to", newMailbox)
	return folderChgResp(wbxml.TagFolderHierarchyFolderUpdate, folderChgSuccess, newHier.SyncKey, ""), nil
}

// handleFolderDelete deletes a folder ([MS-ASCMD] 2.2.1.4) via IMAP DELETE.
// System folders (Inbox, Sent, etc.) are protected.
func (s *Server) handleFolderDelete(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagFolderHierarchyFolderDelete {
		return folderChgResp(wbxml.TagFolderHierarchyFolderDelete, folderChgFormat, "", ""), nil
	}
	syncKey := root.ChildText(wbxml.TagFolderHierarchySyncKey)
	serverID := root.ChildText(wbxml.TagFolderHierarchyServerId)
	if syncKey == "" || serverID == "" {
		return folderChgResp(wbxml.TagFolderHierarchyFolderDelete, folderChgFormat, "", ""), nil
	}

	stored, status := s.loadHierarchyForChange(req, syncKey)
	if status != folderChgSuccess {
		return folderChgResp(wbxml.TagFolderHierarchyFolderDelete, status, "", ""), nil
	}
	folder, ok := folderByID(stored, serverID)
	if !ok {
		return folderChgResp(wbxml.TagFolderHierarchyFolderDelete, folderChgNotFound, "", ""), nil
	}
	if isSpecialFolder(folder.Type) {
		return folderChgResp(wbxml.TagFolderHierarchyFolderDelete, folderChgSpecial, "", ""), nil
	}

	if err := req.Account.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		return cl.Delete(folder.Mailbox).Wait()
	}); err != nil {
		if imap.IsAuth(err) {
			return nil, err
		}
		req.Log.Warn("folderdelete: backend delete failed", "mailbox", folder.Mailbox, "err", err)
		return folderChgResp(wbxml.TagFolderHierarchyFolderDelete, folderChgServer, "", ""), nil
	}

	newHier, err := s.rebuildHierarchy(ctx, req, stored)
	if err != nil {
		req.Log.Error("folderdelete: rebuilding hierarchy failed", "err", err)
		return folderChgResp(wbxml.TagFolderHierarchyFolderDelete, folderChgServer, "", ""), nil
	}
	req.Log.Notice("folder deleted", "mailbox", folder.Mailbox)
	return folderChgResp(wbxml.TagFolderHierarchyFolderDelete, folderChgSuccess, newHier.SyncKey, ""), nil
}

// loadHierarchyForChange reads the stored hierarchy and validates the request's
// SyncKey against it. It returns the hierarchy and folderChgSuccess on a match,
// or the appropriate failure status (server error / sync-key mismatch).
func (s *Server) loadHierarchyForChange(req *Request, syncKey string) (store.FolderHierarchy, int) {
	stored, has, err := s.store.GetFolderHierarchy(req.Account.Ref)
	if err != nil {
		req.Log.Error("folderchange: reading hierarchy failed", "err", err)
		return store.FolderHierarchy{}, folderChgServer
	}
	if !has || syncKey != stored.SyncKey {
		return store.FolderHierarchy{}, folderChgSyncKey
	}
	return stored, folderChgSuccess
}

// remapRenamedFolders returns a copy of prev whose renamed mailbox (and any
// child mailboxes under oldMailbox+delim that actually appear at their new path
// in liveMailboxes) point to their new paths, plus ServerID -> new mailbox for
// updating stored collection records.
func remapRenamedFolders(prev store.FolderHierarchy, oldMailbox, newMailbox, delim string, liveMailboxes map[string]struct{}) (store.FolderHierarchy, map[string]string) {
	out := prev
	out.Folders = make([]store.Folder, len(prev.Folders))
	copy(out.Folders, prev.Folders)
	renamed := make(map[string]string)
	prefix := ""
	if delim != "" {
		prefix = oldMailbox + delim
	}
	for i := range out.Folders {
		mb := out.Folders[i].Mailbox
		switch {
		case mb == oldMailbox:
			out.Folders[i].Mailbox = newMailbox
			renamed[out.Folders[i].ServerID] = newMailbox
		case prefix != "" && strings.HasPrefix(mb, prefix):
			updated := newMailbox + mb[len(oldMailbox):]
			if _, ok := liveMailboxes[updated]; ok {
				out.Folders[i].Mailbox = updated
				renamed[out.Folders[i].ServerID] = updated
			}
		}
	}
	return out, renamed
}

// rebuildHierarchy re-lists the backend folders after a mutation, reassigns
// ServerIds (preserving existing ones by mailbox and never recycling deleted
// IDs), bumps the SyncKey, persists the new hierarchy, and purges state for any
// removed folders.
func (s *Server) rebuildHierarchy(ctx context.Context, req *Request, prev store.FolderHierarchy) (store.FolderHierarchy, error) {
	nh, _, err := s.rebuildHierarchyAfterRename(ctx, req, prev, "", "", "")
	return nh, err
}

func (s *Server) rebuildHierarchyAfterRename(ctx context.Context, req *Request, prev store.FolderHierarchy, oldMailbox, newMailbox, delim string) (store.FolderHierarchy, map[string]string, error) {
	infos, err := s.listFolders(ctx, req.Account)
	if err != nil {
		return store.FolderHierarchy{}, nil, err
	}
	infos = append(infos, s.davContactFolders(ctx, req)...)
	infos = append(infos, s.davCalendarFolders(ctx, req)...)
	infos = append(infos, s.davTaskFolders(ctx, req)...)

	var renamed map[string]string
	base := prev
	if oldMailbox != "" && newMailbox != "" {
		live := make(map[string]struct{}, len(infos))
		for _, in := range infos {
			live[in.mailbox] = struct{}{}
		}
		base, renamed = remapRenamedFolders(prev, oldMailbox, newMailbox, delim, live)
	}

	folders, nextID := assignIDs(infos, base)
	nh := store.FolderHierarchy{SyncKey: incKey(prev.SyncKey), NextID: nextID, Folders: folders}
	if err := s.store.PutFolderHierarchy(req.Account.Ref, nh); err != nil {
		return store.FolderHierarchy{}, nil, err
	}
	s.purgeRemovedFolders(req.Account.Ref, base.Folders, folders)
	return nh, renamed, nil
}

// hierarchyDelimiter returns the backend's mailbox hierarchy delimiter (default
// "/" if the server does not report one).
func (s *Server) hierarchyDelimiter(ctx context.Context, h *account.Handle) string {
	delim := "/"
	_ = h.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		data, e := cl.List("", "%", nil).Collect()
		if e != nil {
			return e
		}
		for _, d := range data {
			if d.Delim != 0 {
				delim = string(d.Delim)
				break
			}
		}
		return nil
	})
	return delim
}

// parentMailboxFor resolves a ParentId to its backend mailbox path. The reserved
// id "0" means the mailbox root (empty path). Returns false if the id is unknown.
func parentMailboxFor(h store.FolderHierarchy, parentID string) (string, bool) {
	if parentID == "" || parentID == "0" {
		return "", true
	}
	f, ok := folderByID(h, parentID)
	if !ok {
		return "", false
	}
	return f.Mailbox, true
}

func folderByID(h store.FolderHierarchy, serverID string) (store.Folder, bool) {
	for _, f := range h.Folders {
		if f.ServerID == serverID {
			return f, true
		}
	}
	return store.Folder{}, false
}

func serverIDForMailbox(h store.FolderHierarchy, mailbox string) string {
	for _, f := range h.Folders {
		if f.Mailbox == mailbox {
			return f.ServerID
		}
	}
	return ""
}

// isSpecialFolder reports whether a folder type is a system folder that the user
// may not rename or delete (everything except user-created mail, Type 12).
func isSpecialFolder(folderType int) bool {
	return folderType != folderTypeUserMail
}

// folderChgResp builds a FolderCreate/Update/Delete response: Status, then an
// optional SyncKey and ServerId (in the spec's element order).
func folderChgResp(tag wbxml.Tag, status int, syncKey, serverID string) *wbxml.Element {
	n := wbxml.Node(tag, wbxml.Text(wbxml.TagFolderHierarchyStatus, strconv.Itoa(status)))
	if syncKey != "" {
		n.Append(wbxml.Text(wbxml.TagFolderHierarchySyncKey, syncKey))
	}
	if serverID != "" {
		n.Append(wbxml.Text(wbxml.TagFolderHierarchyServerId, serverID))
	}
	return n
}
