package eas

import (
	"context"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/eas/wbxml"
)

// flagForwarded is the common IMAP keyword for a forwarded message.
const flagForwarded goimap.Flag = "$Forwarded"

// handleSmartReply submits a reply ([MS-ASCMD] 2.2.1.20). The device sends the
// complete reply in <Mime>; the daemon relays it and marks the original message
// (identified by <Source>) \Answered. (Server-side merge of the original for
// thin clients is a future enhancement; modern clients send full content.)
func (s *Server) handleSmartReply(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagComposeMailSmartReply {
		return composeStatus(wbxml.TagComposeMailSmartReply, composeStatusInvalidXML), nil
	}
	if code := s.submitOutbound(ctx, req, root); code != 0 {
		return composeStatus(wbxml.TagComposeMailSmartReply, code), nil
	}
	s.markSource(ctx, req, root, goimap.FlagAnswered)
	return nil, nil
}

// handleSmartForward submits a forward ([MS-ASCMD] 2.2.1.19): relays the
// device's <Mime> and marks the original $Forwarded.
func (s *Server) handleSmartForward(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagComposeMailSmartForward {
		return composeStatus(wbxml.TagComposeMailSmartForward, composeStatusInvalidXML), nil
	}
	if code := s.submitOutbound(ctx, req, root); code != 0 {
		return composeStatus(wbxml.TagComposeMailSmartForward, code), nil
	}
	s.markSource(ctx, req, root, flagForwarded)
	return nil, nil
}

// markSource flags the original message referenced by <Source> (FolderId +
// ItemId). Best-effort: failures are logged, not surfaced.
func (s *Server) markSource(ctx context.Context, req *Request, root *wbxml.Element, flag goimap.Flag) {
	src := root.Child(wbxml.TagComposeMailSource)
	if src == nil {
		return
	}
	collID := src.ChildText(wbxml.TagComposeMailFolderId)
	itemID := src.ChildText(wbxml.TagComposeMailItemId)
	if collID == "" || itemID == "" {
		return
	}
	mailbox, ok := s.mailboxForCollection(req.Account.Ref, collID)
	if !ok {
		return
	}
	uid := uidFromServerID(itemID)
	if uid == 0 {
		return
	}
	err := req.Account.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		if _, e := cl.Select(mailbox, nil).Wait(); e != nil {
			return e
		}
		_, e := cl.Store(goimap.UIDSetNum(uid), &goimap.StoreFlags{
			Op: goimap.StoreFlagsAdd, Flags: []goimap.Flag{flag},
		}, nil).Collect()
		return e
	})
	if err != nil {
		req.Log.Warn("compose: marking source message failed", "flag", string(flag), "err", err)
	}
}
