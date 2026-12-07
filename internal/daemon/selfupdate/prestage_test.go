package selfupdate

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
)

// artifactHits counts downloads of version's package from the release
// source.
func (r *releaseServer) artifactHits(version string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, p := range r.hits {
		if strings.HasPrefix(p, "/halvo/releases/"+version+"/") && !strings.Contains(p, "manifest.json") {
			n++
		}
	}
	return n
}

func cached(t *testing.T, h *host, name string) bool {
	t.Helper()
	_, err := h.dir.cache.Lstat(name)
	return err == nil
}

// TASK-0291 AC-02, AC-05: the daemon pre-stages the latest release
// (verified, nothing installed) together with the rollback package, and an
// update to it installs the pre-staged copy without downloading it again.
// AC: SPEC-0012 AC-05
func TestPrestageThenUpdateInstallsTheStagedCopy(t *testing.T) {
	h := newHost(t)
	if err := h.daemon.Prestage(t.Context()); err != nil {
		t.Fatal(err)
	}
	if h.installed != "1.0.0" || h.called("dpkg") != 0 || h.called("systemd-run") != 0 {
		t.Fatalf("the pre-stage installed something: installed %s, calls %q", h.installed, h.Calls())
	}
	for _, v := range []string{"1.0.0", "1.1.0"} {
		f, _, err := h.dir.cacheVerify(mustVerifier(t, h), v, testPlatform)
		if err != nil {
			t.Fatalf("cache %s after the pre-stage: %v", v, err)
		}
		_ = f.Close()
	}
	if n := h.rel.artifactHits("1.1.0"); n != 1 {
		t.Fatalf("1.1.0 downloaded %d times by the pre-stage", n)
	}
	// A second pre-stage finds the verified copy and downloads nothing.
	if err := h.daemon.Prestage(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := h.rel.artifactHits("1.1.0"); n != 1 {
		t.Fatalf("1.1.0 downloaded %d times after a second pre-stage", n)
	}
	c, _ := h.submit("1.1.0")
	o := h.result(c).GetUpdateDaemon()
	if o.GetPhaseReached() != phaseSucceeded || h.installed != "1.1.0" {
		t.Fatalf("outcome %v, installed %s", o, h.installed)
	}
	if n := h.rel.artifactHits("1.1.0"); n != 1 {
		t.Fatalf("the update downloaded the pre-staged package again (%d downloads)", n)
	}
	if st := h.state(); !st.Prestaged || st.FetchedAt.IsZero() || st.InstalledAt.IsZero() || st.ReadyAt.IsZero() {
		t.Fatalf("state %+v: want prestaged with fetched, installed and ready times", st)
	}
}

// TASK-0291 AC-05 (verify before use): a pre-staged package that no longer
// matches the freshly verified manifest is never installed; the update
// downloads and verifies the package as before.
// AC: SPEC-0012 AC-05
func TestPrestagedPackageIsVerifiedBeforeUse(t *testing.T) {
	h := newHost(t)
	if err := h.daemon.Prestage(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Tamper with the cached copy (same size, other bytes).
	data, err := h.dir.cache.ReadFile("1.1.0.deb")
	if err != nil {
		t.Fatal(err)
	}
	evil := []byte(strings.Replace(string(data), "halvod", "HALVOD", 1))
	if err = h.dir.cache.WriteFile("1.1.0.deb", evil, 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ := h.submit("1.1.0")
	o := h.result(c).GetUpdateDaemon()
	if o.GetPhaseReached() != phaseSucceeded || h.installed != "1.1.0" {
		t.Fatalf("outcome %v, installed %s", o, h.installed)
	}
	if st := h.state(); st.Prestaged {
		t.Fatal("the tampered pre-staged package was used")
	}
	if n := h.rel.artifactHits("1.1.0"); n != 2 {
		t.Fatalf("1.1.0 downloaded %d times, want the pre-stage and the update's own download", n)
	}
}

// TASK-0291 AC-05 (cleanup, disk bound): at most one pre-staged release is
// kept, it is removed once it is no longer newer than the installed
// version, and nothing is fetched without twice the package plus the
// reserve free.
// AC: SPEC-0012 AC-05
func TestPrestageKeepsOneReleaseAndRespectsTheDisk(t *testing.T) {
	t.Run("a newer release replaces the older pre-stage", func(t *testing.T) {
		h := newHost(t)
		if err := h.daemon.Prestage(t.Context()); err != nil {
			t.Fatal(err)
		}
		h.rel.addVersion("1.2.0", nil)
		h.rel.publishIndex(h.clock.Now(), 7*24*time.Hour)
		h.clock.Advance(time.Second)
		if err := h.daemon.Prestage(t.Context()); err != nil {
			t.Fatal(err)
		}
		if cached(t, h, "1.1.0.deb") || cached(t, h, "1.1.0.manifest.json") || !cached(t, h, "1.2.0.deb") || !cached(t, h, "1.0.0.deb") {
			t.Fatal("want only the installed 1.0.0 and the pre-staged 1.2.0 in the cache")
		}
	})
	t.Run("nothing newer drops the pre-stage", func(t *testing.T) {
		h := newHost(t, "1.0.0")
		// A leftover pre-stage of a release that is no longer offered and a
		// partial download.
		for name, data := range map[string]string{"1.1.0.deb": "x", "1.1.0.manifest.json": "{}", "1.3.0.deb.part": "x"} {
			if err := h.dir.cache.WriteFile(name, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.daemon.Prestage(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, n := range []string{"1.1.0.deb", "1.1.0.manifest.json", "1.3.0.deb.part"} {
			if cached(t, h, n) {
				t.Fatalf("%s survived", n)
			}
		}
		if h.rel.artifactHits("1.0.0") != 0 {
			t.Fatal("the pre-stage fetched a package with nothing to stage")
		}
	})
	t.Run("too little free disk", func(t *testing.T) {
		h := newHost(t)
		h.daemon.o.FreeBytes = func(string) (uint64, error) { return PrestageReserve, nil }
		if err := h.daemon.Prestage(t.Context()); !errors.Is(err, ErrPrestageDisk) {
			t.Fatalf("Prestage = %v, want ErrPrestageDisk", err)
		}
		if h.rel.artifactHits("1.1.0") != 0 || cached(t, h, "1.1.0.deb") || cached(t, h, "1.1.0.deb.part") {
			t.Fatal("a pre-stage without the disk space downloaded the package")
		}
	})
}

// A pre-stage never runs next to an update run, and an update cancels a
// running pre-stage before it touches the cache.
func TestPrestageYieldsToARun(t *testing.T) {
	h := newHost(t)
	h.apply = false // the run stays open (updater unit started, not run)
	c, _ := h.submit("1.1.0")
	if st := h.state(); st.Done || st.RunID != c.GetUpdateDaemon().GetRunId() {
		t.Fatalf("state %+v", st)
	}
	before := h.rel.artifactHits("1.1.0")
	if err := h.daemon.Prestage(t.Context()); err != nil {
		t.Fatal(err)
	}
	if h.rel.artifactHits("1.1.0") != before {
		t.Fatal("a pre-stage ran next to an open run")
	}
	// cancelPrestage waits for a running pre-stage.
	h2 := newHost(t)
	started := make(chan struct{})
	release := make(chan struct{})
	h2.rel.onGet = func(p string) {
		if strings.HasSuffix(p, ".deb") && strings.Contains(p, "1.1.0") {
			close(started)
			<-release
		}
	}
	done := make(chan error, 1)
	go func() { done <- h2.daemon.Prestage(t.Context()) }()
	<-started
	canceled := make(chan struct{})
	go func() { h2.daemon.cancelPrestage(); close(canceled) }()
	close(release)
	<-canceled
	if err := <-done; err == nil {
		// The download may finish before the cancel lands; either way the
		// pre-stage has ended before cancelPrestage returns.
		t.Log("the pre-stage finished before the cancel")
	}
	if _, err := os.Stat(h2.dir.cachePath("1.1.0.deb.part")); err == nil {
		t.Fatal("a canceled pre-stage left its partial download")
	}
}

// TASK-0291 AC-03, AC-05: a daemon that reconnects but fails the doctor is
// rolled back right at its reconnect, without waiting for the stable
// window.
// AC: SPEC-0012 AC-05
func TestReadinessDoctorFailureRollsBackAtOnce(t *testing.T) {
	h := newHost(t)
	h.doctorExit = func(v string) int {
		if v == "1.1.0" {
			return 2
		}
		return 0
	}
	c, _ := h.submit("1.1.0")
	o := h.result(c).GetUpdateDaemon()
	if o.GetPhaseReached() != phaseRolledBack || o.GetFailedPhase() != phaseChecking || h.installed != "1.0.0" {
		t.Fatalf("outcome %v, installed %s", o, h.installed)
	}
	st := h.state()
	if !st.ReadyAt.IsZero() {
		t.Fatal("a daemon that failed the doctor was marked ready")
	}
	if took := st.UpdatedAt.Sub(st.RestartedAt); took >= StableWindow {
		t.Fatalf("rolled back %s after the restart, want before the stable window (%s)", took, StableWindow)
	}
}

// The pre-stage schedule's jitter scales with the interval: a short
// interval (the fresh-VM run's 20 s) stays short, 6 h gets up to 30 min.
func TestPrestageWaitJitter(t *testing.T) {
	for range 200 {
		if w := prestageWait(20 * time.Second); w < 20*time.Second || w >= 20*time.Second+20*time.Second/12 {
			t.Fatalf("20s interval waits %s", w)
		}
		if w := prestageWait(PrestageInterval); w < PrestageInterval || w >= PrestageInterval+PrestageJitter {
			t.Fatalf("6h interval waits %s", w)
		}
	}
}

// TASK-0317 AC-03: with --self-update disabled the node never contacts the
// release source on its own: Prestage fetches nothing, Run starts no
// pre-stage loop, and an UpdateDaemon is refused (feature_unavailable)
// without touching the state, the cache or the release source.
// Task: TASK-0317 AC-03
func TestDisabledSelfUpdateNeverPrestages(t *testing.T) {
	h := newHost(t)
	h.daemon.Close()
	s, err := New(Options{Dir: h.dir, Journal: h.journal, Fetcher: &Fetcher{Base: base, Unary: h.rel, Stream: h.rel}, Verifier: h.rel.verifier,
		System: h, Platform: testPlatform, Installed: "1.0.0", SelfExe: h.selfExe, Now: h.clock.Now, UnitDir: h.unitDir,
		PrestageDelay: time.Millisecond, PrestageInterval: time.Millisecond, Disabled: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	h.daemon = s
	if s.o.PrestageInterval >= 0 {
		t.Fatalf("pre-stage interval %v: the loop would run", s.o.PrestageInterval)
	}
	if err := s.Prestage(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	s.Run(ctx)
	if len(h.rel.hits) != 0 || cached(t, h, "1.1.0.deb") || cached(t, h, "1.0.0.deb") {
		t.Fatalf("a disabled node reached the release source: %q", h.rel.hits)
	}
	res, err := s.Submit(t.Context(), command(ids.New(ids.UpdateRun), "1.1.0", daemonv1.ReleaseChannel_RELEASE_CHANNEL_STABLE))
	if err != nil {
		t.Fatal(err)
	}
	r := res.GetCommandResult()
	if r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || r.GetErrorCode() != string(apierrors.FeatureUnavailable) || !strings.Contains(r.GetUpdateDaemon().GetDetail(), "disabled") {
		t.Fatalf("result = %v", res)
	}
	if len(h.rel.hits) != 0 || len(h.Calls()) != 0 {
		t.Fatalf("the refusal ran tools or fetched: %q %q", h.Calls(), h.rel.hits)
	}
}
