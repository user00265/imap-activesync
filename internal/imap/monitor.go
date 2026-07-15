package imap

import (
	"context"
	"sync"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/logger"
)

// Notification signals that a watched mailbox may have changed. It is a hint,
// not a payload: the consumer re-pulls and reconciles against the backend.
type Notification struct {
	Mailbox string
	Reason  string
}

// MonitorConnectFunc dials and authenticates the dedicated monitor connection,
// wiring the unilateral handler before the connection is used so no change is
// missed.
type MonitorConnectFunc func(ctx context.Context, handler *imapclient.UnilateralDataHandler) (*Conn, error)

// MonitorConfig configures a per-account change monitor.
type MonitorConfig struct {
	Connect MonitorConnectFunc
	// Mailboxes is the initial watched set (the first is the IDLE primary). When
	// WatchAllFolders is set it is only a bootstrap until the first LIST.
	Mailboxes []string
	// WatchAllFolders makes the monitor LIST the backend on connect and watch every
	// selectable mail folder (refreshing the set on reconnect and periodically), so
	// the per-user monitor is authoritative and device-independent. When false the
	// watched set is exactly Mailboxes / SetMailboxes.
	WatchAllFolders bool
	NoopInterval    time.Duration
	IdleRefresh     time.Duration
	PollInterval    time.Duration
	MinBackoff      time.Duration
	MaxBackoff      time.Duration
}

// Monitor defaults.
const (
	defaultNoopInterval = 45 * time.Second
	defaultIdleRefresh  = 29 * time.Minute
	defaultPollInterval = 60 * time.Second
	defaultMinBackoff   = time.Second
	defaultMaxBackoff   = 60 * time.Second
	notifyChanBuffer    = 64
)

// Monitor watches an account's mailboxes for changes over a single dedicated
// connection, choosing NOTIFY, IDLE, or polling from the connection's
// negotiated mode. It reconnects on failure with capped exponential backoff and
// re-pulls (gap resync) on every reconnect.
type Monitor struct {
	cfg MonitorConfig
	log *logger.Logger

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// reconfigure signals the active watch loop that the watched mailbox set
	// changed; the loop re-arms NOTIFY/IDLE/poll on the LIVE connection (no
	// redial). Buffered cap 1: the loop always re-reads the latest set via
	// watchedMailboxes(), so a coalesced signal loses nothing.
	reconfigure chan struct{}

	mu        sync.Mutex
	mailboxes []string               // the watched set (mutable at runtime; guarded by mu)
	selected  string                 //
	state     map[string]folderState //
	subs      map[string]*subscriber // consumers keyed by id (device); fan-out targets
	live      bool                   // a session is active (connected + armed)
	closed    bool                   // set under mu after the run loop exits
}

// subscriber is one consumer of change hints: its notification channel plus the
// set of mailboxes it cares about (empty = all). A mailbox's hint is delivered
// only to subscribers whose set contains it — so a device watching just INBOX is
// never woken by other folders the monitor also watches.
type subscriber struct {
	mailboxes map[string]struct{} // empty = receive every mailbox's hints
	ch        chan Notification
}

type folderState struct {
	exists  uint32
	uidNext goimap.UID
	unseen  uint32
}

// NewMonitor creates a monitor; call Start to launch it.
func NewMonitor(cfg MonitorConfig, log *logger.Logger) *Monitor {
	if cfg.NoopInterval <= 0 {
		cfg.NoopInterval = defaultNoopInterval
	}
	if cfg.IdleRefresh <= 0 {
		cfg.IdleRefresh = defaultIdleRefresh
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = defaultPollInterval
	}
	if cfg.MinBackoff <= 0 {
		cfg.MinBackoff = defaultMinBackoff
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = defaultMaxBackoff
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Monitor{
		cfg:         cfg,
		log:         log,
		ctx:         ctx,
		cancel:      cancel,
		reconfigure: make(chan struct{}, 1),
		mailboxes:   append([]string(nil), cfg.Mailboxes...),
		state:       make(map[string]folderState),
		subs:        make(map[string]*subscriber),
	}
}

// SetMailboxes changes the watched mailbox set on the live connection: the active
// watch loop re-arms NOTIFY/IDLE/poll for the new set without reconnecting. An
// empty set is ignored (the watch primary requires at least one mailbox).
func (m *Monitor) SetMailboxes(mailboxes []string) {
	if len(mailboxes) == 0 {
		return
	}
	m.mu.Lock()
	if sameStringSet(m.mailboxes, mailboxes) {
		m.mu.Unlock()
		return // unchanged — don't trigger a redundant re-arm
	}
	m.mailboxes = append([]string(nil), mailboxes...)
	m.mu.Unlock()
	select {
	case m.reconfigure <- struct{}{}:
	default: // a reconfigure is already pending; the loop will read the latest set
	}
}

// watchedMailboxes returns a snapshot of the current watched set.
func (m *Monitor) watchedMailboxes() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.mailboxes...)
}

