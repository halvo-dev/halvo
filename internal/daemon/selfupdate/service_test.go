package selfupdate

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

const (
	phaseSucceeded      = daemonv1.UpdatePhase_UPDATE_PHASE_SUCCEEDED
	phaseRolledBack     = daemonv1.UpdatePhase_UPDATE_PHASE_ROLLED_BACK
	phaseRollbackFailed = daemonv1.UpdatePhase_UPDATE_PHASE_ROLLBACK_FAILED
	phaseChecking       = daemonv1.UpdatePhase_UPDATE_PHASE_CHECKING
	phaseFetching       = daemonv1.UpdatePhase_UPDATE_PHASE_FETCHING
	phaseVerifying      = daemonv1.UpdatePhase_UPDATE_PHASE_VERIFYING
	phaseInstalling     = daemonv1.UpdatePhase_UPDATE_PHASE_INSTALLING
	phaseRestarting     = daemonv1.UpdatePhase_UPDATE_PHASE_RESTARTING
)

func TestActionMatchesTheServerLane(t *testing.T) {
	if Action != server.ActionUpdateDaemon {
		t.Fatalf("selfupdate.Action %q differs from server.ActionUpdateDaemon %q", Action, server.ActionUpdateDaemon)
	}
}

// AC-05: verification, platform selection, swap through the transient unit
// running a copy of the installed halvod, reconnect, doctor --quick, and the
// result journaled (Hello settlement).
// AC: SPEC-0012 AC-05
func TestUpdateSucceeds(t *testing.T) {
	h := newHost(t)
	c, accepted := h.submit("1.1.0")
	if accepted.GetCommandAccepted().GetCommandId() != c.GetCommandId() {
		t.Fatalf("Submit = %v, want CommandAccepted", accepted)
	}
	res := h.result(c)
	o := res.GetUpdateDaemon()
	if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || res.GetErrorCode() != "" || o.GetPhaseReached() != phaseSucceeded ||
		o.GetFromVersion() != "1.0.0" || o.GetToVersion() != "1.1.0" || o.GetRunId() != c.GetUpdateDaemon().GetRunId() || o.GetFailedPhase() != daemonv1.UpdatePhase_UPDATE_PHASE_UNSPECIFIED {
		t.Fatalf("result = %v", res)
	}
	if h.installed != "1.1.0" {
		t.Fatalf("installed %s", h.installed)
	}
	calls := h.Calls()
	unit := "systemd-run --unit=halvod-update-" + o.GetRunId()
	if h.called(unit) != 1 || h.called("dpkg --force-confold --install "+h.dir.StagingPath(o.GetRunId()+".deb")) != 1 ||
		h.called("systemctl restart halvod.service") != 1 || h.called(Halvod+" doctor --quick --json --state-dir /var/lib/halvod") != 2 {
		t.Fatalf("calls = %q", calls)
	}
	// No rollback, no second install.
	if h.called("dpkg") != 1 {
		t.Fatalf("calls = %q", calls)
	}
	// The new package is the next rollback package; the previous one stays.
	for _, v := range []string{"1.0.0", "1.1.0"} {
		f, _, err := h.dir.cacheVerify(mustVerifier(t, h), v, testPlatform)
		if err != nil {
			t.Fatalf("cache %s: %v", v, err)
		}
		_ = f.Close()
	}
	// Staging keeps only the updater binary of the run.
	entries, _ := os.ReadDir(h.dir.StagingPath(""))
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "halvod-updater-") {
		t.Fatalf("staging = %v", entries)
	}
	// A second delivery of the same command returns the same result.
	again, err := h.daemon.Submit(t.Context(), c)
	if err != nil || again.GetCommandResult().GetUpdateDaemon().GetPhaseReached() != phaseSucceeded {
		t.Fatalf("redelivery = %v, %v", again, err)
	}
}

