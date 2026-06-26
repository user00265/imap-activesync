// Package config loads the daemon's YAML configuration: the HTTP listener, the
// bbolt data path, logging, GC tuning, and the domain → IMAP backend map that
// drives account auto-provisioning. Passwords are never configured here — they
// arrive from devices at runtime and live only in the sealed in-memory vault.
package config

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	yaml "go.yaml.in/yaml/v3"
)

// Config is the full daemon configuration.
type Config struct {
	// Listen is the HTTP listen address (the daemon sits behind a reverse
	// proxy, so plain HTTP here in the first pass).
	Listen string `yaml:"listen"`
	// DataDir holds the bbolt database.
	DataDir string `yaml:"data_dir"`
	// LogLevel / LogFormat configure the logger.
	LogLevel  string `yaml:"log_level"`
	LogFormat string `yaml:"log_format"`
	// ServerVersion is reported in the MS-Server-ActiveSync header.
	ServerVersion string `yaml:"server_version"`
	// Backend is THE mail backend: one IMAP/SMTP/DAV server for every user. The
	// daemon is single-backend by design (like Z-Push) — there is no per-tenant or
	// per-domain routing. A device authenticates with whatever username its owner
	// typed ("jdoe", "jdoe@example.com", or "EXAMPLE\jdoe"); that string is passed
	// to the backend verbatim as the login. Settable here or via the
	// IMAP_ACTIVESYNC_* backend env vars.
	Backend Backend `yaml:"backend"`
	// GC tunes stale device/account reaping.
	GC GC `yaml:"gc"`
	// Ping tunes the long-poll heartbeat bounds.
	Ping Ping `yaml:"ping"`
	// HTTP tunes the server's connection timeouts.
	HTTP HTTP `yaml:"http"`
	// Modules toggles optional data classes. Mail is always on. A module that
	// is on requires its backend to be configured (per domain); a module that
	// is off is simply not advertised to devices.
	Modules Modules `yaml:"modules"`
	// Provisioning controls the [MS-ASPROV] policy-key lifecycle.
	Provisioning Provisioning `yaml:"provisioning"`
}

// Provisioning controls policy-key enforcement. This daemon is an IMAP bridge
// that cannot enforce device restrictions, so by default it issues a permissive
// policy without gating commands on it. Setting Enforce makes the daemon require
// a valid policy key on every non-Provision command ([MS-ASCMD] Status 142/144),
// forcing devices through the provisioning handshake before they can sync.
type Provisioning struct {
	Enforce bool `yaml:"enforce"`
}

// Modules enables/disables the non-Mail data classes.
type Modules struct {
	Notes     bool `yaml:"notes"`     // IMAP-backed (a Notes folder)
	Contacts  bool `yaml:"contacts"`  // CardDAV-backed (requires carddav_url)
	Calendar  bool `yaml:"calendar"`  // CalDAV-backed VEVENT (requires caldav_url)
	Reminders bool `yaml:"reminders"` // CalDAV-backed VTODO (requires caldav_url)
}

// HTTP tunes the front HTTP server. WriteTimeout is intentionally NOT exposed:
// it must stay unset so the Ping long-poll can hold a response open. IdleTimeout
// governs how long an idle keep-alive connection is kept between requests —
// long enough that a device's persistent connection survives the brief gap
// between back-to-back commands, short enough to reap abandoned ones.
type HTTP struct {
	IdleTimeout       Duration `yaml:"idle_timeout"`
	ReadHeaderTimeout Duration `yaml:"read_header_timeout"`
}

// Ping tunes the EAS Ping long-poll. Heartbeats are in seconds on the wire; keep
// MaxHeartbeat safely under any reverse-proxy read timeout.
type Ping struct {
	MinHeartbeat     Duration `yaml:"min_heartbeat"`
	MaxHeartbeat     Duration `yaml:"max_heartbeat"`
	DefaultHeartbeat Duration `yaml:"default_heartbeat"`
	MaxFolders       int      `yaml:"max_folders"`
}