// legacyAllSubscriber is the reserved subscriber id for Notifications() — a
// single consumer that receives every watched mailbox's hints (no filter).
const legacyAllSubscriber = "\x00all"

// Notifications returns a change-hint channel receiving EVERY watched mailbox's
// hints (no per-mailbox filter). Retained for single-consumer callers; per-device
// consumers use Subscribe to receive only their mailboxes' hints.
func (m *Monitor) Notifications() <-chan Notification { return m.subscribe(legacyAllSubscriber, nil) }

// Subscribe registers (or updates) a consumer keyed by id, filtered to the given
// mailboxes (nil/empty = all), and returns its hint channel. Re-subscribing the
// same id returns the same channel with the filter updated — so a device's
// buffered hints survive across Pings.
func (m *Monitor) Subscribe(id string, mailboxes []string) <-chan Notification {
	return m.subscribe(id, mailboxes)
}

func (m *Monitor) subscribe(id string, mailboxes []string) <-chan Notification {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		ch := make(chan Notification)
		close(ch) // monitor torn down; a closed channel ends any consumer's wait
		return ch
	}
	s, ok := m.subs[id]
	if !ok {
		s = &subscriber{ch: make(chan Notification, notifyChanBuffer)}
		m.subs[id] = s
	}
	s.mailboxes = toMailboxSet(mailboxes)
	if !ok && m.live {
		// A new subscriber joining an already-live session missed that session's
		// gap-resync, so nudge an initial re-pull now. On (re)connect the session
		// resync covers all current subscribers — so each subscription resyncs once,
		// and a re-subscribing device (steady-state Ping) does NOT, leaving it free
		// to long-poll.
		for _, mb := range m.resyncTargetsLocked(mailboxes) {
			select {
			case s.ch <- Notification{Mailbox: mb, Reason: "resync"}:
			default:
			}
		}
	}
	return s.ch
}

// resyncTargetsLocked is the mailbox set to resync for a subscriber's filter: the
// filter itself, or the whole watched set when the filter is empty (all). Caller
// holds m.mu.
func (m *Monitor) resyncTargetsLocked(filter []string) []string {
	if len(filter) > 0 {
		return filter
	}
	return append([]string(nil), m.mailboxes...)
}

// Unsubscribe removes a consumer. Its channel is NOT closed here — only Close
// closes channels (which serializes with emit under mu, avoiding a send-on-closed
// race); a dropped, unreferenced buffered channel is reclaimed by the GC.
func (m *Monitor) Unsubscribe(id string) {
	m.mu.Lock()
	delete(m.subs, id)
	m.mu.Unlock()
}

func toMailboxSet(mailboxes []string) map[string]struct{} {
	if len(mailboxes) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(mailboxes))
	for _, mb := range mailboxes {
		set[mb] = struct{}{}
	}
	return set
}

// Start launches the monitor loop.
func (m *Monitor) Start() {
	m.wg.Add(1)
	go m.run()
}

// Close stops the monitor, waits for its loop to exit, then closes every
// subscriber channel so any consumer blocked reading one (e.g. a Ping) unblocks.
// Closing happens AFTER wg.Wait() and under mu, which serializes with emit (emit
// holds mu and bails on m.closed), so no send-on-closed can occur.
func (m *Monitor) Close() {
	m.cancel()
	m.wg.Wait()
	m.mu.Lock()
	m.closed = true
	for _, s := range m.subs {
		close(s.ch)
	}
	m.subs = nil
	m.mu.Unlock()
}

