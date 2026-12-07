package helper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/shared/release"
)

// Pre-staging (TASK-0291). When the panel's index check finds a newer
// release it writes stage.json {run_id, version, channel} next to
// request.json; halvo-update.path starts the helper, which then verifies
// index and manifest itself, caches the installed version's package (the
// rollback target) and downloads the new package into its root-only cache
// with the size and SHA-256 checked on that copy. Nothing is installed, the
// database and the maintenance marker are not touched, and only the version
// and channel of stage.json are trusted. An update to that version later
// re-verifies the cached copy against its freshly verified manifest before
// it moves the copy into staging (stage) and verifies it there again.
const (
	// PrestageReserve is the free space that must remain on the helper's
	// file system besides twice the package.
	PrestageReserve = 512 << 20
	// WatchWindow is the stability watch after the panel is ready again: the
	// service must stay active on the same main process without a restart and
	// keep answering its liveness probe for this long (TASK-0291).
	WatchWindow = 30 * time.Second
	// WatchFailures is how many liveness probes in a row may fail during
	// the watch before it fails (a single slow answer under load is not a
	// crash; a stopped or restarted service fails at once).
	WatchFailures = 3
	// healthPoll is the interval of the readiness probe after the restart.
	healthPoll = 500 * time.Millisecond
	// watchPoll is the interval of the stability watch.
	watchPoll = 2 * time.Second
	// RequestPoll is how often a pre-stage looks for an update request
	// (TASK-0301): halvo-update.path cannot start the helper again while it
	// runs, so the pre-stage hands over to the request itself.
	RequestPoll = 250 * time.Millisecond
)

// ErrPrestageDisk refuses a pre-stage that would leave too little free disk.
var ErrPrestageDisk = errors.New("helper: not enough free disk space to pre-stage the release")

// ReadStageRequest reads stage.json with the checks of ReadRequest.
func ReadStageRequest(dirPath string, halvoUID int) (updates.Request, error) {
	return readRequestFile(dirPath, updates.StageFile, halvoUID)
}

// logf writes one line of the helper's console log (journald timestamps
// it; the fresh-VM timeline reads these lines).
func (h *helper) logf(format string, args ...any) {
	_, _ = fmt.Fprintf(h.env.Out, "halvo update: "+format+"\n", args...)
}

// prestageRequested runs a pending stage request and reports whether
// there was one; failures are logged and never fail the helper (an update
// then downloads the package itself).
//
// While it runs, an update request is picked up within RequestPoll
// (TASK-0301; done reports a request that is no work): a request for
// another version or channel stops the pre-stage at once, and the update
// follows; a request for the same release is journaled right away (step
// preflight, the run shows its download) and the pre-stage's download
// continues as the update's download. Either way the update verifies
// everything again (preflight, cached copy, staged copy).
func (h *helper) prestageRequested(ctx context.Context, halvoUID int, done func(updates.Request) bool) bool {
	req, err := ReadStageRequest(h.env.RequestDir, halvoUID)
	if errors.Is(err, ErrNoRequest) {
		return false
	}
	if err != nil {
		h.logf("stage request refused: %v", h.redact.String(err.Error()))
		return false
	}
	start := h.env.Now()
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := make(chan struct{})
	watched := make(chan *updates.Request, 1)
	go func() { watched <- h.watchRequest(pctx, halvoUID, req, cancel, stop, done) }()
	staged, err := h.prestage(pctx, req.Version, req.Channel)
	close(stop)
	preempting := <-watched
	switch {
	case preempting != nil && err != nil:
		h.logf("pre-staging %s stopped: run %s requests %s", req.Version, preempting.RunID, preempting.Version)
	case err != nil:
		h.logf("pre-staging %s failed: %v", req.Version, h.redact.String(err.Error()))
	case staged:
		h.logf("pre-staged %s (verified) in %s", req.Version, h.env.Now().Sub(start).Round(time.Millisecond))
	}
	return true
}

