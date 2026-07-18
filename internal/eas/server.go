// Package eas implements the Exchange ActiveSync 16.1 surface: the HTTP
// transport endpoint, command dispatch, and the per-command handlers. It sits
// on top of internal/eas/wire (transport envelope), internal/eas/wbxml (body
// codec), internal/account (provisioning), and internal/imap (backend).
package eas

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"imap-activesync/internal/account"
	"imap-activesync/internal/config"
	"imap-activesync/internal/dav"
	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/eas/wire"
	"imap-activesync/internal/imap"
	"imap-activesync/internal/logger"
	"imap-activesync/internal/store"
)

// endpointPath is the canonical EAS endpoint.
const endpointPath = "/Microsoft-Server-ActiveSync"

// maxBodyBytes caps an inbound request body.
const maxBodyBytes = 32 << 20 // 32 MiB

// backendRetryAfter is the baseline Retry-After advertised on a 503 when the
// IMAP backend is unreachable ([MS-ASHTTP] §3.1.5.2.3). It is an estimate; the
// client may grow its own wait exponentially across repeated 503s. Kept modest
// so a recovered backend is picked up promptly without the device hammering it.
const backendRetryAfter = 30 * time.Second

// Request is the decoded context passed to a command handler.
type Request struct {
	Wire            *wire.Request
	Root            *wbxml.Element  // decoded WBXML body (nil for bodyless commands)
	Account         *account.Handle // resolved account
	HTTP            *http.Request
	Log             *logger.Logger    // request-scoped: carries req id + command + device
	ResponseHeaders map[string]string // extra headers the handler wants on the HTTP response
}

// Handler processes one EAS command and returns the WBXML response root.
// Logical failures are reported in-band as response Status elements; a returned
// Go error maps to HTTP 500.
type Handler func(ctx context.Context, req *Request) (*wbxml.Element, error)

// Server is the EAS HTTP server.
type Server struct {
	cfg      *config.Config
	mgr      *account.Manager
	store    *store.Store
	log      *logger.Logger
	handlers map[string]Handler

	// DAV backend factories (overridable in tests).
	newCardDAV davFactory
	newCalDAV  davFactory

	// syncCache holds the last few Sync responses per (device, account,
	// collection), each keyed by the SyncKey that produced it. A client that
	// repeats any recent key — a pipelined/duplicate request, or a second
	// connection a step or two behind — gets that same response re-sent instead of
	// a Status 3 re-prime, which would loop a folder forever ([MS-ASCMD]
	// 2.2.3.181.4: the SyncKey must tolerate a repeated request). A single-entry
	// cache is insufficient: the device interleaves keys (e.g. answers key N then
	// re-asks key N-1), so the history must hold several.
	syncMu    sync.Mutex
	syncCache map[string]*syncCacheEntry

	// pingParams remembers each device's last full Ping parameters (folders +
	// heartbeat) so a subsequent bodyless Ping — iOS's bandwidth-saving "reuse my
	// previous parameters" form ([MS-ASCMD] 2.2.1.13) — can long-poll instead of
	// being rejected, which would silently break push.
	pingMu     sync.Mutex
	pingParams map[string]pingParamsEntry

	// pingLoopCounts tracks per-(device, account, collection) how many times the
	// Ping has returned Status=2 (changes) for a collection without any subsequent
	// Sync for that collection. When the count reaches pingLoopThreshold, the next
	// Ping returns Status=7 (hierarchy required) instead — iOS interprets this as a
	// signal to re-sync ALL subscribed collections after FolderSync, breaking the
	// Ping→FolderSync→Ping deadlock that occurs when the phone's EAS state gets
	// confused (e.g. after MoveItems errors). Modelled after z-push's
	// ProcessLoopDetectionIsHierarchySyncAdvised() (ZP-1077,
	// https://jira.z-hub.io/browse/ZP-1077).
	pingLoopMu     sync.Mutex
	pingLoopCounts map[string]int
}

// pingParamsEntry is one device's remembered Ping parameters.
type pingParamsEntry struct {
	collIDs   []string
	heartbeat time.Duration
}

// maxSyncCacheEntries bounds the per-collection response history.
const maxSyncCacheEntries = 8

// syncCacheEntry is a small FIFO of recent (reqKey → response) for one collection.
type syncCacheEntry struct {
	order []string                  // reqKeys, oldest first
	byKey map[string]*wbxml.Element // reqKey → response
}

