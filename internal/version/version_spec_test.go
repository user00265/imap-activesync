// In-package so the ldflag-injected vars (Version/Revision/BuildTime) can be
// set from the test, proving String() actually interpolates them rather than
// hardcoding a banner.
package version

import (
	"strings"
	"testing"
)

func TestString_DefaultsNonEmptyAndFormatted(t *testing.T) {
	// Snapshot whatever the build left and restore after.
	defer func(v, r, b string) { Version, Revision, BuildTime = v, r, b }(Version, Revision, BuildTime)
	Version, Revision, BuildTime = "dev", "none", "unknown"

	got := String()
	if got == "" {
		t.Fatal("String() returned empty")
	}
	if !strings.HasPrefix(got, "imap-activesync ") {
		t.Fatalf("String() missing product prefix: %q", got)
	}
	for _, want := range []string{"dev", "rev none", "built unknown"} {
		if !strings.Contains(got, want) {
			t.Fatalf("String() = %q, missing %q", got, want)
		}
	}
}

// String() must interpolate the (ldflag-set) vars, not hardcode the banner.
func TestString_ReflectsInjectedVars(t *testing.T) {
	defer func(v, r, b string) { Version, Revision, BuildTime = v, r, b }(Version, Revision, BuildTime)
	Version, Revision, BuildTime = "v1.2.3", "abc1234", "2026-06-25T00:00:00Z"

	got := String()
	for _, want := range []string{"v1.2.3", "abc1234", "2026-06-25T00:00:00Z"} {
		if !strings.Contains(got, want) {
			t.Fatalf("String() = %q, missing injected %q", got, want)
		}
	}
	// Single line.
	if strings.Contains(got, "\n") {
		t.Fatalf("String() is not one line: %q", got)
	}
}
