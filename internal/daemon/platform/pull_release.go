//go:build !halvo_e2e

package platform

import (
	"context"

	"github.com/halvo/halvo/internal/daemon/fileops"
)

// pullClient is the release pull client (SPEC-0014 D39, D76, D78). Release
// builds contain no test-origin path. The function reports whether a pull may
// use http:// now.
func pullClient(release *publicPulls) (fileops.Doer, func(context.Context) bool, error) {
	return release, release.PlainHTTP, nil
}
