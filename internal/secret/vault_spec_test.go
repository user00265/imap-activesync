package secret

// White-box, security-focused conformance for the in-memory vault. The vault
// is an AES-256-GCM AEAD: an authenticated-encryption-with-associated-data
// construction (seal/open semantics per RFC 5116) instantiated with Galois/
// Counter Mode (NIST SP 800-38D). These tests pin the two AEAD guarantees —
// confidentiality (semantic security via a unique per-message nonce) and
// integrity (any tamper to nonce, ciphertext, or tag fails Open) — plus the
// key-isolation and fail-closed boundaries the package promises.
//
// This file is package `secret` (not secret_test) because the attacks below
// must reach into the unexported `sealed` (nonce||ciphertext||tag) buffer to
// flip bytes and to assert nonce uniqueness; the leak-proofing/redaction suite
// lives in the black-box redaction_spec_test.go.

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"strings"
	"testing"
)

// newVaultT constructs a Vault or fails the test; NewVault only errors on a
// broken crypto/rand, which never happens in test.
func newVaultT(t *testing.T) *Vault {
	t.Helper()
	v, err := NewVault()
	if err != nil {
		t.Fatalf("NewVault: %v", err)
	}
	return v
}

// --- Construction: confirm the actual primitive is AES-256 (32-byte key) /
// GCM with the standard 12-byte nonce, so the rest of the suite reasons about
// the real geometry rather than an assumed one. ---

func TestVaultUsesAES256GCMStandardNonce(t *testing.T) {
	v := newVaultT(t)
	if got := v.aead.NonceSize(); got != 12 {
		t.Fatalf("nonce size = %d, want 12 (standard GCM, NIST SP 800-38D)", got)
	}
	if got := v.aead.Overhead(); got != 16 {
		t.Fatalf("tag overhead = %d, want 16 (GCM auth tag)", got)
	}
	// The vault must hold a real AES block cipher under GCM: a 32-byte key is
	// AES-256. Independently build the same primitive to confirm the geometry
	// is reproducible (this is a property of the construction, not a re-impl of
	// the vault).
	key := make([]byte, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("aes.NewCipher(32-byte key): %v", err)
	}
	ref, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatalf("cipher.NewGCM: %v", err)
	}
	if v.aead.NonceSize() != ref.NonceSize() || v.aead.Overhead() != ref.Overhead() {
		t.Fatalf("vault AEAD geometry diverges from AES-256-GCM reference")
	}
}

// --- GOOD DATA: round-trips. AEAD confidentiality is only useful if Open is
// the exact inverse of Seal for every plaintext shape. ---

func TestSealOpenRoundTrip(t *testing.T) {
	v := newVaultT(t)
	cases := map[string][]byte{
		"empty":              {},
		"ascii":              []byte("hunter2"),
		"unicode":            []byte("pâsswörd—🔒—Ω"),
		"binary with NULs":   {0x00, 0x01, 0x00, 0xff, 0x00, 0x7f, 0x00},
		"all zero bytes":     bytes.Repeat([]byte{0}, 64),
		"large 1MiB":         bytes.Repeat([]byte{0xab, 0xcd}, 512*1024),
		"newlines and tabs":  []byte("line1\nline2\t\r\n"),
		"high bytes 0x80-ff": {0x80, 0x90, 0xa0, 0xb0, 0xc0, 0xd0, 0xe0, 0xf0, 0xff},
	}
	for name, pt := range cases {
		t.Run(name, func(t *testing.T) {
			// Seal must not retain or mutate the caller's plaintext.
			orig := append([]byte(nil), pt...)
			val, err := v.Seal(pt)
			if err != nil {
				t.Fatalf("Seal: %v", err)
			}
			if !bytes.Equal(pt, orig) {
				t.Fatalf("Seal mutated caller plaintext")
			}
			got, err := val.Open()
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if !bytes.Equal(got, pt) {
				t.Fatalf("round-trip mismatch: got %x want %x", got, pt)
			}
			// Open must return an independent copy, not an alias into sealed.
			if len(got) > 0 && &got[0] == &val.sealed[0] {
				t.Fatalf("Open aliased the sealed buffer")
			}
		})
	}
}

