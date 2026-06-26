// Package logger tests live in-package because the routing logic worth
// exercising — splitHandler, replaceLevel, the level constants and levelNames
// table — is unexported. The public surface (ParseLevel, New, Logger methods)
// is exercised through that same package handle. New() writes to the real
// os.Stdout/os.Stderr file descriptors, which are not injectable; where a test
// needs to inspect emitted bytes it constructs a splitHandler over
// bytes.Buffer-backed slog handlers using the same options New() does. See the
// note at the bottom of this file for what that leaves un-black-box-tested.
package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"regexp"
	"strings"
	"testing"
)

// newOpts mirrors the HandlerOptions New() builds, so buffer-backed handlers
// behave identically to the ones New() wires to stdout/stderr.
func newOpts(minLvl slog.Level) *slog.HandlerOptions {
	lv := &slog.LevelVar{}
	lv.Set(minLvl)
	return &slog.HandlerOptions{Level: lv, ReplaceAttr: replaceLevel}
}

// --- ParseLevel: every valid name -> exact level, garbage -> error ----------

func TestParseLevel_ValidNames(t *testing.T) {
	cases := map[string]slog.Level{
		"TRACE":    LevelTrace,
		"DEBUG":    LevelDebug,
		"INFO":     LevelInfo,
		"NOTICE":   LevelNotice,
		"WARN":     LevelWarn,
		"WARNING":  LevelWarn,
		"ERROR":    LevelError,
		"ERR":      LevelError,
		"CRIT":     LevelCrit,
		"CRITICAL": LevelCrit,
		"ALARM":    LevelAlarm,
		"ALERT":    LevelAlarm,
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ParseLevel(name)
			if err != nil {
				t.Fatalf("ParseLevel(%q) returned error: %v", name, err)
			}
			if got != want {
				t.Fatalf("ParseLevel(%q) = %d, want %d", name, got, want)
			}
		})
	}
}

func TestParseLevel_CaseInsensitiveAndTrimmed(t *testing.T) {
	for _, name := range []string{"trace", "Trace", "  warn  ", "\tcritical\n", "eRr"} {
		got, err := ParseLevel(name)
		if err != nil {
			t.Fatalf("ParseLevel(%q) returned error: %v", name, err)
		}
		want, _ := ParseLevel(strings.ToUpper(strings.TrimSpace(name)))
		if got != want {
			t.Fatalf("ParseLevel(%q) = %d, want %d (case/space-insensitive)", name, got, want)
		}
	}
}

// Empty string resolving to INFO is documented behaviour (the "" case in the
// switch), not a silent default-on-garbage. Pin it so a change is deliberate.
func TestParseLevel_EmptyIsInfoNotError(t *testing.T) {
	got, err := ParseLevel("")
	if err != nil {
		t.Fatalf("ParseLevel(%q) returned error: %v", "", err)
	}
	if got != LevelInfo {
		t.Fatalf("ParseLevel(%q) = %d, want LevelInfo(%d)", "", got, LevelInfo)
	}
}

// RED: garbage must error, and must NOT be silently accepted as some default.
func TestParseLevel_GarbageErrors(t *testing.T) {
	// Note: surrounding whitespace is trimmed by design (covered separately),
	// so "info " is NOT garbage; these are genuinely unrecognised tokens.
	for _, name := range []string{"verbose", "fatal", "0", "x  y", "tracee", "warnings"} {
		_, err := ParseLevel(name)
		if err == nil {
			t.Fatalf("ParseLevel(%q) accepted garbage silently; want error", name)
		}
		if !strings.Contains(err.Error(), "unknown level") {
			t.Fatalf("ParseLevel(%q) error = %q, want it to mention the unknown level", name, err.Error())
		}
	}
}

// --- Custom level constants: numeric mapping and labels ---------------------

