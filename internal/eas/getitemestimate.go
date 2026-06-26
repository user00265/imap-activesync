package eas

import (
	"context"
	"strconv"

	"imap-activesync/internal/eas/wbxml"
)

// GetItemEstimate status values ([MS-ASCMD] 2.2.3.177.7).
const (
	gieStatusSuccess     = 1
	gieStatusInvalidColl = 2 // collection invalid
	gieStatusNotPrimed   = 3 // sync state not primed (Sync with key 0 first)
	gieStatusInvalidKey  = 4 // invalid sync key
)

// handleGetItemEstimate estimates how many items a Sync would return for each
// requested collection ([MS-ASCMD] 2.2.1.9) by diffing current IMAP state
// against the stored per-item state — the same diff Sync uses, without bodies.
func (s *Server) handleGetItemEstimate(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagGetItemEstimateGetItemEstimate {
		return gieResponse(gieStatusInvalidColl, "", 0), nil
	}
	colls := root.Child(wbxml.TagGetItemEstimateCollections)
	resp := wbxml.Node(wbxml.TagGetItemEstimateGetItemEstimate)
	if colls == nil {
		return resp, nil
	}
	for _, c := range colls.ChildrenWith(wbxml.TagGetItemEstimateCollection) {
		collID := c.ChildText(wbxml.TagGetItemEstimateCollectionId)
		syncKey := c.ChildText(wbxml.TagAirSyncSyncKey) // SyncKey is in the AirSync namespace
		resp.Append(s.estimateOne(ctx, req, collID, syncKey))
	}
	return resp, nil
}

func (s *Server) estimateOne(ctx context.Context, req *Request, collID, syncKey string) *wbxml.Element {
	mailbox, ok := s.mailboxForCollection(req.Account.Ref, collID)
	if !ok {
		return gieResponse(gieStatusInvalidColl, collID, 0)
	}
	if syncKey == "0" {
		return gieResponse(gieStatusNotPrimed, collID, 0)
	}
	stored, has, err := s.store.GetCollection(req.Account.Ref, collID)
	if err != nil || !has || syncKey != stored.SyncKey {
		return gieResponse(gieStatusInvalidKey, collID, 0)
	}

	// Estimate by running the same planner Sync uses, unwindowed and on a throwaway
	// cursor copy (nothing is persisted, no bodies are fetched), then counting the
	// pending adds/changes/deletes.
	updated := stored
	plan, err := s.planMailSync(ctx, req, &updated, collID, mailbox, stored.FilterDays, 1<<30)
	if err != nil {
		// A transient backend fetch failure is NOT an invalid collection (Status 2
		// would send the client off to rebuild its folder hierarchy for nothing).
		// Status 4 directs it to retry via Sync, which is the actual remedy
		// ([MS-ASCMD] 2.2.3.177.7).
		req.Log.Error("getitemestimate: planning failed", "collection", collID, "err", err)
		return gieResponse(gieStatusInvalidKey, collID, 0)
	}
	return gieResponse(gieStatusSuccess, collID, len(plan.adds)+len(plan.changes)+len(plan.deletes))
}

func gieResponse(status int, collID string, estimate int) *wbxml.Element {
	r := wbxml.Node(wbxml.TagGetItemEstimateResponse,
		wbxml.Text(wbxml.TagGetItemEstimateStatus, strconv.Itoa(status)),
	)
	if collID != "" {
		coll := wbxml.Node(wbxml.TagGetItemEstimateCollection,
			wbxml.Text(wbxml.TagGetItemEstimateCollectionId, collID),
			wbxml.Text(wbxml.TagGetItemEstimateEstimate, strconv.Itoa(estimate)),
		)
		r.Append(coll)
	}
	return r
}
