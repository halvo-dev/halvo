//go:build halvo_e2e

package platform

import (
	"context"
	"os"
	"strings"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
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
func pullClient(own func() []uint16, settings func(context.Context) (*daemonv1.NodeSettings, error)) (fileops.Doer, bool, error) {
	origins := os.Getenv(PullTestOriginsEnv)
	if origins == "" {
		return &publicPulls{own: own, settings: settings}, false, nil
	}
	c, err := safehttp.NewTestOriginClient(strings.Split(origins, ","), safehttp.PolicyClientOptions{MaxRedirects: 5})
	if err != nil {
		return nil, false, err
	}
	return c, true, nil
}