func mustVerifier(t *testing.T, h *host) *release.Verifier {
	t.Helper()
	v, err := h.rel.verifier()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// AC-05: the new daemon does not reconnect within the check window; the
// updater (the old binary, D34) reinstalls the previous package.
// AC: SPEC-0012 AC-05
func TestRollbackWhenTheNewDaemonDoesNotReconnect(t *testing.T) {
	h := newHost(t)
	h.reconnect = func(v string) bool { return v != "1.1.0" }
	c, _ := h.submit("1.1.0")
	res := h.result(c)
	o := res.GetUpdateDaemon()
	if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || res.GetErrorCode() != string(apierrors.Internal) ||
		o.GetPhaseReached() != phaseRolledBack || o.GetFailedPhase() != phaseChecking || o.GetToVersion() != "1.0.0" || o.GetFromVersion() != "1.0.0" ||
		!strings.Contains(o.GetDetail(), "did not reconnect") {
		t.Fatalf("result = %v", res)
	}
	if h.installed != "1.0.0" || h.called("dpkg --force-confold --install "+h.dir.cachePath("1.0.0.deb")) != 1 || h.called("systemctl restart") != 2 {
		t.Fatalf("installed %s, calls %q", h.installed, h.Calls())
	}
	// The doctor never ran: there was no reconnect to judge.
	if h.called(Halvod) != 0 {
		t.Fatalf("calls %q", h.Calls())
	}
	// The window is the 5 minutes of D16.
	if st := h.state(); time.Duration(st.CheckTimeout) != CheckTimeout || st.CheckDeadline.Sub(st.RestartedAt) != CheckTimeout {
		t.Fatalf("check window %s, deadline %s after the restart", time.Duration(st.CheckTimeout), st.CheckDeadline.Sub(st.RestartedAt))
	}
}

// AC-05, D34: a release whose new daemon is broken (it reconnects but fails
// doctor --quick) still rolls back, because the known-good copy judges it.
// AC: SPEC-0012 AC-05
func TestRollbackWhenTheNewDaemonFailsTheQuickDoctor(t *testing.T) {
	h := newHost(t)
	h.doctorExit = func(v string) int {
		if v == "1.1.0" {
			return 2
		}
		return 0
	}
	c, _ := h.submit("1.1.0")
	o := h.result(c).GetUpdateDaemon()
	if o.GetPhaseReached() != phaseRolledBack || o.GetFailedPhase() != phaseChecking || !strings.Contains(o.GetDetail(), "doctor --quick") || h.installed != "1.0.0" {
		t.Fatalf("outcome %v, installed %s", o, h.installed)
	}
	// Warnings (exit 1) pass.
	h2 := newHost(t)
	h2.doctorExit = func(string) int { return 1 }
	c2, _ := h2.submit("1.1.0")
	if o := h2.result(c2).GetUpdateDaemon(); o.GetPhaseReached() != phaseSucceeded {
		t.Fatalf("doctor warnings: %v", o)
	}
}

func TestRollbackAfterAFailedInstallOrRestart(t *testing.T) {
	t.Run("install changed nothing", func(t *testing.T) {
		// Review M4: dpkg failed and the previous package is still
		// installed and configured: no rollback, never ROLLBACK_FAILED.
		h := newHost(t)
		h.fail["dpkg --force-confold --install "+h.dir.StagingPath("")] = exitErr(1)
		c, _ := h.submit("1.1.0")
		o := h.result(c).GetUpdateDaemon()
		if o.GetPhaseReached() != phaseInstalling || o.GetFailedPhase() != phaseInstalling || o.GetToVersion() != "1.0.0" ||
			h.called("dpkg --force-confold --install "+h.dir.cachePath("")) != 0 || h.called("systemctl restart") != 0 {
			t.Fatalf("outcome %v, calls %q", o, h.Calls())
		}
	})
	t.Run("install half done", func(t *testing.T) {
		h := newHost(t)
		h.dpkgHook = func(path string) ([]byte, error) {
			if strings.HasPrefix(path, h.dir.StagingPath("")) {
				h.installed, h.status = "1.1.0", "iU"
				return []byte("dpkg: error processing package halvod"), exitErr(1)
			}
			h.status = ""
			return nil, nil
		}
		c, _ := h.submit("1.1.0")
		o := h.result(c).GetUpdateDaemon()
		if o.GetPhaseReached() != phaseRolledBack || o.GetFailedPhase() != phaseInstalling || h.called("dpkg --force-confold --install "+h.dir.cachePath("1.0.0.deb")) != 1 || h.installed != "1.0.0" {
			t.Fatalf("outcome %v, calls %q", o, h.Calls())
		}
	})
	t.Run("restart", func(t *testing.T) {
		// Every restart fails, the rollback's too: rollback_failed.
		h := newHost(t)
		h.fail["systemctl restart"] = exitErr(1)
		c, _ := h.submit("1.1.0")
		res := h.result(c)
		o := res.GetUpdateDaemon()
		if o.GetPhaseReached() != phaseRollbackFailed || o.GetFailedPhase() != phaseRestarting || res.GetErrorCode() != string(apierrors.Internal) || !strings.Contains(o.GetDetail(), "rollback:") {
			t.Fatalf("result %v", res)
		}
	})
}

// D29: the cached previous package is re-verified before the rollback
// install; a tampered cache entry ends in rollback_failed without dpkg.
func TestRollbackRefusesATamperedCache(t *testing.T) {
	h := newHost(t)
	h.reconnect = func(v string) bool {
		if v == "1.1.0" {
			if err := os.WriteFile(h.dir.cachePath("1.0.0.deb"), []byte("evil package"), 0o600); err != nil {
				t.Error(err)
			}
			return false
		}
		return true
	}
	c, _ := h.submit("1.1.0")
	res := h.result(c)
	o := res.GetUpdateDaemon()
	if o.GetPhaseReached() != phaseRollbackFailed || o.GetFailedPhase() != phaseChecking || !strings.Contains(o.GetDetail(), "failed verification") ||
		o.GetToVersion() != "1.1.0" || res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED {
		t.Fatalf("result %v", res)
	}
	if h.called("dpkg --force-confold --install "+h.dir.cachePath("")) != 0 {
		t.Fatalf("a tampered package was installed: %q", h.Calls())
	}
}

// D49(2), contract: refusals before the run starts, journaled with their
// outcome and never touching the run state.
// AC: SPEC-0012 AC-05
func TestRefusals(t *testing.T) {
	stable := daemonv1.ReleaseChannel_RELEASE_CHANNEL_STABLE
	for _, tc := range []struct {
		name  string
		cmd   *daemonv1.Command
		setup func(*host)
		code  apierrors.Code
	}{
		{"invalid run id", command("run_x", "1.1.0", stable), nil, apierrors.ValidationFailed},
		{"schedule run id", command(ids.New(ids.ScheduleRun), "1.1.0", stable), nil, apierrors.ValidationFailed},
		{"unspecified channel", command(ids.New(ids.UpdateRun), "1.1.0", daemonv1.ReleaseChannel_RELEASE_CHANNEL_UNSPECIFIED), nil, apierrors.ValidationFailed},
		{"leading v", command(ids.New(ids.UpdateRun), "v1.1.0", stable), nil, apierrors.ValidationFailed},
		{"build metadata", command(ids.New(ids.UpdateRun), "1.1.0+build.1", stable), nil, apierrors.ValidationFailed},
		{"not semver", command(ids.New(ids.UpdateRun), "latest", stable), nil, apierrors.ValidationFailed},
		{"downgrade", command(ids.New(ids.UpdateRun), "0.9.0", stable), nil, apierrors.ValidationFailed},
		{"same version", command(ids.New(ids.UpdateRun), "1.0.0", stable), nil, apierrors.ValidationFailed},
		{"dev build", command(ids.New(ids.UpdateRun), "1.1.0", stable), func(h *host) { h.daemon.o.Installed = "dev" }, apierrors.ValidationFailed},
		{"not linux", command(ids.New(ids.UpdateRun), "1.1.0", stable), func(h *host) { h.daemon.o.Platform.OS = "darwin" }, apierrors.UpdateUnsupportedPlatform},
		{"keys missing", command(ids.New(ids.UpdateRun), "1.1.0", stable), func(h *host) {
			h.daemon.o.Verifier = func() (*release.Verifier, error) { return release.NewVerifier(nil) }
		}, apierrors.ReleaseKeysMissing},
		{"no release source", command(ids.New(ids.UpdateRun), "1.1.0", stable), func(h *host) {
			h.daemon.o.Fetcher, h.daemon.o.FetcherErr = nil, errors.New("bad --release-url")
		}, apierrors.Internal},
		{"run in progress", command(ids.New(ids.UpdateRun), "1.1.0", stable), func(h *host) {
			if err := h.dir.Save(&RunState{RunID: ids.New(ids.UpdateRun), CommandID: ids.New(ids.Command), Phase: phaseChecking.String(), Version: "1.1.0"}); err != nil {
				t.Fatal(err)
			}
		}, apierrors.UpdateInProgress},
		{"damaged state", command(ids.New(ids.UpdateRun), "1.1.0", stable), func(h *host) {
			if err := os.WriteFile(h.dir.Path()+"/"+StateName, []byte(`{"schema":1,"unknown":true}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}, apierrors.UpdateStateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			if tc.setup != nil {
				tc.setup(h)
			}
			before, _ := os.ReadFile(h.dir.Path() + "/" + StateName)
			res, err := h.daemon.Submit(t.Context(), tc.cmd)
			if err != nil {
				t.Fatal(err)
			}
			r := res.GetCommandResult()
			if r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || r.GetErrorCode() != string(tc.code) || r.GetUpdateDaemon() == nil ||
				r.GetUpdateDaemon().GetPhaseReached() != daemonv1.UpdatePhase_UPDATE_PHASE_UNSPECIFIED {
				t.Fatalf("result = %v", res)
			}
			after, _ := os.ReadFile(h.dir.Path() + "/" + StateName)
			if string(before) != string(after) || len(h.Calls()) != 0 || len(h.rel.hits) != 0 {
				t.Fatalf("a refusal changed state or ran tools: %q, hits %q", h.Calls(), h.rel.hits)
			}
			// The refusal is journaled: Hello reports it.
			cmd, _ := h.journal.Command(t.Context(), tc.cmd.GetCommandId())
			if cmd == nil || cmd.Phase != "done" || cmd.Result().GetUpdateDaemon() == nil {
				t.Fatalf("journal %v", cmd)
			}
		})
	}
}

// D48, D49(4): every verifier error refuses the run with its fixed code
// before anything is installed.
// AC: SPEC-0012 AC-05
func TestVerificationFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*host)
		code  apierrors.Code
		phase daemonv1.UpdatePhase
	}{
		{"index signature", func(h *host) {
			h.rel.files["/halvo/channels/stable.json.sigs"] = releasetest.NewKey(t).Sign(h.rel.files["/halvo/channels/stable.json"])
		},
			apierrors.ReleaseSignatureInvalid, phaseFetching},
		{"manifest signature", func(h *host) {
			h.rel.files["/halvo/releases/1.1.0/manifest.json.sigs"] = releasetest.NewKey(t).Sign(h.rel.files["/halvo/releases/1.1.0/manifest.json"])
		}, apierrors.ReleaseSignatureInvalid, phaseFetching},
		{"index expired", func(h *host) { h.rel.publishIndex(h.clock.Now().Add(-48*time.Hour), 24*time.Hour) }, apierrors.UpdateIndexExpired, phaseFetching},
		{"index from the future", func(h *host) { h.rel.publishIndex(h.clock.Now().Add(25*time.Hour), 30*24*time.Hour) }, apierrors.UpdateIndexFromFuture, phaseFetching},
		{"index rollback", func(h *host) {
			sf, _ := h.dir.IndexState()
			newer := newRelease(t, h.clock, "1.0.0", "1.1.0")
			newer.key = h.rel.key
			newer.publishIndex(h.clock.Now(), 24*time.Hour)
			newer.files["/halvo/channels/stable.json.sigs"] = h.rel.key.Sign(newer.files["/halvo/channels/stable.json"])
			v, _ := h.rel.verifier()
			vi, err := v.VerifyIndex(newer.files["/halvo/channels/stable.json"], newer.files["/halvo/channels/stable.json.sigs"], release.IndexCheck{Channel: "stable"})
			if err != nil {
				t.Fatal(err)
			}
			if err = sf.Record(vi); err != nil {
				t.Fatal(err)
			}
		}, apierrors.UpdateIndexRollback, phaseFetching},
		{"not in index", func(h *host) {
			h.rel.addVersion("1.1.0", func(m *release.Manifest) { m.Changelog = "changed after the index was signed\n" })
		}, apierrors.ReleaseNotInIndex, phaseFetching},
		{"channel mismatch", func(h *host) {
			h.rel.addVersion("1.1.0", func(m *release.Manifest) { m.Channel = release.ChannelBeta })
			h.rel.publishIndex(h.clock.Now().Add(-time.Hour), 24*time.Hour)
		}, apierrors.ReleaseMismatch, phaseFetching},
		{"artifact digest", func(h *host) {
			h.rel.files["/halvo/releases/1.1.0/v1.1.0/halvod_1.1.0_amd64.deb"] = []byte("deb package of halvod 6.6.6\n")
		}, apierrors.ReleaseSignatureInvalid, phaseVerifying},
		{"artifact larger than the manifest", func(h *host) {
			h.rel.files["/halvo/releases/1.1.0/v1.1.0/halvod_1.1.0_amd64.deb"] = append([]byte("deb package of halvod 1.1.0\n"), 'x')
		}, apierrors.ReleaseSignatureInvalid, phaseFetching},
		{"min_upgrade_from", func(h *host) {
			h.rel.addVersion("1.1.0", func(m *release.Manifest) { m.MinUpgradeFrom = "1.0.5" })
			h.rel.publishIndex(h.clock.Now().Add(-time.Hour), 24*time.Hour)
		}, apierrors.ValidationFailed, phaseFetching},
		{"no package for the platform", func(h *host) {
			h.rel.addVersion("1.1.0", func(m *release.Manifest) { m.Artifacts[0].Arch = "arm64" })
			h.rel.publishIndex(h.clock.Now().Add(-time.Hour), 24*time.Hour)
		}, apierrors.UpdateUnsupportedPlatform, phaseFetching},
		{"only the panel package", func(h *host) {
			h.rel.addVersion("1.1.0", func(m *release.Manifest) {
				m.Artifacts[0].Name, m.Artifacts[0].URL = "halvo_1.1.0_amd64.deb", "v1.1.0/halvo_1.1.0_amd64.deb"
			})
			h.rel.publishIndex(h.clock.Now().Add(-time.Hour), 24*time.Hour)
		}, apierrors.UpdateUnsupportedPlatform, phaseFetching},
		{"index state damaged", func(h *host) {
			if err := os.WriteFile(h.dir.Path()+"/"+IndexStateName, []byte(`{"schema":1,"channels":null}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}, apierrors.UpdateStateFailed, phaseFetching},
		{"index state not recordable", func(h *host) {
			if err := os.Mkdir(h.dir.Path()+"/"+IndexStateName, 0o700); err != nil {
				t.Fatal(err)
			}
		}, apierrors.UpdateStateFailed, phaseFetching},
		{"previous package missing", func(h *host) {
			delete(h.rel.files, "/halvo/releases/1.0.0/v1.0.0/halvod_1.0.0_amd64.deb")
		}, apierrors.Internal, phaseFetching},
		{"release source unreachable", func(h *host) { h.rel.fail["/halvo/channels/stable.json"] = errors.New("connection refused") }, apierrors.Internal, phaseFetching},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			tc.setup(h)
			c, _ := h.submit("1.1.0")
			res := h.result(c)
			o := res.GetUpdateDaemon()
			if res.GetErrorCode() != string(tc.code) || o.GetPhaseReached() != tc.phase || o.GetFailedPhase() != tc.phase || o.GetToVersion() != "1.0.0" {
				t.Fatalf("result = %v", res)
			}
			if h.called("dpkg") != 0 || h.called("systemd-run") != 0 || h.installed != "1.0.0" {
				t.Fatalf("calls %q", h.Calls())
			}
			if st := h.state(); !st.Done || st.Code != string(tc.code) {
				t.Fatalf("state %+v", st)
			}
			// The failed run leaves nothing staged.
			if entries, _ := os.ReadDir(h.dir.StagingPath("")); len(entries) != 0 {
				t.Fatalf("staging %v", entries)
			}
		})
	}
}

// D48(1): the index expires between the fetch and the install; the updater's
// CheckIndexFresh refuses before dpkg and nothing changes (no rollback).
func TestIndexExpiresBeforeTheInstall(t *testing.T) {
	h := newHost(t)
	h.rel.publishIndex(h.clock.Now().Add(-time.Hour), 2*time.Hour)
	// The download takes 90 minutes on the clock: the daemon's own check
	// before the unit start already sees the expiry.
	h.rel.onGet = func(p string) {
		if strings.HasSuffix(p, "1.1.0_amd64.deb") {
			h.clock.Advance(90 * time.Minute)
		}
	}
	c, _ := h.submit("1.1.0")
	o := h.result(c)
	if o.GetErrorCode() != string(apierrors.UpdateIndexExpired) || o.GetUpdateDaemon().GetPhaseReached() != daemonv1.UpdatePhase_UPDATE_PHASE_STAGED || h.called("systemd-run") != 0 {
		t.Fatalf("daemon check: %v, calls %q", o, h.Calls())
	}

	// Expiry after the unit started: the updater refuses immediately
	// before dpkg.
	h = newHost(t)
	h.rel.publishIndex(h.clock.Now().Add(-time.Hour), 2*time.Hour)
	h.apply = false
	c, _ = h.submit("1.1.0")
	h.clock.Advance(time.Hour)
	if err := Apply(t.Context(), h.applyOptions(c.GetUpdateDaemon().GetRunId())); err != nil {
		t.Fatal(err)
	}
	res := h.result(c)
	if res.GetErrorCode() != string(apierrors.UpdateIndexExpired) || res.GetUpdateDaemon().GetPhaseReached() != phaseInstalling || h.called("dpkg") != 0 || h.called("systemctl restart") != 0 {
		t.Fatalf("updater check: %v, calls %q", res, h.Calls())
	}
}

// D29, D39: a staged package replaced by a symlink after staging is refused
// by the updater; nothing is installed.
func TestUpdaterRefusesAReplacedStagedPackage(t *testing.T) {
	h := newHost(t)
	h.apply = false
	c, _ := h.submit("1.1.0")
	runID := c.GetUpdateDaemon().GetRunId()
	staged := h.dir.StagingPath(runID + ".deb")
	evil := t.TempDir() + "/evil.deb"
	if err := os.WriteFile(evil, []byte("deb package of halvod 1.1.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(staged); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(evil, staged); err != nil {
		t.Fatal(err)
	}
	if err := Apply(t.Context(), h.applyOptions(runID)); err != nil {
		t.Fatal(err)
	}
	res := h.result(c)
	if res.GetErrorCode() != string(apierrors.ReleaseSignatureInvalid) || h.called("dpkg") != 0 {
		t.Fatalf("result %v, calls %q", res, h.Calls())
	}
	// Apply refuses a run that is not staged, and a foreign run ID.
	if err := Apply(t.Context(), h.applyOptions(runID)); err == nil {
		t.Fatal("Apply took over a finished run")
	}
	if err := Apply(t.Context(), h.applyOptions(ids.New(ids.UpdateRun))); err == nil {
		t.Fatal("Apply took over a foreign run")
	}
}

func TestUpdateInProgressWhileStaged(t *testing.T) {
	h := newHost(t)
	h.apply = false
	h.unitActive = true
	first, _ := h.submit("1.1.0")
	second := command(ids.New(ids.UpdateRun), "1.1.0", daemonv1.ReleaseChannel_RELEASE_CHANNEL_STABLE)
	res, err := h.daemon.Submit(t.Context(), second)
	if err != nil || res.GetCommandResult().GetErrorCode() != string(apierrors.UpdateInProgress) {
		t.Fatalf("second = %v, %v", res, err)
	}
	// The first run is untouched and still open.
	if st := h.state(); st.Done || st.RunID != first.GetUpdateDaemon().GetRunId() {
		t.Fatalf("state %+v", st)
	}
}

// A daemon restart during the fetch, and an updater unit that ended without
// a result, settle the run (internal) instead of leaving it open.
// AC: SPEC-0012 AC-05
func TestOrphanedRunsAreSettled(t *testing.T) {
	h := newHost(t)
	h.apply = false
	c, _ := h.submit("1.1.0")
	// The updater unit ended without writing a result.
	d := h.newDaemon("1.0.0")
	d.Poll(t.Context())
	cmd, _ := h.journal.Command(t.Context(), c.GetCommandId())
	r := cmd.Result()
	if r.GetErrorCode() != string(apierrors.Internal) || r.GetUpdateDaemon().GetPhaseReached() != daemonv1.UpdatePhase_UPDATE_PHASE_STAGED || !strings.Contains(r.GetUpdateDaemon().GetDetail(), "ended without a result") {
		t.Fatalf("result %v", r)
	}

	// An interrupted fetch.
	h = newHost(t)
	run := &RunState{RunID: ids.New(ids.UpdateRun), CommandID: ids.New(ids.Command), Version: "1.1.0", FromVersion: "1.0.0", Channel: "stable", UpdatedAt: h.clock.Now()}
	run.setPhase(phaseFetching)
	if err := h.dir.Save(run); err != nil {
		t.Fatal(err)
	}
	h.daemon.Poll(t.Context())
	if st := h.state(); !st.Done || st.Code != string(apierrors.Internal) || st.FailedPhase != phaseFetching.String() {
		t.Fatalf("state %+v", st)
	}

	// An updater that died while rolling back: rollback_failed.
	h = newHost(t)
	run.Done = false
	run.setPhase(daemonv1.UpdatePhase_UPDATE_PHASE_ROLLING_BACK)
	if err := h.dir.Save(run); err != nil {
		t.Fatal(err)
	}
	h.daemon.Poll(t.Context())
	if st := h.state(); !st.Done || st.phase() != phaseRollbackFailed {
		t.Fatalf("state %+v", st)
	}

	// An active unit keeps the run open.
	h = newHost(t)
	h.unitActive = true
	run.Done = false
	run.setPhase(phaseChecking)
	run.UpdatedAt = h.clock.Now()
	if err := h.dir.Save(run); err != nil {
		t.Fatal(err)
	}
	h.daemon.Poll(t.Context())
	if st := h.state(); st.Done {
		t.Fatalf("state %+v", st)
	}
	// ... unless it made no progress for 30 minutes.
	h.clock.Advance(StaleRun)
	h.daemon.Poll(t.Context())
	if st := h.state(); !st.Done {
		t.Fatalf("state %+v", st)
	}
}

// D16: progress reaches the panel as UpdateStatus samples, at most 1/s.
func TestReportsAreRateLimited(t *testing.T) {
	h := newHost(t)
	h.apply = false
	h.unitActive = true
	wakes := 0
	h.daemon.o.Wake = func() { wakes++ }
	c, _ := h.submit("1.1.0")
	runID := c.GetUpdateDaemon().GetRunId()
	first := h.daemon.Reports()
	if len(first) != 1 || first[0].GetUpdateStatus().GetRunId() != runID || first[0].GetUpdateStatus().GetPhase() != daemonv1.UpdatePhase_UPDATE_PHASE_STAGED ||
		first[0].GetUpdateStatus().GetBytesTotal() == 0 || first[0].GetUpdateStatus().GetBytesDone() != first[0].GetUpdateStatus().GetBytesTotal() {
		t.Fatalf("first = %v", first)
	}
	if wakes == 0 {
		t.Fatal("no wake")
	}
	// Unchanged: nothing more.
	h.clock.Advance(2 * time.Second)
	if again := h.daemon.Reports(); len(again) != 0 {
		t.Fatalf("again = %v", again)
	}
	// The updater advances the phase: one new sample, not before 1 s.
	st := h.state()
	st.setPhase(phaseInstalling)
	if err := h.dir.Save(st); err != nil {
		t.Fatal(err)
	}
	h.daemon.sentAt = h.clock.Now()
	h.daemon.Poll(t.Context())
	if early := h.daemon.Reports(); len(early) != 0 {
		t.Fatalf("early = %v", early)
	}
	h.clock.Advance(SampleInterval)
	if late := h.daemon.Reports(); len(late) != 1 || late[0].GetUpdateStatus().GetPhase() != phaseInstalling {
		t.Fatalf("late = %v", late)
	}
	// A reconnect sends the current sample again.
	h.daemon.Connected(t.Context())
	h.clock.Advance(SampleInterval)
	if resent := h.daemon.Reports(); len(resent) != 1 {
		t.Fatalf("resent = %v", resent)
	}
}

// The reconnect marker is written only by a daemon of the target version
// while the run is being swapped.
func TestReconnectMarker(t *testing.T) {
	h := newHost(t)
	run := &RunState{RunID: ids.New(ids.UpdateRun), CommandID: ids.New(ids.Command), Version: "1.1.0", FromVersion: "1.0.0", Channel: "stable", UpdatedAt: h.clock.Now()}
	run.setPhase(phaseChecking)
	if err := h.dir.Save(run); err != nil {
		t.Fatal(err)
	}
	h.daemon.Connected(t.Context()) // 1.0.0: not the target
	if r, _ := h.dir.LoadReconnect(); r != nil {
		t.Fatalf("marker from the old daemon: %v", r)
	}
	d := h.newDaemon("v1.1.0")
	d.Connected(t.Context())
	if r, _ := h.dir.LoadReconnect(); r == nil || r.RunID != run.RunID || r.Version != "1.1.0" {
		t.Fatalf("marker %v", r)
	}
}

// TASK-0119 run 11: the release lists the panel package next to halvod;
// in either order the daemon downloads, installs and caches halvod.
func TestUpdateInstallsTheDaemonPackage(t *testing.T) {
	for _, panelFirst := range []bool{true, false} {
		h := newHost(t, "1.0.0")
		for _, v := range []string{"1.0.0", "1.1.0"} {
			panel := []byte("deb package of the halvo panel " + v + "\n")
			h.rel.addVersion(v, func(m *release.Manifest) {
				p := m.Artifacts[0]
				p.Name, p.URL = "halvo_"+v+"_amd64.deb", "v"+v+"/halvo_"+v+"_amd64.deb"
				p.Size, p.SHA256 = int64(len(panel)), releasetest.SHA256(panel)
				if panelFirst {
					m.Artifacts = append([]release.Artifact{p}, m.Artifacts...)
				} else {
					m.Artifacts = append(m.Artifacts, p)
				}
			})
			h.rel.files["/halvo/releases/"+v+"/v"+v+"/halvo_"+v+"_amd64.deb"] = panel
		}
		h.rel.publishIndex(h.clock.Now().Add(-time.Hour), 24*time.Hour)
		c, _ := h.submit("1.1.0")
		res := h.result(c)
		if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || h.installed != "1.1.0" {
			t.Fatalf("panel first %v: result %v, installed %q", panelFirst, res, h.installed)
		}
		for _, v := range []string{"1.0.0", "1.1.0"} {
			f, _, err := h.dir.cacheVerify(mustVerifier(t, h), v, testPlatform)
			if err != nil {
				t.Fatalf("cache %s: %v", v, err)
			}
			data, err := io.ReadAll(f)
			_ = f.Close()
			if err != nil || string(data) != string(h.rel.debs[v]) {
				t.Fatalf("panel first %v: cached %s = %q, want the halvod package", panelFirst, v, data)
			}
		}
	}
}

// AC: SPEC-0012 AC-05
func TestSelectArtifact(t *testing.T) {
	arts := []release.Artifact{
		{Name: "halvo_1.1.0_linux_amd64.tar.gz", Kind: release.KindBinary, OS: "linux", Arch: "amd64"},
		{Name: "halvo_1.1.0_amd64.deb", Kind: release.KindDeb, OS: "linux", Arch: "amd64"},
		{Name: "halvo_1.1.0_bookworm_amd64.deb", Kind: release.KindDeb, OS: "linux", Arch: "amd64", Distro: "bookworm"},
		{Name: "halvo_1.1.0_noble_arm64.deb", Kind: release.KindDeb, OS: "linux", Arch: "arm64", Distro: "noble"},
		{Name: "halvod_1.1.0_amd64.deb", Kind: release.KindDeb, OS: "linux", Arch: "amd64"},
		{Name: "halvod_1.1.0_bookworm_amd64.deb", Kind: release.KindDeb, OS: "linux", Arch: "amd64", Distro: "bookworm"},
		{Name: "halvod_1.1.0_noble_arm64.deb", Kind: release.KindDeb, OS: "linux", Arch: "arm64", Distro: "noble"},
	}
	reversed := slices.Clone(arts)
	slices.Reverse(reversed)
	// The panel package is listed first (tools/release assemble order) or
	// last: the daemon always selects halvod.
	for _, list := range [][]release.Artifact{arts, reversed} {
		m := &release.Manifest{Version: "1.1.0", Artifacts: list}
		for _, tc := range []struct {
			p    Platform
			want string
		}{
			{Platform{"linux", "amd64", "bookworm"}, "halvod_1.1.0_bookworm_amd64.deb"},
			{Platform{"linux", "amd64", "noble"}, "halvod_1.1.0_amd64.deb"},
			{Platform{"linux", "amd64", ""}, "halvod_1.1.0_amd64.deb"},
			{Platform{"linux", "arm64", "noble"}, "halvod_1.1.0_noble_arm64.deb"},
			{Platform{"linux", "arm64", "trixie"}, ""},
			{Platform{"linux", "riscv64", "noble"}, ""},
		} {
			a, ok := SelectArtifact(m, tc.p)
			if a.Name != tc.want || ok != (tc.want != "") {
				t.Errorf("%v: %q %v, want %q", tc.p, a.Name, ok, tc.want)
			}
		}
	}
	// A release with only the panel package has nothing for the daemon.
	panelOnly := &release.Manifest{Version: "1.1.0", Artifacts: arts[:4]}
	if a, ok := SelectArtifact(panelOnly, Platform{"linux", "amd64", "bookworm"}); ok {
		t.Errorf("panel-only release: %q", a.Name)
	}
	if got := osCodename(strings.NewReader("NAME=\"Ubuntu\"\nVERSION_CODENAME=noble\n")); got != "noble" {
		t.Errorf("codename %q", got)
	}
	if got := osCodename(strings.NewReader("VERSION_CODENAME=\"../x\"\n")); got != "" {
		t.Errorf("codename %q", got)
	}
}

func TestVerifierCodes(t *testing.T) {
	for err, want := range map[error]apierrors.Code{
		release.ErrKeysMissing: apierrors.ReleaseKeysMissing, release.ErrIndexExpired: apierrors.UpdateIndexExpired,
		release.ErrIndexFromFuture: apierrors.UpdateIndexFromFuture, release.ErrIndexRollback: apierrors.UpdateIndexRollback,
		release.ErrMismatch: apierrors.ReleaseMismatch, release.ErrNotInIndex: apierrors.ReleaseNotInIndex, release.ErrState: apierrors.UpdateStateFailed,
		release.ErrDowngrade: apierrors.ValidationFailed, release.ErrSignatureInvalid: apierrors.ReleaseSignatureInvalid,
		release.ErrMalformed: apierrors.ReleaseSignatureInvalid, release.ErrTooLarge: apierrors.ReleaseSignatureInvalid,
		release.ErrUnsupportedSchema: apierrors.ReleaseSignatureInvalid, release.ErrArtifactSize: apierrors.ReleaseSignatureInvalid,
		release.ErrArtifactDigest: apierrors.ReleaseSignatureInvalid, release.ErrLegacyAlgorithm: apierrors.ReleaseSignatureInvalid,
	} {
		if got := VerifierCode(err); got != want {
			t.Errorf("%v: %s, want %s", err, got, want)
		}
	}
}

func TestRedact(t *testing.T) {
	got := redact("fetch https://user:pw@releases.example/x?token=abc#frag failed\x00\n")
	if strings.Contains(got, "pw") || strings.Contains(got, "token") || strings.Contains(got, "\x00") || !strings.Contains(got, "https://releases.example/x") {
		t.Fatalf("redact = %q", got)
	}
	if long := redact(strings.Repeat("ä", 4000)); len(long) > MaxDetailBytes {
		t.Fatalf("len %d", len(long))
	}
}

// A Poll right after Submit wrote the state never takes the fresh run for
// an orphan of a restart: the run belongs to the submitting process before
// its state exists.
func TestPollDuringSubmitKeepsTheRun(t *testing.T) {
	h := newHost(t)
	h.apply = false
	h.unitActive = true
	h.daemon.savedHook = func() { h.daemon.Poll(t.Context()) }
	c, _ := h.submit("1.1.0")
	if cmd, err := h.journal.Command(t.Context(), c.GetCommandId()); err != nil || cmd.Phase == "done" {
		t.Fatalf("the open run was settled: %+v %v", cmd.Result(), err)
	}
	if st := h.state(); st.Done || st.RunID != c.GetUpdateDaemon().GetRunId() || st.phase() != daemonv1.UpdatePhase_UPDATE_PHASE_STAGED {
		t.Fatalf("state %+v", st)
	}
}

// S-04, D15, D49(2): UpdateDaemon carries only run_id, version and channel;
// no field can hand the daemon a URL, so the release source is always its
// own --release-url.
func TestUpdateDaemonCarriesNoURL(t *testing.T) {
	fields := (&daemonv1.UpdateDaemon{}).ProtoReflect().Descriptor().Fields()
	var names []string
	for i := range fields.Len() {
		names = append(names, string(fields.Get(i).Name()))
	}
	if strings.Join(names, ",") != "run_id,version,channel" {
		t.Fatalf("UpdateDaemon fields %v", names)
	}
	h := newHost(t)
	c, _ := h.submit("1.1.0")
	h.result(c)
	for _, hit := range h.rel.hits {
		if !strings.HasPrefix(hit, "/halvo/") {
			t.Fatalf("fetched outside the release source: %s", hit)
		}
	}
}

// Review M1: a SIGTERM to the updater (its context canceled) while dpkg runs
// neither kills the install nor the rollback: both run to their end.
func TestCancelDuringInstallStillRollsBack(t *testing.T) {
	h := newHost(t)
	h.dpkgHook = func(path string) ([]byte, error) {
		if strings.HasPrefix(path, h.dir.StagingPath("")) {
			h.cancelApply() // SIGTERM while dpkg runs
		}
		return nil, nil
	}
	c, _ := h.submit("1.1.0")
	o := h.result(c).GetUpdateDaemon()
	// The install finished, the canceled check rolled back, and the
	// rollback's dpkg and restart ran on the uncanceled tool context.
	if o.GetPhaseReached() != phaseRolledBack || o.GetFailedPhase() != phaseChecking || !strings.Contains(o.GetDetail(), "interrupted") ||
		h.installed != "1.0.0" || h.called("dpkg --force-confold --install "+h.dir.cachePath("1.0.0.deb")) != 1 {
		t.Fatalf("outcome %v, installed %s, calls %q", o, h.Calls(), h.installed)
	}
	// The unit lets the updater finish: SIGTERM only to the main process,
	// 20 min before SIGKILL.
	if h.called("systemd-run") != 1 || !slices.ContainsFunc(h.Calls(), func(c string) bool {
		return strings.Contains(c, "--property=KillMode=mixed --property=TimeoutStopSec=1200")
	}) {
		t.Fatalf("calls %q", h.Calls())
	}
}

// Review M3: a daemon that reconnects and then restarts (a crash loop), or
// loses its connection, is rolled back; a healthy one must stay up for the
// whole window.
func TestCheckNeedsAStableDaemon(t *testing.T) {
	for name, tc := range map[string]struct {
		alive   func(*host) func(string, int) bool
		restart bool
		detail  string
	}{
		"crash loop": {alive: func(h *host) func(string, int) bool {
			return func(v string, n int) bool {
				if v == "1.1.0" && n > 10 {
					h.mainPID++ // systemd restarted the crashed daemon
				}
				return true
			}
		}, detail: "restarted after its reconnect"},
		// The heartbeat stops right after the reconnect; it goes stale
		// (HeartbeatStale) inside the stable window.
		"connection lost": {alive: func(*host) func(string, int) bool {
			return func(v string, n int) bool { return v != "1.1.0" || n < 3 }
		}, detail: "lost its panel connection"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t)
			h.alive = tc.alive(h)
			c, _ := h.submit("1.1.0")
			o := h.result(c).GetUpdateDaemon()
			if o.GetPhaseReached() != phaseRolledBack || o.GetFailedPhase() != phaseChecking || !strings.Contains(o.GetDetail(), tc.detail) || h.installed != "1.0.0" {
				t.Fatalf("outcome %v, installed %s", o, h.installed)
			}
			// TASK-0291: the doctor passed the daemon at its reconnect (it
			// was ready); the crash or the lost connection after that still
			// rolled it back, and the final doctor never judged it.
			if h.called(Halvod) != 1 {
				t.Fatalf("doctor runs %d, want only the readiness check", h.called(Halvod))
			}
			if st := h.state(); st.ReadyAt.IsZero() || st.ReadyAt.Before(st.RestartedAt) {
				t.Fatalf("ready at %s, restarted at %s: the daemon was never ready", st.ReadyAt, st.RestartedAt)
			}
		})
	}
}

