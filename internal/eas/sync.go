package eas

import (
	"bytes"
	"context"
	"sort"
	"strconv"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/imap"
	"imap-activesync/internal/store"
)

// Sync status values ([MS-ASCMD] 2.2.3.177.17).
const (
	syncStatusSuccess        = 1
	syncStatusInvalidKey     = 3
	syncStatusProtocol       = 4
	syncStatusServer         = 5
	syncStatusConversion     = 6  // Item scope: client sent a malformed/invalid item (non-transient)
	syncStatusObjectGone     = 8  // Item scope: referenced object not found on the server
	syncStatusOutOfSpace     = 9  // Item scope: mailbox/account out of disk space
	syncStatusHierarchy      = 12 // folder hierarchy out of date → client re-FolderSyncs
	syncStatusHeartbeatRange = 14 // HeartbeatInterval/Wait out of server-configured bounds
)

// Windowing.
const (
	defaultWindowSize = 100
	maxWindowSize     = 512
)

// handleSync implements the Sync command read path ([MS-ASCMD] 2.2.1.21):
// initial priming, then per-collection Add/Change/Delete computed by diffing
// current IMAP state against the stored per-item state.
//
// When the body is absent or the root carries a <Partial/> tag (or has no
// <Collections> child), the server reuses all previously-stored sync states
// ("partial / empty sync") per [MS-ASCMD] 2.2.1.21 rather than returning a
// protocol error — Android heartbeat-sync relies on this.
func (s *Server) handleSync(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root

	// Malformed (non-nil root with the wrong tag) is still a protocol error.
	if root != nil && root.Tag != wbxml.TagAirSyncSync {
		return syncGlobalStatus(syncStatusProtocol), nil
	}

	// Partial / empty-body sync: nil body OR <Partial/> present ([MS-ASCMD] 2.2.1.21).
	// A non-nil root that carries the right tag but lacks <Collections> is still a
	// protocol error — only an absent body or an explicit <Partial/> flag triggers
	// the stored-state replay path.
	if root == nil || root.Child(wbxml.TagAirSyncPartial) != nil {
		return s.handlePartialSync(ctx, req)
	}

	collsReq := root.Child(wbxml.TagAirSyncCollections)
	if collsReq == nil {
		return syncGlobalStatus(syncStatusProtocol), nil
	}

	// Long-poll Sync: <HeartbeatInterval> (seconds) or <Wait> (minutes) asks the
	// server to hold the connection until a change is detected or the timer fires
	// ([MS-ASCMD] §2.2.3.82 / §2.2.3.163). HeartbeatInterval takes precedence when
	// both are present. Out-of-range returns Status 14 with the adjusted bound.
	var heartbeat time.Duration
	if hi := root.ChildText(wbxml.TagAirSyncHeartbeatInterval); hi != "" {
		secs, _ := strconv.Atoi(hi)
		if secs <= 0 {
			return syncGlobalStatus(syncStatusProtocol), nil
		}
		heartbeat = time.Duration(secs) * time.Second
	} else if w := root.ChildText(wbxml.TagAirSyncWait); w != "" {
		mins, _ := strconv.Atoi(w)
		if mins <= 0 {
			return syncGlobalStatus(syncStatusProtocol), nil
		}
		heartbeat = time.Duration(mins) * time.Minute
	}
	if heartbeat > 0 {
		minHB := s.cfg.Ping.MinHeartbeat.Std()
		maxHB := s.cfg.Ping.MaxHeartbeat.Std()
		if heartbeat < minHB {
			return syncHeartbeatError(minHB), nil
		}
		if heartbeat > maxHB {
			return syncHeartbeatError(maxHB), nil
		}
		return s.handleSyncWithHeartbeat(ctx, req, collsReq, heartbeat)
	}

	respColls := wbxml.Node(wbxml.TagAirSyncCollections)
	for _, c := range collsReq.ChildrenWith(wbxml.TagAirSyncCollection) {
		coll, err := s.syncCollection(ctx, req, c)
		if err != nil {
			// Only a refused credential aborts the whole Sync (→ 401, re-auth);
			// every other backend hiccup is folded into the collection's in-band
			// Status by syncCollection itself.
			return nil, err
		}
		respColls.Append(coll)
	}
	return wbxml.Node(wbxml.TagAirSyncSync, respColls), nil
}

// handlePartialSync serves a Sync with no body, a <Partial/> flag, or no
// <Collections> element. It reloads all active (non-zero SyncKey) collections
// and runs a server-push sync on each, without applying any client commands
// ([MS-ASCMD] 2.2.1.21: "the server SHOULD reuse the stored synchronization
// state").
func (s *Server) handlePartialSync(ctx context.Context, req *Request) (*wbxml.Element, error) {
	colls, err := s.store.ListCollections(req.Account.Ref)
	if err != nil {
		req.Log.Error("sync: partial sync — listing collections failed", "err", err)
		return syncGlobalStatus(syncStatusServer), nil
	}

	respColls := wbxml.Node(wbxml.TagAirSyncCollections)
	for _, coll := range colls {
		if coll.SyncKey == "" || coll.SyncKey == "0" {
			continue // un-primed collections have nothing to push
		}
		// Synthesise a minimal <Collection> element carrying the stored key and
		// CollectionId. parseBodyPref / parseWindowSize / parseGetChanges all
		// return safe defaults when the optional children are absent.
		synth := wbxml.Node(wbxml.TagAirSyncCollection,
			wbxml.Text(wbxml.TagAirSyncSyncKey, coll.SyncKey),
			wbxml.Text(wbxml.TagAirSyncCollectionId, coll.CollectionID),
			wbxml.Text(wbxml.TagAirSyncGetChanges, "1"),
		)
		resp, cerr := s.syncCollection(ctx, req, synth)
		if cerr != nil {
			return nil, cerr // auth rejection bubbles up as 401
		}
		respColls.Append(resp)
	}
	return wbxml.Node(wbxml.TagAirSyncSync, respColls), nil
}

