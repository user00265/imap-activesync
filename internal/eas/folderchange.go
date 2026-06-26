package eas

import (
	"context"
	"strconv"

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
	newMailbox := displayName
	if parentMailbox != "" {
		newMailbox = parentMailbox + s.hierarchyDelimiter(ctx, req.Account) + displayName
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

	newHier, err := s.rebuildHierarchy(ctx, req, stored)
	if err != nil {
		req.Log.Error("folderupdate: rebuilding hierarchy failed", "err", err)
		return folderChgResp(wbxml.TagFolderHierarchyFolderUpdate, folderChgServer, "", ""), nil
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

// rebuildHierarchy re-lists the backend folders after a mutation, reassigns
// ServerIds (preserving existing ones by mailbox), bumps the SyncKey, and
// persists the new hierarchy.
func (s *Server) rebuildHierarchy(ctx context.Context, req *Request, prev store.FolderHierarchy) (store.FolderHierarchy, error) {
	infos, err := s.listFolders(ctx, req.Account)
	if err != nil {
		return store.FolderHierarchy{}, err
	}
	infos = append(infos, s.davContactFolders(ctx, req)...)
	infos = append(infos, s.davCalendarFolders(ctx, req)...)
	infos = append(infos, s.davTaskFolders(ctx, req)...)
	nh := store.FolderHierarchy{SyncKey: incKey(prev.SyncKey), Folders: assignIDs(infos, prev.Folders)}
	if err := s.store.PutFolderHierarchy(req.Account.Ref, nh); err != nil {
		return store.FolderHierarchy{}, err
	}
	return nh, nil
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
