package eas

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/imap"
	"imap-activesync/internal/store"
)

// Ping status values ([MS-ASCMD] 2.2.3.177.11).
const (
	pingStatusExpired        = 1 // heartbeat expired, no changes
	pingStatusChanges        = 2 // changes occurred in one or more folders
	pingStatusMissingParams  = 3 // missing required parameters
	pingStatusProtocol       = 4 // malformed request
	pingStatusHeartbeatRange = 5 // heartbeat out of range
	pingStatusTooManyFolders = 6 // too many folders to monitor
	pingStatusHierarchy      = 7 // folder hierarchy out of date
	pingStatusServer         = 8 // server error
)

// Ping folder-resolution outcomes that aren't a clean success: a stale hierarchy
// (client must FolderSync, Status 7) vs a backend/store fault (Status 8).
var (
	errPingHierarchy = errors.New("ping: folder hierarchy stale")
	errPingServer    = errors.New("ping: server error")
)

// handlePing implements the Ping long-poll ([MS-ASCMD] 2.2.1.13). It holds the
// request open for up to the (bounded) heartbeat, watching the requested
// folders via the account's IMAP monitor, and returns as soon as a change is
// seen (Status 2) or the heartbeat expires (Status 1). The wait is bounded by
// the heartbeat timer and the client-disconnect context, never by an HTTP
// server write timeout (which MUST stay unset for this to work).
func (s *Server) handlePing(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root != nil && root.Tag != wbxml.TagPingPing {
		return pingStatus(pingStatusProtocol), nil
	}

	var foldersEl *wbxml.Element
	if root != nil {
		foldersEl = root.Child(wbxml.TagPingFolders)
	}

	var collIDs []string
	var heartbeat time.Duration

	if foldersEl == nil {
		// Bodyless (or folderless) Ping: reuse this device's previous parameters
		// ([MS-ASCMD] 2.2.1.13). Without a remembered full Ping we cannot, so ask
		// the client to resend them (Status 3) rather than reject as malformed.
		cached, ok := s.cachedPingParams(req.Account.Ref)
		if !ok {
			return pingStatus(pingStatusMissingParams), nil
		}
		collIDs = cached.collIDs
		heartbeat = cached.heartbeat
		// A bodyless Ping may still carry a fresh HeartbeatInterval; honor it.
		if root != nil && root.ChildText(wbxml.TagPingHeartbeatInterval) != "" {
			hb, errResp := s.pingHeartbeat(root)
			if errResp != nil {
				return errResp, nil
			}
			heartbeat = hb
		}
	} else {
		folderEls := foldersEl.ChildrenWith(wbxml.TagPingFolder)
		if len(folderEls) == 0 {
			return pingStatus(pingStatusMissingParams), nil
		}
		if len(folderEls) > s.cfg.Ping.MaxFolders {
			return pingTooManyFolders(s.cfg.Ping.MaxFolders), nil
		}
		collIDs = make([]string, 0, len(folderEls))
		for _, f := range folderEls {
			id := f.ChildText(wbxml.TagPingId)
			if id == "" {
				return pingStatus(pingStatusMissingParams), nil
			}
			collIDs = append(collIDs, id)
		}
		hb, errResp := s.pingHeartbeat(root)
		if errResp != nil {
			return errResp, nil
		}
		heartbeat = hb
		// Remember the full parameters so the next bodyless Ping can reuse them.
		s.storePingParams(req.Account.Ref, collIDs, heartbeat)
	}

	mailboxes, collByMailbox, err := s.resolvePingFolders(req.Account.Ref, collIDs)
	if err != nil {
		if errors.Is(err, errPingServer) {
			req.Log.Error("ping: reading folder hierarchy failed", "err", err)
			return pingStatus(pingStatusServer), nil
		}
		return pingStatus(pingStatusHierarchy), nil
	}

	notes := req.Account.Subscribe(mailboxes)

	// Catch-up check: a flag change fired while no Ping goroutine was subscribed
	// (e.g. a concurrent IMAP client reacted to an expunge milliseconds after the
	// previous Ping unsubscribed) would have been dropped by fanoutLocked. A
	// STATUS HIGHESTMODSEQ check here closes that gap: if any mailbox has already
	// advanced past its stored cursor we return Status=2 without waiting.
	var changedMailboxes []string
	if already := s.pingCheckModSeq(ctx, req, mailboxes, collByMailbox); len(already) > 0 {
		req.Log.Debug("ping: changes already present at subscribe time", "mailboxes", already)
		changedMailboxes = already
	} else {
		req.Log.Debug("ping: waiting", "folders", len(mailboxes), "heartbeat", heartbeat.String())
		changedMailboxes = pingWait(ctx, notes, mailboxes, heartbeat)
	}
	if len(changedMailboxes) == 0 {
		if ctx.Err() != nil {
			req.Log.Debug("ping: client disconnected")
		} else {
			req.Log.Debug("ping: heartbeat expired, no changes")
		}
		return pingStatus(pingStatusExpired), nil
	}
	req.Log.Debug("ping: changes detected", "mailboxes", changedMailboxes)

	changedColls := make([]string, 0, len(changedMailboxes))
	seen := make(map[string]struct{}, len(changedMailboxes))
	for _, mb := range changedMailboxes {
		cid, ok := collByMailbox[mb]
		if !ok {
			continue
		}
		if _, dup := seen[cid]; dup {
			continue
		}
		seen[cid] = struct{}{}
		changedColls = append(changedColls, cid)
	}

	// Loop detection: if the same collection keeps appearing in Ping Status=2
	// responses without the phone ever Syncing it, return Status=7 (hierarchy
	// required). iOS treats Status=7 as a stronger signal than Status=2 — after
	// FolderSync it re-syncs all subscribed collections instead of going back to
	// Ping, breaking the Ping→FolderSync→Ping deadlock.
	// Z-Push solved the same problem in ProcessLoopDetectionIsHierarchySyncAdvised()
	// (https://jira.z-hub.io/browse/ZP-1077).
	if s.incPingLoopAny(req.Account.Ref, changedColls) {
		req.Log.Info("ping: Ping→FolderSync→Ping loop detected — returning hierarchy sync to break deadlock",
			"changed", changedColls)
		return pingStatus(pingStatusHierarchy), nil
	}
	return pingChanges(changedColls), nil
}