// watchRequest looks for an update request every RequestPoll until stop.
// A request for stage's release is journaled as a running run in step
// preflight (the update continues with the pre-stage's download); one for
// another release cancels the pre-stage and is returned. Requests that are
// no work (done) or refused are left to Apply.
func (h *helper) watchRequest(ctx context.Context, halvoUID int, stage updates.Request, cancel context.CancelFunc, stop <-chan struct{}, done func(updates.Request) bool) *updates.Request {
	t := time.NewTicker(h.env.RequestPoll)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return nil
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		r, err := ReadRequest(h.env.RequestDir, halvoUID)
		if err != nil || done(r) {
			continue
		}
		if updates.Plain(r.Version) != updates.Plain(stage.Version) || r.Channel != stage.Channel {
			cancel()
			return &r
		}
		h.run = updates.StateRun{RunID: r.RunID, FromVersion: h.installed, ToVersion: r.Version, Channel: r.Channel,
			State: updates.StateRunning, StartedAt: h.env.Now().UTC()}
		h.logf("run %s joins the pre-stage of %s", r.RunID, stage.Version)
		if err := h.step("preflight"); err != nil {
			h.logf("run %s not journaled: %v", r.RunID, h.redact.String(err.Error()))
			h.run = updates.StateRun{}
		}
		return nil
	}
}

// prestage verifies and caches version; staged reports a new download.
func (h *helper) prestage(ctx context.Context, version, channel string) (staged bool, err error) {
	if err := updates.ValidVersion(version); err != nil || !updates.ValidChannel(channel) {
		return false, errors.New("invalid version or channel")
	}
	newer, err := newerVersion(version, h.installed)
	if err != nil {
		return false, err
	}
	if !newer {
		h.dropPrestaged("")
		return false, nil
	}
	if h.verifier, err = h.env.Verifier(h.env.Now); err != nil {
		return false, err
	}
	if h.unary, h.stream, err = h.env.Fetch(h.cfg); err != nil {
		return false, err
	}
	if err := h.verifyIndex(ctx, channel); err != nil {
		return false, err
	}
	mj, ms, err := h.fetchPair(ctx, updates.ManifestURL(h.cfg.BaseURL, version))
	if err != nil {
		return false, err
	}
	m, err := h.verifier.VerifyManifest(mj, ms, h.index, release.ManifestCheck{Version: version, Installed: h.installed})
	if err != nil {
		return false, err
	}
	if ok, err := m.AllowsUpgradeFrom(h.installed); err != nil || !ok {
		return false, fmt.Errorf("the release needs at least %s", m.MinUpgradeFrom)
	}
	art, ok := m.FindPackage(release.PackagePanel, h.env.Platform.OS, h.env.Platform.Arch, h.env.Platform.Distro)
	if !ok {
		return false, nil // an update reports update_unsupported_platform
	}
	v := updates.Plain(m.Version)
	if f, err := h.cacheVerify(v); err == nil {
		_ = f.Close()
		h.dropPrestaged(v)
		return false, nil
	}
	h.dropPrestaged("")
	if h.env.Statfs != nil {
		free, err := h.env.Statfs(h.env.HelperDir)
		need := 2*uint64(max(art.Size, 0)) + PrestageReserve
		if err != nil || free < need {
			return false, fmt.Errorf("%w: %d bytes free, %d needed", ErrPrestageDisk, free, need)
		}
	}
	if _, err := h.cachePrevious(ctx, h.installed); err != nil {
		return false, err
	}
	part := v + ".deb.part"
	if err := h.cache.remove(part); err != nil {
		return false, err
	}
	f, err := h.cache.create(part, 0o600)
	if err != nil {
		return false, err
	}
	err = h.download(ctx, updates.ArtifactURL(h.cfg.BaseURL, m.Version, art), art.Size, f)
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err == nil {
		err = release.VerifyArtifact(f, art)
	}
	_ = f.Close()
	if err == nil {
		err = h.cache.writeAtomic(v+".manifest.json", mj, 0o600)
	}
	if err == nil {
		err = h.cache.writeAtomic(v+".manifest.json.sigs", ms, 0o600)
	}
	if err == nil {
		err = renameBetween(h.cache, part, h.cache, v+".deb")
	}
	if err != nil {
		_ = h.cache.remove(part)
		return false, err
	}
	return true, nil
}

// newerVersion reports whether v is newer than installed.
func newerVersion(v, installed string) (bool, error) {
	a, err := release.ParseVersion(v)
	if err != nil {
		return false, err
	}
	b, err := release.ParseVersion(installed)
	if err != nil {
		return false, err
	}
	return a.Compare(b) > 0, nil
}

