package eas

import (
	"context"
	"strconv"
	"sync"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/eas/wbxml"
)

// MoveItems status values ([MS-ASCMD] 2.2.3.177.10).
const (
	moveStatusInvalidSrc = 1 // invalid source collection or item ID
	moveStatusInvalidDst = 2 // invalid destination collection
	moveStatusSuccess    = 3 // moved
	moveStatusSameFolder = 4 // source and destination are the same
	moveStatusMultiDest  = 5 // more than one DstFldId in the request (structural)
	moveStatusRetry      = 7 // transient server condition — retry the MoveItems command
)

// handleMoveItems moves messages between folders ([MS-ASCMD] 2.2.1.12) via IMAP
// MOVE, returning the new server IDs.
//
// Each Move element is independent — different UIDs, no ordering constraint — so
// they are fanned out concurrently. Concurrent pool.Do() calls queue multiple jobs
// simultaneously, which causes maybeScale() to spawn additional data connections up
// to the pool maximum instead of serialising everything through one warm connection.
func (s *Server) handleMoveItems(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagMoveMoveItems {
		return wbxml.Node(wbxml.TagMoveMoveItems), nil
	}
	mvs := root.ChildrenWith(wbxml.TagMoveMove)
	if len(mvs) == 0 {
		return wbxml.Node(wbxml.TagMoveMoveItems), nil
	}
	results := make([]*wbxml.Element, len(mvs))
	var wg sync.WaitGroup
	for i, mv := range mvs {
		src := mv.ChildText(wbxml.TagMoveSrcMsgId)
		srcFld := mv.ChildText(wbxml.TagMoveSrcFldId)
		// [MS-ASCMD] 2.2.3.177.10 Status 5: more than one DstFldId in a Move.
		if dsts := mv.ChildrenWith(wbxml.TagMoveDstFldId); len(dsts) > 1 {
			req.Log.Debug("moveitems: multiple DstFldId in one Move", "src", src, "count", len(dsts))
			results[i] = moveResult(src, "", moveStatusMultiDest)
			continue
		}
		dstFld := mv.ChildText(wbxml.TagMoveDstFldId)
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = s.moveOne(ctx, req, src, srcFld, dstFld)
		}()
	}
	wg.Wait()
	resp := wbxml.Node(wbxml.TagMoveMoveItems)
	for _, r := range results {
		resp.Append(r)
	}
	return resp, nil
}

func (s *Server) moveOne(ctx context.Context, req *Request, src, srcFld, dstFld string) *wbxml.Element {
	status := moveStatusSuccess
	var dstMsgID string

	srcMailbox, okSrc := s.mailboxForCollection(req.Account.Ref, srcFld)
	dstMailbox, okDst := s.mailboxForCollection(req.Account.Ref, dstFld)
	uid := uidFromServerID(src)

	// Reject moves from collections that have never been synced: the server has
	// never issued server IDs for them, so any ServerId in the request was not
	// given by us ([MS-ASCMD] 2.2.1.11; mirrors Z-Push's HasSyncKey() guard).
	srcSynced := false
	if coll, found, _ := s.store.GetCollection(req.Account.Ref, srcFld); found && coll.SyncKey != "" && coll.SyncKey != "0" {
		srcSynced = true
	}

	switch {
	case !okSrc || uid == 0:
		status = moveStatusInvalidSrc
	case !okDst:
		status = moveStatusInvalidDst
	case srcFld == dstFld:
		status = moveStatusSameFolder
	case !srcSynced:
		status = moveStatusInvalidSrc
	default:
		newUID, err := s.doMove(ctx, req, srcMailbox, dstMailbox, uid)
		if err != nil {
			// A backend MOVE/SELECT failure is a transient server condition, not a
			// malformed request: Status 7 tells the client to retry ([MS-ASCMD]
			// 2.2.3.177.10), where Status 5 would wrongly mean "you sent it wrong".
			req.Log.Error("moveitems: move failed", "src", src, "dst_folder", dstFld, "err", err)
			status = moveStatusRetry
		} else {
			// The item left the source (or was never there); drop its stored state so
			// the source Sync doesn't echo a Delete the client already knows about.
			if derr := s.store.DeleteItem(req.Account.Ref, srcFld, src); derr != nil {
				req.Log.Warn("moveitems: clearing moved item's source state failed", "src", src, "err", derr)
			}
			if newUID != 0 {
				dstMsgID = serverID(dstFld, newUID)
			} else {
				// UID MOVE returned OK but no COPYUID: the source UID was not present
				// in the mailbox (already moved or deleted by another client). Return
				// moveStatusInvalidSrc (1) so the client drops this move from its queue.
				// Status 3 (success) without a DstMsgId is a protocol violation
				// ([MS-ASCMD] 2.2.3.180.3) that causes iPhones to retry indefinitely.
				req.Log.Debug("moveitems: source UID not found in mailbox", "src", src, "mailbox", srcMailbox)
				status = moveStatusInvalidSrc
			}
		}
	}

	return moveResult(src, dstMsgID, status)
}

// moveResult builds a MoveItems <Response> for one move.
func moveResult(src, dstMsgID string, status int) *wbxml.Element {
	r := wbxml.Node(wbxml.TagMoveResponse,
		wbxml.Text(wbxml.TagMoveSrcMsgId, src),
		wbxml.Text(wbxml.TagMoveStatus, strconv.Itoa(status)),
	)
	if dstMsgID != "" {
		r.Append(wbxml.Text(wbxml.TagMoveDstMsgId, dstMsgID))
	}
	return r
}

func (s *Server) doMove(ctx context.Context, req *Request, srcMailbox, dstMailbox string, uid goimap.UID) (goimap.UID, error) {
	var newUID goimap.UID
	err := req.Account.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		if _, e := cl.Select(srcMailbox, nil).Wait(); e != nil {
			return e
		}
		data, e := cl.Move(goimap.UIDSetNum(uid), dstMailbox).Wait()
		if e != nil {
			return e
		}
		if data != nil {
			if u, ok := firstUID(data.DestUIDs); ok {
				newUID = u
			}
		}
		return nil
	})
	return newUID, err
}

// firstUID extracts the first UID from a NumSet (the destination UID returned
// by MOVE under UIDPLUS/IMAP4rev2).
func firstUID(ns goimap.NumSet) (goimap.UID, bool) {
	us, ok := ns.(goimap.UIDSet)
	if !ok {
		return 0, false
	}
	nums, ok := us.Nums()
	if !ok || len(nums) == 0 {
		return 0, false
	}
	return nums[0], true
}