// davFactory builds a DAV backend from an endpoint + credentials.
type davFactory func(endpoint, username, password string, tlsConfig *tls.Config) (dav.Backend, error)

// NewServer wires the EAS server.
func NewServer(cfg *config.Config, mgr *account.Manager, st *store.Store, log *logger.Logger) *Server {
	s := &Server{
		cfg: cfg, mgr: mgr, store: st, log: log,
		newCardDAV:     dav.NewCardDAV,
		newCalDAV:      dav.NewCalDAV,
		syncCache:      make(map[string]*syncCacheEntry),
		pingParams:     make(map[string]pingParamsEntry),
		pingLoopCounts: make(map[string]int),
	}
	s.handlers = map[string]Handler{
		"Provision":         s.handleProvision,
		"FolderSync":        s.handleFolderSync,
		"FolderCreate":      s.handleFolderCreate,
		"FolderUpdate":      s.handleFolderUpdate,
		"FolderDelete":      s.handleFolderDelete,
		"Sync":              s.handleSync,
		"Ping":              s.handlePing,
		"SendMail":          s.handleSendMail,
		"SmartReply":        s.handleSmartReply,
		"SmartForward":      s.handleSmartForward,
		"MoveItems":         s.handleMoveItems,
		"MeetingResponse":   s.handleMeetingResponse,
		"GetItemEstimate":   s.handleGetItemEstimate,
		"ItemOperations":    s.handleItemOperations,
		"Settings":          s.handleSettings,
		"Search":            s.handleSearch,
		"Find":              s.handleFind,
		"ResolveRecipients": s.handleResolveRecipients,
	}
	return s
}

// Handler returns the HTTP handler for the daemon.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(endpointPath, s.handleEAS)
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	})
	return mux
}