// dropPrestaged removes every cached package newer than the installed
// version except keep, and leftover partial downloads: at most one
// pre-staged release stays (bounded disk use).
func (h *helper) dropPrestaged(keep string) {
	names, err := h.cache.names()
	if err != nil {
		return
	}
	for _, n := range names {
		if strings.HasSuffix(n, ".part") {
			_ = h.cache.remove(n)
			continue
		}
		v, ok := strings.CutSuffix(n, ".deb")
		if !ok || v == keep {
			continue
		}
		if newer, err := newerVersion(v, h.installed); err == nil && newer {
			for _, name := range []string{v + ".deb", v + ".manifest.json", v + ".manifest.json.sigs"} {
				_ = h.cache.remove(name)
			}
		}
	}
}

// prestagedSize is the size of a cached package of version that matches
// art's size (0 without one): the preflight does not count it twice.
func (h *helper) prestagedSize(version string, art release.Artifact) int64 {
	f, st, err := h.cache.open(version + ".deb")
	if err != nil {
		return 0
	}
	_ = f.Close()
	if st.Size != art.Size {
		return 0
	}
	return st.Size
}

// takePrestaged moves the cached package of version into staging as name
// when it matches art of the freshly verified manifest (size and SHA-256,
// checked on the cached file first). The caller verifies the staged copy
// again (D29). A mismatch removes the cache entry.
func (h *helper) takePrestaged(version, name string, art release.Artifact) bool {
	f, st, err := h.cache.open(version + ".deb")
	if err != nil {
		return false
	}
	if st.Size == art.Size {
		err = release.VerifyArtifact(f, art)
	} else {
		err = release.ErrArtifactSize
	}
	_ = f.Close()
	if err == nil {
		err = renameBetween(h.cache, version+".deb", h.staging, name)
	}
	for _, n := range []string{version + ".manifest.json", version + ".manifest.json.sigs"} {
		_ = h.cache.remove(n)
	}
	if err != nil {
		_ = h.cache.remove(version + ".deb")
		return false
	}
	return true
}

// watch is the stability watch after the panel answered again (TASK-0291):
// for WatchWindow the service must stay active on the same main process
// with the same restart count, and its liveness probe may fail at most
// WatchFailures-1 times in a row. Any failure is a failed check step, which
// rolls back like a failed health check (D12).
func (h *helper) watch(ctx context.Context) error {
	window := h.env.WatchWindow
	if window <= 0 {
		window = WatchWindow
	}
	state, pid, restarts := h.unit(ctx)
	if state != "active" || pid == "" || pid == "0" {
		return fmt.Errorf("the panel service is %s after its health check", orUnknown(state))
	}
	client := h.healthClient()
	base := strings.TrimSuffix(h.cfg.HealthURL, "/")
	deadline := h.env.Now().Add(window)
	failures := 0
	for h.env.Now().Before(deadline) {
		if err := h.env.Sleep(ctx, watchPoll); err != nil {
			return err
		}
		s, p, r := h.unit(ctx)
		switch {
		case s != "active":
			return fmt.Errorf("the panel service stopped during the stability watch (%s)", orUnknown(s))
		case p != pid || r != restarts:
			return errors.New("the panel service restarted during the stability watch")
		}
		if err := probe(ctx, client, base+"/health/live", ""); err != nil {
			failures++
			if failures >= WatchFailures {
				return fmt.Errorf("the panel stopped answering during the stability watch: %w", err)
			}
			continue
		}
		failures = 0
	}
	return nil
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// unit reads ActiveState, MainPID and NRestarts of the panel service.
func (h *helper) unit(ctx context.Context) (state, pid, restarts string) {
	out, err := h.env.Runner.Run(ctx, Command{Path: "/usr/bin/systemctl", Args: []string{"show", "--property=ActiveState", "--property=MainPID", "--property=NRestarts", "--", h.cfg.Service}})
	if err != nil {
		return "", "", ""
	}
	for _, line := range strings.Split(out, "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch k {
		case "ActiveState":
			state = v
		case "MainPID":
			pid = v
		case "NRestarts":
			restarts = v
		}
	}
	return state, pid, restarts
}

// checkFailed is the failed watch's error.
func checkFailed(err error) error { return fail("check", apierrors.Internal, err) }
