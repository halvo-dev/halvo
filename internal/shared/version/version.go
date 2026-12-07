// Package version reports build information for Halvo binaries.
//
// Version, Commit and Date are set at build time via -ldflags, for example:
//
//	go build -ldflags "-X github.com/halvo/halvo/internal/shared/version.Version=v0.1.0"
package version

import "fmt"

var (
	// Version is the release version, or "dev" for local builds.
	Version = "dev"
	// Commit is the git commit the binary was built from.
	Commit = "unknown"
	// Date is the build date in RFC 3339 format.
	Date = "unknown"
)

// String returns a one-line description of the build for the given binary.
func String(binary string) string {
	return fmt.Sprintf("%s %s (commit %s, built %s)", binary, Version, Commit, Date)
}