// pingHeartbeat resolves the requested heartbeat against the configured bounds.
// It returns the duration to use, or a Status 5 response if out of range.
func (s *Server) pingHeartbeat(root *wbxml.Element) (time.Duration, *wbxml.Element) {
	raw := root.ChildText(wbxml.TagPingHeartbeatInterval)
	if raw == "" {
		return s.cfg.Ping.DefaultHeartbeat.Std(), nil
	}
	secs, err := strconv.Atoi(raw)
	if err != nil || secs <= 0 {
		return 0, pingStatus(pingStatusProtocol)
	}
	d := time.Duration(secs) * time.Second
	if minHB := s.cfg.Ping.MinHeartbeat.Std(); d < minHB {
		return 0, pingHeartbeatError(minHB)
	}
	if maxHB := s.cfg.Ping.MaxHeartbeat.Std(); d > maxHB {
		return 0, pingHeartbeatError(maxHB)
	}
	return d, nil
}

// resolvePingFolders maps the requested collection IDs to backend mailboxes and
// builds the reverse map. It fails if any collection is unknown (the client
// must FolderSync first).
func (s *Server) resolvePingFolders(ref store.AccountRef, collIDs []string) (mailboxes []string, collByMailbox map[string]string, err error) {
	fh, has, ferr := s.store.GetFolderHierarchy(ref)
	if ferr != nil {
		// A store read failure is a server fault (Status 8), distinct from a
		// client that simply hasn't FolderSync'd yet (Status 7).
		return nil, nil, fmt.Errorf("%w: %w", errPingServer, ferr)
	}
	if !has {
		return nil, nil, errPingHierarchy
	}
	mailboxByColl := make(map[string]string, len(fh.Folders))
	for _, f := range fh.Folders {
		mailboxByColl[f.ServerID] = f.Mailbox
	}
	collByMailbox = make(map[string]string, len(collIDs))
	for _, cid := range collIDs {
		mb, found := mailboxByColl[cid]
		if !found {
			return nil, nil, errPingHierarchy
		}
		mailboxes = append(mailboxes, mb)
		collByMailbox[mb] = cid
	}
	return mailboxes, collByMailbox, nil
}

