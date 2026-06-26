package config

import (
	"os"
	"path/filepath"
	"testing"
)

// These tests exercise the env/.env overlay layer directly (package-private), so
// they neither mutate the real process environment nor depend on the working
// directory. They use a synthetic lookup func, exactly as Load wires one up.

// overlayEnv applies only the present scalar keys, leaving others untouched, and
// uses the IMAP_ACTIVESYNC_ prefix.
func TestOverlayEnv_AppliesPresentKeysOnly(t *testing.T) {
	src := map[string]string{
		envPrefix + "LISTEN":         "1.2.3.4:1234",
		envPrefix + "DATA_DIR":       "/data/x.db",
		envPrefix + "LOG_LEVEL":      "warn",
		envPrefix + "LOG_FORMAT":     "json",
		envPrefix + "SERVER_VERSION": "14.1",
	}
	c := &Config{}
	overlayEnv(c, mapLookup(src))

	if c.Listen != "1.2.3.4:1234" {
		t.Errorf("Listen = %q", c.Listen)
	}
	if c.DataDir != "/data/x.db" {
		t.Errorf("DataDir = %q", c.DataDir)
	}
	if c.LogLevel != "warn" {
		t.Errorf("LogLevel = %q", c.LogLevel)
	}
	if c.LogFormat != "json" {
		t.Errorf("LogFormat = %q", c.LogFormat)
	}
	if c.ServerVersion != "14.1" {
		t.Errorf("ServerVersion = %q", c.ServerVersion)
	}
}

func TestOverlayEnv_AbsentKeysLeaveValuesUntouched(t *testing.T) {
	c := &Config{Listen: "keep:me", LogLevel: "info"}
	overlayEnv(c, mapLookup(map[string]string{})) // nothing present
	if c.Listen != "keep:me" || c.LogLevel != "info" {
		t.Errorf("overlay clobbered untouched fields: %+v", c)
	}
}

// readDotEnv: skips blanks and comments, trims surrounding quotes and spaces,
// and ignores lines without '='. Missing file → os.IsNotExist error.
func TestReadDotEnv_ParsesAndTrims(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, ".env")
	const body = `
# a comment
IMAP_ACTIVESYNC_LISTEN = "0.0.0.0:9"
IMAP_ACTIVESYNC_LOG_LEVEL='debug'
no_equals_here
   IMAP_ACTIVESYNC_DATA_DIR=/spaced/path
`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := readDotEnv(p)
	if err != nil {
		t.Fatalf("readDotEnv: %v", err)
	}
	if got := m[envPrefix+"LISTEN"]; got != "0.0.0.0:9" {
		t.Errorf("LISTEN = %q, want stripped of quotes/spaces", got)
	}
	if got := m[envPrefix+"LOG_LEVEL"]; got != "debug" {
		t.Errorf("LOG_LEVEL = %q, want single-quote stripped", got)
	}
	if got := m[envPrefix+"DATA_DIR"]; got != "/spaced/path" {
		t.Errorf("DATA_DIR = %q, want spaces trimmed", got)
	}
	if _, ok := m["no_equals_here"]; ok {
		t.Error("line without '=' should be ignored")
	}
	if len(m) != 3 {
		t.Errorf("parsed %d keys, want 3: %v", len(m), m)
	}
}

func TestReadDotEnv_MissingFileIsNotExist(t *testing.T) {
	_, err := readDotEnv(filepath.Join(t.TempDir(), "absent.env"))
	if err == nil {
		t.Fatal("readDotEnv(absent) = nil error, want not-exist error")
	}
	if !os.IsNotExist(err) {
		t.Errorf("err = %v, want os.IsNotExist", err)
	}
}

func TestMapLookup(t *testing.T) {
	get := mapLookup(map[string]string{"K": "v"})
	if v, ok := get("K"); !ok || v != "v" {
		t.Errorf("get(K) = (%q,%v), want (v,true)", v, ok)
	}
	if _, ok := get("missing"); ok {
		t.Error("get(missing) = ok true, want false")
	}
}