// TASK-0284: a healthy daemon is judged once it has stayed connected for
// StableWindow after its reconnect, not at the end of the 5-minute window;
// a late reconnect still gets the whole stable window.
// AC: SPEC-0012 AC-05
func TestHealthyDaemonIsJudgedAfterTheStableWindow(t *testing.T) {
	for name, tc := range map[string]struct {
		lateBy time.Duration // reconnect this long after the restart
	}{
		"reconnect at once":            {},
		"reconnect late in the window": {lateBy: CheckTimeout - 10*time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t)
			if tc.lateBy > 0 {
				// The new daemon connects only lateBy after its restart.
				var restartedAt time.Time
				connected := false
				h.reconnect = func(v string) bool {
					if v != "1.1.0" {
						return true
					}
					if restartedAt.IsZero() {
						restartedAt = h.clock.Now()
					}
					return h.clock.Now().Sub(restartedAt) >= tc.lateBy
				}
				h.alive = func(v string, _ int) bool {
					if v == "1.1.0" && !connected {
						connected = true
						h.daemon.Connected(t.Context())
					}
					return true
				}
			}
			c, _ := h.submit("1.1.0")
			o := h.result(c).GetUpdateDaemon()
			if o.GetPhaseReached() != phaseSucceeded || h.installed != "1.1.0" {
				t.Fatalf("outcome %v, installed %s", o, h.installed)
			}
			st := h.state()
			r, err := h.dir.LoadReconnect()
			if err != nil || r == nil {
				t.Fatalf("reconnect marker %v, %v", r, err)
			}
			took := st.UpdatedAt.Sub(st.RestartedAt)
			if took < tc.lateBy+StableWindow || took > tc.lateBy+StableWindow+10*time.Second {
				t.Fatalf("judged %s after the restart, want %s + the stable window %s", took, tc.lateBy, StableWindow)
			}
			if tc.lateBy == 0 && !st.UpdatedAt.Before(st.CheckDeadline) {
				t.Fatalf("judged at %s, not before the window's end %s", st.UpdatedAt, st.CheckDeadline)
			}
			// TASK-0291: the doctor runs at the reconnect (readiness) and
			// again at the end of the stable window.
			if h.called(Halvod) != 2 {
				t.Fatalf("doctor runs %d, want 2", h.called(Halvod))
			}
			if ready := st.ReadyAt.Sub(r.At); st.ReadyAt.IsZero() || ready < 0 || ready > 5*time.Second {
				t.Fatalf("ready %s after the reconnect, want within 5s", ready)
			}
		})
	}
}