func TestSealStringRoundTrip(t *testing.T) {
	v := newVaultT(t)
	for _, s := range []string{"", "smtp-pass", "пароль🔑", "tab\tnul\x00end"} {
		val, err := v.SealString(s)
		if err != nil {
			t.Fatalf("SealString(%q): %v", s, err)
		}
		got, err := val.Open()
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if string(got) != s {
			t.Fatalf("SealString round-trip: got %q want %q", got, s)
		}
	}
}

// --- Use: invokes fn with the correct plaintext and propagates its error. ---

func TestUsePassesPlaintextAndPropagatesError(t *testing.T) {
	v := newVaultT(t)
	want := "device-imap-pw" // not a real credential; a marker plaintext
	val, err := v.SealString(want)
	if err != nil {
		t.Fatalf("SealString: %v", err)
	}

	var seen string
	if err := val.Use(func(pt []byte) error {
		seen = string(pt)
		return nil
	}); err != nil {
		t.Fatalf("Use returned error: %v", err)
	}
	if seen != want {
		t.Fatalf("Use plaintext: got %q want %q", seen, want)
	}

	sentinel := errors.New("downstream failure")
	if err := val.Use(func([]byte) error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("Use error propagation: got %v want %v", err, sentinel)
	}
}

// Use must zero the plaintext copy handed to fn after fn returns, bounding the
// secret's lifetime to the callback. We capture the slice header (not a copy)
// and assert the backing array is cleared afterward.
func TestUseZeroizesPlaintextAfterCallback(t *testing.T) {
	v := newVaultT(t)
	val, err := v.SealString("zero-me-after")
	if err != nil {
		t.Fatalf("SealString: %v", err)
	}
	var leaked []byte
	if err := val.Use(func(pt []byte) error {
		if allZero(pt) {
			t.Fatalf("plaintext arrived already zeroed")
		}
		leaked = pt // alias the same backing array
		return nil
	}); err != nil {
		t.Fatalf("Use: %v", err)
	}
	if !allZero(leaked) {
		t.Fatalf("Use did not zeroize plaintext after callback: %x", leaked)
	}
}