// handleSyncWithHeartbeat implements the long-poll Sync variant ([MS-ASCMD]
// §2.2.3.82 / §2.2.3.163). Phase 1 runs a fast pass through all collections;
// if any show changes (server Commands or client-command Responses), the result
// is returned immediately. Otherwise the server holds the connection for up to
// heartbeat, watches for IMAP IDLE notifications, then runs a second pass over
// only the collections that signalled a change.
func (s *Server) handleSyncWithHeartbeat(ctx context.Context, req *Request, collsEl *wbxml.Element, heartbeat time.Duration) (*wbxml.Element, error) {
	type entry struct {
		id   string
		elem *wbxml.Element // original client Collection element
		resp *wbxml.Element // fast-pass response
	}

	var reqColls []*wbxml.Element
	if collsEl != nil {
		reqColls = collsEl.ChildrenWith(wbxml.TagAirSyncCollection)
	}
	entries := make([]entry, 0, len(reqColls))

	// Phase 1: fast pass — apply client commands and check for server changes.
	for _, c := range reqColls {
		resp, err := s.syncCollection(ctx, req, c)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry{
			id:   c.ChildText(wbxml.TagAirSyncCollectionId),
			elem: c,
			resp: resp,
		})
	}

	// Return immediately if any collection already has server or client changes.
	for _, e := range entries {
		if syncCollHasChanges(e.resp) {
			resps := make([]*wbxml.Element, len(entries))
			for i, en := range entries {
				resps[i] = en.resp
			}
			return syncBuildResponse(resps), nil
		}
	}

	// Subscribe to IMAP IDLE for email/notes collections. DAV-backed classes
	// (calendar/contacts/tasks) don't support IMAP notifications.
	var mailboxes []string
	collByMailbox := make(map[string]string)
	for _, e := range entries {
		cl := s.collectionClass(req.Account.Ref, e.id)
		if cl == classContacts || cl == classCalendar || cl == classTasks {
			continue
		}
		if mb, ok := s.mailboxForCollection(req.Account.Ref, e.id); ok {
			mailboxes = append(mailboxes, mb)
			collByMailbox[mb] = e.id
		}
	}

	notes := req.Account.Subscribe(mailboxes)

	var changedMailboxes []string
	if already := s.pingCheckModSeq(ctx, req, mailboxes, collByMailbox); len(already) > 0 {
		req.Log.Debug("sync: long-poll — changes already present at subscribe time", "mailboxes", already)
		changedMailboxes = already
	} else {
		req.Log.Debug("sync: long-poll wait", "collections", len(entries), "heartbeat", heartbeat)
		changedMailboxes = pingWait(ctx, notes, mailboxes, heartbeat)
	}

	if len(changedMailboxes) == 0 {
		// Heartbeat expired or client disconnected — return empty fast-pass responses.
		resps := make([]*wbxml.Element, len(entries))
		for i, e := range entries {
			resps[i] = e.resp
		}
		return syncBuildResponse(resps), nil
	}
	req.Log.Debug("sync: long-poll changes detected", "mailboxes", changedMailboxes)

	// Phase 3: re-run syncCollection for changed collections using synthetic
	// elements (GetChanges only; client commands were already applied in phase 1).
	changedIDs := make(map[string]bool, len(changedMailboxes))
	for _, mb := range changedMailboxes {
		if cid, ok := collByMailbox[mb]; ok {
			changedIDs[cid] = true
		}
	}

	respColls := wbxml.Node(wbxml.TagAirSyncCollections)
	for _, e := range entries {
		if !changedIDs[e.id] {
			respColls.Append(e.resp)
			continue
		}
		synth := wbxml.Node(wbxml.TagAirSyncCollection,
			wbxml.Text(wbxml.TagAirSyncSyncKey, e.elem.ChildText(wbxml.TagAirSyncSyncKey)),
			wbxml.Text(wbxml.TagAirSyncCollectionId, e.id),
			wbxml.Text(wbxml.TagAirSyncGetChanges, "1"),
		)
		if ws := e.elem.Child(wbxml.TagAirSyncWindowSize); ws != nil {
			synth.Append(ws)
		}
		if opts := e.elem.Child(wbxml.TagAirSyncOptions); opts != nil {
			synth.Append(opts)
		}
		resp, err := s.syncCollection(ctx, req, synth)
		if err != nil {
			return nil, err
		}
		respColls.Append(resp)
	}
	return wbxml.Node(wbxml.TagAirSyncSync, respColls), nil
}

// syncCollHasChanges reports whether a collection response carries server
// Commands or client-command Responses that warrant an immediate return.
func syncCollHasChanges(coll *wbxml.Element) bool {
	if coll == nil {
		return false
	}
	if c := coll.Child(wbxml.TagAirSyncCommands); c != nil && len(c.Children) > 0 {
		return true
	}
	if r := coll.Child(wbxml.TagAirSyncResponses); r != nil && len(r.Children) > 0 {
		return true
	}
	return false
}

// syncBuildResponse assembles the outer <Sync><Collections>…</Collections></Sync>
// element from the per-collection responses already computed.
func syncBuildResponse(resps []*wbxml.Element) *wbxml.Element {
	respColls := wbxml.Node(wbxml.TagAirSyncCollections)
	for _, r := range resps {
		respColls.Append(r)
	}
	return wbxml.Node(wbxml.TagAirSyncSync, respColls)
}

// syncHeartbeatError returns the Status 14 response for an out-of-bounds
// HeartbeatInterval, with the corrected bound in seconds ([MS-ASCMD] 2.2.3.82).
func syncHeartbeatError(bound time.Duration) *wbxml.Element {
	return wbxml.Node(wbxml.TagAirSyncSync,
		wbxml.Text(wbxml.TagAirSyncStatus, strconv.Itoa(syncStatusHeartbeatRange)),
		wbxml.Text(wbxml.TagAirSyncHeartbeatInterval, strconv.Itoa(int(bound.Seconds()))),
	)
}