// Review L7: a doctor that exits 0 without a report does not pass.
// AC: SPEC-0012 AC-05
func TestDoctorNeedsAReport(t *testing.T) {
	h := newHost(t)
	h.doctorOut = func(v string) []byte {
		if v == "1.1.0" {
			return []byte("panic: boom")
		}
		return []byte(`{"checks":[{"id":"docker","status":"ok"}]}`)
	}
	c, _ := h.submit("1.1.0")
	if o := h.result(c).GetUpdateDaemon(); o.GetPhaseReached() != phaseRolledBack || !strings.Contains(o.GetDetail(), "no report") {
		t.Fatalf("outcome %v", o)
	}
}

// Review M4: dpkg lock contention is waited out with backoff, for the
// install and for the rollback.
func TestDpkgLockIsRetried(t *testing.T) {
	h := newHost(t)
	locked := 0
	h.dpkgHook = func(string) ([]byte, error) {
		if locked < 3 {
			locked++
			return []byte("dpkg: error: dpkg frontend lock was locked by another process with pid 4711"), exitErr(2)
		}
		return nil, nil
	}
	c, _ := h.submit("1.1.0")
	if o := h.result(c).GetUpdateDaemon(); o.GetPhaseReached() != phaseSucceeded {
		t.Fatalf("outcome %v", o)
	}
	if n := h.called("dpkg --force-confold --install " + h.dir.StagingPath("")); n != 4 {
		t.Fatalf("%d installs", n)
	}

	// A lock held past LockWait during the install changes nothing: the
	// run fails at INSTALLING without a rollback.
	h = newHost(t)
	h.dpkgHook = func(string) ([]byte, error) {
		return []byte("dpkg: error: dpkg frontend lock was locked by another process"), exitErr(2)
	}
	c, _ = h.submit("1.1.0")
	if o := h.result(c).GetUpdateDaemon(); o.GetPhaseReached() != phaseInstalling || h.installed != "1.0.0" || h.called("systemctl restart") != 0 {
		t.Fatalf("outcome %v", o)
	}

	// The rollback waits for the lock too.
	h = newHost(t)
	h.reconnect = func(v string) bool { return v != "1.1.0" }
	rollbackLocked := 0
	h.dpkgHook = func(path string) ([]byte, error) {
		if strings.HasPrefix(path, h.dir.cachePath("")) && rollbackLocked < 2 {
			rollbackLocked++
			return []byte("dpkg: error: dpkg status database is locked by another process"), exitErr(2)
		}
		return nil, nil
	}
	c, _ = h.submit("1.1.0")
	if o := h.result(c).GetUpdateDaemon(); o.GetPhaseReached() != phaseRolledBack || h.installed != "1.0.0" {
		t.Fatalf("rollback: %v", o)
	}
}

