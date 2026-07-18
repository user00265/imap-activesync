package eas

import (
	"context"
	"errors"
	"strconv"
	"strings"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/imap"
	"imap-activesync/internal/store"
)

// errObjectGone is returned by applyFlags when the target UID was not present in
// the selected mailbox — UID STORE returned OK with zero FETCH responses. The
// caller must report syncStatusObjectGone (8) rather than success so the client
// removes the stale item from its queue instead of retrying indefinitely.
var errObjectGone = errors.New("sync: message not found in mailbox")

// applyClientCommands applies the device's changes (Change/Delete/Fetch) to the
// backend before server changes are computed, and returns any Responses (for
// Fetch) plus whether anything was processed. Stored item state is updated so
// the subsequent server diff does not echo the client's own changes back.
func (s *Server) applyClientCommands(ctx context.Context, req *Request, collID, mailbox string, c *wbxml.Element, pref bodyPref) (*wbxml.Element, bool, error) {
	cmds := c.Child(wbxml.TagAirSyncCommands)
	if cmds == nil || len(cmds.Children) == 0 {
		return nil, false, nil
	}
	ref := req.Account.Ref
	class := s.collectionClass(ref, collID)
	deletesAsMoves := parseDeletesAsMoves(c)
	trash := s.deletedMailbox(ref)

	var fetchUIDs []goimap.UID
	fetchSID := make(map[goimap.UID]string)
	var addResults []addResult
	// Per-item failures are reported in-band (each item gets its own Status) so a
	// single bad item never aborts the whole collection ([MS-ASCMD] 2.2.3.177.17,
	// Item scope). Only a mailbox-level fault (SELECT) or an auth rejection is fatal.
	var itemResponses []*wbxml.Element
	var earlyFetch []*wbxml.Element
	processed := false

	err := req.Account.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		if commandsNeedWrite(cmds) {
			if _, e := cl.Select(mailbox, nil).Wait(); e != nil { // read-write
				return e // mailbox-level failure: the whole collection can't proceed
			}
		}
		for _, cmd := range cmds.Children {
			switch cmd.Tag {
			case wbxml.TagAirSyncChange:
				sid := cmd.ChildText(wbxml.TagAirSyncServerId)
				uid := uidFromServerID(sid)
				if uid == 0 {
					req.Log.Debug("sync: client Change for unparseable ServerId", "server_id", sid)
					itemResponses = append(itemResponses, changeError(sid, syncStatusObjectGone))
					continue
				}
				ad := cmd.Child(wbxml.TagAirSyncApplicationData)
				if e := applyFlags(cl, uid, ad); e != nil {
					if errors.Is(e, errObjectGone) {
						// UID no longer exists in this mailbox (moved or deleted by
						// another client). Tell the phone so it clears the stale item.
						// processed=true so the sync key advances and the per-item
						// Status=8 is included in the response, not silently dropped.
						req.Log.Debug("sync: client Change on gone message", "server_id", sid)
						itemResponses = append(itemResponses, changeError(sid, syncStatusObjectGone))
						processed = true
						continue
					}
					if imap.IsAuth(e) {
						return e
					}
					req.Log.Warn("sync: applying client Change failed", "server_id", sid, "err", e)
					itemResponses = append(itemResponses, changeError(sid, syncStatusConversion))
					continue
				}
				if it, ok, _ := s.store.GetItem(ref, collID, sid); ok && ad != nil {
					if r := ad.ChildText(wbxml.TagEmailRead); r != "" {
						it.Read = r == "1"
						_ = s.store.PutItem(ref, collID, it)
					}
				}
				processed = true
			case wbxml.TagAirSyncDelete:
				sid := cmd.ChildText(wbxml.TagAirSyncServerId)
				uid := uidFromServerID(sid)
				if uid == 0 {
					req.Log.Debug("sync: client Delete for unparseable ServerId", "server_id", sid)
					itemResponses = append(itemResponses, deleteError(sid, syncStatusObjectGone))
					continue
				}
				if e := deleteMessage(cl, uid, mailbox, trash, deletesAsMoves); e != nil {
					if imap.IsAuth(e) {
						return e
					}
					req.Log.Warn("sync: deleting client item failed", "server_id", sid, "err", e)
					itemResponses = append(itemResponses, deleteError(sid, syncStatusObjectGone))
					processed = true
					continue
				}
				_ = s.store.DeleteItem(ref, collID, sid)
				processed = true
			case wbxml.TagAirSyncFetch:
				sid := cmd.ChildText(wbxml.TagAirSyncServerId)
				uid := uidFromServerID(sid)
				if uid == 0 {
					req.Log.Debug("sync: client Fetch for unparseable ServerId", "server_id", sid)
					earlyFetch = append(earlyFetch, fetchResponse(sid, fetchStatusNotFound, nil))
					continue
				}
				fetchUIDs = append(fetchUIDs, uid)
				fetchSID[uid] = sid
			case wbxml.TagAirSyncAdd:
				clientID := cmd.ChildText(wbxml.TagAirSyncClientId)
				// Client-created items: supported for Notes (a note is an APPENDed
				// message). Mail drafts via Add are deferred — report the item as
				// non-creatable rather than silently dropping it (which would loop
				// the client retrying forever).
				if class != classNotes {
					req.Log.Debug("sync: client Add unsupported on this collection", "class", int(class))
					itemResponses = append(itemResponses, addError(clientID, syncStatusConversion))
					continue
				}
				ad := cmd.Child(wbxml.TagAirSyncApplicationData)
				if ad == nil {
					req.Log.Debug("sync: client Add carried no ApplicationData", "client_id", clientID)
					itemResponses = append(itemResponses, addError(clientID, syncStatusProtocol))
					continue
				}
				uid, e := appendNote(cl, mailbox, ad)
				if e != nil {
					if imap.IsAuth(e) {
						return e
					}
					status := syncStatusConversion
					if imap.IsOverQuota(e) {
						status = syncStatusOutOfSpace
					}
					req.Log.Warn("sync: client Add (note) failed", "client_id", clientID, "status", status, "err", e)
					itemResponses = append(itemResponses, addError(clientID, status))
					continue
				}
				sid := serverID(collID, uid)
				_ = s.store.PutItem(ref, collID, store.Item{ServerID: sid, UID: uint32(uid), Read: true})
				addResults = append(addResults, addResult{clientID: clientID, serverID: sid})
				processed = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}

	if len(addResults) == 0 && len(fetchUIDs) == 0 && len(itemResponses) == 0 && len(earlyFetch) == 0 {
		return nil, processed, nil
	}

	responses := wbxml.Node(wbxml.TagAirSyncResponses)
	for _, ar := range addResults {
		responses.Append(addResponse(ar.clientID, ar.serverID))
	}
	for _, ir := range itemResponses {
		responses.Append(ir)
	}
	for _, ef := range earlyFetch {
		responses.Append(ef)
	}
	if len(fetchUIDs) > 0 {
		emails, err := s.fetchEmails(ctx, req, mailbox, fetchUIDs, 0)
		if err != nil {
			return nil, false, err
		}
		for _, uid := range fetchUIDs {
			sid := fetchSID[uid]
			if em, ok := emails[uid]; ok {
				responses.Append(fetchResponse(sid, 1, renderItemData(class, em, collID, pref)))
			} else {
				responses.Append(fetchResponse(sid, fetchStatusNotFound, nil))
			}
		}
	}
	return responses, true, nil
}

// addResult records a client-created item's ClientId → assigned ServerId.
type addResult struct {
	clientID string
	serverID string
}

func addResponse(clientID, serverID string) *wbxml.Element {
	return wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, clientID),
		wbxml.Text(wbxml.TagAirSyncStatus, "1"),
		wbxml.Text(wbxml.TagAirSyncServerId, serverID),
	)
}