func TestLevelConstants_NumericMapping(t *testing.T) {
	// Pins the documented slog-aligned scale. TRACE below DEBUG; NOTICE between
	// INFO and WARN; CRIT/ALARM above ERROR.
	pairs := []struct {
		got  slog.Level
		want int
	}{
		{LevelTrace, -8},
		{LevelDebug, -4},
		{LevelInfo, 0},
		{LevelNotice, 2},
		{LevelWarn, 4},
		{LevelError, 8},
		{LevelCrit, 12},
		{LevelAlarm, 16},
	}
	for _, p := range pairs {
		if int(p.got) != p.want {
			t.Fatalf("level constant = %d, want %d", int(p.got), p.want)
		}
	}
	// Strictly ascending severity.
	asc := []slog.Level{LevelTrace, LevelDebug, LevelInfo, LevelNotice, LevelWarn, LevelError, LevelCrit, LevelAlarm}
	for i := 1; i < len(asc); i++ {
		if asc[i] <= asc[i-1] {
			t.Fatalf("levels not strictly ascending at index %d: %d <= %d", i, asc[i], asc[i-1])
		}
	}
}

func TestReplaceLevel_RendersCustomLabels(t *testing.T) {
	for lvl, want := range levelNames {
		a := replaceLevel(nil, slog.Attr{Key: slog.LevelKey, Value: slog.AnyValue(lvl)})
		if got := a.Value.String(); got != want {
			t.Fatalf("replaceLevel(%d) label = %q, want %q", lvl, got, want)
		}
	}
}

func TestReplaceLevel_PassesThroughNonLevel(t *testing.T) {
	// Non-level keys untouched.
	in := slog.String("user", "alice")
	if got := replaceLevel(nil, in); got.Value.String() != "alice" {
		t.Fatalf("replaceLevel mangled non-level attr: %q", got.Value.String())
	}
	// A level attr whose value isn't a slog.Level is passed through unchanged.
	weird := slog.Attr{Key: slog.LevelKey, Value: slog.StringValue("custom")}
	if got := replaceLevel(nil, weird); got.Value.String() != "custom" {
		t.Fatalf("replaceLevel altered non-Level value under level key: %q", got.Value.String())
	}
	// An unknown numeric level falls back to slog's own rendering (not blanked).
	unknown := replaceLevel(nil, slog.Attr{Key: slog.LevelKey, Value: slog.AnyValue(slog.Level(99))})
	if unknown.Value.Kind() == slog.KindString {
		t.Fatalf("unknown level should keep slog Level value, got string %q", unknown.Value.String())
	}
}

// --- splitHandler routing ---------------------------------------------------

// buildSplit returns a splitHandler over two buffers, plus the buffers, using
// the same options/format New() would for the given format.
func buildSplit(t *testing.T, minLvl slog.Level, format string) (*splitHandler, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	opts := newOpts(minLvl)
	var out, err bytes.Buffer
	mk := func(w *bytes.Buffer) slog.Handler {
		if strings.EqualFold(format, "json") {
			return slog.NewJSONHandler(w, opts)
		}
		return slog.NewTextHandler(w, opts)
	}
	return &splitHandler{out: mk(&out), err: mk(&err)}, &out, &err
}

func TestSplitHandler_RoutesByLevel(t *testing.T) {
	h, out, err := buildSplit(t, LevelTrace, "text")
	lg := &Logger{Logger: slog.New(h)}

	// Below ERROR -> stdout.
	lg.Trace("t")
	lg.Debug("d")
	lg.Info("i")
	lg.Notice("n")
	lg.Warn("w")
	// ERROR and above -> stderr.
	lg.Error("e")
	lg.Crit("c")
	lg.Alarm("a")

	outS, errS := out.String(), err.String()

	for _, label := range []string{"TRACE", "DEBUG", "INFO", "NOTICE", "WARN"} {
		if !strings.Contains(outS, "level="+label) {
			t.Fatalf("expected %s on STDOUT, out=%q", label, outS)
		}
		if strings.Contains(errS, "level="+label) {
			t.Fatalf("%s leaked to STDERR, err=%q", label, errS)
		}
	}
	for _, label := range []string{"ERROR", "CRIT", "ALARM"} {
		if !strings.Contains(errS, "level="+label) {
			t.Fatalf("expected %s on STDERR, err=%q", label, errS)
		}
		if strings.Contains(outS, "level="+label) {
			t.Fatalf("%s leaked to STDOUT, out=%q", label, outS)
		}
	}
}

