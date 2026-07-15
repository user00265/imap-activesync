package imap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/logger"
)

// Pool errors.
var (
	// ErrUnavailable wraps any failure to reach a working backend connection that
	// is transient (dial refused, TLS handshake failed, server temporarily busy).
	// The EAS layer keys off it to tell the client to back off (HTTP 503 +
	// Retry-After) instead of ramrodding an unreachable backend. See IsUnavailable.
	ErrUnavailable = errors.New("imap: backend unavailable")
	// ErrAuth wraps a backend LOGIN rejection (the credential was refused). It is
	// NOT transient: retrying the same password just hammers the backend (and can
	// trip account lockout), so the EAS layer answers HTTP 401 and the device
	// re-authenticates. See IsAuth.
	ErrAuth = errors.New("imap: authentication rejected")
	// ErrMissingExtensions means the backend does not advertise the CONDSTORE +
	// QRESYNC extensions the sync engine relies on (RFC 7162). Unless the account
	// is configured to allow missing extensions (legacy fallback), the connection
	// is refused so the device gets a clean failure rather than silent wrong sync.
	ErrMissingExtensions = errors.New("imap: backend lacks CONDSTORE/QRESYNC")
	// ErrPoolClosed is returned once the pool is shutting down.
	ErrPoolClosed = errors.New("imap: pool closed")
	// ErrQueueFull is returned when the FIFO queue cannot accept more work.
	ErrQueueFull = errors.New("imap: pool queue full")
)

// IsUnavailable reports whether err means the IMAP backend could not service the
// request right now — a transient, back-off-and-retry condition rather than a
// caller mistake. Connection refusals, a draining pool, and a saturated queue
// all qualify: the device should slow down, not hammer. An auth rejection does
// NOT qualify (see IsAuth) — backing off would not fix a wrong password.
func IsUnavailable(err error) bool {
	return errors.Is(err, ErrUnavailable) ||
		errors.Is(err, ErrPoolClosed) ||
		errors.Is(err, ErrQueueFull)
}

// IsAuth reports whether err is a backend authentication rejection — the
// credential was refused, so the client must re-authenticate (HTTP 401) rather
// than retry.
func IsAuth(err error) bool { return errors.Is(err, ErrAuth) }

// IsOverQuota reports whether err is an IMAP "mailbox full" condition — an
// APPEND/COPY rejected with RFC 5530 [OVERQUOTA] or [LIMIT]. The EAS layer maps
// it to HTTP 507 (Insufficient Storage), the spec's mailbox-full signal.
func IsOverQuota(err error) bool {
	var ie *imap.Error
	if errors.As(err, &ie) {
		return ie.Code == imap.ResponseCodeOverQuota || ie.Code == imap.ResponseCodeLimit
	}
	return false
}

// IsAlreadyExists reports whether err is an IMAP CREATE/RENAME rejected because
// the target mailbox already exists (RFC 5530 [ALREADYEXISTS]) — FolderCreate /
// FolderUpdate map it to the spec's "name already exists" status.
func IsAlreadyExists(err error) bool {
	var ie *imap.Error
	if errors.As(err, &ie) {
		return ie.Code == imap.ResponseCodeAlreadyExists
	}
	return false
}

// classifyConnErr ensures a connection failure carries a disposition the EAS
// layer can act on. Errors already tagged at the source (dial/handshake →
// ErrUnavailable, login → ErrAuth) pass through unchanged; anything untagged is
// treated as transiently unavailable (back off), never as the caller's fault.
func classifyConnErr(err error) error {
	if IsUnavailable(err) || IsAuth(err) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}

// Job runs one unit of work against an authenticated data connection. Return a
// non-nil error to surface it to the caller; a connection-level failure causes
// the pool to recycle the connection and retry the job on a fresh one.
type Job func(ctx context.Context, c *imapclient.Client) error

// ConnectFunc opens a fresh authenticated data connection.
type ConnectFunc func(ctx context.Context) (*Conn, error)

// Pool defaults.
const (
	defaultMaxConns    = 4
	defaultIdleTimeout = 15 * time.Second
	maxJobAttempts     = 2
	queueCapacity      = 256
)

// Pool is the per-account elastic data-connection pool. It scales from 0 up to
// max connections under load and drains back toward 0 when idle, keeping a
// single warm connection until the server closes it. Work is dequeued FIFO;
// connection failures recycle the connection and retry the job (bounded).
type Pool struct {
	connect ConnectFunc
	max     int
	idle    time.Duration
	log     *logger.Logger

	jobs chan *jobReq
	done chan struct{}

	ctx    context.Context
	cancel context.CancelFunc

	mu        sync.Mutex
	workers   int
	idleN     int // workers currently parked waiting for a job (a subset of workers)
	warmHeld  bool
	closed    bool
	closeOnce sync.Once
	wg        sync.WaitGroup

	// Connect-failure log rate-limiting: a persistently unreachable backend must
	// degrade gracefully, not flood one WARN per spawn attempt.
	connFailAt time.Time
	connFailN  int
}

