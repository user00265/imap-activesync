// Package version holds build-stamped version information. The values are
// injected at build time via -ldflags -X (see .goreleaser.yaml); the defaults
// apply to `go run` / plain `go build` development builds.
package version

import "fmt"

var (
	// Version is the release version (goreleaser {{.Version}}).
	Version = "dev"
	// Revision is the short commit hash ({{.ShortCommit}}).
	Revision = "none"
	// BuildTime is the build timestamp ({{.Date}}).
	BuildTime = "unknown"
)

// String returns a one-line human-readable version banner.
func String() string {
	return fmt.Sprintf("imap-activesync %s (rev %s, built %s)", Version, Revision, BuildTime)
}