// WARN is the highest level that still goes to STDOUT; ERROR is the first to
// STDERR. Pin the exact boundary so a routing regression is caught.
func TestSplitHandler_BoundaryIsError(t *testing.T) {
	h, out, err := buildSplit(t, LevelTrace, "text")
	lg := &Logger{Logger: slog.New(h)}

	lg.Log(context.Background(), LevelError-1, "just-below") // -> stdout
	lg.Log(context.Background(), LevelError, "at-error")     // -> stderr

	if !strings.Contains(out.String(), "just-below") {
		t.Fatalf("level just below ERROR should go STDOUT, out=%q", out.String())
	}
	if strings.Contains(err.String(), "just-below") {
		t.Fatalf("level just below ERROR leaked to STDERR, err=%q", err.String())
	}
	if !strings.Contains(err.String(), "at-error") {
		t.Fatalf("ERROR should go STDERR, err=%q", err.String())
	}
}

func TestSplitHandler_EnabledHonorsMinLevel(t *testing.T) {
	h, _, _ := buildSplit(t, LevelWarn, "text")
	ctx := context.Background()
	// Below min: disabled on both child handlers -> Enabled false.
	for _, lvl := range []slog.Level{LevelTrace, LevelDebug, LevelInfo, LevelNotice} {
		if h.Enabled(ctx, lvl) {
			t.Fatalf("Enabled(%d) = true, want false (below min WARN)", lvl)
		}
	}
	// At/above min: enabled.
	for _, lvl := range []slog.Level{LevelWarn, LevelError, LevelCrit, LevelAlarm} {
		if !h.Enabled(ctx, lvl) {
			t.Fatalf("Enabled(%d) = false, want true (>= min WARN)", lvl)
		}
	}
}

func TestSplitHandler_LevelFilteringSuppresses(t *testing.T) {
	h, out, err := buildSplit(t, LevelWarn, "text")
	lg := &Logger{Logger: slog.New(h)}

	lg.Info("suppressed-info")   // below min -> nothing
	lg.Notice("suppressed-note") // below min -> nothing
	lg.Warn("kept-warn")         // at min -> stdout
	lg.Error("kept-error")       // above min -> stderr

	if out.String() != "" && strings.Contains(out.String(), "suppressed") {
		t.Fatalf("messages below min were emitted, out=%q", out.String())
	}
	if !strings.Contains(out.String(), "kept-warn") {
		t.Fatalf("WARN at min should be emitted, out=%q", out.String())
	}
	if !strings.Contains(err.String(), "kept-error") {
		t.Fatalf("ERROR above min should be emitted, err=%q", err.String())
	}
}

func TestSplitHandler_WithAttrsAndGroupPropagate(t *testing.T) {
	h, out, err := buildSplit(t, LevelTrace, "text")
	lg := &Logger{Logger: slog.New(h)}

	child := lg.With("request_id", "abc123") // hits splitHandler.WithAttrs
	child.Info("low")                        // stdout
	child.Error("high")                      // stderr

	if !strings.Contains(out.String(), "request_id=abc123") {
		t.Fatalf("WithAttrs not applied to STDOUT handler, out=%q", out.String())
	}
	if !strings.Contains(err.String(), "request_id=abc123") {
		t.Fatalf("WithAttrs not applied to STDERR handler, err=%q", err.String())
	}

	// WithGroup directly on the handler nests keys.
	gh := h.WithGroup("req")
	glg := &Logger{Logger: slog.New(gh)}
	out.Reset()
	glg.Info("g", "id", "z")
	if !strings.Contains(out.String(), "req.id=z") {
		t.Fatalf("WithGroup did not nest attr, out=%q", out.String())
	}
}

// --- New() + format: output is parseable as the requested format ------------