// syncCollection processes one <Collection>. It returns a non-nil error ONLY for
// a backend authentication rejection, which must abort the request as HTTP 401
// so the device re-authenticates; all other failures (invalid key, transient
// backend trouble) are reported in-band via the collection's Sync Status.
func (s *Server) syncCollection(ctx context.Context, req *Request, c *wbxml.Element) (*wbxml.Element, error) {
	collID := c.ChildText(wbxml.TagAirSyncCollectionId)
	syncKey := c.ChildText(wbxml.TagAirSyncSyncKey)
	pref := parseBodyPref(c)
	// Apple clients don't request a <Preview>; for them the truncated Type-1/2 list
	// body is scrubbed to clean text so the message list is readable.
	pref.scrubBody = isAppleDevice(req.Wire.DeviceType)
	// MIMESupport=2 means the client wants full MIME for all items ([MS-ASCMD]
	// 2.2.3.117). Override the body type so email.go returns type-4 (MIME) bodies.
	if opts := c.Child(wbxml.TagAirSyncOptions); opts != nil {
		if opts.ChildText(wbxml.TagAirSyncMIMESupport) == "2" {
			pref.typ = bodyTypeMIME
		}
	}
	window := parseWindowSize(c)
	filterDays, filterPresent := parseFilterType(c)

	mailbox, ok := s.mailboxForCollection(req.Account.Ref, collID)
	if !ok {
		return collStatus(collID, "0", syncStatusHierarchy), nil
	}

	// DAV-backed classes (Contacts, Calendar, Tasks) sync over their own backend;
	// `mailbox` here is the DAV collection path.
	switch s.collectionClass(req.Account.Ref, collID) {
	case classContacts:
		return s.syncDav(ctx, req, c, collID, mailbox, s.contactsBackend, renderContactData, encodeContact, mergeContact), nil
	case classCalendar:
		return s.syncDav(ctx, req, c, collID, mailbox, s.calendarBackend, renderCalendarData, encodeCalendar, mergeCalendar), nil
	case classTasks:
		return s.syncDav(ctx, req, c, collID, mailbox, s.tasksBackend, renderTaskData, encodeTask, mergeTask), nil
	}

	// The phone is actively syncing this IMAP collection — reset the Ping loop
	// counter so repeated Status=2 Pings start fresh. Any Sync attempt (valid key,
	// stale key, or re-prime) proves the phone is not ignoring the notification.
	s.resetPingLoop(req.Account.Ref, collID)

	wantChanges, gcPresent := parseGetChanges(c, syncKey)

	// Initial priming: reset state, hand back SyncKey 1 with no data. GetChanges
	// present-and-(empty or 1) at SyncKey 0 is a protocol error ([MS-ASCMD]
	// 2.2.3.84 → Status 4).
	req.Log.Debug("sync: collection request", "collection", collID, "mailbox", mailbox,
		"class", int(s.collectionClass(req.Account.Ref, collID)), "sync_key", syncKey,
		"window", window, "want_changes", wantChanges)

	if syncKey == "0" {
		if gcPresent && wantChanges {
			return collStatus(collID, "0", syncStatusProtocol), nil
		}
		// SyncKey 0 means the client has no state and wants a fresh prime: reset the
		// collection and drop any cached responses (which now describe a superseded
		// key lineage). Key 0 is NEVER served from cache — a re-prime must re-read.
		s.clearSyncCache(req.Account.Ref, collID)
		_ = s.store.ClearItems(req.Account.Ref, collID)
		_ = s.store.PutCollection(req.Account.Ref, store.Collection{CollectionID: collID, Mailbox: mailbox, SyncKey: "1"})
		req.Log.Debug("sync: primed collection", "collection", collID, "mailbox", mailbox, "new_key", "1")
		return collResponse(collID, "1"), nil
	}

	stored, has, err := s.store.GetCollection(req.Account.Ref, collID)
	// Belt-and-suspenders guard: if this CollectionID's persisted state belongs
	// to a different mailbox (e.g. from a pre-fix DB where IDs shifted), never
	// diff across mailboxes or replay cached responses — force a clean re-prime.
	if has && stored.Mailbox != "" && stored.Mailbox != mailbox {
		s.clearSyncCache(req.Account.Ref, collID)
		req.Log.Warn("sync: collection mailbox mismatch → client must re-prime",
			"collection", collID, "stored_mailbox", stored.Mailbox, "mailbox", mailbox)
		return collStatus(collID, "0", syncStatusInvalidKey), nil
	}
	// A store miss, a stale key, or an unreadable record are all reported in-band
	// as an invalid sync key (the client re-primes from 0) — not as a transport
	// error.
	invalidKey := err != nil || !has || syncKey != stored.SyncKey
	if invalidKey {
		// Tolerate the client repeating the SyncKey it was just answered (pipelined
		// request, or a second device connection one step behind): re-send the same
		// response instead of forcing a re-prime, which loops a large folder forever.
		if resp, ok := s.cachedSyncResponse(req.Account.Ref, collID, syncKey); ok {
			req.Log.Debug("sync: re-sending cached response for repeated key", "collection", collID, "key", syncKey)
			return resp, nil
		}
		req.Log.Debug("sync: invalid sync key → client must re-prime", "collection", collID,
			"client_key", syncKey, "stored_key", stored.SyncKey, "has", has)
		return collStatus(collID, "0", syncStatusInvalidKey), nil
	}
	// Preserve the collection's stored FilterDays when <Options>/<FilterType> is
	// omitted (e.g. Partial sync or delta Sync without Options) so an absent
	// option never wipes the sync cursor and re-backfills the folder.
	if !filterPresent {
		filterDays = stored.FilterDays
	}

	// Apply the client's own changes first, then compute server changes so the
	// diff doesn't echo the client's changes back.
	responses, clientProcessed, err := s.applyClientCommands(ctx, req, collID, mailbox, c, pref)
	if err != nil {
		if imap.IsAuth(err) {
			return nil, err
		}
		req.Log.Error("sync: apply client commands failed", "collection", collID, "err", err)
		return collStatus(collID, stored.SyncKey, syncStatusServer), nil
	}

	// GetChanges=0 means the client does NOT want server-side changes returned
	// ([MS-ASCMD] 2.2.3.84) — apply its own commands but compute nothing.
	commands, more := (*wbxml.Element)(nil), false
	updated := stored
	var itemPuts []store.Item
	var itemDeletes []string
	if wantChanges {
		commands, more, updated, itemPuts, itemDeletes, err = s.computeChanges(ctx, req, stored, collID, mailbox, pref, window, filterDays)
		if err != nil {
			if imap.IsAuth(err) {
				return nil, err
			}
			req.Log.Error("sync: compute changes failed", "collection", collID, "err", err)
			// If the client's write commands were applied (writes landed on IMAP) but
			// reading server changes failed, acknowledge the writes anyway by advancing
			// the sync key and returning an empty success (no server Commands). The
			// device's next Ping→Sync cycle will deliver the deferred server changes.
			//
			// Without this, a persistent read failure (bad IMAP FETCH response, slow
			// connection, email that triggers a server-side error) holds the sync key
			// hostage: the device retries indefinitely, re-applies the same idempotent
			// writes, and eventually gives up — leaving the user convinced their
			// read/delete/move never landed, even though it did.
			if clientProcessed {
				newKey := incKey(stored.SyncKey)
				committed := stored
				committed.CollectionID, committed.Mailbox, committed.SyncKey = collID, mailbox, newKey
				_ = s.store.CommitSync(req.Account.Ref, committed, nil, nil)
				resp := collResponseFull(collID, newKey, responses, nil, false)
				s.cacheSyncResponse(req.Account.Ref, collID, syncKey, resp)
				req.Log.Debug("sync: acknowledged writes despite read failure", "collection", collID,
					"old_key", stored.SyncKey, "new_key", newKey)
				return resp, nil
			}
			return collStatus(collID, stored.SyncKey, syncStatusServer), nil
		}
	}

	hasCommands := commands != nil && len(commands.Children) > 0
	if !clientProcessed && !hasCommands {
		// Nothing to report: keep the same key. Persist the cursor only if it
		// actually advanced (e.g. MODSEQ moved on changes outside the window, or a
		// tied-MODSEQ cursor cleared) so idle Ping→Sync cycles don't fsync on every
		// empty poll.
		if wantChanges && (updated.HighestModSeq != stored.HighestModSeq || updated.ModSeqCursorUID != stored.ModSeqCursorUID) {
			updated.CollectionID, updated.Mailbox, updated.SyncKey = collID, mailbox, stored.SyncKey
			_ = s.store.PutCollection(req.Account.Ref, updated)
		}
		req.Log.Debug("sync: no changes — key unchanged", "collection", collID, "mailbox", mailbox, "key", stored.SyncKey)
		resp := collResponse(collID, stored.SyncKey)
		s.cacheSyncResponse(req.Account.Ref, collID, syncKey, resp)
		return resp, nil
	}

	newKey := incKey(stored.SyncKey)
	updated.CollectionID, updated.Mailbox, updated.SyncKey = collID, mailbox, newKey
	// Commit the windowed item state (legacy path) and the new cursor+key in ONE
	// transaction — one fsync, atomic. The qresync path carries no item rows.
	_ = s.store.CommitSync(req.Account.Ref, updated, itemPuts, itemDeletes)
	req.Log.Debug("sync: collection response", "collection", collID, "mailbox", mailbox,
		"key", stored.SyncKey, "new_key", newKey, "commands", commandCount(commands), "more", more)
	resp := collResponseFull(collID, newKey, responses, commands, more)
	s.cacheSyncResponse(req.Account.Ref, collID, syncKey, resp)
	return resp, nil
}

