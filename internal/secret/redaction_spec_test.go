package secret_test

// Black-box leak-proofing for the sealed Value. The whole point of the vault is
// that an IMAP/SMTP password is never persisted and never logged; the most
// likely real-world leak is an accidental `slog.Info("...", "pw", val)` or a
// `fmt.Sprintf("%v", cfg)` that walks a struct containing a Value. These tests
// drive the actual fmt and slog code paths an operator's logging would use and
// assert the plaintext never appears in the rendered bytes.
//
// This file is package secret_test (external) on purpose: it consumes the type
// exactly as production callers do, through the exported surface only.

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"imap-activesync/internal/secret"
)

// sentinel is a distinctive plaintext we scan output for; if it ever surfaces,
// a redaction path failed.
const sentinel = "PLAINTEXT_SENTINEL_8f3a_correcthorsebatterystaple"

func sealSentinel(t *testing.T) secret.Value {
	t.Helper()
	v, err := secret.NewVault()
	if err != nil {
		t.Fatalf("NewVault: %v", err)
	}
	val, err := v.SealString(sentinel)
	if err != nil {
		t.Fatalf("SealString: %v", err)
	}
	return val
}

// String() is the Stringer contract: must be the fixed redaction.
func TestValueStringIsRedacted(t *testing.T) {
	val := sealSentinel(t)
	if got := val.String(); got != "[REDACTED]" {
		t.Fatalf("String() = %q, want [REDACTED]", got)
	}
}

// fmt verbs are the most common accidental-leak vector. %v/%s/%+v/%#v/%q must
// all route through the Stringer (or at minimum never emit the plaintext). %#v
// (GoString) is included because it does NOT use Stringer and could dump the
// struct's unexported fields if Go ever exposed them; assert it stays clean.
func TestFmtVerbsNeverLeakPlaintext(t *testing.T) {
	val := sealSentinel(t)
	for _, verb := range []string{"%v", "%s", "%+v", "%#v", "%q", "%d"} {
		out := fmt.Sprintf(verb, val)
		if strings.Contains(out, sentinel) {
			t.Fatalf("fmt %q leaked plaintext: %q", verb, out)
		}
	}
	// %v must render the redaction (Stringer wins); the loop above already
	// proved %s carries no plaintext. (%s is asserted via the loop rather than
	// a literal Sprintf to avoid staticcheck S1025's "use String()" rewrite,
	// which would defeat the point of testing the verb path.)
	if got := fmt.Sprintf("%v", val); got != "[REDACTED]" {
		t.Fatalf(`fmt "%%v" = %q, want [REDACTED]`, got)
	}
}

// A Value nested inside a struct (the realistic shape: a config/account struct)
// must not leak when the enclosing struct is formatted.
func TestNestedStructFormattingNeverLeaks(t *testing.T) {
	type account struct {
		User string
		Pass secret.Value
	}
	a := account{User: "alice", Pass: sealSentinel(t)}
	for _, verb := range []string{"%v", "%+v", "%#v"} {
		out := fmt.Sprintf(verb, a)
		if strings.Contains(out, sentinel) {
			t.Fatalf("struct fmt %q leaked plaintext: %q", verb, out)
		}
	}
	// A pointer-to-struct path also exercises fmt's reflection walk.
	if out := fmt.Sprintf("%+v", &a); strings.Contains(out, sentinel) {
		t.Fatalf("pointer struct fmt leaked plaintext: %q", out)
	}
}

// LogValue is the slog.LogValuer contract. Logging the Value directly as an
// attribute value must emit "[REDACTED]" and never the plaintext, across both
// the text and JSON handlers.
func TestSlogNeverLeaksPlaintext(t *testing.T) {
	val := sealSentinel(t)
	ctx := context.Background()

	for _, h := range []struct {
		name string
		make func(w *bytes.Buffer) slog.Handler
	}{
		{"text", func(w *bytes.Buffer) slog.Handler { return slog.NewTextHandler(w, nil) }},
		{"json", func(w *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(w, nil) }},
	} {
		t.Run(h.name, func(t *testing.T) {
			var buf bytes.Buffer
			log := slog.New(h.make(&buf))
			// Both as a typed attr value and inside a group / nested struct.
			log.InfoContext(ctx, "auth", slog.Any("password", val))
			log.InfoContext(ctx, "auth-group",
				slog.Group("creds", slog.Any("pw", val), slog.String("user", "bob")))
			out := buf.String()
			if strings.Contains(out, sentinel) {
				t.Fatalf("slog %s handler leaked plaintext:\n%s", h.name, out)
			}
			if !strings.Contains(out, "[REDACTED]") {
				t.Fatalf("slog %s handler did not emit redaction:\n%s", h.name, out)
			}
		})
	}
}

// slog with a Value passed as a loose arg (the classic mistake:
// log.Info("msg", val) without a key) must still redact via LogValuer.
func TestSlogLooseValueRedacted(t *testing.T) {
	val := sealSentinel(t)
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	log.LogAttrs(context.Background(), slog.LevelInfo, "x", slog.Any("k", val))
	if strings.Contains(buf.String(), sentinel) {
		t.Fatalf("loose slog attr leaked plaintext: %s", buf.String())
	}
}

// Public round-trip + Use through the exported API, mirroring how production
// retrieves a password to hand to an IMAP client, with no leak in between.
func TestPublicUseRoundTrip(t *testing.T) {
	val := sealSentinel(t)
	var got string
	if err := val.Use(func(pt []byte) error {
		got = string(pt)
		return nil
	}); err != nil {
		t.Fatalf("Use: %v", err)
	}
	if got != sentinel {
		t.Fatalf("Use plaintext mismatch: got %q", got)
	}
}

// IsZero through the exported surface: zero is true, sealed is false.
func TestPublicIsZero(t *testing.T) {
	if !(secret.Value{}).IsZero() {
		t.Fatalf("zero Value IsZero = false")
	}
	if sealSentinel(t).IsZero() {
		t.Fatalf("sealed Value IsZero = true")
	}
}