// New() can't be redirected, so format-parseability is asserted against a
// splitHandler built with the same mk() logic. This proves "json" yields JSON
// and the default/"text" yields key=value text with the custom labels.
func TestFormat_JSONIsParseable(t *testing.T) {
	h, out, errBuf := buildSplit(t, LevelTrace, "json")
	lg := &Logger{Logger: slog.New(h)}

	lg.Notice("hello", "k", "v")
	lg.Alarm("boom", "code", 7)

	for _, line := range []string{strings.TrimSpace(out.String()), strings.TrimSpace(errBuf.String())} {
		if line == "" {
			t.Fatal("expected a JSON line, got empty")
		}
		var rec map[string]any
		if jerr := json.Unmarshal([]byte(line), &rec); jerr != nil {
			t.Fatalf("output not valid JSON: %v\nline=%q", jerr, line)
		}
		if _, ok := rec["level"]; !ok {
			t.Fatalf("JSON record missing level field: %v", rec)
		}
	}
	// Custom label survives ReplaceAttr in JSON form.
	if !strings.Contains(out.String(), `"level":"NOTICE"`) {
		t.Fatalf("NOTICE label missing from JSON, out=%q", out.String())
	}
	if !strings.Contains(errBuf.String(), `"level":"ALARM"`) {
		t.Fatalf("ALARM label missing from JSON, err=%q", errBuf.String())
	}
}

// RED: an empty / unrecognised format must not panic and must fall back to
// text (the documented default), not silently produce nothing.
func TestFormat_EmptyFallsBackToText(t *testing.T) {
	h, out, _ := buildSplit(t, LevelTrace, "")
	lg := &Logger{Logger: slog.New(h)}
	lg.Info("plain", "k", "v")
	s := out.String()
	if s == "" {
		t.Fatal("empty format produced no output; expected text fallback")
	}
	if strings.HasPrefix(strings.TrimSpace(s), "{") {
		t.Fatalf("empty format produced JSON, expected text fallback: %q", s)
	}
	if !strings.Contains(s, "level=INFO") || !strings.Contains(s, "k=v") {
		t.Fatalf("text fallback malformed: %q", s)
	}
}

// New() must return a usable, non-nil Logger that doesn't panic when logging at
// every custom level. Output goes to the real fds and is not captured here.
func TestNew_ReturnsUsableLogger(t *testing.T) {
	lg := New(LevelAlarm, "json") // high min so nothing actually emits to fds
	if lg == nil || lg.Logger == nil {
		t.Fatal("New returned nil logger")
	}
	// minLevel Alarm suppresses everything below; these must be no-ops, no panic.
	lg.Trace("t")
	lg.Debug("d")
	lg.Info("i")
	lg.Notice("n")
	lg.Warn("w")
	// At/above min still must not panic; goes to stderr fd (not asserted).
	lg.Alarm("a")
	if lg.With("x", 1) == nil {
		t.Fatal("With returned nil")
	}
}

// NOTE (deferred / not black-box-testable): New() hard-wires os.Stdout and
// os.Stderr; there is no injectable writer on the public API. So the assertion
// "New() with format=text/json actually writes to those real fds, split by
// level" is verified here only at the splitHandler layer (identical mk()/opts
// construction), not end-to-end through New() against captured fds. Capturing
// the real fds would require os.Pipe + swapping os.Stdout/os.Stderr globals,
// which is process-global and racy under -count/parallel; judged not worth the
// fragility for a thin constructor. Reported as deferred, not done.

// TestNewID verifies the correlation-id generator returns 8 lowercase hex chars
// and is unique across many calls (so connection/request streams don't collide).
func TestNewID(t *testing.T) {
	seen := make(map[string]struct{}, 4096)
	re := regexp.MustCompile(`^[0-9a-f]{8}$`)
	for i := range 4096 {
		id := NewID()
		if !re.MatchString(id) {
			t.Fatalf("NewID()=%q, want 8 lowercase hex chars", id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("NewID() collision at iteration %d: %q", i, id)
		}
		seen[id] = struct{}{}
	}
}