// cacheSyncResponse records the response produced for reqKey so a repeat of that
// key (pipelined/duplicate request, or a lagging second connection) can be
// answered idempotently instead of forcing a re-prime.
func (s *Server) cacheSyncResponse(ref store.AccountRef, collID, reqKey string, resp *wbxml.Element) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	k := syncCacheKey(ref, collID)
	e := s.syncCache[k]
	if e == nil {
		e = &syncCacheEntry{byKey: make(map[string]*wbxml.Element)}
		s.syncCache[k] = e
	}
	if _, exists := e.byKey[reqKey]; !exists {
		e.order = append(e.order, reqKey)
		for len(e.order) > maxSyncCacheEntries {
			delete(e.byKey, e.order[0])
			e.order = e.order[1:]
		}
	}
	e.byKey[reqKey] = resp
}

// clearSyncCache drops a collection's cached response history (on re-prime).
func (s *Server) clearSyncCache(ref store.AccountRef, collID string) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	delete(s.syncCache, syncCacheKey(ref, collID))
}

// cachedSyncResponse returns the response previously produced for reqKey, if it
// is still in this collection's recent history.
func (s *Server) cachedSyncResponse(ref store.AccountRef, collID, reqKey string) (*wbxml.Element, bool) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if e := s.syncCache[syncCacheKey(ref, collID)]; e != nil {
		if resp, ok := e.byKey[reqKey]; ok {
			return resp, true
		}
	}
	return nil, false
}

func syncCacheKey(ref store.AccountRef, collID string) string {
	return ref.DeviceID + "\x00" + ref.Account + "\x00" + collID
}

// commandCount returns the number of Sync command children, or 0 if nil.
func commandCount(commands *wbxml.Element) int {
	if commands == nil {
		return 0
	}
	return len(commands.Children)
}

// parseGetChanges interprets the Sync Collection's GetChanges element
// ([MS-ASCMD] 2.2.3.84): present-and-"0" → don't return server changes;
// present-and-(empty or "1") → return them. When absent, the default keys off the
// SyncKey (0 → no changes, non-zero → changes). It returns whether the client
// wants changes and whether the element was present.
func parseGetChanges(c *wbxml.Element, syncKey string) (want, present bool) {
	el := c.Child(wbxml.TagAirSyncGetChanges)
	if el == nil {
		return syncKey != "0", false
	}
	return el.Str() != "0", true
}

// overview is the cheap per-message state used for diffing.
type overview struct {
	uid  goimap.UID
	read bool
}

// bodyFetchHeadroom is fetched on top of the client's TruncationSize to cover the
// message headers (SPF/DKIM/ARC/Received chains routinely reach 10-20 KiB on
// modern mail) plus any HTML <head>/<style> block before visible body text.
const bodyFetchHeadroom = 32 * 1024

// bodyFetchCap returns how many raw bytes to fetch per message for a list Sync:
// the client's TruncationSize plus header headroom, or 0 (full body) when the
// client requested no truncation.
func bodyFetchCap(pref bodyPref) int {
	if pref.truncation <= 0 {
		return 0
	}
	return pref.truncation + bodyFetchHeadroom
}

// mailPlan is the outcome of asking the IMAP server what a mail collection needs
// to send next: the add/change/delete UID sets, whether more remain, and (legacy
// path only) the per-item state to persist. The qresync path stores no item rows.
type mailPlan struct {
	mode        string
	adds        []goimap.UID
	changes     []store.Item
	deletes     []string
	more        bool
	itemPuts    []store.Item // legacy fallback persistence
	itemDeletes []string     // legacy fallback persistence
}

