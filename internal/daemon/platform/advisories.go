package platform

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/advisory"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/release"
)

// advisoryVerifier is the advisory list's verifier: the built-in release
// keys (SPEC-0012 D4, D54); tests replace it with generated keys.
var advisoryVerifier = func() (*release.Verifier, error) { return release.NewBuiltinVerifier() }

// componentVersions is what the advisory check reads from Docker.
type componentVersions interface {
	ComponentVersions(ctx context.Context) (engine, containerd, runc string, err error)
}

// runtimeVersions reads the node's runtime versions for the advisory check
// (SPEC-0012 D54): Docker's /version components and the kernel release. A
// failed Docker call leaves the Docker components unknown.
func runtimeVersions(ctx context.Context, rt componentVersions, kernel string) advisory.Versions {
	v := advisory.Versions{Kernel: kernel}
	if rt == nil {
		return v
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if engine, containerd, runc, err := rt.ComponentVersions(ctx); err == nil {
		v.Docker, v.Containerd, v.Runc = engine, containerd, runc
	}
	return v
}

// advisoriesURL is the list below the daemon's own release URL (never a
// URL from the panel, D15, D54).
func advisoriesURL(base string) string {
	return strings.TrimSuffix(base, "/") + "/" + release.AdvisoriesPath
}

// newAdvisoryChecker builds the S-14 check of halvod run: the built-in
// release keys, the fetch from --release-url, the node:runtime_vulnerable
// event and the WARN log lines. It only warns (ADR-0030).
func newAdvisoryChecker(c config.Config, rt componentVersions, kernel string, recorder *activity.Recorder, logger *slog.Logger) *advisory.Checker {
	v, verr := advisoryVerifier()
	ch := &advisory.Checker{StateDir: c.StateDir, Verifier: v, VerifierErr: verr, Logger: logger,
		Versions: func(ctx context.Context) advisory.Versions { return runtimeVersions(ctx, rt, kernel) },
		Record: func(ctx context.Context, ids []string) {
			ev, err := activity.RuntimeVulnerable(time.Now(), ids)
			recorder.Maintenance(ctx, ev, err)
		}}
	fetcher, err := releaseFetcher(c.ReleaseURL)
	if err != nil {
		logger.Warn("runtime advisory list not fetched: invalid release source; the cached copy is used", "error", err.Error())
		return ch
	}
	ch.Fetch = func(ctx context.Context) ([]byte, []byte, error) {
		return fetcher.Pair(ctx, advisoriesURL(fetcher.Base), release.MaxAdvisoriesBytes)
	}
	return ch
}

// advisoryDoctorCheck is the doctor's runtime_advisories check: the cached
// list only, no fetch, nothing written (SPEC-0012 D54).
func advisoryDoctorCheck(ctx context.Context, c config.Config, rt componentVersions, kernel string) advisory.Result {
	v, verr := advisoryVerifier()
	return advisory.Evaluate(c.StateDir, v, verr, runtimeVersions(ctx, rt, kernel))
}