// connFailLogEvery bounds how often a sustained connect failure is logged.
const connFailLogEvery = 30 * time.Second

type jobReq struct {
	fn       Job
	res      chan error
	attempts int
}

// Option configures a Pool.
type Option func(*Pool)

// WithMaxConns sets the maximum concurrent data connections (default 4).
func WithMaxConns(n int) Option {
	return func(p *Pool) {
		if n > 0 {
			p.max = n
		}
	}
}

// WithIdleTimeout sets how long a transient (non-warm) connection stays open
// with no work before draining (default 15s).
func WithIdleTimeout(d time.Duration) Option {
	return func(p *Pool) {
		if d > 0 {
			p.idle = d
		}
	}
}

// NewPool creates a data-connection pool that dials via connect.
func NewPool(connect ConnectFunc, log *logger.Logger, opts ...Option) *Pool {
	ctx, cancel := context.WithCancel(context.Background())
	p := &Pool{
		connect: connect,
		max:     defaultMaxConns,
		idle:    defaultIdleTimeout,
		log:     log,
		jobs:    make(chan *jobReq, queueCapacity),
		done:    make(chan struct{}),
		ctx:     ctx,
		cancel:  cancel,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// Do submits a job and waits for its result. It honors ctx for both the
// enqueue and the wait.
func (p *Pool) Do(ctx context.Context, fn Job) error {
	req := &jobReq{fn: fn, res: make(chan error, 1)}

	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return ErrPoolClosed
	}

	select {
	case p.jobs <- req:
	case <-ctx.Done():
		return ctx.Err()
	case <-p.done:
		return ErrPoolClosed
	}
	p.maybeScale()

	select {
	case err := <-req.res:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Warm proactively spawns the warm worker so its connection is dialed and
// authenticated before the first job arrives — removing dial+login latency from
// the device's initial sync. No-op if a worker already exists or the pool is
// closed. A failed dial is handled by the worker's normal backoff path.
func (p *Pool) Warm() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.workers > 0 {
		return
	}
	p.spawnLocked()
}

// Workers reports the current live worker count (for observability/tests).
func (p *Pool) Workers() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.workers
}

// Close stops the pool, cancels in-flight work, and fails any queued jobs.
func (p *Pool) Close() {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
		close(p.done)
		p.cancel()
	})
	p.wg.Wait()
	// Fail anything still queued.
	for {
		select {
		case req := <-p.jobs:
			req.res <- ErrPoolClosed
		default:
			return
		}
	}
}

// maybeScale spawns an additional worker when there is pending work and we are
// below the max connection count.
func (p *Pool) maybeScale() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	// Spawn only when pending work outnumbers the workers already parked and ready
	// to take it. Without the idleN guard, a job enqueued in the instant before an
	// idle worker dequeues it reads as "pending" and triggers a redundant
	// connection — so back-to-back sequential jobs could each dial a fresh conn
	// instead of reusing the warm one.
	if p.workers < p.max && len(p.jobs) > p.idleN {
		p.spawnLocked()
	}
}

// setIdle adjusts the count of workers parked waiting for work. A worker marks
// itself idle BEFORE handing back a job's result, so the caller's next Do →
// maybeScale already sees it as available and declines to spawn a redundant
// connection. The pool only grows when pending work exceeds idle capacity.
func (p *Pool) setIdle(idle bool) {
	p.mu.Lock()
	if idle {
		p.idleN++
	} else {
		p.idleN--
	}
	p.mu.Unlock()
}

func (p *Pool) spawnLocked() {
	warm := false
	if !p.warmHeld {
		p.warmHeld = true
		warm = true
	}
	p.workers++
	p.wg.Add(1)
	go p.worker(warm)
}

// onConnectFailed handles a failed dial/login gracefully. It fails one queued job
// so a caller waiting for a connection gets a prompt error and can back off,
// rather than the pool spinning workers against an unreachable backend (the death
// loop). It rate-limits the log so a persistently-down backend does not flood.
func (p *Pool) onConnectFailed(warm bool, err error) {
	// Fail EVERY queued job, not just one: a connect failure means none of them
	// can run right now. Draining the whole queue also stops releaseWorker from
	// immediately respawning a worker to redial (a tight, backoff-free loop
	// against a down backend — or a rejected credential, which must never be
	// retried in a loop). A later job arrives → one fresh attempt, fail, drain.
	ce := classifyConnErr(err)
	for {
		select {
		case req := <-p.jobs:
			req.res <- ce
			continue
		default:
		}
		break
	}
	p.logConnectFailure(err)
	p.releaseWorker(warm)
}