// addError reports a failed client Add with a per-item Status ([MS-ASCMD]
// 2.2.3.177.17: Status is a required child of Add) and no ServerId.
func addError(clientID string, status int) *wbxml.Element {
	return wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, clientID),
		wbxml.Text(wbxml.TagAirSyncStatus, strconv.Itoa(status)),
	)
}

// changeError reports a failed client Change with a per-item Status.
func changeError(serverID string, status int) *wbxml.Element {
	return wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, serverID),
		wbxml.Text(wbxml.TagAirSyncStatus, strconv.Itoa(status)),
	)
}

// deleteError reports a failed client Delete with a per-item Status
// ([MS-ASCMD] 2.2.3.177.17: item-scope Status in the Responses block).
func deleteError(serverID string, status int) *wbxml.Element {
	return wbxml.Node(wbxml.TagAirSyncDelete,
		wbxml.Text(wbxml.TagAirSyncServerId, serverID),
		wbxml.Text(wbxml.TagAirSyncStatus, strconv.Itoa(status)),
	)
}

// fetchStatusNotFound is the Sync Fetch status for a missing object.
const fetchStatusNotFound = 8

func commandsNeedWrite(cmds *wbxml.Element) bool {
	for _, cmd := range cmds.Children {
		if cmd.Tag == wbxml.TagAirSyncChange || cmd.Tag == wbxml.TagAirSyncDelete {
			return true
		}
	}
	return false
}