// pingCheckModSeq does a one-shot STATUS HIGHESTMODSEQ check for every Ping
// collection and returns the mailbox names whose server-side MODSEQ has already
// advanced past the stored cursor. Used as a catch-up check immediately after
// Subscribe so that flag changes that fired while no Ping goroutine was
// subscribed (dropped by fanoutLocked) are detected before entering the wait.
// Returns nil when CONDSTORE is not available or no mailbox has advanced.
func (s *Server) pingCheckModSeq(ctx context.Context, req *Request, mailboxes []string, collByMailbox map[string]string) []string {
	type entry struct {
		mailbox    string
		storedMSEQ uint64
	}
	var toCheck []entry
	var changed []string
	for _, mb := range mailboxes {
		cid, ok := collByMailbox[mb]
		if !ok {
			continue
		}
		stored, ok, err := s.store.GetCollection(req.Account.Ref, cid)
		if err != nil || !ok || stored.HighestModSeq == 0 {
			continue // no CONDSTORE cursor established yet — skip
		}
		if stored.ModSeqCursorUID > 0 {
			// A previous incremental Sync split a tied MODSEQ across pages; more
			// items are already known to be pending at stored.HighestModSeq.
			changed = append(changed, mb)
			continue
		}
		toCheck = append(toCheck, entry{mailbox: mb, storedMSEQ: stored.HighestModSeq})
	}
	if len(toCheck) == 0 {
		return changed
	}

	_ = req.Account.Do(ctx, func(ctx context.Context, cl *imapclient.Client) error {
		for _, e := range toCheck {
			data, err := cl.Status(e.mailbox, &goimap.StatusOptions{HighestModSeq: true}).Wait()
			if err != nil || data == nil || data.HighestModSeq == 0 {
				continue // STATUS failed or server doesn't support CONDSTORE
			}
			if data.HighestModSeq > e.storedMSEQ {
				changed = append(changed, e.mailbox)
			}
		}
		return nil
	})
	return changed
}

// pingWait blocks until a watched mailbox changes, the heartbeat expires, or the
// client disconnects. It first drains any pending notifications (changes the
// client hasn't synced yet), then waits for new ones.
func pingWait(ctx context.Context, notes <-chan imap.Notification, mailboxes []string, heartbeat time.Duration) []string {
	want := make(map[string]struct{}, len(mailboxes))
	for _, m := range mailboxes {
		want[m] = struct{}{}
	}
	changed := make(map[string]struct{})
	collect := func(n imap.Notification) {
		if _, ok := want[n.Mailbox]; ok {
			changed[n.Mailbox] = struct{}{}
		}
	}

	// Drain pending notifications first. A closed channel (the account's monitor
	// was torn down — last-detach or a password rebuild) ends the wait cleanly.
	for draining := true; draining; {
		select {
		case n, ok := <-notes:
			if !ok {
				return nil
			}
			collect(n)
		default:
			draining = false
		}
	}
	if len(changed) > 0 {
		return keysOf(changed)
	}

	timer := time.NewTimer(heartbeat)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			return nil
		case n, ok := <-notes:
			if !ok {
				return nil // monitor torn down; treat as heartbeat-expired
			}
			collect(n)
			if len(changed) == 0 {
				continue
			}
			// Briefly coalesce other simultaneous changes before responding.
			for grabbing := true; grabbing; {
				select {
				case n2, ok := <-notes:
					if !ok {
						grabbing = false
						break
					}
					collect(n2)
				default:
					grabbing = false
				}
			}
			return keysOf(changed)
		}
	}
}