func (m *Monitor) run() {
	defer m.wg.Done()
	backoff := m.cfg.MinBackoff
	for m.ctx.Err() == nil {
		connected, err := m.session()
		m.sessionEnded() // session is no longer live
		if m.ctx.Err() != nil {
			return
		}
		if connected {
			backoff = m.cfg.MinBackoff // had a working connection; reset
			if m.log != nil {
				m.log.Notice("imap monitor: connection lost, reconnecting", "err", err)
			}
		} else if m.log != nil {
			m.log.Warn("imap monitor: connect failed", "err", err, "backoff", backoff.String())
		}
		select {
		case <-m.ctx.Done():
			return
		case <-time.After(backoff):
		}
		if !connected {
			backoff = minDuration(backoff*2, m.cfg.MaxBackoff)
		}
	}
}

// session runs one connect-and-watch cycle. It returns whether a connection was
// established (to drive backoff) and the error that ended the session.
func (m *Monitor) session() (bool, error) {
	conn, err := m.cfg.Connect(m.ctx, m.handler())
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close() }()

	cl := conn.Client()
	// Prefer the connection's logger so the monitor session's lines share the
	// conn id with the dial/login/close lines.
	clog := m.log
	if cl := conn.Log(); cl != nil {
		clog = cl
	}

	// When watching all folders, discover the user's mailboxes on this connection
	// before arming — authoritative and device-independent.
	if m.cfg.WatchAllFolders {
		if folders, err := listMailboxes(cl); err == nil && len(folders) > 0 {
			m.mu.Lock()
			m.mailboxes = folders
			m.mu.Unlock()
		}
	}

	// Drop any reconfigure token queued before this session: the loops below read
	// the latest watched set directly, so a stale signal would only force a
	// redundant re-arm.
	select {
	case <-m.reconfigure:
	default:
	}

	// Seed mailbox state silently, then gap-resync: mark the session live and nudge
	// a re-pull of every watched folder (fanned to current subscribers) so a
	// disconnect window never drops changes.
	watched := m.watchedMailboxes()
	m.seed(cl)
	m.sessionResync(watched)

	if clog != nil {
		clog.Debug("imap monitor: watching", "mode", conn.Mode().String(), "folders", len(watched))
	}

	var werr error
	switch conn.Mode() {
	case ModeNotify:
		werr = m.watchNotify(cl)
	case ModeIdle:
		werr = m.watchIdle(cl)
	default:
		werr = m.watchPoll(cl)
	}
	if clog != nil && m.ctx.Err() == nil {
		clog.Debug("imap monitor: session ended", "err", werr)
	}
	return true, werr
}

func (m *Monitor) handler() *imapclient.UnilateralDataHandler {
	return &imapclient.UnilateralDataHandler{
		Mailbox: func(*imapclient.UnilateralDataMailbox) {
			m.emit(m.currentSelected(), "exists")
		},
		Expunge: func(uint32) {
			// In NOTIFY mode currentSelected() is ""; fanoutLocked no-ops on an
			// empty mailbox name. RFC 5465 servers send STATUS for non-selected
			// mailbox changes; the Status handler below carries the real mailbox
			// name and covers NOTIFY expunge hints. In IDLE mode currentSelected()
			// is set by watchIdle and the emit is meaningful.
			m.emit(m.currentSelected(), "expunge")
		},
		Fetch: func(msg *imapclient.FetchMessageData) {
			// Drain the streamed message so the client can proceed, then treat
			// it as a flag-change hint on the selected mailbox.
			_, _ = msg.Collect()
			m.emit(m.currentSelected(), "fetch")
		},
		Status: func(data *goimap.StatusData) {
			m.emit(data.Mailbox, "notify-status")
		},
		List: func(data *goimap.ListData) {
			m.emit(data.Mailbox, "notify-list")
		},
	}
}

// watchNotify registers NOTIFY for all watched mailboxes and keeps the
// connection alive with periodic NOOPs; change hints arrive via the handler.
func (m *Monitor) watchNotify(cl *imapclient.Client) error {
	armed := m.watchedMailboxes()
	if err := m.notifySet(cl, armed); err != nil {
		return err
	}

	ticker := time.NewTicker(m.cfg.NoopInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return nil
		case <-m.reconfigure:
			next := m.watchedMailboxes()
			if err := m.notifySet(cl, next); err != nil {
				return err
			}
			m.seedAndResync(cl, mailboxesAdded(armed, next))
			armed = next
		case <-ticker.C:
			m.relistIfWatchingAll(cl)
			if err := cl.Noop().Wait(); err != nil {
				return err
			}
		}
	}
}