// Backend is one domain's mail backend.
type Backend struct {
	// IMAPAddress is the backend "host:port".
	IMAPAddress string `yaml:"imap_address"`
	// IMAPStartTLS uses STARTTLS on a plain connection (port 143) instead of
	// implicit TLS (port 993, the default).
	IMAPStartTLS bool `yaml:"imap_starttls"`
	// SMTPAddress is the submission endpoint for outbound mail (SendMail). May
	// be empty until outbound is configured.
	SMTPAddress string `yaml:"smtp_address"`
	// SMTPStartTLS uses STARTTLS on a plain connection (port 587) instead of
	// implicit TLS (port 465, the default).
	SMTPStartTLS bool `yaml:"smtp_starttls"`
	// CardDAVURL is the CardDAV base endpoint for this domain (Contacts). Empty
	// = no contacts for this domain.
	CardDAVURL string `yaml:"carddav_url"`
	// CalDAVURL is the CalDAV base endpoint for this domain (Calendar). Empty =
	// no calendar for this domain.
	CalDAVURL string `yaml:"caldav_url"`
	// InsecureSkipVerify disables TLS verification (test/self-signed only).
	InsecureSkipVerify bool `yaml:"insecure_skip_verify"`
	// IMAPAllowMissingExtensions lets the daemon connect to a backend that does
	// not advertise CONDSTORE + QRESYNC (RFC 7162), falling back to the slower
	// legacy diff-based sync. When false (the default) such a backend is refused
	// so the device fails cleanly instead of syncing incorrectly.
	IMAPAllowMissingExtensions bool `yaml:"imap_allow_missing_extensions"`
}

// GC tunes stale-account reaping.
type GC struct {
	StaleAfter Duration `yaml:"stale_after"`
	Interval   Duration `yaml:"interval"`
}

// Defaults.
const (
	defaultListen        = "127.0.0.1:9000"
	defaultDataDir       = "./imap-activesync.db"
	defaultLogLevel      = "info"
	defaultLogFormat     = "text"
	defaultServerVersion = "16.1"
	defaultStaleAfter    = 30 * 24 * time.Hour
	defaultGCInterval    = 6 * time.Hour
	defaultPingMin       = 60 * time.Second
	defaultPingMax       = 59 * time.Minute // under typical proxy/IDLE limits
	defaultPingHeartbeat = 10 * time.Minute
	defaultPingMaxFold   = 200
	defaultHTTPIdle      = 3 * time.Minute
	defaultHTTPReadHdr   = 30 * time.Second
)

// envPrefix namespaces the daemon's environment variables.
const envPrefix = "IMAP_ACTIVESYNC_"

// dotEnvPath is the optional dotenv file overlaid between process env and the
// config file.
const dotEnvPath = ".env"