// computeChanges asks the server what changed (via the MODSEQ cursor, or the
// legacy diff when CONDSTORE/QRESYNC is unavailable), fetches bodies for the
// windowed additions, and returns the Commands element, whether more remain, the
// advanced collection cursor, and any item state to persist (legacy only).
func (s *Server) computeChanges(ctx context.Context, req *Request, stored store.Collection, collID, mailbox string, pref bodyPref, window, filterDays int) (*wbxml.Element, bool, store.Collection, []store.Item, []string, error) {
	class := s.collectionClass(req.Account.Ref, collID)
	updated := stored

	plan, err := s.planMailSync(ctx, req, &updated, collID, mailbox, filterDays, window)
	if err != nil {
		return nil, false, stored, nil, nil, err
	}

	commands := wbxml.Node(wbxml.TagAirSyncCommands)
	for _, sid := range plan.deletes {
		commands.Append(wbxml.Node(wbxml.TagAirSyncDelete, wbxml.Text(wbxml.TagAirSyncServerId, sid)))
	}
	for _, ch := range plan.changes {
		commands.Append(changeCommand(ch))
	}
	rendered := 0
	if len(plan.adds) > 0 {
		emails, ferr := s.fetchEmails(ctx, req, mailbox, plan.adds, bodyFetchCap(pref))
		if ferr != nil {
			return nil, false, stored, nil, nil, ferr
		}
		s.learnReceivedContacts(req, emails)
		for _, uid := range plan.adds {
			em, ok := emails[uid]
			if !ok {
				req.Log.Debug("sync: add skipped — body fetch returned nothing for UID", "mailbox", mailbox, "uid", uint32(uid))
				continue
			}
			commands.Append(wbxml.Node(wbxml.TagAirSyncAdd,
				wbxml.Text(wbxml.TagAirSyncServerId, serverID(collID, uid)),
				renderItemData(class, em, collID, pref),
			))
			rendered++
		}
	}

	req.Log.Debug("sync: computed changes",
		"collection", collID, "mailbox", mailbox, "mode", plan.mode,
		"adds", len(plan.adds), "rendered", rendered, "changes", len(plan.changes),
		"deletes", len(plan.deletes), "more", plan.more,
		"modseq", updated.HighestModSeq, "high_uid", updated.HighestSentUID,
		"backfill_done", updated.BackfillDone, "filter_days", filterDays)

	return commands, plan.more, updated, plan.itemPuts, plan.itemDeletes, nil
}

// planMailSync runs one backend round trip to decide what to sync: it selects the
// mailbox (CONDSTORE), resets the cursor on a UIDVALIDITY or filter change, and
// dispatches to the backfill, incremental, or legacy planner. The cursor on
// *updated is advanced in place.
func (s *Server) planMailSync(ctx context.Context, req *Request, updated *store.Collection, collID, mailbox string, filterDays, window int) (mailPlan, error) {
	var plan mailPlan
	err := req.Account.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		qr := cl.Caps().Has(goimap.CapQResync)
		sel, e := cl.Select(mailbox, &goimap.SelectOptions{ReadOnly: true, CondStore: qr}).Wait()
		if e != nil {
			return e
		}
		// UIDVALIDITY renumbering or a changed sync window invalidates the cursor:
		// restart the backfill from scratch.
		if (updated.UIDValidity != 0 && sel.UIDValidity != 0 && updated.UIDValidity != sel.UIDValidity) || updated.FilterDays != filterDays {
			updated.HighestModSeq = 0
			updated.ModSeqCursorUID = 0
			updated.HighestSentUID = 0
			updated.BackfillCursorUID = 0
			updated.BackfillDone = false
			updated.PendingDeletes = nil
			if !qr {
				_ = s.store.ClearItems(req.Account.Ref, collID)
			}
		}
		updated.UIDValidity = sel.UIDValidity
		updated.FilterDays = filterDays

		switch {
		case !qr:
			return s.planLegacy(req, cl, sel, collID, window, &plan)
		case !updated.BackfillDone:
			return s.planBackfill(cl, sel, updated, filterDays, window, &plan)
		default:
			return s.planIncremental(cl, sel, updated, collID, window, &plan)
		}
	})
	return plan, err
}

// planBackfill pages the filtered mailbox newest-first. It captures the MODSEQ
// anchor before sending anything (so changes during a long backfill are caught by
// the first incremental sync), then sends the next WindowSize UIDs below the
// stored cursor as Adds.
func (s *Server) planBackfill(cl *imapclient.Client, sel *goimap.SelectData, updated *store.Collection, filterDays, window int, plan *mailPlan) error {
	plan.mode = "backfill"
	if updated.HighestModSeq == 0 {
		updated.HighestModSeq = sel.HighestModSeq // anchor
	}
	crit := &goimap.SearchCriteria{}
	if filterDays > 0 {
		crit.Since = time.Now().AddDate(0, 0, -filterDays)
	}
	sd, e := cl.UIDSearch(crit, &goimap.SearchOptions{ReturnAll: true}).Wait()
	if e != nil {
		return e
	}
	uids := sd.AllUIDs()
	if len(uids) == 0 {
		updated.BackfillDone = true
		return nil
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] > uids[j] }) // newest first
	if uint32(uids[0]) > updated.HighestSentUID {
		updated.HighestSentUID = uint32(uids[0])
	}
	start := 0
	if updated.BackfillCursorUID != 0 {
		for start < len(uids) && uint32(uids[start]) >= updated.BackfillCursorUID {
			start++
		}
	}
	end := start + window
	if end >= len(uids) {
		end = len(uids)
		updated.BackfillDone = true
	} else {
		plan.more = true
	}
	plan.adds = uids[start:end]
	if len(plan.adds) > 0 {
		updated.BackfillCursorUID = uint32(plan.adds[len(plan.adds)-1]) // lowest sent
	}
	return nil
}