// notifySet issues a NOTIFY SET ([RFC 5465]) registering MessageNew/Expunge/
// FlagChange on the given mailboxes. A fresh NOTIFY SET replaces the prior
// registration on the same connection, so this is also the in-place reconfigure.
func (m *Monitor) notifySet(cl *imapclient.Client, mailboxes []string) error {
	opts := &goimap.NotifyOptions{
		Status: true,
		Items: []goimap.NotifyItem{{
			Mailboxes: mailboxes,
			Events: []goimap.NotifyEvent{
				goimap.NotifyEventMessageNew,
				goimap.NotifyEventMessageExpunge,
				goimap.NotifyEventFlagChange,
			},
		}},
	}
	cmd, err := cl.Notify(opts)
	if err != nil {
		return err
	}
	return cmd.Wait()
}

// watchIdle IDLEs the primary mailbox, refreshing on a timer (DONE → re-IDLE),
// and polls the remaining mailboxes on each refresh (IDLE watches only the
// selected mailbox).
func (m *Monitor) watchIdle(cl *imapclient.Client) error {
	armed := m.watchedMailboxes()
	primary := armed[0]
	if _, err := cl.Select(primary, nil).Wait(); err != nil {
		return err
	}
	m.setSelected(primary)
	others := armed[1:]

	for {
		select {
		case <-m.ctx.Done():
			return nil
		default:
		}
		idleCmd, err := cl.Idle()
		if err != nil {
			return err
		}
		select {
		case <-m.ctx.Done():
			_ = idleCmd.Close()
			_ = idleCmd.Wait()
			return nil
		case <-m.reconfigure:
			// Leave IDLE to re-arm the watched set on the live connection.
			if err := idleCmd.Close(); err != nil {
				return err
			}
			if err := idleCmd.Wait(); err != nil {
				return err
			}
			next := m.watchedMailboxes()
			if next[0] != primary {
				primary = next[0]
				if _, err := cl.Select(primary, nil).Wait(); err != nil {
					return err
				}
				m.setSelected(primary)
			}
			others = next[1:]
			m.seedAndResync(cl, mailboxesAdded(armed, next))
			armed = next
		case <-time.After(m.cfg.IdleRefresh):
			if err := idleCmd.Close(); err != nil {
				return err
			}
			if err := idleCmd.Wait(); err != nil {
				return err
			}
			m.relistIfWatchingAll(cl)
			if err := m.poll(cl, others); err != nil {
				return err
			}
		}
	}
}

// watchPoll re-examines every watched mailbox on an interval.
func (m *Monitor) watchPoll(cl *imapclient.Client) error {
	armed := m.watchedMailboxes()
	ticker := time.NewTicker(m.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return nil
		case <-m.reconfigure:
			next := m.watchedMailboxes()
			m.seedAndResync(cl, mailboxesAdded(armed, next))
			armed = next
		case <-ticker.C:
			m.relistIfWatchingAll(cl)
			if err := m.poll(cl, m.watchedMailboxes()); err != nil {
				return err
			}
		}
	}
}

// seed records current mailbox state without emitting, so the first poll only
// reports real changes.
func (m *Monitor) seed(cl *imapclient.Client) {
	for _, mb := range m.watchedMailboxes() {
		data, err := cl.Status(mb, statusOptions()).Wait()
		if err != nil {
			continue
		}
		m.recordState(mb, data)
	}
}

// seedAndResync records baseline state for and emits a resync hint per mailbox —
// used for mailboxes newly added to the watch set by a live reconfigure, so the
// device re-pulls them and the next poll has a baseline (no false positive).
func (m *Monitor) seedAndResync(cl *imapclient.Client, mailboxes []string) {
	for _, mb := range mailboxes {
		if data, err := cl.Status(mb, statusOptions()).Wait(); err == nil {
			m.recordState(mb, data)
		}
		m.emit(mb, "resync")
	}
}

// listMailboxes returns the selectable mail folders from LIST "" "*" — the
// monitor's authoritative, device-independent watch set when WatchAllFolders.
func listMailboxes(cl *imapclient.Client) ([]string, error) {
	entries, err := cl.List("", "*", &goimap.ListOptions{}).Collect()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.Mailbox == "" {
			continue
		}
		selectable := true
		for _, attr := range e.Attrs {
			if attr == goimap.MailboxAttrNonExistent || attr == goimap.MailboxAttrNoSelect {
				selectable = false
				break
			}
		}
		if selectable {
			out = append(out, e.Mailbox)
		}
	}
	return out, nil
}