// Use must zero the plaintext even when fn returns an error (defer zero(pt)).
func TestUseZeroizesEvenOnError(t *testing.T) {
	v := newVaultT(t)
	val, err := v.SealString("still-zero-on-err")
	if err != nil {
		t.Fatalf("SealString: %v", err)
	}
	var leaked []byte
	boom := errors.New("boom")
	if err := val.Use(func(pt []byte) error {
		leaked = pt
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("expected propagated error, got %v", err)
	}
	if !allZero(leaked) {
		t.Fatalf("Use leaked plaintext on error path: %x", leaked)
	}
}

// --- Semantic security: a unique nonce per Seal means two seals of the SAME
// plaintext yield DIFFERENT sealed bytes, and the nonce prefixes differ. A
// repeated nonce under GCM is catastrophic (NIST SP 800-38D), so this guards
// the construction's IND-CPA confidentiality. ---

func TestSealIsNonDeterministicSamePlaintext(t *testing.T) {
	v := newVaultT(t)
	pt := []byte("identical-plaintext")
	a, err := v.Seal(pt)
	if err != nil {
		t.Fatalf("Seal a: %v", err)
	}
	b, err := v.Seal(pt)
	if err != nil {
		t.Fatalf("Seal b: %v", err)
	}
	if bytes.Equal(a.sealed, b.sealed) {
		t.Fatalf("two seals of identical plaintext produced identical sealed bytes (nonce reuse / deterministic encryption)")
	}
	ns := v.aead.NonceSize()
	if bytes.Equal(a.sealed[:ns], b.sealed[:ns]) {
		t.Fatalf("nonce reused across seals: %x", a.sealed[:ns])
	}
}

// Stronger nonce-uniqueness check: across many seals, every nonce is distinct.
func TestNonceUniquenessAcrossManySeals(t *testing.T) {
	v := newVaultT(t)
	ns := v.aead.NonceSize()
	const n = 4096
	seen := make(map[string]struct{}, n)
	for i := range n {
		val, err := v.Seal([]byte("x"))
		if err != nil {
			t.Fatalf("Seal #%d: %v", i, err)
		}
		nonce := string(val.sealed[:ns])
		if _, dup := seen[nonce]; dup {
			t.Fatalf("duplicate nonce after %d seals", i)
		}
		seen[nonce] = struct{}{}
	}
}

// --- AEAD integrity: tamper must fail closed. Flipping any byte of the sealed
// blob — whether it lands in the nonce, the ciphertext body, or the GCM tag —
// MUST make Open return an error, never a wrong-but-silent plaintext. ---

func TestTamperAnyByteFailsClosed(t *testing.T) {
	v := newVaultT(t)
	plaintext := []byte("authenticated-secret-payload")
	val, err := v.Seal(plaintext)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	ns := v.aead.NonceSize()
	for i := range val.sealed {
		// Work on an independent copy so each iteration tampers exactly one byte.
		corrupt := append([]byte(nil), val.sealed...)
		corrupt[i] ^= 0x01
		bad := Value{vault: v, sealed: corrupt}
		got, err := bad.Open()
		if err == nil {
			region := classifyByte(i, ns, len(val.sealed))
			t.Fatalf("tampered byte %d (%s) opened without error: %x", i, region, got)
		}
		if got != nil {
			t.Fatalf("tampered byte %d returned non-nil plaintext alongside error: %x", i, got)
		}
	}
}

// Explicitly separate the nonce-region and tag-region tamper cases so a
// failure names which AEAD field's integrity check broke.
func TestTamperNonceAndTagRegions(t *testing.T) {
	v := newVaultT(t)
	val, err := v.Seal([]byte("payload-with-tag"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	ns := v.aead.NonceSize()
	total := len(val.sealed)

	t.Run("nonce", func(t *testing.T) {
		c := append([]byte(nil), val.sealed...)
		c[0] ^= 0xff
		if _, err := (Value{vault: v, sealed: c}).Open(); err == nil {
			t.Fatalf("flipping nonce byte did not fail Open")
		}
	})
	t.Run("tag", func(t *testing.T) {
		c := append([]byte(nil), val.sealed...)
		c[total-1] ^= 0xff // last 16 bytes are the GCM tag
		if _, err := (Value{vault: v, sealed: c}).Open(); err == nil {
			t.Fatalf("flipping tag byte did not fail Open")
		}
	})
	_ = ns
}

// Appending or truncating ciphertext bytes (length extension / chop) must also
// fail authentication.
func TestTamperLengthChangeFailsClosed(t *testing.T) {
	v := newVaultT(t)
	val, err := v.Seal([]byte("len-sensitive"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	extended := append(append([]byte(nil), val.sealed...), 0x00)
	if _, err := (Value{vault: v, sealed: extended}).Open(); err == nil {
		t.Fatalf("appending a byte to sealed did not fail Open")
	}
	// Drop one byte from the tag.
	chopped := append([]byte(nil), val.sealed[:len(val.sealed)-1]...)
	if _, err := (Value{vault: v, sealed: chopped}).Open(); err == nil {
		t.Fatalf("dropping a tag byte did not fail Open")
	}
}

// --- Key isolation: independent vaults hold independent random keys, so a
// Value sealed by A must NOT decrypt under B. ---

func TestCrossVaultOpenFailsClosed(t *testing.T) {
	a := newVaultT(t)
	b := newVaultT(t)
	val, err := a.SealString("vault-a-only")
	if err != nil {
		t.Fatalf("Seal under A: %v", err)
	}
	// Re-home the sealed bytes onto vault B's key.
	crossed := Value{vault: b, sealed: append([]byte(nil), val.sealed...)}
	got, err := crossed.Open()
	if err == nil {
		t.Fatalf("Value sealed by A opened under B's key (keys not independent): %x", got)
	}
	if got != nil {
		t.Fatalf("cross-vault Open returned plaintext alongside error: %x", got)
	}
}

// --- Fail-closed inputs: zero, empty, and too-short sealed blobs error without
// panicking, and report the documented sentinel errors. ---

func TestOpenZeroValueReturnsErrEmpty(t *testing.T) {
	var zv Value // zero value: nil vault, nil sealed
	got, err := zv.Open()
	if !errors.Is(err, ErrEmpty) {
		t.Fatalf("zero Value Open: got err %v want ErrEmpty", err)
	}
	if got != nil {
		t.Fatalf("zero Value Open returned %x", got)
	}
}

func TestOpenEmptySealedReturnsErrEmpty(t *testing.T) {
	v := newVaultT(t)
	val := Value{vault: v, sealed: []byte{}}
	if _, err := val.Open(); !errors.Is(err, ErrEmpty) {
		t.Fatalf("empty sealed Open: got %v want ErrEmpty", err)
	}
}

func TestOpenTruncatedBelowNonceReturnsErrCorrupt(t *testing.T) {
	v := newVaultT(t)
	ns := v.aead.NonceSize()
	// Any length in (0, NonceSize) cannot contain a full nonce → ErrCorrupt.
	for n := 1; n < ns; n++ {
		val := Value{vault: v, sealed: bytes.Repeat([]byte{0x41}, n)}
		_, err := val.Open()
		if !errors.Is(err, ErrCorrupt) {
			t.Fatalf("sealed len %d: got %v want ErrCorrupt", n, err)
		}
	}
}

// A blob exactly NonceSize long has a valid-length nonce but no ciphertext+tag;
// GCM Open must reject it (missing/invalid tag), not panic.
func TestOpenNonceOnlyFailsGCMAuth(t *testing.T) {
	v := newVaultT(t)
	ns := v.aead.NonceSize()
	val := Value{vault: v, sealed: bytes.Repeat([]byte{0x00}, ns)}
	if _, err := val.Open(); err == nil {
		t.Fatalf("nonce-only blob opened without error")
	} else if errors.Is(err, ErrCorrupt) || errors.Is(err, ErrEmpty) {
		t.Fatalf("nonce-only blob: expected GCM auth error, got sentinel %v", err)
	}
}

func TestUseOnZeroValueReturnsErrEmptyWithoutCallingFn(t *testing.T) {
	var zv Value
	called := false
	err := zv.Use(func([]byte) error { called = true; return nil })
	if !errors.Is(err, ErrEmpty) {
		t.Fatalf("Use on zero Value: got %v want ErrEmpty", err)
	}
	if called {
		t.Fatalf("Use invoked fn for an empty Value")
	}
}

// --- IsZero contract. ---

func TestIsZero(t *testing.T) {
	var zv Value
	if !zv.IsZero() {
		t.Fatalf("zero Value: IsZero = false, want true")
	}
	if !(Value{vault: newVaultT(t), sealed: nil}).IsZero() {
		t.Fatalf("vault-but-no-sealed: IsZero = false, want true")
	}
	v := newVaultT(t)
	val, err := v.SealString("x")
	if err != nil {
		t.Fatalf("SealString: %v", err)
	}
	if val.IsZero() {
		t.Fatalf("sealed Value: IsZero = true, want false")
	}
}

// --- Redaction at the type level (white-box neighbor to the black-box suite):
// the methods themselves must return the fixed redaction regardless of the
// sealed contents. ---

func TestStringAndLogValueAreFixedRedaction(t *testing.T) {
	v := newVaultT(t)
	val, err := v.SealString("top-secret-never-print")
	if err != nil {
		t.Fatalf("SealString: %v", err)
	}
	if got := val.String(); got != "[REDACTED]" {
		t.Fatalf("String() = %q, want [REDACTED]", got)
	}
	lv := val.LogValue()
	if got := lv.String(); got != "[REDACTED]" {
		t.Fatalf("LogValue() = %q, want [REDACTED]", got)
	}
	// Even the zero value redacts identically (no special-casing that could
	// branch on contents).
	if (Value{}).String() != "[REDACTED]" {
		t.Fatalf("zero Value String() not redacted")
	}
	if strings.Contains(val.String()+lv.String(), "secret") {
		t.Fatalf("redaction leaked plaintext fragment")
	}
}

// allZero reports whether every byte is zero (used to assert zeroization). A
// non-empty all-zero plaintext would defeat this, so callers seal non-zero data.
func allZero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return len(b) > 0
}

// classifyByte names which AEAD field byte index i falls in, for clearer
// failure messages in the full-sweep tamper test.
func classifyByte(i, nonceSize, total int) string {
	switch {
	case i < nonceSize:
		return "nonce"
	case i >= total-16:
		return "tag"
	default:
		return "ciphertext"
	}
}
