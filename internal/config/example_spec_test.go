package config

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

const exampleConfigPath = "../../imap-activesync.example.yaml"

// TestExampleConfigLoads verifies the shipped example config parses cleanly and
// its sample values bind where expected (a typo'd key would silently not bind
// now that unknown keys are ignored).
func TestExampleConfigLoads(t *testing.T) {
	c, err := Load(exampleConfigPath)
	if err != nil {
		t.Fatalf("example config failed to load: %v", err)
	}
	if c.Backend.IMAPAddress == "" {
		t.Error("example config does not define the backend's imap_address")
	}
	if c.HTTP.IdleTimeout.Std() <= 0 || c.Ping.MaxFolders <= 0 {
		t.Error("example config http/ping blocks did not bind")
	}
}

// TestExampleConfigDocumentsEveryOption is the anti-drift guard: every YAML key
// the config struct accepts MUST appear (as a key, possibly commented) in the
// shipped example. This fails the moment a new config option is added without
// documenting it — the exact drift that left imap_starttls/http/provisioning
// undocumented.
func TestExampleConfigDocumentsEveryOption(t *testing.T) {
	raw, err := os.ReadFile(exampleConfigPath)
	if err != nil {
		t.Fatalf("read example: %v", err)
	}
	content := string(raw)

	for _, key := range yamlKeys(reflect.TypeOf(Config{})) {
		// The key must appear as a YAML key — active (`key:`) or commented
		// (`# key:`) — not merely in prose.
		re := regexp.MustCompile(`(?m)^\s*#?\s*` + regexp.QuoteMeta(key) + `:`)
		if !re.MatchString(content) {
			t.Errorf("config option %q is not documented in %s (add it, even commented)", key, exampleConfigPath)
		}
	}
}

// yamlKeys recursively collects every yaml tag name reachable from t (into nested
// structs and struct map/slice element types).
func yamlKeys(t reflect.Type) []string {
	seen := map[string]bool{}
	var out []string
	var walk func(reflect.Type)
	walk = func(rt reflect.Type) {
		for rt.Kind() == reflect.Pointer {
			rt = rt.Elem()
		}
		if rt.Kind() != reflect.Struct {
			return
		}
		for i := range rt.NumField() {
			f := rt.Field(i)
			tag := f.Tag.Get("yaml")
			if tag != "" && tag != "-" {
				name, _, _ := strings.Cut(tag, ",")
				if name != "" && !seen[name] {
					seen[name] = true
					out = append(out, name)
				}
			}
			// Recurse into nested structs and the element types of maps/slices.
			ft := f.Type
			switch ft.Kind() {
			case reflect.Map, reflect.Slice, reflect.Pointer:
				walk(ft.Elem())
			default:
				walk(ft)
			}
		}
	}
	walk(t)
	return out
}