// relistIfWatchingAll re-discovers the folder set on the live connection and, if
// it changed (a folder created/deleted since the last LIST), applies it via the
// in-place reconfigure. A no-op unless WatchAllFolders. Errors are ignored — the
// next tick or reconnect retries.
func (m *Monitor) relistIfWatchingAll(cl *imapclient.Client) {
	if !m.cfg.WatchAllFolders {
		return
	}
	if folders, err := listMailboxes(cl); err == nil && len(folders) > 0 {
		m.SetMailboxes(folders) // SetMailboxes is a no-op when the set is unchanged
	}
}

// mailboxesAdded returns the mailboxes present in next but not in prev.
func mailboxesAdded(prev, next []string) []string {
	have := make(map[string]struct{}, len(prev))
	for _, mb := range prev {
		have[mb] = struct{}{}
	}
	var added []string
	for _, mb := range next {
		if _, ok := have[mb]; !ok {
			added = append(added, mb)
		}
	}
	return added
}

// poll issues STATUS for each mailbox and emits a hint when its state changed.
// A connection-level error is returned (to trigger reconnect); a per-mailbox
// command error is skipped.
func (m *Monitor) poll(cl *imapclient.Client, mailboxes []string) error {
	for _, mb := range mailboxes {
		data, err := cl.Status(mb, statusOptions()).Wait()
		if err != nil {
			if isConnErr(err) {
				return err
			}
			continue
		}
		if m.recordState(mb, data) {
			m.emit(mb, "poll")
		}
	}
	return nil
}

func statusOptions() *goimap.StatusOptions {
	return &goimap.StatusOptions{NumMessages: true, UIDNext: true, NumUnseen: true}
}

// recordState updates the stored state for mb and reports whether it changed.
func (m *Monitor) recordState(mb string, data *goimap.StatusData) bool {
	next := folderState{uidNext: data.UIDNext}
	if data.NumMessages != nil {
		next.exists = *data.NumMessages
	}
	if data.NumUnseen != nil {
		next.unseen = *data.NumUnseen
	}
	m.mu.Lock()
	prev, existed := m.state[mb]
	m.state[mb] = next
	m.mu.Unlock()
	return existed && prev != next
}

// emit fans a change hint out to every subscriber of the given mailbox. The send
// is non-blocking (drop-on-full: hints are idempotent and re-surface on the next
// poll/resync), so doing it under mu never blocks the monitor — and holding mu
// across the sends serializes with Close, so a subscriber channel can never be
// closed mid-send.
func (m *Monitor) emit(mailbox, reason string) {
	m.mu.Lock()
	m.fanoutLocked(mailbox, reason)
	m.mu.Unlock()
}

// fanoutLocked delivers a hint to every subscriber of the mailbox. Caller holds
// m.mu. The send is non-blocking (drop-on-full: hints are idempotent and
// re-surface on the next poll/resync), so it never blocks under the lock.
func (m *Monitor) fanoutLocked(mailbox, reason string) {
	if mailbox == "" || m.closed {
		return
	}
	n := Notification{Mailbox: mailbox, Reason: reason}
	for _, s := range m.subs {
		if len(s.mailboxes) > 0 {
			if _, ok := s.mailboxes[mailbox]; !ok {
				continue // subscriber doesn't watch this mailbox
			}
		}
		select {
		case s.ch <- n:
		default: // consumer behind; drop
		}
	}
	if m.log != nil {
		m.log.Trace("imap monitor: change hint", "mailbox", mailbox, "reason", reason)
	}
}

// sessionResync marks the session live and emits a gap-resync to every current
// subscriber of each watched mailbox, so each device re-pulls after a (re)connect.
// Setting live and fanning out happen under one lock, so a subscribe racing the
// connect gets exactly one resync (either this fan-out or its own catch-up).
func (m *Monitor) sessionResync(mailboxes []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.live = true
	for _, mb := range mailboxes {
		m.fanoutLocked(mb, "resync")
	}
}

// sessionEnded marks the session not-live (on disconnect).
func (m *Monitor) sessionEnded() {
	m.mu.Lock()
	m.live = false
	m.mu.Unlock()
}

func (m *Monitor) setSelected(mb string) {
	m.mu.Lock()
	m.selected = mb
	m.mu.Unlock()
}

func (m *Monitor) currentSelected() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.selected
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
