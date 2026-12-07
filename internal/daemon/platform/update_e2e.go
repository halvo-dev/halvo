//go:build halvo_e2e

package platform

import (
	"os"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/daemon/selfupdate"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// releaseFetcher in halvo_e2e builds reaches exactly the listed test
// origins when HALVO_UPDATE_TEST_ORIGINS is set (the local release server of
// the halvo_systemd test, SPEC-0012 D38(13)); release builds never contain
// this file.
func releaseFetcher(base string) (*selfupdate.Fetcher, error) {
	origins := os.Getenv(TestOriginsEnv)
	if origins == "" {
		if err := selfupdate.ValidReleaseURL(base, false); err != nil {
			return nil, err
		}
		c, err := safehttp.NewRelease(safehttp.PublicConfig{})
		if err != nil {
			return nil, err
		}
		return &selfupdate.Fetcher{Base: base, Unary: c.Unary(), Stream: c.Stream()}, nil
	}
	if err := selfupdate.ValidReleaseURL(base, true); err != nil {
		return nil, err
	}
	list := strings.Split(origins, ",")
	c, err := safehttp.NewTestOriginClient(list, safehttp.PolicyClientOptions{})
	if err != nil {
		return nil, err
	}
	// Artifacts exceed the test-origin client's 1 MiB and 60 s; the stream
	// client admits the same origins without those bounds or redirects, and
	// the Fetcher bounds size and time itself (D15).
	stream, err := safehttp.NewTestOriginStreamClient(list, nil)
	if err != nil {
		return nil, err
	}
	return &selfupdate.Fetcher{Base: base, Unary: c, Stream: stream}, nil
}

// checkTimeout in halvo_e2e builds may be shortened through
// HALVO_UPDATE_CHECK_TIMEOUT so the rollback test does not wait 5 minutes;
// the updater clamps it to [5 s, 5 min].
func checkTimeout() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("HALVO_UPDATE_CHECK_TIMEOUT")); err == nil && d > 0 {
		return d
	}
	return selfupdate.CheckTimeout
}

// prestageSchedule in halvo_e2e builds may be shortened through
// HALVO_UPDATE_PRESTAGE_INTERVAL (the fresh-VM run pre-stages a release it
// publishes minutes before the update, TASK-0291); the first pre-stage then
// runs after at most that interval.
func prestageSchedule() (delay, interval time.Duration) {
	d, err := time.ParseDuration(os.Getenv("HALVO_UPDATE_PRESTAGE_INTERVAL"))
	if err != nil || d <= 0 {
		return 0, 0
	}
	return min(selfupdate.PrestageDelay, d), d
}