// applyFlags applies the Read and Flag changes in a client Change's
// ApplicationData to the message via STORE. It returns errObjectGone when the
// UID is not present in the selected mailbox (STORE returns OK with zero FETCH
// responses — per RFC 3501 the server always echoes updated flags on a match).
func applyFlags(cl *imapclient.Client, uid goimap.UID, ad *wbxml.Element) error {
	if ad == nil {
		return nil
	}
	us := goimap.UIDSetNum(uid)
	if r := ad.ChildText(wbxml.TagEmailRead); r != "" {
		op := goimap.StoreFlagsDel
		if r == "1" {
			op = goimap.StoreFlagsAdd
		}
		msgs, err := cl.Store(us, &goimap.StoreFlags{Op: op, Flags: []goimap.Flag{goimap.FlagSeen}}, nil).Collect()
		if err != nil {
			return err
		}
		if len(msgs) == 0 {
			return errObjectGone
		}
	}
	if flag := ad.Child(wbxml.TagEmailFlag); flag != nil {
		op := goimap.StoreFlagsDel // an empty Flag element clears the flag
		if len(flag.Children) > 0 {
			op = goimap.StoreFlagsAdd
		}
		msgs, err := cl.Store(us, &goimap.StoreFlags{Op: op, Flags: []goimap.Flag{goimap.FlagFlagged}}, nil).Collect()
		if err != nil {
			return err
		}
		if len(msgs) == 0 {
			return errObjectGone
		}
	}
	return nil
}

// deleteMessage removes a message: when DeletesAsMoves is set and a Deleted
// Items mailbox exists, MOVE it there; otherwise mark \Deleted and expunge.
func deleteMessage(cl *imapclient.Client, uid goimap.UID, mailbox, trash string, asMove bool) error {
	us := goimap.UIDSetNum(uid)
	if asMove && trash != "" && trash != mailbox {
		_, err := cl.Move(us, trash).Wait()
		return err
	}
	if _, err := cl.Store(us, &goimap.StoreFlags{Op: goimap.StoreFlagsAdd, Flags: []goimap.Flag{goimap.FlagDeleted}}, nil).Collect(); err != nil {
		return err
	}
	_, err := cl.Expunge().Collect()
	return err
}

func (s *Server) deletedMailbox(ref store.AccountRef) string {
	fh, ok, err := s.store.GetFolderHierarchy(ref)
	if err != nil || !ok {
		return ""
	}
	for _, f := range fh.Folders {
		if f.Type == folderTypeDeleted {
			return f.Mailbox
		}
	}
	return ""
}

func parseDeletesAsMoves(c *wbxml.Element) bool {
	el := c.Child(wbxml.TagAirSyncDeletesAsMoves)
	if el == nil {
		return true // EAS default: deletes move to the Deleted Items folder
	}
	return el.Str() != "0"
}

func uidFromServerID(sid string) goimap.UID {
	i := strings.LastIndex(sid, ":")
	if i < 0 {
		return 0
	}
	n, err := strconv.ParseUint(sid[i+1:], 10, 32)
	if err != nil {
		return 0
	}
	return goimap.UID(n)
}

func fetchResponse(sid string, status int, appData *wbxml.Element) *wbxml.Element {
	f := wbxml.Node(wbxml.TagAirSyncFetch,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		wbxml.Text(wbxml.TagAirSyncStatus, strconv.Itoa(status)),
	)
	if appData != nil {
		f.Append(appData)
	}
	return f
}