func (s *Server) handleEAS(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodOptions:
		s.handleOptions(w, r)
	case http.MethodPost:
		s.handlePost(w, r)
	default:
		w.Header().Set("Allow", "OPTIONS, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleOptions answers the [MS-ASHTTP] discovery request. Authorization is
// required; we do not validate it against the backend here.
func (s *Server) handleOptions(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := r.BasicAuth(); !ok {
		s.requireAuth(w)
		return
	}
	s.log.Trace("eas: OPTIONS discovery", "remote", r.RemoteAddr, "ua", r.UserAgent())
	wire.WriteOptions(w, s.cfg.ServerVersion)
}

func (s *Server) handlePost(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	user, pass, ok := r.BasicAuth()
	if !ok {
		s.requireAuth(w)
		return
	}

	req, err := wire.ParseRequest(r)
	if err != nil {
		s.log.Debug("eas: bad request envelope", "err", err, "remote", r.RemoteAddr)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	// Request-scoped logger: every line for this command shares a req id.
	rlog := s.log.With("req", logger.NewID(), "command", req.Command, "device", req.DeviceID)
	rlog.Trace("eas: request received",
		"remote", r.RemoteAddr, "ua", r.UserAgent(), "len", r.ContentLength, "ver", req.ProtocolVersion)

	// The daemon speaks only the versions it advertises. A device announcing an
	// unsupported version is told to reinitialize via MS-ASProtocolVersions
	// ([MS-ASHTTP] 2.2.2.1.2.8) rather than being served a 16.1 body it can't parse.
	if req.ProtocolVersion != "" && !wire.IsSupportedVersion(req.ProtocolVersion) {
		rlog.Notice("eas: unsupported protocol version", "version", req.ProtocolVersion)
		w.Header().Set(wire.HeaderProtocolVersions, wire.SupportedVersionsValue())
		http.Error(w, "unsupported protocol version", http.StatusBadRequest)
		return
	}

	handler, known := s.handlers[req.Command]
	if !known {
		rlog.Notice("eas: unsupported command")
		http.Error(w, "not implemented", http.StatusNotImplemented)
		return
	}

	handle, err := s.mgr.Resolve(account.Credentials{
		DeviceID:        req.DeviceID,
		DeviceType:      req.DeviceType,
		Username:        user,
		Password:        pass,
		ProtocolVersion: req.ProtocolVersion,
		PolicyKey:       req.PolicyKey,
	})
	if err != nil {
		// RFC 7235 §3.1: a 401 MUST carry a WWW-Authenticate challenge so the
		// device knows to re-prompt for credentials.
		rlog.Notice("eas: account resolution failed", "err", err)
		s.requireAuth(w)
		return
	}
	rlog = rlog.With("account", handle.Ref.Account)

	// Provisioning gate: when enforcement is on, every command except Provision
	// must carry a valid policy key, else the device is told to (re)provision
	// ([MS-ASCMD] Status 142/144; [MS-ASPROV] 3.1.5.1).
	if s.cfg.Provisioning.Enforce && requiresProvisioning(req.Command) {
		if code := s.provisioningStatus(handle.Ref, req); code != 0 {
			rlog.Notice("eas: provisioning required", "status", code, "has_key", req.HasPolicyKey)
			s.writeWBXML(w, provisioningResponse(req.Command, code), rlog)
			return
		}
	}

	root, err := s.readBody(r)
	if err != nil {
		rlog.Debug("eas: body decode failed", "err", err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	rlog.Debug("eas: dispatch")
	s.traceEAS(rlog, "recv", root)
	easReq := &Request{Wire: req, Root: root, Account: handle, HTTP: r, Log: rlog}
	resp, err := handler(r.Context(), easReq)
	if err != nil {
		s.writeHandlerError(w, rlog, err, time.Since(start))
		return
	}

	for k, v := range easReq.ResponseHeaders {
		w.Header().Set(k, v)
	}
	s.writeWBXML(w, resp, rlog)
	rlog.Trace("eas: request completed", "elapsed", time.Since(start).String())
}

// writeHandlerError maps a handler error to the HTTP status the client should
// see and writes it. The mapping (see handlerErrorStatus) keys off the backend's
// actual condition so the device reacts correctly instead of hammering.
func (s *Server) writeHandlerError(w http.ResponseWriter, log *logger.Logger, err error, elapsed time.Duration) {
	status, retryAfter := handlerErrorStatus(err)
	switch status {
	case http.StatusServiceUnavailable:
		// [MS-ASHTTP] §3.1.5.2.3: a transiently-unreachable backend is a "come
		// back later", not our 500. Retry-After lets the device back off instead
		// of pounding a backend that is already down.
		log.Warn("eas: backend unavailable, asking client to retry",
			"err", err, "retry_after", retryAfter.String(), "elapsed", elapsed.String())
		w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
	case http.StatusUnauthorized:
		// [MS-ASHTTP] §3.1.5.2.1: the backend refused the credential. Challenge so
		// the device re-authenticates rather than retrying a rejected password.
		log.Notice("eas: backend rejected credentials, challenging client", "err", err, "elapsed", elapsed.String())
		w.Header().Set("WWW-Authenticate", `Basic realm="ActiveSync"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	case http.StatusInsufficientStorage:
		// [MS-ASHTTP] §2.2.2.1.1: 507 is the spec's "the user's mailbox is full".
		log.Warn("eas: backend mailbox full", "err", err, "elapsed", elapsed.String())
		http.Error(w, "insufficient storage", http.StatusInsufficientStorage)
	default:
		log.Error("eas: handler error", "err", err, "elapsed", elapsed.String())
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

// handlerErrorStatus classifies a handler error into the HTTP status the client
// should receive. It is a pure function (no I/O) so the policy is unit-testable:
//   - a transiently-unavailable backend → 503 + Retry-After (back off),
//   - a refused IMAP credential → 401 (re-authenticate),
//   - anything else → 500 (a genuine internal fault).
func handlerErrorStatus(err error) (status int, retryAfter time.Duration) {
	switch {
	case imap.IsAuth(err):
		return http.StatusUnauthorized, 0
	case imap.IsOverQuota(err):
		return http.StatusInsufficientStorage, 0 // 507: the user's mailbox is full
	case imap.IsUnavailable(err):
		return http.StatusServiceUnavailable, backendRetryAfter
	default:
		return http.StatusInternalServerError, 0
	}
}

// readBody decodes the WBXML request body, if any.
func (s *Server) readBody(r *http.Request) (*wbxml.Element, error) {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBodyBytes))
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, nil
	}
	return wbxml.Unmarshal(body)
}

func (s *Server) writeWBXML(w http.ResponseWriter, root *wbxml.Element, log *logger.Logger) {
	if root == nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	s.traceEAS(log, "send", root)
	data, err := wbxml.Marshal(root)
	if err != nil {
		log.Error("eas: response encode failed", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", wire.ContentTypeWBXML)
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(data); err != nil {
		log.Debug("eas: response write failed", "err", err)
	}
}

func (s *Server) requireAuth(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="ActiveSync"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}
