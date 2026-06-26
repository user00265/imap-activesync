package config

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	yaml "go.yaml.in/yaml/v3"
)

// ---------------------------------------------------------------------------
// SHIT DATA — hostile / invalid configs must be REJECTED with a clear error.
// Each case targets one specific rule found in Load → validate / the YAML
// decoder; the assertion pins the rejection to that rule.
// ---------------------------------------------------------------------------

// requireLoadError runs Load and demands an error whose message contains want.
func requireLoadError(t *testing.T, content, want string) {
	t.Helper()
	_, err := Load(writeConfig(t, content))
	if err == nil {
		t.Fatalf("Load accepted invalid config; want error containing %q", want)
	}
	if want != "" && !strings.Contains(err.Error(), want) {
		t.Fatalf("Load error = %q, want it to contain %q", err.Error(), want)
	}
}

// Rule (decoder): malformed YAML syntax → parse error.
func TestLoad_MalformedYAML_Rejected(t *testing.T) {
	requireLoadError(t, "backend: : :\n  - [unbalanced\n", "config: parse")
}

// Rule (KnownFields(false)): an unknown top-level field is ignored, not rejected,
// so the daemon still starts. Known fields alongside it must still load.
func TestLoad_UnknownField_Ignored(t *testing.T) {
	cfg := "listen: \"0.0.0.0:7000\"\nbogus_field: 1\naccount:\n  username: x\n"
	c, err := Load(writeConfig(t, cfg))
	if err != nil {
		t.Fatalf("Load with unknown fields: %v, want success (unknown keys ignored)", err)
	}
	if c.Listen != "0.0.0.0:7000" {
		t.Errorf("Listen = %q, want the known field to still load", c.Listen)
	}
}

// Rule (decoder): a duplicate mapping key is rejected rather than
// last-wins-silently. go.yaml.in/yaml/v3 errors on duplicate keys.
func TestLoad_DuplicateKey_Rejected(t *testing.T) {
	const cfg = `
backend:
  imap_address: "imap.a.example:993"
  imap_address: "imap.b.example:993"
`
	requireLoadError(t, cfg, "config: parse")
}

// Rule (validate): a configured backend MUST name an imap_address.
func TestLoad_BackendMissingIMAPAddress_Rejected(t *testing.T) {
	const cfg = `
backend:
  smtp_address: "smtp.example.com:465"
`
	requireLoadError(t, cfg, "imap_address is required")
}

// Rule (validate): the backend sets carddav_url while the contacts module is OFF.
func TestLoad_CardDAVWithoutContactsModule_Rejected(t *testing.T) {
	const cfg = `
modules:
  contacts: false
backend:
  imap_address: "imap.example.com:993"
  carddav_url: "https://dav.example.com/"
`
	requireLoadError(t, cfg, "sets carddav_url but the contacts module is off")
}

// Rule (validate): the backend sets caldav_url while BOTH calendar and reminders
// are OFF. (Either module on would justify it — see the comment on the check.)
func TestLoad_CalDAVWithoutCalendarOrReminders_Rejected(t *testing.T) {
	const cfg = `
modules:
  calendar: false
  reminders: false
backend:
  imap_address: "imap.example.com:993"
  caldav_url: "https://dav.example.com/"
`
	requireLoadError(t, cfg, "the calendar and reminders modules are both off")
}

// Rule (validate): contacts module ON but the backend has no carddav_url.
func TestLoad_ContactsModuleOnNoCardDAV_Rejected(t *testing.T) {
	const cfg = `
modules:
  contacts: true
backend:
  imap_address: "imap.example.com:993"
`
	requireLoadError(t, cfg, "contacts module is on but the backend has no carddav_url")
}

// Rule (validate): calendar module ON but the backend has no caldav_url.
func TestLoad_CalendarModuleOnNoCalDAV_Rejected(t *testing.T) {
	const cfg = `
modules:
  calendar: true
backend:
  imap_address: "imap.example.com:993"
`
	requireLoadError(t, cfg, "calendar module is on but the backend has no caldav_url")
}

// Rule (validate): reminders module ON but the backend has no caldav_url.
func TestLoad_RemindersModuleOnNoCalDAV_Rejected(t *testing.T) {
	const cfg = `
modules:
  reminders: true
backend:
  imap_address: "imap.example.com:993"
`
	requireLoadError(t, cfg, "reminders module is on but the backend has no caldav_url")
}