// pingLoopThreshold is the number of consecutive Ping Status=2 responses for the
// same collection without any Sync before the loop detector fires Status=7.
const pingLoopThreshold = 3

// incPingLoopAny increments the loop counter for each collection and reports
// whether any has reached the threshold. On threshold: the counters for ALL
// changed collections are reset so the next firing starts fresh.
func (s *Server) incPingLoopAny(ref store.AccountRef, collIDs []string) bool {
	s.pingLoopMu.Lock()
	defer s.pingLoopMu.Unlock()
	over := false
	for _, cid := range collIDs {
		k := pingLoopKey(ref, cid)
		s.pingLoopCounts[k]++
		if s.pingLoopCounts[k] >= pingLoopThreshold {
			over = true
		}
	}
	if over {
		for _, cid := range collIDs {
			delete(s.pingLoopCounts, pingLoopKey(ref, cid))
		}
	}
	return over
}

// resetPingLoop clears the loop counter for one collection. Called by Sync so
// the loop detector knows the phone is actually processing the collection.
func (s *Server) resetPingLoop(ref store.AccountRef, collID string) {
	s.pingLoopMu.Lock()
	delete(s.pingLoopCounts, pingLoopKey(ref, collID))
	s.pingLoopMu.Unlock()
}

// pingLoopKey is the map key for the loop-count table.
func pingLoopKey(ref store.AccountRef, collID string) string {
	return ref.DeviceID + "\x00" + ref.Account + "\x00" + collID
}

// storePingParams remembers a device's full Ping parameters for later reuse by a
// bodyless Ping. The collection slice is copied so the caller may reuse it.
func (s *Server) storePingParams(ref store.AccountRef, collIDs []string, heartbeat time.Duration) {
	cp := make([]string, len(collIDs))
	copy(cp, collIDs)
	s.pingMu.Lock()
	s.pingParams[pingParamsKey(ref)] = pingParamsEntry{collIDs: cp, heartbeat: heartbeat}
	s.pingMu.Unlock()
}

// cachedPingParams returns a device's last remembered Ping parameters, if any.
func (s *Server) cachedPingParams(ref store.AccountRef) (pingParamsEntry, bool) {
	s.pingMu.Lock()
	defer s.pingMu.Unlock()
	e, ok := s.pingParams[pingParamsKey(ref)]
	return e, ok
}

func pingParamsKey(ref store.AccountRef) string {
	return ref.DeviceID + "\x00" + ref.Account
}

func keysOf(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func pingStatus(code int) *wbxml.Element {
	return wbxml.Node(wbxml.TagPingPing, wbxml.Text(wbxml.TagPingStatus, strconv.Itoa(code)))
}

func pingChanges(collIDs []string) *wbxml.Element {
	folders := wbxml.Node(wbxml.TagPingFolders)
	for _, c := range collIDs {
		folders.Append(wbxml.Text(wbxml.TagPingFolder, c))
	}
	return wbxml.Node(wbxml.TagPingPing,
		wbxml.Text(wbxml.TagPingStatus, strconv.Itoa(pingStatusChanges)),
		folders,
	)
}

func pingHeartbeatError(bound time.Duration) *wbxml.Element {
	return wbxml.Node(wbxml.TagPingPing,
		wbxml.Text(wbxml.TagPingStatus, strconv.Itoa(pingStatusHeartbeatRange)),
		wbxml.Text(wbxml.TagPingHeartbeatInterval, strconv.Itoa(int(bound.Seconds()))),
	)
}

func pingTooManyFolders(maxFolders int) *wbxml.Element {
	return wbxml.Node(wbxml.TagPingPing,
		wbxml.Text(wbxml.TagPingStatus, strconv.Itoa(pingStatusTooManyFolders)),
		wbxml.Text(wbxml.TagPingMaxFolders, strconv.Itoa(maxFolders)),
	)
}
