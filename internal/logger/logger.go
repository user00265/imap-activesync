// Package logger is the application's single logging utility: a thin
// abstraction over log/slog that exposes a fixed set of severity levels — even
// those not yet used, since future use is expected — and routes records to
// STDOUT or STDERR by severity. All application code logs through this package.
package logger

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// Severity levels. Values align with log/slog's numeric scale (DEBUG=-4,
// INFO=0, WARN=4, ERROR=8) so slog tooling stays compatible, with TRACE below
// DEBUG and NOTICE/CRIT/ALARM interleaved above. The set is intentionally
// broader than current usage.
const (
	LevelTrace  = slog.Level(-8)
	LevelDebug  = slog.LevelDebug // -4
	LevelInfo   = slog.LevelInfo  // 0
	LevelNotice = slog.Level(2)
	LevelWarn   = slog.LevelWarn  // 4
	LevelError  = slog.LevelError // 8
	LevelCrit   = slog.Level(12)
	LevelAlarm  = slog.Level(16)
)

// levelNames maps each named level to its display string.
var levelNames = map[slog.Level]string{
	LevelTrace:  "TRACE",
	LevelDebug:  "DEBUG",
	LevelInfo:   "INFO",
	LevelNotice: "NOTICE",
	LevelWarn:   "WARN",
	LevelError:  "ERROR",
	LevelCrit:   "CRIT",
	LevelAlarm:  "ALARM",
}

// ParseLevel resolves a case-insensitive level name to its Level.
func ParseLevel(name string) (slog.Level, error) {
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "TRACE":
		return LevelTrace, nil
	case "DEBUG":
		return LevelDebug, nil
	case "INFO", "":
		return LevelInfo, nil
	case "NOTICE":
		return LevelNotice, nil
	case "WARN", "WARNING":
		return LevelWarn, nil
	case "ERROR", "ERR":
		return LevelError, nil
	case "CRIT", "CRITICAL":
		return LevelCrit, nil
	case "ALARM", "ALERT":
		return LevelAlarm, nil
	default:
		return LevelInfo, fmt.Errorf("logger: unknown level %q", name)
	}
}

// Logger wraps *slog.Logger and adds the severity levels slog lacks natively
// (Trace, Notice, Crit, Alarm). Debug/Info/Warn/Error/With come from the
// embedded *slog.Logger.
type Logger struct {
	*slog.Logger
}

// New builds a Logger emitting at minLevel and above. format is "text" or
// "json". Records below ERROR go to STDOUT; ERROR and above go to STDERR.
func New(minLevel slog.Level, format string) *Logger {
	lvl := &slog.LevelVar{}
	lvl.Set(minLevel)

	opts := &slog.HandlerOptions{
		Level:       lvl,
		ReplaceAttr: replaceLevel,
	}

	mk := func(w *os.File) slog.Handler {
		if strings.EqualFold(format, "json") {
			return slog.NewJSONHandler(w, opts)
		}
		return slog.NewTextHandler(w, opts)
	}

	h := &splitHandler{
		out: mk(os.Stdout),
		err: mk(os.Stderr),
	}
	return &Logger{Logger: slog.New(h)}
}

// Trace logs at TRACE.
func (l *Logger) Trace(msg string, args ...any) {
	l.log(LevelTrace, msg, args...)
}

// Notice logs at NOTICE.
func (l *Logger) Notice(msg string, args ...any) {
	l.log(LevelNotice, msg, args...)
}

// Crit logs at CRIT.
func (l *Logger) Crit(msg string, args ...any) {
	l.log(LevelCrit, msg, args...)
}

// Alarm logs at ALARM — the highest severity.
func (l *Logger) Alarm(msg string, args ...any) {
	l.log(LevelAlarm, msg, args...)
}

// With returns a child Logger annotated with the given attributes.
func (l *Logger) With(args ...any) *Logger {
	return &Logger{Logger: l.Logger.With(args...)}
}

// NewID returns a short, unique-enough correlation id (8 hex chars) for tagging
// a connection or request so its log lines can be grepped as one stream. Falls
// back to a counter-free constant only if the system RNG is unavailable.
func NewID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(b[:])
}

func (l *Logger) log(level slog.Level, msg string, args ...any) {
	l.Log(context.Background(), level, msg, args...)
}

// replaceLevel renders the level attribute using levelNames so custom levels
// print as TRACE/NOTICE/CRIT/ALARM rather than slog's "DEBUG+N" form.
func replaceLevel(_ []string, a slog.Attr) slog.Attr {
	if a.Key != slog.LevelKey {
		return a
	}
	lvl, ok := a.Value.Any().(slog.Level)
	if !ok {
		return a
	}
	if name, known := levelNames[lvl]; known {
		a.Value = slog.StringValue(name)
	}
	return a
}

// splitHandler dispatches each record to a STDOUT or STDERR handler by level.
type splitHandler struct {
	out slog.Handler
	err slog.Handler
}

func (h *splitHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.out.Enabled(ctx, level) || h.err.Enabled(ctx, level)
}

func (h *splitHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= LevelError {
		return h.err.Handle(ctx, r)
	}
	return h.out.Handle(ctx, r)
}

func (h *splitHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &splitHandler{out: h.out.WithAttrs(attrs), err: h.err.WithAttrs(attrs)}
}

func (h *splitHandler) WithGroup(name string) slog.Handler {
	return &splitHandler{out: h.out.WithGroup(name), err: h.err.WithGroup(name)}
}