// Load builds the configuration by layering sources, in increasing order of
// precedence: defaults < process environment < .env file < config file. A
// missing config file (or .env) is not an error — the lower layers stand in.
// The scalar top-level settings, the module toggles, AND the global backend
// (IMAP_ACTIVESYNC_IMAP_ADDRESS, _SMTP_ADDRESS, _CARDDAV_URL, …) are overridable
// via env (IMAP_ACTIVESYNC_*), so a container can be configured entirely from the
// environment with no domains defined at all. The Domains map remains file-only.
func Load(path string) (*Config, error) {
	c := &Config{}

	// Lowest overlays first so later ones win.
	overlayEnv(c, os.LookupEnv)
	if env, err := readDotEnv(dotEnvPath); err == nil {
		overlayEnv(c, mapLookup(env))
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("config: read %s: %w", dotEnvPath, err)
	}

	// Config file (highest precedence). An absent file — or one that is empty or
	// contains only comments (yaml.Decode → io.EOF) — leaves the env/defaults
	// layers in place rather than erroring, so an operator who comments out every
	// setting still gets a working default config.
	if raw, err := os.ReadFile(path); err == nil { // #nosec G304 -- operator-supplied config path
		dec := yaml.NewDecoder(strings.NewReader(string(raw)))
		// Ignore unknown keys (KnownFields(false), the decoder default): an operator
		// may keep ad-hoc/forward-compatible/commented-out-elsewhere keys in the file
		// without the daemon refusing to start. Known keys are still type-checked and
		// validated below.
		dec.KnownFields(false)
		if err := dec.Decode(c); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("config: parse %s: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("config: read %s: %w", path, err)
	}

	c.applyDefaults()
	if err := c.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// overlayEnv applies the scalar top-level settings from an env-style lookup,
// overwriting only the keys that are present.
func overlayEnv(c *Config, get func(string) (string, bool)) {
	if v, ok := get(envPrefix + "LISTEN"); ok {
		c.Listen = v
	}
	if v, ok := get(envPrefix + "DATA_DIR"); ok {
		c.DataDir = v
	}
	if v, ok := get(envPrefix + "LOG_LEVEL"); ok {
		c.LogLevel = v
	}
	if v, ok := get(envPrefix + "LOG_FORMAT"); ok {
		c.LogFormat = v
	}
	if v, ok := get(envPrefix + "SERVER_VERSION"); ok {
		c.ServerVersion = v
	}
	// Module toggles. These sit in the env layer (the config file's `modules:`
	// block still overrides), so a container can enable a data class without a
	// file. A module turned on still requires its backend (validated below).
	if v, ok := get(envPrefix + "MODULE_NOTES"); ok {
		c.Modules.Notes = envBool(v)
	}
	if v, ok := get(envPrefix + "MODULE_CONTACTS"); ok {
		c.Modules.Contacts = envBool(v)
	}
	if v, ok := get(envPrefix + "MODULE_CALENDAR"); ok {
		c.Modules.Calendar = envBool(v)
	}
	if v, ok := get(envPrefix + "MODULE_REMINDERS"); ok {
		c.Modules.Reminders = envBool(v)
	}
	// The single backend. These populate it so the daemon can be configured
	// entirely from env (a container). They sit in the env layer, so a `backend:`
	// block in the config file overrides per field. imap_address is not defaulted
	// here — an omitted one with any other backend field set is caught by
	// validate(). Booleans take strconv.ParseBool forms.
	if v, ok := get(envPrefix + "IMAP_ADDRESS"); ok {
		c.Backend.IMAPAddress = strings.TrimSpace(v)
	}
	if v, ok := get(envPrefix + "IMAP_STARTTLS"); ok {
		c.Backend.IMAPStartTLS = envBool(v)
	}
	if v, ok := get(envPrefix + "SMTP_ADDRESS"); ok {
		c.Backend.SMTPAddress = strings.TrimSpace(v)
	}
	if v, ok := get(envPrefix + "SMTP_STARTTLS"); ok {
		c.Backend.SMTPStartTLS = envBool(v)
	}
	if v, ok := get(envPrefix + "CARDDAV_URL"); ok {
		c.Backend.CardDAVURL = strings.TrimSpace(v)
	}
	if v, ok := get(envPrefix + "CALDAV_URL"); ok {
		c.Backend.CalDAVURL = strings.TrimSpace(v)
	}
	if v, ok := get(envPrefix + "INSECURE_SKIP_VERIFY"); ok {
		c.Backend.InsecureSkipVerify = envBool(v)
	}
	if v, ok := get(envPrefix + "IMAP_ALLOW_MISSING_EXTENSIONS"); ok {
		c.Backend.IMAPAllowMissingExtensions = envBool(v)
	}
}

// envBool parses an env-supplied boolean (strconv.ParseBool forms). An unset or
// unparseable value is false — callers only invoke it when the key is present.
func envBool(s string) bool {
	b, _ := strconv.ParseBool(strings.TrimSpace(s))
	return b
}

// readDotEnv parses a simple KEY=VALUE dotenv file (ignoring blanks and #
// comments, trimming surrounding quotes).
func readDotEnv(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- fixed relative path
	if err != nil {
		return nil, err
	}
	m := make(map[string]string)
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		m[k] = v
	}
	return m, nil
}

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func (c *Config) applyDefaults() {
	if c.Listen == "" {
		c.Listen = defaultListen
	}
	if c.DataDir == "" {
		c.DataDir = defaultDataDir
	}
	if c.LogLevel == "" {
		c.LogLevel = defaultLogLevel
	}
	if c.LogFormat == "" {
		c.LogFormat = defaultLogFormat
	}
	if c.ServerVersion == "" {
		c.ServerVersion = defaultServerVersion
	}
	if c.GC.StaleAfter <= 0 {
		c.GC.StaleAfter = Duration(defaultStaleAfter)
	}
	if c.GC.Interval <= 0 {
		c.GC.Interval = Duration(defaultGCInterval)
	}
	if c.Ping.MinHeartbeat <= 0 {
		c.Ping.MinHeartbeat = Duration(defaultPingMin)
	}
	if c.Ping.MaxHeartbeat <= 0 {
		c.Ping.MaxHeartbeat = Duration(defaultPingMax)
	}
	if c.Ping.DefaultHeartbeat <= 0 {
		c.Ping.DefaultHeartbeat = Duration(defaultPingHeartbeat)
	}
	if c.Ping.MaxFolders <= 0 {
		c.Ping.MaxFolders = defaultPingMaxFold
	}
	if c.HTTP.IdleTimeout <= 0 {
		c.HTTP.IdleTimeout = Duration(defaultHTTPIdle)
	}
	if c.HTTP.ReadHeaderTimeout <= 0 {
		c.HTTP.ReadHeaderTimeout = Duration(defaultHTTPReadHdr)
	}
}

func (c *Config) validate() error {
	// The backend is optional (the daemon starts and rejects requests until one is
	// configured). If configured, it must name an IMAP address, and its DAV URLs
	// must agree with the module toggles. A backend is "configured" once any field
	// is set, so setting only smtp_address (no imap_address) is a clear error
	// rather than a silently-ignored block.
	if c.Backend != (Backend{}) {
		if c.Backend.IMAPAddress == "" {
			return errors.New("config: backend.imap_address is required when a backend is configured")
		}
		if err := c.validateBackendDAV(c.Backend); err != nil {
			return err
		}
	}
	if c.Modules.Contacts && c.Backend.CardDAVURL == "" {
		return errors.New("config: contacts module is on but the backend has no carddav_url")
	}
	if c.Modules.Calendar && c.Backend.CalDAVURL == "" {
		return errors.New("config: calendar module is on but the backend has no caldav_url")
	}
	if c.Modules.Reminders && c.Backend.CalDAVURL == "" {
		return errors.New("config: reminders module is on but the backend has no caldav_url")
	}
	return nil
}

// validateBackendDAV checks the backend's DAV URLs against the module toggles.
func (c *Config) validateBackendDAV(b Backend) error {
	if b.CardDAVURL != "" && !c.Modules.Contacts {
		return errors.New("config: backend sets carddav_url but the contacts module is off")
	}
	// caldav_url backs both Calendar (VEVENT) and Reminders (VTODO) — the task list
	// lives on the same CalDAV server, so either module justifies it.
	if b.CalDAVURL != "" && !c.Modules.Calendar && !c.Modules.Reminders {
		return errors.New("config: backend sets caldav_url but the calendar and reminders modules are both off")
	}
	return nil
}

// HasContacts reports whether this backend has a CardDAV endpoint.
func (b Backend) HasContacts() bool { return b.CardDAVURL != "" }

// HasCalendar reports whether this backend has a CalDAV endpoint.
func (b Backend) HasCalendar() bool { return b.CalDAVURL != "" }

// TLSConfig builds the TLS configuration for dialing this backend. It returns
// nil for secure defaults (verify chain + host), or an insecure config when
// explicitly opted in. The insecure config still pins a TLS 1.2 floor (RFC 7525
// §3.1.1) — a non-nil config is passed verbatim to the IMAP/SMTP/DAV clients and
// would otherwise OVERRIDE their library default floor, silently permitting a
// downgrade to TLS 1.0/1.1 on exactly the path most likely pointed at a sketchy
// host.
func (b Backend) TLSConfig() *tls.Config {
	if b.InsecureSkipVerify {
		return &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12} // #nosec G402 -- opt-in for self-signed backends
	}
	return nil
}

// Duration is a time.Duration that unmarshals from a YAML duration string
// (e.g. "30m", "720h").
type Duration time.Duration

// UnmarshalYAML parses a Go duration string.
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return err
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("config: invalid duration %q: %w", s, err)
	}
	*d = Duration(parsed)
	return nil
}

// Std returns the standard library duration.
func (d Duration) Std() time.Duration { return time.Duration(d) }
