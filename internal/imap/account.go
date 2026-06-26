package imap

import (
	"context"
	"crypto/tls"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/logger"
	"imap-activesync/internal/secret"
)

// AccountConfig describes one EAS account's IMAP backend and what to watch.
type AccountConfig struct {
	Address   string       // backend "host:port"
	StartTLS  bool         // STARTTLS (143) vs implicit TLS (993)
	TLSConfig *tls.Config  // nil = secure defaults
	Username  string       // user@domain.ext
	Password  secret.Value // sealed in-memory password
	Mailboxes []string     // folders to monitor (first is the IDLE primary)

	// AllowMissingExtensions permits a backend that lacks CONDSTORE/QRESYNC to
	// connect anyway (the sync engine falls back to the legacy diff). When false
	// (the default), such a backend is refused so the device fails cleanly.
	AllowMissingExtensions bool

	// Tuning (zero values fall back to package defaults).
	MaxConns     int
	IdleTimeout  time.Duration
	NoopInterval time.Duration
	IdleRefresh  time.Duration
	PollInterval time.Duration
	MinBackoff   time.Duration
	MaxBackoff   time.Duration
}

// Account owns one account's IMAP resources: the dedicated change monitor and
// the elastic data-connection pool. It is the single entry point the EAS layer
// uses to watch for and act on a backend mailbox. The data pool is ready
// immediately; the monitor is created lazily by Watch (driven by Ping's folder
// set).
type Account struct {
	cfg  AccountConfig
	log  *logger.Logger
	pool *Pool

	mu      sync.Mutex
	monitor *Monitor
}

// NewAccount wires an account's data pool. Call Start to bring up the monitor
// and warm the pool; otherwise the monitor starts lazily on the first Watch.
func NewAccount(cfg AccountConfig, log *logger.Logger) *Account {
	a := &Account{cfg: cfg, log: log}
	a.pool = NewPool(
		func(ctx context.Context) (*Conn, error) { return a.dial(ctx, nil) },
		log,
		WithMaxConns(cfg.MaxConns),
		WithIdleTimeout(cfg.IdleTimeout),
	)
	return a
}

// Start brings the account's resources up in the order an EAS session needs
// them, eagerly rather than on demand: the change monitor first — so push is
// live from the moment the device connects, not deferred until its first Ping
// (a device that only ever sends bodyless Pings would otherwise never start it)
// — then a warm data connection for the initial sync. The monitor watches INBOX
// by default; a later Ping refines the folder set. Both steps are asynchronous,
// so Start never blocks the EAS request that triggered it.
func (a *Account) Start() {
	a.mu.Lock()
	a.ensureMonitorLocked(nil) // start watching; devices subscribe on their first Ping
	a.mu.Unlock()
	a.pool.Warm()
}

// ensureMonitorLocked starts the change monitor if it isn't running. The monitor
// watches every mail folder (LIST-derived); subscribers filter per device. Caller
// holds a.mu. bootstrap is the watched set until the first LIST.
func (a *Account) ensureMonitorLocked(bootstrap []string) {
	if a.monitor != nil {
		return
	}
	if len(bootstrap) == 0 {
		bootstrap = []string{"INBOX"}
	}
	a.monitor = NewMonitor(MonitorConfig{
		Connect:         func(ctx context.Context, h *imapclient.UnilateralDataHandler) (*Conn, error) { return a.dial(ctx, h) },
		Mailboxes:       bootstrap,
		WatchAllFolders: true, // per-user monitor watches every folder; fan-out filters per device
		NoopInterval:    a.cfg.NoopInterval,
		IdleRefresh:     a.cfg.IdleRefresh,
		PollInterval:    a.cfg.PollInterval,
		MinBackoff:      a.cfg.MinBackoff,
		MaxBackoff:      a.cfg.MaxBackoff,
	}, a.log)
	a.monitor.Start()
}

// Subscribe registers a device (by id) as a consumer of change hints for the
// given mailboxes and returns its per-device notification stream; the monitor is
// started on first use. A device receives hints only for the mailboxes it
// subscribes to, regardless of what other devices on the shared monitor watch.
func (a *Account) Subscribe(deviceID string, mailboxes []string) <-chan Notification {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ensureMonitorLocked(mailboxes)
	return a.monitor.Subscribe(deviceID, mailboxes)
}

// Unsubscribe removes a device's monitor subscription.
func (a *Account) Unsubscribe(deviceID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.monitor != nil {
		a.monitor.Unsubscribe(deviceID)
	}
}

// Watch starts the monitor (if needed) and returns an unfiltered hint stream
// receiving every watched mailbox's hints. Retained for callers that filter
// downstream; device-scoped consumers use Subscribe.
func (a *Account) Watch(mailboxes []string) <-chan Notification {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ensureMonitorLocked(mailboxes)
	return a.monitor.Notifications()
}

// dial opens and authenticates one connection, optionally wiring a unilateral
// handler (for the monitor connection). The password is opened from its sealed
// form only for the LOGIN.
func (a *Account) dial(_ context.Context, h *imapclient.UnilateralDataHandler) (*Conn, error) {
	// Each physical connection gets its own id + role so its whole lifetime
	// (dial → login → mode → idle/poll → close) greps as one stream.
	log := a.log
	if log != nil {
		role := "data"
		if h != nil {
			role = "monitor"
		}
		log = log.With("conn", logger.NewID(), "role", role)
	}
	cn, err := Dial(DialConfig{Address: a.cfg.Address, StartTLS: a.cfg.StartTLS, TLSConfig: a.cfg.TLSConfig, Handler: h}, log)
	if err != nil {
		return nil, err
	}
	if err := cn.Login(a.cfg.Username, a.cfg.Password); err != nil {
		_ = cn.Close()
		return nil, err
	}
	if h != nil {
		// Monitor connection: negotiate the change-detection mode (NOTIFY/IDLE/
		// poll). It stays on EXPUNGE — QRESYNC is not enabled here.
		if err := cn.NegotiateMode(); err != nil {
			_ = cn.Close()
			return nil, err
		}
	} else {
		// Data-pool connection: require CONDSTORE+QRESYNC for the MODSEQ-cursor
		// sync, or fail cleanly — unless configured to allow the legacy fallback.
		if err := cn.EnsureSyncExtensions(); err != nil {
			if errors.Is(err, ErrMissingExtensions) && a.cfg.AllowMissingExtensions {
				if log != nil {
					log.Warn("imap: backend lacks CONDSTORE/QRESYNC; using legacy sync", "addr", a.cfg.Address)
				}
			} else {
				_ = cn.Close()
				return nil, err
			}
		}
	}
	return cn, nil
}

// Do runs a job against a data connection from the pool (fetch/store, flag
// changes, moves, expunges).
func (a *Account) Do(ctx context.Context, fn Job) error { return a.pool.Do(ctx, fn) }

// Close stops the monitor (if running) and drains the pool.
func (a *Account) Close() {
	a.mu.Lock()
	m := a.monitor
	a.mu.Unlock()
	if m != nil {
		m.Close()
	}
	a.pool.Close()
}

// sameStringSet reports whether two string slices contain the same elements.
func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	ac := append([]string(nil), a...)
	bc := append([]string(nil), b...)
	sort.Strings(ac)
	sort.Strings(bc)
	for i := range ac {
		if ac[i] != bc[i] {
			return false
		}
	}
	return true
}
