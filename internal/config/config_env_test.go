package config

import (
	"os"
	"path/filepath"
	"testing"
)

// These exercise the env-configurable single backend and module toggles, plus the
// precedence rule that a file `backend:` block overrides the env per field.

func TestOverlayEnv_AppliesModuleToggles(t *testing.T) {
	src := map[string]string{
		envPrefix + "MODULE_NOTES":     "true",
		envPrefix + "MODULE_CONTACTS":  "1",
		envPrefix + "MODULE_CALENDAR":  "false",
		envPrefix + "MODULE_REMINDERS": "0",
	}
	c := &Config{}
	overlayEnv(c, mapLookup(src))

	if !c.Modules.Notes || !c.Modules.Contacts {
		t.Errorf("Notes/Contacts = %v/%v, want true/true", c.Modules.Notes, c.Modules.Contacts)
	}
	if c.Modules.Calendar || c.Modules.Reminders {
		t.Errorf("Calendar/Reminders = %v/%v, want false/false", c.Modules.Calendar, c.Modules.Reminders)
	}
}

func TestOverlayEnv_BuildsBackend(t *testing.T) {
	src := map[string]string{
		envPrefix + "IMAP_ADDRESS":                  "imap.example.com:143",
		envPrefix + "IMAP_STARTTLS":                 "true",
		envPrefix + "SMTP_ADDRESS":                  "smtp.example.com:587",
		envPrefix + "SMTP_STARTTLS":                 "true",
		envPrefix + "CARDDAV_URL":                   "https://dav.example.com/carddav",
		envPrefix + "CALDAV_URL":                    "https://dav.example.com/caldav",
		envPrefix + "INSECURE_SKIP_VERIFY":          "true",
		envPrefix + "IMAP_ALLOW_MISSING_EXTENSIONS": "true",
	}
	c := &Config{}
	overlayEnv(c, mapLookup(src))

	b := c.Backend
	if b.IMAPAddress != "imap.example.com:143" {
		t.Errorf("IMAPAddress = %q", b.IMAPAddress)
	}
	if !b.IMAPStartTLS || !b.SMTPStartTLS || !b.InsecureSkipVerify || !b.IMAPAllowMissingExtensions {
		t.Errorf("a boolean flag did not bind: %+v", b)
	}
	if b.SMTPAddress != "smtp.example.com:587" {
		t.Errorf("SMTPAddress = %q", b.SMTPAddress)
	}
	if b.CardDAVURL != "https://dav.example.com/carddav" || b.CalDAVURL != "https://dav.example.com/caldav" {
		t.Errorf("DAV URLs did not bind: %+v", b)
	}
}

func TestEnvBool(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"true", true}, {"True", true}, {"1", true}, {"t", true},
		{"false", false}, {"0", false}, {"", false}, {"garbage", false}, {" true ", true},
	} {
		if got := envBool(tc.in); got != tc.want {
			t.Errorf("envBool(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// Load builds a working backend from env alone (the container case, no file).
func TestLoad_BackendFromEnv(t *testing.T) {
	t.Setenv(envPrefix+"IMAP_ADDRESS", "imap.env.example:993")
	t.Setenv(envPrefix+"SMTP_ADDRESS", "smtp.env.example:465")

	c, err := Load(filepath.Join(t.TempDir(), "absent.yaml")) // no file → env stands in
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Backend.IMAPAddress != "imap.env.example:993" || c.Backend.SMTPAddress != "smtp.env.example:465" {
		t.Fatalf("backend not built from env: %+v", c.Backend)
	}
}

// A file `backend:` block overrides the env backend per field (env < file).
func TestLoad_FileBackendOverridesEnv(t *testing.T) {
	t.Setenv(envPrefix+"IMAP_ADDRESS", "imap.env.example:993")
	t.Setenv(envPrefix+"SMTP_ADDRESS", "smtp.env.example:465")

	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	// File sets only imap_address; smtp_address must survive from env.
	if err := os.WriteFile(cfg, []byte("backend:\n  imap_address: \"imap.file.example:993\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(cfg)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Backend.IMAPAddress != "imap.file.example:993" {
		t.Errorf("imap_address = %q, want file value", c.Backend.IMAPAddress)
	}
	if c.Backend.SMTPAddress != "smtp.env.example:465" {
		t.Errorf("smtp_address = %q, want env value preserved", c.Backend.SMTPAddress)
	}
}

// A module enabled via env is satisfied by the backend's DAV URL from env.
func TestLoad_Backend_ModuleAndDAVFromEnv(t *testing.T) {
	t.Setenv(envPrefix+"IMAP_ADDRESS", "imap.env.example:993")
	t.Setenv(envPrefix+"MODULE_CALENDAR", "true")
	t.Setenv(envPrefix+"CALDAV_URL", "https://dav.env.example/caldav")

	c, err := Load(filepath.Join(t.TempDir(), "absent.yaml"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !c.Modules.Calendar {
		t.Error("calendar module not enabled from env")
	}
	if !c.Backend.HasCalendar() {
		t.Errorf("backend has no CalDAV URL: %+v", c.Backend)
	}
}

// Calendar-on via env with no CalDAV URL fails validation.
func TestLoad_EnvModuleWithoutBackend_Rejected(t *testing.T) {
	t.Setenv(envPrefix+"IMAP_ADDRESS", "imap.env.example:993")
	t.Setenv(envPrefix+"MODULE_CALENDAR", "true") // but no CALDAV_URL

	if _, err := Load(filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Fatal("Load succeeded; want a validation error (calendar on, no caldav_url)")
	}
}

// A backend with DAV fields but no imap_address (from env) is a misconfiguration.
func TestLoad_EnvBackendMissingIMAP_Rejected(t *testing.T) {
	t.Setenv(envPrefix+"SMTP_ADDRESS", "smtp.env.example:465") // backend set, but no imap_address

	if _, err := Load(filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Fatal("Load succeeded; want an error (backend configured without imap_address)")
	}
}
