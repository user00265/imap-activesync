package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeConfig writes content to a temp file and returns its path. Each test gets
// its own t.TempDir(), so files never collide and Load reads a real path.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return p
}

// ---------------------------------------------------------------------------
// GOOD DATA — valid configs load and populate correctly.
// ---------------------------------------------------------------------------

// A complete config exercising every block: the backend, modules, HTTP, Ping, GC.
// All values are non-default so we can prove they came from the file.
const completeConfig = `
listen: "0.0.0.0:8443"
data_dir: "/srv/state.db"
log_level: "debug"
log_format: "json"
server_version: "16.0"
modules:
  notes: true
  contacts: true
  calendar: true
  reminders: true
backend:
  imap_address: "imap.example.com:993"
  smtp_address: "smtp.example.com:587"
  smtp_starttls: true
  carddav_url: "https://dav.example.com/card/"
  caldav_url: "https://dav.example.com/cal/"
  insecure_skip_verify: true
gc:
  stale_after: "240h"
  interval: "12h"
ping:
  min_heartbeat: "30s"
  max_heartbeat: "45m"
  default_heartbeat: "5m"
  max_folders: 64
http:
  idle_timeout: "2m"
  read_header_timeout: "15s"
`

func TestLoad_CompleteConfig_PopulatesAllFields(t *testing.T) {
	c, err := Load(writeConfig(t, completeConfig))
	if err != nil {
		t.Fatalf("Load valid config: %v", err)
	}

	// Top-level scalars from the file (config file beats defaults).
	if c.Listen != "0.0.0.0:8443" {
		t.Errorf("Listen = %q, want 0.0.0.0:8443", c.Listen)
	}
	if c.DataDir != "/srv/state.db" {
		t.Errorf("DataDir = %q, want /srv/state.db", c.DataDir)
	}
	if c.LogLevel != "debug" {
		t.Errorf("LogLevel = %q, want debug", c.LogLevel)
	}
	if c.LogFormat != "json" {
		t.Errorf("LogFormat = %q, want json", c.LogFormat)
	}
	if c.ServerVersion != "16.0" {
		t.Errorf("ServerVersion = %q, want 16.0", c.ServerVersion)
	}

	// Modules.
	if !c.Modules.Notes || !c.Modules.Contacts || !c.Modules.Calendar || !c.Modules.Reminders {
		t.Errorf("Modules = %+v, want all true", c.Modules)
	}

	// The single backend.
	b := c.Backend
	if b.IMAPAddress != "imap.example.com:993" {
		t.Errorf("IMAPAddress = %q", b.IMAPAddress)
	}
	if b.SMTPAddress != "smtp.example.com:587" {
		t.Errorf("SMTPAddress = %q", b.SMTPAddress)
	}
	if !b.SMTPStartTLS {
		t.Error("SMTPStartTLS = false, want true")
	}
	if b.CardDAVURL != "https://dav.example.com/card/" {
		t.Errorf("CardDAVURL = %q", b.CardDAVURL)
	}
	if b.CalDAVURL != "https://dav.example.com/cal/" {
		t.Errorf("CalDAVURL = %q", b.CalDAVURL)
	}
	if !b.InsecureSkipVerify {
		t.Error("InsecureSkipVerify = false, want true")
	}

	// GC.
	if got := c.GC.StaleAfter.Std(); got != 240*time.Hour {
		t.Errorf("GC.StaleAfter = %v, want 240h", got)
	}
	if got := c.GC.Interval.Std(); got != 12*time.Hour {
		t.Errorf("GC.Interval = %v, want 12h", got)
	}

	// Ping.
	if got := c.Ping.MinHeartbeat.Std(); got != 30*time.Second {
		t.Errorf("Ping.MinHeartbeat = %v, want 30s", got)
	}
	if got := c.Ping.MaxHeartbeat.Std(); got != 45*time.Minute {
		t.Errorf("Ping.MaxHeartbeat = %v, want 45m", got)
	}
	if got := c.Ping.DefaultHeartbeat.Std(); got != 5*time.Minute {
		t.Errorf("Ping.DefaultHeartbeat = %v, want 5m", got)
	}
	if c.Ping.MaxFolders != 64 {
		t.Errorf("Ping.MaxFolders = %d, want 64", c.Ping.MaxFolders)
	}

	// HTTP.
	if got := c.HTTP.IdleTimeout.Std(); got != 2*time.Minute {
		t.Errorf("HTTP.IdleTimeout = %v, want 2m", got)
	}
	if got := c.HTTP.ReadHeaderTimeout.Std(); got != 15*time.Second {
		t.Errorf("HTTP.ReadHeaderTimeout = %v, want 15s", got)
	}
}

