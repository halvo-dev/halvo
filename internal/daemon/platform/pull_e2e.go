//go:build halvo_e2e

package platform

import (
	"context"
	"os"
	"strings"

	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// PullTestOriginsEnv lists the test origins (scheme://ip:port, comma
// separated) pulls reach in halvo_e2e builds (SPEC-0014 D39, D76); release
// builds never read it.
const PullTestOriginsEnv = "HALVO_PULL_TEST_ORIGINS"

// pullClient in halvo_e2e builds reaches exactly the listed test origins
// through safehttp.NewTestOriginClient (its 1 MiB and 60 s bounds apply)
// when HALVO_PULL_TEST_ORIGINS is set, plain http included; otherwise it
// is the release client.
func pullClient(release *publicPulls) (fileops.Doer, func(context.Context) bool, error) {
	origins := os.Getenv(PullTestOriginsEnv)
	if origins == "" {
		return release, release.PlainHTTP, nil
	}
	c, err := safehttp.NewTestOriginClient(strings.Split(origins, ","), safehttp.PolicyClientOptions{MaxRedirects: 5})
	if err != nil {
		return nil, nil, err
	}
	return c, func(context.Context) bool { return true }, nil
}