// planIncremental asks the server for everything changed since the MODSEQ cursor
// (CHANGEDSINCE) plus the UIDs expunged in that window (VANISHED). New UIDs become
// Adds, lower UIDs become flag Changes, vanished UIDs become Deletes. The cursor
// advances to the mailbox HIGHESTMODSEQ, or — when the change set overflows the
// window — to the last MODSEQ actually sent (plus ModSeqCursorUID when splitting
// inside a tied MODSEQ, since RFC 7162 §3.1.4.1 CHANGEDSINCE is strictly >).
func (s *Server) planIncremental(cl *imapclient.Client, sel *goimap.SelectData, updated *store.Collection, collID string, window int, plan *mailPlan) error {
	plan.mode = "incremental"
	if len(updated.PendingDeletes) > 0 {
		n := min(len(updated.PendingDeletes), window)
		for _, uid := range updated.PendingDeletes[:n] {
			plan.deletes = append(plan.deletes, serverID(collID, goimap.UID(uid)))
		}
		if n < len(updated.PendingDeletes) {
			updated.PendingDeletes = append([]uint32(nil), updated.PendingDeletes[n:]...)
			plan.more = true
		} else {
			updated.PendingDeletes = nil
			if updated.ModSeqCursorUID > 0 || sel.HighestModSeq > updated.HighestModSeq {
				plan.more = true
			}
		}
		return nil
	}
	if sel.HighestModSeq == 0 || (sel.HighestModSeq == updated.HighestModSeq && updated.ModSeqCursorUID == 0) {
		return nil // nothing changed since last sync
	}

	resumingTie := updated.ModSeqCursorUID > 0
	if resumingTie {
		if err := s.planIncrementalTie(cl, sel, updated, collID, window, plan); err != nil {
			return err
		}
		// If all remaining tied-MODSEQ items were expunged before this page ran,
		// ModSeqCursorUID is now 0; fall through to the normal CHANGEDSINCE pass if
		// the mailbox has newer changes.
		if updated.ModSeqCursorUID != 0 || len(plan.adds)+len(plan.changes) > 0 || sel.HighestModSeq <= updated.HighestModSeq {
			return nil
		}
	}

	var us goimap.UIDSet
	us.AddRange(1, 0) // 1:*
	cmd := cl.Fetch(us, &goimap.FetchOptions{
		UID: true, Flags: true, ModSeq: true,
		ChangedSince: updated.HighestModSeq, Vanished: true,
	})
	msgs, e := cmd.Collect()
	if e != nil {
		return e
	}
	var vanishedUIDs []uint32
	if vanished, ok := cmd.Vanished().Nums(); ok {
		for _, u := range vanished {
			uid := uint32(u)
			if uid >= updated.BackfillCursorUID && uid <= updated.HighestSentUID { // only what the device knows about
				vanishedUIDs = append(vanishedUIDs, uid)
			}
		}
	}

	// Order changed messages by (MODSEQ, UID) ascending so windowed pagination
	// across both distinct and tied MODSEQs is deterministic; classify add-vs-change
	// against the ORIGINAL high-water UID.
	sortMsgsByModSeqUID(msgs)
	items := buildIncrementalItems(msgs, updated.BackfillCursorUID, updated.HighestSentUID)

	// Honor WindowSize ([MS-ASCMD] 2.2.3.199) across Deletes, Adds, and Changes.
	// When deletes alone meet or exceed WindowSize and there are also changed or
	// added items, reserve 1 slot for the first item so HighestModSeq advances
	// and avoids a VANISHED re-fetch loop while overflow deletes drain via
	// PendingDeletes on subsequent pages.
	deleteLimit := window
	if len(items) > 0 && len(vanishedUIDs) >= window {
		deleteLimit = window - 1
	}
	if len(vanishedUIDs) > deleteLimit {
		for _, uid := range vanishedUIDs[:deleteLimit] {
			plan.deletes = append(plan.deletes, serverID(collID, goimap.UID(uid)))
		}
		updated.PendingDeletes = append([]uint32(nil), vanishedUIDs[deleteLimit:]...)
		plan.more = true
	} else {
		for _, uid := range vanishedUIDs {
			plan.deletes = append(plan.deletes, serverID(collID, goimap.UID(uid)))
		}
	}

	budget := window - len(plan.deletes)
	sent := items
	if len(items) > budget {
		sent = items[:budget]
		plan.more = true
	}
	applyIncrementalSent(sent, collID, updated, plan)

	if len(sent) < len(items) {
		last := sent[len(sent)-1]
		updated.HighestModSeq = last.modseq
		if items[len(sent)].modseq == last.modseq {
			// Split inside a tied MODSEQ: record last sent UID so the next Sync
			// resumes at this MODSEQ without dropping siblings.
			updated.ModSeqCursorUID = uint32(last.uid)
		} else {
			updated.ModSeqCursorUID = 0
		}
	} else {
		updated.HighestModSeq = sel.HighestModSeq
		updated.ModSeqCursorUID = 0
	}
	return nil
}

// incrementalItem is one changed/added message discovered by CHANGEDSINCE.
type incrementalItem struct {
	uid    goimap.UID
	read   bool
	modseq uint64
	isAdd  bool
}

// planIncrementalTie finishes a tied MODSEQ that was split across a window
// boundary on the previous Sync. It processes only messages at
// updated.HighestModSeq with UID > updated.ModSeqCursorUID; once that MODSEQ is
// drained, ModSeqCursorUID resets to 0 and any newer MODSEQ (> HighestModSeq)
// is picked up on the next Sync with VANISHED enabled so no expunges are missed.
func (s *Server) planIncrementalTie(cl *imapclient.Client, sel *goimap.SelectData, updated *store.Collection, collID string, window int, plan *mailPlan) error {
	var us goimap.UIDSet
	us.AddRange(1, 0) // 1:*
	opts := &goimap.FetchOptions{UID: true, Flags: true, ModSeq: true}
	if updated.HighestModSeq > 1 {
		opts.ChangedSince = updated.HighestModSeq - 1
	}
	msgs, e := cl.Fetch(us, opts).Collect()
	if e != nil {
		return e
	}
	sortMsgsByModSeqUID(msgs)

	var tied []*imapclient.FetchMessageBuffer
	for _, m := range msgs {
		if m.ModSeq == updated.HighestModSeq && uint32(m.UID) > updated.ModSeqCursorUID && uint32(m.UID) >= updated.BackfillCursorUID {
			tied = append(tied, m)
		}
	}
	if len(tied) == 0 {
		updated.ModSeqCursorUID = 0
		return nil
	}

	items := buildIncrementalItems(tied, updated.BackfillCursorUID, updated.HighestSentUID)
	sent := items
	if len(items) > window {
		sent = items[:window]
		plan.more = true
	}
	applyIncrementalSent(sent, collID, updated, plan)

	if plan.more {
		updated.ModSeqCursorUID = uint32(sent[len(sent)-1].uid)
		return nil
	}
	updated.ModSeqCursorUID = 0
	if sel.HighestModSeq > updated.HighestModSeq {
		// Newer changes/expunges arrived while we were draining this tied MODSEQ;
		// signal MoreAvailable so the next Sync fetches > HighestModSeq with VANISHED.
		plan.more = true
	}
	return nil
}

func sortMsgsByModSeqUID(msgs []*imapclient.FetchMessageBuffer) {
	sort.Slice(msgs, func(i, j int) bool {
		if msgs[i].ModSeq != msgs[j].ModSeq {
			return msgs[i].ModSeq < msgs[j].ModSeq
		}
		return msgs[i].UID < msgs[j].UID
	})
}

func buildIncrementalItems(msgs []*imapclient.FetchMessageBuffer, minUID, highUID uint32) []incrementalItem {
	items := make([]incrementalItem, 0, len(msgs))
	for _, m := range msgs {
		if uint32(m.UID) < minUID {
			continue
		}
		items = append(items, incrementalItem{
			uid:    m.UID,
			read:   hasFlag(m.Flags, goimap.FlagSeen),
			modseq: m.ModSeq,
			isAdd:  uint32(m.UID) > highUID,
		})
	}
	return items
}