// A minimal config (a mail-only backend, every tuning block omitted) must load
// and have every default applied.
func TestLoad_Defaults_AppliedWhenOmitted(t *testing.T) {
	const minimal = `
backend:
  imap_address: "imap.example.com:993"
`
	c, err := Load(writeConfig(t, minimal))
	if err != nil {
		t.Fatalf("Load minimal config: %v", err)
	}

	checks := []struct {
		name string
		got  any
		want any
	}{
		{"Listen", c.Listen, defaultListen},
		{"DataDir", c.DataDir, defaultDataDir},
		{"LogLevel", c.LogLevel, defaultLogLevel},
		{"LogFormat", c.LogFormat, defaultLogFormat},
		{"ServerVersion", c.ServerVersion, defaultServerVersion},
		{"GC.StaleAfter", c.GC.StaleAfter.Std(), defaultStaleAfter},
		{"GC.Interval", c.GC.Interval.Std(), defaultGCInterval},
		{"Ping.MinHeartbeat", c.Ping.MinHeartbeat.Std(), defaultPingMin},
		{"Ping.MaxHeartbeat", c.Ping.MaxHeartbeat.Std(), defaultPingMax},
		{"Ping.DefaultHeartbeat", c.Ping.DefaultHeartbeat.Std(), defaultPingHeartbeat},
		{"Ping.MaxFolders", c.Ping.MaxFolders, defaultPingMaxFold},
		{"HTTP.IdleTimeout", c.HTTP.IdleTimeout.Std(), defaultHTTPIdle},
		{"HTTP.ReadHeaderTimeout", c.HTTP.ReadHeaderTimeout.Std(), defaultHTTPReadHdr},
	}
	for _, tc := range checks {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want default %v", tc.name, tc.got, tc.want)
		}
	}
}

// HasContacts / HasCalendar reflect the presence of the DAV URLs exactly.
func TestBackend_HasContactsHasCalendar(t *testing.T) {
	tests := []struct {
		name        string
		b           Backend
		wantContact bool
		wantCal     bool
	}{
		{"both empty", Backend{}, false, false},
		{"carddav only", Backend{CardDAVURL: "https://x/"}, true, false},
		{"caldav only", Backend{CalDAVURL: "https://x/"}, false, true},
		{"both set", Backend{CardDAVURL: "https://x/", CalDAVURL: "https://y/"}, true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.b.HasContacts(); got != tc.wantContact {
				t.Errorf("HasContacts() = %v, want %v", got, tc.wantContact)
			}
			if got := tc.b.HasCalendar(); got != tc.wantCal {
				t.Errorf("HasCalendar() = %v, want %v", got, tc.wantCal)
			}
		})
	}
}

// TLSConfig: nil (secure default) unless InsecureSkipVerify opts in, in which
// case the returned config sets InsecureSkipVerify.
func TestBackend_TLSConfig(t *testing.T) {
	if tc := (Backend{}).TLSConfig(); tc != nil {
		t.Errorf("secure default TLSConfig() = %+v, want nil", tc)
	}
	insecure := Backend{InsecureSkipVerify: true}.TLSConfig()
	if insecure == nil {
		t.Fatal("insecure TLSConfig() = nil, want non-nil")
	}
	if !insecure.InsecureSkipVerify {
		t.Error("insecure TLSConfig().InsecureSkipVerify = false, want true")
	}
}
