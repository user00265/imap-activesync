// Package secret seals sensitive values — chiefly device-supplied IMAP
// passwords — under an ephemeral, process-lifetime AES-256-GCM key generated at
// startup. Plaintext is never persisted; when the daemon restarts the key is
// gone and devices simply re-authenticate. Values redact themselves in logs.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
)

var (
	// ErrEmpty is returned when opening a zero-value Value.
	ErrEmpty = errors.New("secret: empty value")
	// ErrCorrupt is returned when sealed bytes are too short to be valid.
	ErrCorrupt = errors.New("secret: corrupt ciphertext")
)

// Vault holds the ephemeral key and seals/opens values under it. Construct one
// per process with NewVault; share it wherever secrets are stored.
type Vault struct {
	aead cipher.AEAD
}

// NewVault generates a fresh random AES-256 key and returns a Vault. The key
// exists only in memory for the lifetime of the process.
func NewVault() (*Vault, error) {
	key := make([]byte, 32) // AES-256
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("secret: generate key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secret: cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secret: gcm: %w", err)
	}
	// The key bytes are now captured inside the cipher; drop our copy.
	zero(key)
	return &Vault{aead: aead}, nil
}

// SealString seals a string, returning a redacting Value.
func (v *Vault) SealString(s string) (Value, error) {
	return v.Seal([]byte(s))
}

// Seal encrypts plaintext under the vault key. The caller may zero plaintext
// afterward; Seal does not retain a reference to it.
func (v *Vault) Seal(plaintext []byte) (Value, error) {
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return Value{}, fmt.Errorf("secret: nonce: %w", err)
	}
	// Seal appends the ciphertext to nonce, yielding nonce||ciphertext.
	sealed := v.aead.Seal(nonce, nonce, plaintext, nil)
	return Value{vault: v, sealed: sealed}, nil
}

// Value is a sealed secret. Its zero value is empty (Open returns ErrEmpty).
// It never prints its plaintext: String and LogValue return a redaction.
type Value struct {
	vault  *Vault
	sealed []byte // nonce || ciphertext
}

// Open decrypts and returns a fresh copy of the plaintext. The caller owns the
// returned slice and should zero it when done (or prefer Use).
func (val Value) Open() ([]byte, error) {
	if val.vault == nil || len(val.sealed) == 0 {
		return nil, ErrEmpty
	}
	ns := val.vault.aead.NonceSize()
	if len(val.sealed) < ns {
		return nil, ErrCorrupt
	}
	nonce, ct := val.sealed[:ns], val.sealed[ns:]
	pt, err := val.vault.aead.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, fmt.Errorf("secret: open: %w", err)
	}
	return pt, nil
}

// Use opens the secret, passes the plaintext to fn, and zeroes it immediately
// after fn returns — bounding the plaintext's lifetime to the callback.
func (val Value) Use(fn func(plaintext []byte) error) error {
	pt, err := val.Open()
	if err != nil {
		return err
	}
	defer zero(pt)
	return fn(pt)
}

// IsZero reports whether the Value is the empty zero value.
func (val Value) IsZero() bool {
	return val.vault == nil || len(val.sealed) == 0
}

// String returns a redaction so secrets never leak via fmt.
func (val Value) String() string { return "[REDACTED]" }

// GoString returns a redaction so the sealed blob/vault pointer never leak via
// fmt's %#v verb (which bypasses String).
func (val Value) GoString() string { return "secret.Value{[REDACTED]}" }

// LogValue returns a redaction so secrets never leak via slog.
func (val Value) LogValue() slog.Value { return slog.StringValue("[REDACTED]") }

func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