func applyIncrementalSent(sent []incrementalItem, collID string, updated *store.Collection, plan *mailPlan) {
	for _, it := range sent {
		if it.isAdd {
			plan.adds = append(plan.adds, it.uid)
			if uint32(it.uid) > updated.HighestSentUID {
				updated.HighestSentUID = uint32(it.uid)
			}
		} else {
			plan.changes = append(plan.changes, store.Item{ServerID: serverID(collID, it.uid), UID: uint32(it.uid), Read: it.read})
		}
	}
	sort.Slice(plan.adds, func(i, j int) bool { return plan.adds[i] < plan.adds[j] })
}

// planLegacy is the fallback for backends without CONDSTORE/QRESYNC: the classic
// diff of the live mailbox against stored per-item rows. It accumulates the item
// state into the plan so syncCollection can persist it (with the new key) in one
// transaction via CommitSync — avoiding the per-item fsync storm.
func (s *Server) planLegacy(req *Request, cl *imapclient.Client, sel *goimap.SelectData, collID string, window int, plan *mailPlan) error {
	plan.mode = "legacy"
	ref := req.Account.Ref
	var current []overview
	if sel.NumMessages > 0 {
		var seq goimap.SeqSet
		seq.AddRange(1, 0)
		msgs, e := cl.Fetch(seq, &goimap.FetchOptions{UID: true, Flags: true}).Collect()
		if e != nil {
			return e
		}
		current = make([]overview, 0, len(msgs))
		for _, m := range msgs {
			current = append(current, overview{uid: m.UID, read: hasFlag(m.Flags, goimap.FlagSeen)})
		}
	}
	storedItems := map[string]store.Item{}
	_ = s.store.ForEachItem(ref, collID, func(it store.Item) error {
		storedItems[it.ServerID] = it
		return nil
	})
	adds, changes, deletes := diffItems(collID, current, storedItems)
	total := len(deletes) + len(changes) + len(adds)
	plan.more = total > window
	budget := window
	for _, sid := range deletes {
		if budget <= 0 {
			break
		}
		plan.deletes = append(plan.deletes, sid)
		plan.itemDeletes = append(plan.itemDeletes, sid)
		budget--
	}
	for _, ch := range changes {
		if budget <= 0 {
			break
		}
		plan.changes = append(plan.changes, ch)
		plan.itemPuts = append(plan.itemPuts, ch)
		budget--
	}
	for _, a := range adds {
		if budget <= 0 {
			break
		}
		plan.adds = append(plan.adds, a.uid)
		plan.itemPuts = append(plan.itemPuts, store.Item{ServerID: serverID(collID, a.uid), UID: uint32(a.uid), Read: a.read})
		budget--
	}
	return nil
}

// parseFilterType maps the device's AirSync FilterType ([MS-ASCMD] 2.2.3.78.2,
// email scope) to a backfill cutoff in days, and reports whether <FilterType>
// was explicitly present in the request. 0 means no date filter (sync all).
// FilterType is a child of the collection's Options element (like BodyPreference).
func parseFilterType(c *wbxml.Element) (days int, present bool) {
	opts := c.Child(wbxml.TagAirSyncOptions)
	if opts == nil {
		return 0, false
	}
	ft := opts.Child(wbxml.TagAirSyncFilterType)
	if ft == nil {
		return 0, false
	}
	switch ft.Str() {
	case "1":
		return 1, true // 1 day
	case "2":
		return 3, true // 3 days
	case "3":
		return 7, true // 1 week
	case "4":
		return 14, true // 2 weeks
	case "5":
		return 30, true // 1 month
	default:
		return 0, true // 0 or unrecognized → no filter
	}
}

// diffItems computes additions, flag changes, and deletions between the current
// mailbox overview and the stored item state.
func diffItems(collID string, current []overview, stored map[string]store.Item) (adds []overview, changes []store.Item, deletes []string) {
	seen := make(map[string]struct{}, len(current))
	for _, ov := range current {
		sid := serverID(collID, ov.uid)
		seen[sid] = struct{}{}
		prev, ok := stored[sid]
		switch {
		case !ok:
			adds = append(adds, ov)
		case prev.Read != ov.read:
			changes = append(changes, store.Item{ServerID: sid, UID: uint32(ov.uid), Read: ov.read})
		}
	}
	for sid := range stored {
		if _, ok := seen[sid]; !ok {
			deletes = append(deletes, sid)
		}
	}
	// Deterministic order: additions ascending by UID, deletes lexicographic.
	sort.Slice(adds, func(i, j int) bool { return adds[i].uid < adds[j].uid })
	sort.Strings(deletes)
	return adds, changes, deletes
}