// Review M2: a swap interrupted after the package changed (reboot, killed
// updater) is resumed by the persistent resume unit: the daemon that comes
// up starts it, and the resumed updater judges the new daemon from a fresh
// restart or rolls back.
func TestResumeAfterAnInterruptedSwap(t *testing.T) {
	interrupted := func(t *testing.T, installed, status string, phase daemonv1.UpdatePhase) (*host, *daemonv1.Command) {
		h := newHost(t)
		h.apply = false
		c, _ := h.submit("1.1.0")
		st := h.state()
		// What the updater left behind when the host went down.
		st.setPhase(phase)
		st.PackageChanged = true
		if err := h.dir.Save(st); err != nil {
			t.Fatal(err)
		}
		u := &updater{o: h.applyOptions(st.RunID), run: st, tools: t.Context()}
		if err := u.installResumeUnit(); err != nil {
			t.Fatal(err)
		}
		h.installed, h.status = installed, status
		return h, c
	}
	t.Run("checking, new package installed", func(t *testing.T) {
		h, c := interrupted(t, "1.1.0", "ii", phaseChecking)
		unit, err := os.ReadFile(filepath.Join(h.unitDir, ResumeUnit))
		if err != nil || !strings.Contains(string(unit), h.dir.StagingPath(h.state().Updater)+" update apply --update-dir "+h.dir.Path()+" --run-id "+c.GetUpdateDaemon().GetRunId()+" --resume") ||
			!strings.Contains(string(unit), "WantedBy=multi-user.target") || !strings.Contains(string(unit), "KillMode=mixed") {
			t.Fatalf("resume unit %s %v", unit, err)
		}
		// The daemon that boots finds the updater gone and starts the
		// resume unit instead of settling an unjudged version.
		h.daemon = h.newDaemon("1.1.0")
		h.daemon.Poll(t.Context())
		if st := h.state(); st.Done || h.called("systemctl start --no-block "+ResumeUnit) != 1 {
			t.Fatalf("state %+v, calls %q", st, h.Calls())
		}
		o := h.applyOptions(c.GetUpdateDaemon().GetRunId())
		o.Resume = true
		h.unitActive = true
		if err = Apply(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		h.unitActive = false
		res := h.result(c)
		if res.GetUpdateDaemon().GetPhaseReached() != phaseSucceeded || h.called("systemctl restart halvod.service") != 1 {
			t.Fatalf("result %v, calls %q", res, h.Calls())
		}
		if st := h.state(); st.Resumes != 1 {
			t.Fatalf("resumes %d", st.Resumes)
		}
		if _, err = os.Stat(filepath.Join(h.unitDir, ResumeUnit)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the resume unit stayed: %v", err)
		}
		// A resume after the result only removes the unit.
		if err = Apply(t.Context(), o); err != nil {
			t.Fatalf("resume of a finished run: %v", err)
		}
	})
	t.Run("installing, half installed", func(t *testing.T) {
		h, c := interrupted(t, "1.1.0", "iU", phaseInstalling)
		o := h.applyOptions(c.GetUpdateDaemon().GetRunId())
		o.Resume = true
		h.dpkgHook = func(string) ([]byte, error) { h.status = ""; return nil, nil }
		if err := Apply(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		if r := h.result(c).GetUpdateDaemon(); r.GetPhaseReached() != phaseRolledBack || r.GetFailedPhase() != phaseInstalling || h.installed != "1.0.0" {
			t.Fatalf("outcome %v installed %s", r, h.installed)
		}
	})
	t.Run("rolling back", func(t *testing.T) {
		h, c := interrupted(t, "1.1.0", "ii", daemonv1.UpdatePhase_UPDATE_PHASE_ROLLING_BACK)
		st := h.state()
		st.FailedPhase, st.Code, st.Detail = phaseChecking.String(), "internal", "did not reconnect"
		if err := h.dir.Save(st); err != nil {
			t.Fatal(err)
		}
		o := h.applyOptions(c.GetUpdateDaemon().GetRunId())
		o.Resume = true
		if err := Apply(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		if r := h.result(c).GetUpdateDaemon(); r.GetPhaseReached() != phaseRolledBack || r.GetFailedPhase() != phaseChecking || h.installed != "1.0.0" {
			t.Fatalf("outcome %v", r)
		}
	})
	t.Run("boot loop", func(t *testing.T) {
		h, c := interrupted(t, "1.1.0", "ii", phaseChecking)
		st := h.state()
		st.Resumes = MaxResumes
		if err := h.dir.Save(st); err != nil {
			t.Fatal(err)
		}
		// The daemon no longer resumes; it would settle. The unit itself
		// rolls back.
		o := h.applyOptions(c.GetUpdateDaemon().GetRunId())
		o.Resume = true
		if err := Apply(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		if r := h.result(c).GetUpdateDaemon(); r.GetPhaseReached() != phaseRolledBack || !strings.Contains(r.GetDetail(), "interrupted 3 times") {
			t.Fatalf("outcome %v", r)
		}
	})
}
