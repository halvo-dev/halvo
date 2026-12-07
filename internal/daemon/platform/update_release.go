//go:build !halvo_e2e

package platform

import (
	"errors"
	"os"
	"time"

	"github.com/halvo/halvo/internal/daemon/selfupdate"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// releaseFetcher is the release client of release builds: safehttp's
// public client (D15, D38(11)); the test-origin override does not exist
// here and its variable is refused.
func releaseFetcher(base string) (*selfupdate.Fetcher, error) {
	if os.Getenv(TestOriginsEnv) != "" {
		return nil, errors.New(TestOriginsEnv + " exists only in test builds")
	}
	if err := selfupdate.ValidReleaseURL(base, false); err != nil {
		return nil, err
	}
	c, err := safehttp.NewRelease(safehttp.PublicConfig{})
	if err != nil {
		return nil, err
	}
	return &selfupdate.Fetcher{Base: base, Unary: c.Unary(), Stream: c.Stream()}, nil
}

// checkTimeout is the D16 window of release builds.
func checkTimeout() time.Duration { return selfupdate.CheckTimeout }

// prestageSchedule is the pre-stage schedule of release builds: the
// selfupdate defaults (TASK-0291).
func prestageSchedule() (delay, interval time.Duration) { return 0, 0 }