// logConnectFailure surfaces the first failure (and at most one per
// connFailLogEvery) at WARN with a suppressed-repeat count, keeping the rest out
// of the log.
func (p *Pool) logConnectFailure(err error) {
	if p.log == nil {
		return
	}
	p.mu.Lock()
	now := time.Now()
	p.connFailN++
	emit := p.connFailAt.IsZero() || now.Sub(p.connFailAt) >= connFailLogEvery
	suppressed := p.connFailN - 1
	if emit {
		p.connFailAt = now
		p.connFailN = 0
	}
	p.mu.Unlock()
	if !emit {
		return
	}
	if suppressed > 0 {
		p.log.Warn("imap pool: connect failed", "err", err, "repeats_suppressed", suppressed)
	} else {
		p.log.Warn("imap pool: connect failed", "err", err)
	}
}

// releaseWorker accounts for a worker exit and, if work remains, spawns a
// replacement so the queue keeps draining after a connection failure.
func (p *Pool) releaseWorker(warm bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.workers--
	if warm {
		p.warmHeld = false
	}
	if !p.closed && p.workers < p.max && len(p.jobs) > 0 {
		p.spawnLocked()
	}
}

func (p *Pool) worker(warm bool) {
	defer p.wg.Done()

	conn, err := p.connect(p.ctx)
	if err != nil {
		p.onConnectFailed(warm, err)
		return
	}
	defer func() { _ = conn.Close() }()
	clog := p.log
	if cl := conn.Log(); cl != nil {
		clog = cl
	}
	if clog != nil {
		clog.Trace("imap pool: data connection ready", "warm", warm)
	}

	// Transient (non-warm) workers drain after an idle period; the warm worker
	// stays until its connection dies or the pool closes (no proactive NOOP).
	var idleC <-chan time.Time
	var timer *time.Timer
	if !warm {
		timer = time.NewTimer(p.idle)
		idleC = timer.C
	}
	resetIdle := func() {
		if timer == nil {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(p.idle)
	}

	// Parked-and-ready: count this worker as idle before the first wait so a job
	// arriving now reuses it instead of spawning a sibling.
	p.setIdle(true)
	for {
		select {
		case <-p.ctx.Done():
			p.setIdle(false)
			p.releaseWorker(warm)
			return
		case <-idleC:
			p.setIdle(false)
			if clog != nil {
				clog.Debug("imap pool: draining idle connection")
			}
			p.releaseWorker(warm)
			return
		case <-conn.Client().Closed():
			// The go-imap read loop exited — the connection is dead (e.g. server
			// idle-timeout surfaced by OS TCP keepalive, or a server-sent BYE).
			// Close our wrapper (best-effort LOGOUT + socket close) then act on
			// the death: transient workers exit; the warm worker reconnects in
			// place so the warm slot is never left empty.
			p.setIdle(false)
			_ = conn.Close()
			if !warm {
				p.releaseWorker(warm)
				return
			}
			if clog != nil {
				clog.Debug("imap pool: warm connection closed, reconnecting")
			}
			newConn, dialErr := p.connect(p.ctx)
			if dialErr != nil {
				p.onConnectFailed(warm, dialErr)
				return
			}
			conn = newConn
			if cl := conn.Log(); cl != nil {
				clog = cl
			}
			if clog != nil {
				clog.Trace("imap pool: data connection ready", "warm", warm)
			}
			p.setIdle(true)
		case req := <-p.jobs:
			p.setIdle(false)
			err := req.fn(p.ctx, conn.Client())
			if isConnErr(err) {
				// Connection-level failure: recycle this connection and retry
				// the job on a fresh one (bounded), then exit.
				if clog != nil {
					clog.Debug("imap pool: recycling connection after error", "err", err)
				}
				req.attempts++
				if req.attempts < maxJobAttempts {
					p.requeue(req)
				} else {
					req.res <- err
				}
				p.releaseWorker(warm)
				return
			}
			resetIdle()
			// Mark ready for the next job BEFORE delivering this result: the caller
			// unblocks on req.res and may immediately submit another job, whose
			// maybeScale must see this worker as available (else it dials anew).
			p.setIdle(true)
			req.res <- err
		}
	}
}

func (p *Pool) requeue(req *jobReq) {
	select {
	case p.jobs <- req:
	case <-p.done:
		req.res <- ErrPoolClosed
	default:
		req.res <- ErrQueueFull
	}
}

// isConnErr reports whether err indicates a dead connection (as opposed to a
// server command rejection, which is *imap.Error and leaves the connection
// usable).
func isConnErr(err error) bool {
	if err == nil {
		return false
	}
	var imapErr *imap.Error
	if errors.As(err, &imapErr) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	return errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, net.ErrClosed)
}