// fetchEmails fetches envelope, internal date, flags, and the raw body for the
// given UIDs.
func (s *Server) fetchEmails(ctx context.Context, req *Request, mailbox string, uids []goimap.UID, maxBody int) (map[goimap.UID]fetchedEmail, error) {
	out := make(map[goimap.UID]fetchedEmail, len(uids))
	err := req.Account.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		if _, e := cl.Select(mailbox, &goimap.SelectOptions{ReadOnly: true}).Wait(); e != nil {
			return e
		}
		uidSet := goimap.UIDSetNum(uids...)
		// Honor the client's TruncationSize: for the list view it asks for a small
		// preview, so fetch only that many bytes (plus header headroom) instead of
		// pulling the entire raw message of every item — the difference between a
		// fast Sync and a multi-second batch that times the device out. maxBody == 0
		// means the client wants the full body (no truncation).
		body := &goimap.FetchItemBodySection{Peek: true}
		if maxBody > 0 {
			body.Partial = &goimap.SectionPartial{Offset: 0, Size: int64(maxBody)}
		}
		opts := &goimap.FetchOptions{
			UID: true, Flags: true, Envelope: true, InternalDate: true,
			BodyStructure: &goimap.FetchItemBodyStructure{Extended: true},
			BodySection:   []*goimap.FetchItemBodySection{body},
		}
		msgs, e := cl.Fetch(uidSet, opts).Collect()
		if e != nil {
			return e
		}
		var headerOnlyUIDs []goimap.UID
		for _, m := range msgs {
			var raw []byte
			if len(m.BodySection) > 0 {
				raw = m.BodySection[0].Bytes
			}
			if maxBody > 0 && len(raw) >= maxBody && !hasHeaderBodySep(raw) {
				headerOnlyUIDs = append(headerOnlyUIDs, m.UID)
			}
			out[m.UID] = fetchedEmail{
				uid:           m.UID,
				read:          hasFlag(m.Flags, goimap.FlagSeen),
				flagged:       hasFlag(m.Flags, goimap.FlagFlagged),
				envelope:      m.Envelope,
				internalDate:  m.InternalDate,
				raw:           raw,
				bodyStructure: m.BodyStructure,
			}
		}
		// If a partial fetch truncated inside a very large header block (>32 KiB),
		// fetch only the MIME body-decoding headers plus BODY.PEEK[TEXT]<0.maxBody>
		// on the same connection so transport headers never starve the body preview.
		if len(headerOnlyUIDs) > 0 {
			hdrSec := &goimap.FetchItemBodySection{
				Specifier:    goimap.PartSpecifierHeader,
				HeaderFields: []string{"Content-Type", "Content-Transfer-Encoding"},
				Peek:         true,
			}
			txtSec := &goimap.FetchItemBodySection{
				Specifier: goimap.PartSpecifierText,
				Partial:   &goimap.SectionPartial{Offset: 0, Size: int64(maxBody)},
				Peek:      true,
			}
			fallbackMsgs, ferr := cl.Fetch(goimap.UIDSetNum(headerOnlyUIDs...), &goimap.FetchOptions{
				UID:         true,
				BodySection: []*goimap.FetchItemBodySection{hdrSec, txtSec},
			}).Collect()
			if ferr == nil {
				for _, fm := range fallbackMsgs {
					em, ok := out[fm.UID]
					if !ok {
						continue
					}
					hdr := bytes.TrimRight(fm.FindBodySection(hdrSec), "\r\n")
					txt := fm.FindBodySection(txtSec)
					if len(hdr) > 0 {
						em.raw = append(append(hdr, "\r\n\r\n"...), txt...)
					} else {
						em.raw = append([]byte("\r\n"), txt...)
					}
					out[fm.UID] = em
				}
			}
		}
		return nil
	})
	return out, err
}

func (s *Server) mailboxForCollection(ref store.AccountRef, collID string) (string, bool) {
	fh, ok, err := s.store.GetFolderHierarchy(ref)
	if err != nil || !ok {
		return "", false
	}
	for _, f := range fh.Folders {
		if f.ServerID == collID {
			return f.Mailbox, true
		}
	}
	return "", false
}

func changeCommand(it store.Item) *wbxml.Element {
	return wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, it.ServerID),
		wbxml.Node(wbxml.TagAirSyncApplicationData,
			wbxml.Text(wbxml.TagEmailRead, boolBit(it.Read)),
		),
	)
}

// collResponse builds an empty (no-change) collection response: just the key,
// id, and success status.
func collResponse(collID, syncKey string) *wbxml.Element {
	return wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, syncKey),
		wbxml.Text(wbxml.TagAirSyncCollectionId, collID),
		wbxml.Text(wbxml.TagAirSyncStatus, strconv.Itoa(syncStatusSuccess)),
	)
}

// collResponseFull builds a collection response carrying client-command
// Responses and/or server Commands. Order: SyncKey, CollectionId, Status,
// MoreAvailable, Responses, Commands.
func collResponseFull(collID, syncKey string, responses, commands *wbxml.Element, more bool) *wbxml.Element {
	coll := wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, syncKey),
		wbxml.Text(wbxml.TagAirSyncCollectionId, collID),
		wbxml.Text(wbxml.TagAirSyncStatus, strconv.Itoa(syncStatusSuccess)),
	)
	if more {
		coll.Append(wbxml.Empty(wbxml.TagAirSyncMoreAvailable))
	}
	// [MS-ASCMD] 2.2.1.21: the Collection child order is …Status, MoreAvailable,
	// Commands, Responses — Commands MUST precede Responses.
	if commands != nil && len(commands.Children) > 0 {
		coll.Append(commands)
	}
	if responses != nil && len(responses.Children) > 0 {
		coll.Append(responses)
	}
	return coll
}

func collStatus(collID, syncKey string, status int) *wbxml.Element {
	return wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, syncKey),
		wbxml.Text(wbxml.TagAirSyncCollectionId, collID),
		wbxml.Text(wbxml.TagAirSyncStatus, strconv.Itoa(status)),
	)
}

func syncGlobalStatus(status int) *wbxml.Element {
	return wbxml.Node(wbxml.TagAirSyncSync, wbxml.Text(wbxml.TagAirSyncStatus, strconv.Itoa(status)))
}

func parseBodyPref(c *wbxml.Element) bodyPref {
	opts := c.Child(wbxml.TagAirSyncOptions)
	if opts == nil {
		return bodyPref{}
	}
	bp := opts.Child(wbxml.TagAirSyncBaseBodyPreference)
	if bp == nil {
		return bodyPref{}
	}
	typ, _ := strconv.Atoi(bp.ChildText(wbxml.TagAirSyncBaseType))
	tr, _ := strconv.Atoi(bp.ChildText(wbxml.TagAirSyncBaseTruncationSize))
	pv, _ := strconv.Atoi(bp.ChildText(wbxml.TagAirSyncBasePreview))
	return bodyPref{typ: typ, truncation: tr, preview: pv}
}

func parseWindowSize(c *wbxml.Element) int {
	w, _ := strconv.Atoi(c.ChildText(wbxml.TagAirSyncWindowSize))
	switch {
	case w <= 0:
		return defaultWindowSize
	case w > maxWindowSize:
		return maxWindowSize
	default:
		return w
	}
}

func serverID(collID string, uid goimap.UID) string {
	return collID + ":" + strconv.FormatUint(uint64(uid), 10)
}

// learnReceivedContacts upserts the From address of each newly-synced email
// into the learned contact store. This is lower-priority than names from sent
// mail (ContactSourceSent), so it only fills gaps.
func (s *Server) learnReceivedContacts(req *Request, emails map[goimap.UID]fetchedEmail) {
	account := req.Account.Ref.Account
	for _, em := range emails {
		if em.envelope == nil {
			continue
		}
		for _, addr := range em.envelope.From {
			if addr.Mailbox == "" || addr.Host == "" {
				continue
			}
			_ = s.store.UpsertContact(account, store.Contact{
				Email:       addr.Mailbox + "@" + addr.Host,
				DisplayName: addr.Name,
				Source:      store.ContactSourceReceived,
			})
		}
	}
}

func hasFlag(flags []goimap.Flag, want goimap.Flag) bool {
	for _, f := range flags {
		if f == want {
			return true
		}
	}
	return false
}