// Rule (Duration.UnmarshalYAML): a non-duration string is rejected. "abc" has no
// unit, "5x" has a bad unit, "" is empty — all must fail to parse.
func TestLoad_InvalidDurationStrings_Rejected(t *testing.T) {
	bad := []string{"abc", "5x", "", "10", "1.2.3s"}
	for _, v := range bad {
		t.Run(v, func(t *testing.T) {
			cfg := "gc:\n  interval: \"" + v + "\"\n"
			requireLoadError(t, cfg, "config: parse")
		})
	}
}

// A duration given as a YAML number (not a string) cannot be decoded into a
// string by UnmarshalYAML and must be rejected, not silently zeroed.
func TestLoad_DurationAsBareNumber_Rejected(t *testing.T) {
	requireLoadError(t, "gc:\n  interval: 5\n", "config: parse")
}

// ---------------------------------------------------------------------------
// Duration unit tests (UnmarshalYAML / Std), independent of Load.
// ---------------------------------------------------------------------------

func TestDuration_UnmarshalAndStd(t *testing.T) {
	tests := []struct {
		in   string
		want time.Duration
	}{
		{"5s", 5 * time.Second},
		{"2m", 2 * time.Minute},
		{"1h", time.Hour},
		{"720h", 720 * time.Hour},
		{"90m", 90 * time.Minute},
		{"-5s", -5 * time.Second}, // time.ParseDuration accepts negatives
	}
	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			var d Duration
			if err := yaml.Unmarshal([]byte(tc.in), &d); err != nil {
				t.Fatalf("Unmarshal(%q): %v", tc.in, err)
			}
			if d.Std() != tc.want {
				t.Errorf("Std() = %v, want %v", d.Std(), tc.want)
			}
		})
	}
}

func TestDuration_InvalidRejected(t *testing.T) {
	for _, in := range []string{"abc", "5x", "", "12"} {
		t.Run(in, func(t *testing.T) {
			var d Duration
			if err := yaml.Unmarshal([]byte("\""+in+"\""), &d); err == nil {
				t.Errorf("Unmarshal(%q) = nil error, want invalid-duration error", in)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Missing-file / empty-file behavior. NOTE: per Load's contract these are NOT
// errors (lower layers stand in), so we assert the documented behavior rather
// than a rejection. See the accompanying FINDING in the report.
// ---------------------------------------------------------------------------

// A nonexistent config path is not an error: defaults are returned.
func TestLoad_NonexistentPath_UsesDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "does-not-exist.yaml")
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load(nonexistent) = error %v, want nil (defaults stand in)", err)
	}
	if c.Listen != defaultListen {
		t.Errorf("Listen = %q, want default %q", c.Listen, defaultListen)
	}
	if c.Backend != (Backend{}) {
		t.Errorf("Backend = %+v, want zero", c.Backend)
	}
}

// A present-but-empty or comment-only file (yaml.Decode → io.EOF) loads DEFAULTS,
// the same as an ABSENT file — an operator who comments out every setting still
// gets a working default config rather than a hard startup error (FIXED).
func TestLoad_EmptyFile_UsesDefaults(t *testing.T) {
	for _, body := range []string{"", "\n", "   \n", "# just a comment\n"} {
		c, err := Load(writeConfig(t, body))
		if err != nil {
			t.Errorf("Load(%q) = error %v, want nil (empty/comment-only → defaults)", body, err)
			continue
		}
		if c.Listen != defaultListen || c.ServerVersion != defaultServerVersion {
			t.Errorf("Load(%q): defaults not applied: %+v", body, c)
		}
	}
}

// An explicitly-null document ("null" or "{}") is the documented way to get an
// empty-but-valid config: defaults apply, zero domains allowed.
func TestLoad_NullDocument_UsesDefaults(t *testing.T) {
	for _, body := range []string{"null\n", "{}\n"} {
		c, err := Load(writeConfig(t, body))
		if err != nil {
			t.Fatalf("Load(%q) = error %v, want nil", body, err)
		}
		if c.Listen != defaultListen || c.ServerVersion != defaultServerVersion {
			t.Errorf("Load(%q): defaults not applied: %+v", body, c)
		}
	}
}
