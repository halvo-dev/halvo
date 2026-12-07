package selfupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/release"
)

// MinCheckTimeout bounds a configured check window from below.
const MinCheckTimeout = 5 * time.Second

// Updater bounds (SPEC-0012 D16; review M2–M4).
const (
	// ResumeUnit is the persistent unit that resumes a swap after a reboot
	// or a killed updater; it exists only while a package swap is open.
	ResumeUnit = "halvod-update-resume.service"
	// MaxResumes bounds the resumes of one run (a boot loop ends in a
	// rollback, then ROLLBACK_FAILED).
	MaxResumes = 3
	// LockWait bounds the wait for the dpkg lock (unattended-upgrades).
	LockWait = 10 * time.Minute
	// HeartbeatStale is how old the daemon's reconnect heartbeat may be
	// while the check window runs.
	HeartbeatStale = 20 * time.Second
	// StableWindow is how long the new daemon must stay connected, active
	// and on the same main process after its reconnect before the doctor
	// judges it (review M3; TASK-0284). It is longer than HeartbeatStale, so
	// a connection lost right after the reconnect is seen, and covers
	// several crash-and-restart cycles of halvod.service (RestartSec=5s).
	// A check window shorter than it (tests) uses the window instead.
	StableWindow = 30 * time.Second
	// PackageName is the daemon's package.
	PackageName = "halvod"
)

// ApplyOptions configures the updater (`halvod update apply`).
type ApplyOptions struct {
	Dir   *Dir
	RunID string
	// Resume takes over a run whose swap was interrupted (the resume unit,
	// review M2).
	Resume bool
	// Verifier defaults to release.NewBuiltinVerifier: the keys of the
	// known-good binary the updater is a copy of.
	Verifier func() (*release.Verifier, error)
	System   System
	Platform Platform
	// Halvod is the installed daemon binary judged by `doctor --quick`;
	// DaemonUnit the unit restarted.
	Halvod, DaemonUnit string
	// UnitDir holds the resume unit (default /etc/systemd/system).
	UnitDir string
	Now     func() time.Time
	// After waits between checks (time.After by default); Poll is the
	// interval (2 s).
	After  func(time.Duration) <-chan time.Time
	Poll   time.Duration
	Logger *slog.Logger
}

type updater struct {
	o   ApplyOptions
	run *RunState
	// tools runs dpkg and systemctl: never canceled, so a SIGTERM to the
	// updater cannot kill dpkg mid-install or the rollback (review M1);
	// the per-tool timeout of ExecSystem still applies.
	tools context.Context
}

// Apply runs one staged run to its result: re-verify, install, restart,
// judge, and roll back on failure (SPEC-0012 D16, D34, D48). It returns an
// error only when the run cannot be taken over at all (wrong run, not
// staged, unreadable state); every other outcome is written to the state.
// ctx only cuts the check window short; install, restart and rollback run
// to their end.
func Apply(ctx context.Context, o ApplyOptions) error {
	if o.Dir == nil || o.System == nil {
		return errors.New("selfupdate: Dir and System are required")
	}
	if o.Verifier == nil {
		o.Verifier = func() (*release.Verifier, error) { return release.NewBuiltinVerifier() }
	}
	if o.Halvod == "" {
		o.Halvod = Halvod
	}
	if o.DaemonUnit == "" {
		o.DaemonUnit = DaemonUnit
	}
	if o.UnitDir == "" {
		o.UnitDir = "/etc/systemd/system"
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.After == nil {
		o.After = func(d time.Duration) <-chan time.Time {
			t := time.NewTimer(d)
			return t.C
		}
	}
	if o.Poll <= 0 {
		o.Poll = 2 * time.Second
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	run, err := o.Dir.Load()
	if err != nil {
		return err
	}
	if run == nil || run.RunID != o.RunID {
		return fmt.Errorf("selfupdate: no run %s in the update state", o.RunID)
	}
	u := &updater{o: o, run: run, tools: context.WithoutCancel(ctx)}
	if o.Resume {
		return u.resume(ctx)
	}
	if run.Done || run.phase() != daemonv1.UpdatePhase_UPDATE_PHASE_STAGED || run.Artifact == "" || run.Previous == "" {
		return fmt.Errorf("selfupdate: run %s is not staged (phase %s)", o.RunID, run.Phase)
	}
	u.apply(ctx)
	return nil
}

func (u *updater) save(p daemonv1.UpdatePhase) {
	u.run.setPhase(p)
	u.run.UpdatedAt = u.o.Now()
	if err := u.o.Dir.Save(u.run); err != nil {
		u.o.Logger.Error("daemon update state not saved", "run_id", u.run.RunID, "phase", p.String(), "error", err.Error())
	}
}

func (u *updater) apply(ctx context.Context) {
	installing := daemonv1.UpdatePhase_UPDATE_PHASE_INSTALLING
	u.save(installing)
	path, f := u.verifyStaged()
	if f != nil {
		// Nothing changed yet: the running daemon stays; no rollback.
		u.finish(installing, f.code, f.err)
		return
	}
	// M2: from here on a reboot or a killed updater resumes the run.
	if err := u.installResumeUnit(); err != nil {
		u.finish(installing, string(apierrors.Internal), fmt.Errorf("resume unit: %w", err))
		return
	}
	u.run.PackageChanged = true
	u.save(installing)
	if err := u.dpkgInstall(path); err != nil {
		if v, ok := u.installedPackage(); ok && v == u.run.FromVersion {
			// M4: dpkg changed nothing (the previous package is still
			// installed and configured): no rollback is needed.
			u.run.PackageChanged = false
			u.finish(installing, string(apierrors.Internal), err)
			return
		}
		u.rollback(installing, apierrors.Internal, err)
		return
	}
	u.run.InstalledAt = u.o.Now()
	u.restartAndCheck(ctx)
}

// restartAndCheck restarts the daemon on the new package and judges it.
func (u *updater) restartAndCheck(ctx context.Context) {
	restarting := daemonv1.UpdatePhase_UPDATE_PHASE_RESTARTING
	u.run.RestartedAt = u.o.Now()
	u.save(restarting)
	if out, err := u.o.System.Run(u.tools, "systemctl", "restart", u.o.DaemonUnit); err != nil {
		u.rollback(restarting, apierrors.Internal, toolErr(err, out))
		return
	}
	checking := daemonv1.UpdatePhase_UPDATE_PHASE_CHECKING
	u.run.CheckDeadline = u.o.Now().Add(u.checkTimeout())
	u.save(checking)
	if err := u.check(ctx); err != nil {
		u.rollback(checking, apierrors.Internal, err)
		return
	}
	u.keepNew()
	u.run.InstalledVersion = u.run.Version
	u.finish(daemonv1.UpdatePhase_UPDATE_PHASE_SUCCEEDED, "", nil)
}

func (u *updater) checkTimeout() time.Duration {
	timeout := time.Duration(u.run.CheckTimeout)
	if timeout <= 0 || timeout > CheckTimeout {
		timeout = CheckTimeout
	}
	return max(timeout, MinCheckTimeout)
}

// stableWindow is StableWindow, or the check window when that is shorter.
func (u *updater) stableWindow() time.Duration {
	return min(StableWindow, u.checkTimeout())
}

// resume takes over an interrupted swap (review M2): a rollback in progress
// is redone; an install or check in progress is judged again from a fresh
// restart when the new package is installed and configured, and rolled back
// otherwise. A finished run only removes the resume unit.
func (u *updater) resume(ctx context.Context) error {
	run := u.run
	if run.Done {
		u.removeResumeUnit()
		return nil
	}
	p := run.phase()
	switch p {
	case daemonv1.UpdatePhase_UPDATE_PHASE_INSTALLING, daemonv1.UpdatePhase_UPDATE_PHASE_RESTARTING,
		daemonv1.UpdatePhase_UPDATE_PHASE_CHECKING, daemonv1.UpdatePhase_UPDATE_PHASE_ROLLING_BACK:
	default:
		return fmt.Errorf("selfupdate: run %s cannot be resumed (phase %s)", run.RunID, run.Phase)
	}
	if !run.PackageChanged {
		// The package never changed: nothing to judge or undo.
		u.finish(p, string(apierrors.Internal), errors.New("the updater was interrupted before the install"))
		return nil
	}
	run.Resumes++
	u.o.Logger.Warn("daemon update resumed after an interruption", "run_id", run.RunID, "phase", p.String(), "resume", run.Resumes)
	if run.Resumes > MaxResumes {
		if p == daemonv1.UpdatePhase_UPDATE_PHASE_ROLLING_BACK {
			u.rollbackFailed(fmt.Errorf("interrupted %d times", run.Resumes-1))
			return nil
		}
		u.rollback(p, apierrors.Internal, fmt.Errorf("the swap was interrupted %d times", run.Resumes-1))
		return nil
	}
	u.save(p)
	if p == daemonv1.UpdatePhase_UPDATE_PHASE_ROLLING_BACK {
		u.rollback(daemonv1.UpdatePhase(daemonv1.UpdatePhase_value[run.FailedPhase]), apierrors.Code(run.Code), errors.New(run.Detail+" (resumed)"))
		return nil
	}
	if v, ok := u.installedPackage(); !ok || v != run.Version {
		u.rollback(p, apierrors.Internal, fmt.Errorf("the swap was interrupted in %s; the installed package is %q", p, v))
		return nil
	}
	u.restartAndCheck(ctx)
	return nil
}

// dpkgLocked reports dpkg's lock contention messages (review M4).
func dpkgLocked(out []byte) bool {
	s := strings.ToLower(string(out))
	return strings.Contains(s, "lock was locked") || strings.Contains(s, "database is locked") ||
		strings.Contains(s, "frontend lock") || strings.Contains(s, "could not get lock")
}

// dpkgInstall installs path, waiting with backoff while another process
// holds the dpkg lock (at most LockWait); the contention itself is never a
// failure of the package.
func (u *updater) dpkgInstall(path string) error {
	start := u.o.Now()
	retry := backoff.New(2*time.Second, 30*time.Second)
	for {
		out, err := u.o.System.Run(u.tools, "dpkg", "--force-confold", "--install", path)
		if err == nil {
			return nil
		}
		if !dpkgLocked(out) || u.o.Now().Sub(start) >= LockWait {
			return toolErr(err, out)
		}
		delay := retry.Next()
		u.o.Logger.Info("dpkg is locked by another process; waiting", "run_id", u.run.RunID, "retry_in", delay.String())
		<-u.o.After(delay)
	}
}

// installedPackage is the installed and configured version of the daemon
// package ("", false if it is missing or half-installed).
func (u *updater) installedPackage() (string, bool) {
	out, err := u.o.System.Run(u.tools, "dpkg-query", "--show", "--showformat=${Version} ${db:Status-Abbrev}", PackageName)
	if err != nil {
		return "", false
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return "", false
	}
	return fields[0], fields[1] == "ii"
}

// resumeUnit is the persistent unit file that resumes this run: it runs the
// staged known-good updater (D34), never the installed halvod.
func (u *updater) resumeUnit() string {
	return "[Unit]\nDescription=Halvo daemon update recovery " + u.run.RunID + "\n" +
		"After=network-online.target docker.service\nWants=network-online.target\n\n" +
		"[Service]\nType=exec\nKillMode=mixed\nTimeoutStopSec=1200\n" +
		"ExecStart=" + u.o.Dir.StagingPath(u.run.Updater) + " update apply --update-dir " + u.o.Dir.Path() + " --run-id " + u.run.RunID + " --resume\n\n" +
		"[Install]\nWantedBy=multi-user.target\n"
}

func (u *updater) installResumeUnit() error {
	dir, err := os.OpenRoot(u.o.UnitDir)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if err = writeAtomic(dir, ResumeUnit, []byte(u.resumeUnit()), 0o644); err != nil {
		return err
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", ResumeUnit}} {
		if out, err := u.o.System.Run(u.tools, "systemctl", args...); err != nil {
			return toolErr(err, out)
		}
	}
	return nil
}

func (u *updater) removeResumeUnit() {
	_, _ = u.o.System.Run(u.tools, "systemctl", "disable", ResumeUnit)
	if dir, err := os.OpenRoot(u.o.UnitDir); err == nil {
		if err = dir.Remove(ResumeUnit); err != nil && !errors.Is(err, fs.ErrNotExist) {
			u.o.Logger.Warn("daemon update resume unit not removed", "error", err.Error())
		}
		_ = dir.Close()
	}
	_, _ = u.o.System.Run(u.tools, "systemctl", "daemon-reload")
}

// verifyStaged re-verifies index, manifest and the staged package with the
// known-good keys and calls CheckIndexFresh last, immediately before the
// install (D48(1)); it returns the staged package path for dpkg.
func (u *updater) verifyStaged() (string, *failure) {
	p := daemonv1.UpdatePhase_UPDATE_PHASE_INSTALLING
	d, run := u.o.Dir, u.run
	v, err := u.o.Verifier()
	if err != nil {
		return "", verifierFailure(p, err)
	}
	sf, err := d.IndexState()
	if err != nil {
		return "", fail(p, apierrors.UpdateStateFailed, err)
	}
	state, err := sf.Load()
	if err != nil {
		return "", fail(p, apierrors.UpdateStateFailed, err)
	}
	read := func(name string, limit int64) []byte {
		if err != nil {
			return nil
		}
		var b []byte
		b, err = readRegular(d.staging, run.RunID+name, limit)
		return b
	}
	idx, idxSigs := read(".index.json", release.MaxIndexBytes), read(".index.json.sigs", maxSigsBytes)
	man, manSigs := read(".manifest.json", release.MaxManifestBytes), read(".manifest.json.sigs", maxSigsBytes)
	if err != nil {
		return "", fail(p, apierrors.Internal, err)
	}
	vi, err := v.VerifyIndex(idx, idxSigs, release.IndexCheck{Channel: run.Channel, LastIssuedAt: state.LastIssuedAt(run.Channel)})
	if err != nil {
		return "", verifierFailure(p, err)
	}
	m, err := v.VerifyManifest(man, manSigs, vi, release.ManifestCheck{Version: run.Version, Installed: run.FromVersion})
	if err != nil {
		return "", verifierFailure(p, err)
	}
	art, ok := SelectArtifact(m, u.o.Platform)
	if !ok {
		return "", fail(p, apierrors.UpdateUnsupportedPlatform, errors.New("no package for this platform"))
	}
	fi, err := d.staging.Lstat(run.Artifact)
	if err != nil {
		return "", fail(p, apierrors.Internal, err)
	}
	if !fi.Mode().IsRegular() {
		return "", fail(p, apierrors.ReleaseSignatureInvalid, errors.New("the staged package is not a regular file"))
	}
	f, err := d.staging.OpenFile(run.Artifact, os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return "", fail(p, apierrors.Internal, err)
	}
	err = release.VerifyArtifact(f, art)
	_ = f.Close()
	if err != nil {
		return "", verifierFailure(p, err)
	}
	if err = v.CheckIndexFresh(vi); err != nil {
		return "", verifierFailure(p, err)
	}
	return d.StagingPath(run.Artifact), nil
}

// check judges the new daemon (D16; review M3, L7): it must reconnect with
// the new version (the marker) within the check window and pass `halvod
// doctor --quick --json` right then (readiness, TASK-0291), then keep
// heartbeating, keep the same main process (no restart, no crash loop) and
// stay active for the stable window after its reconnect; then the doctor
// must pass once more. A healthy daemon is judged as soon as its stable
// window ends (TASK-0284): the check window bounds the reconnect, it is not
// a wait.
func (u *updater) check(ctx context.Context) error {
	start := u.o.Now()
	stable := u.stableWindow()
	var reconnectedAt time.Time
	var pid, restarts string
	for {
		now := u.o.Now()
		r, _ := u.o.Dir.LoadReconnect()
		fresh := r != nil && r.RunID == u.run.RunID && r.Version == u.run.Version && !r.Seen.Before(start) && now.Sub(r.Seen) <= HeartbeatStale
		state, mainPID, nRestarts := u.daemonUnit()
		switch {
		case reconnectedAt.IsZero() && fresh && state == "active":
			reconnectedAt, pid, restarts = now, mainPID, nRestarts
			// TASK-0291: readiness. The doctor judges the new daemon right
			// at its reconnect (a broken one is rolled back within seconds);
			// the stable window then keeps watching it and the doctor runs
			// again at its end.
			if err := u.doctor(); err != nil {
				return err
			}
			u.run.ReadyAt = u.o.Now()
			u.save(daemonv1.UpdatePhase_UPDATE_PHASE_CHECKING)
			u.o.Logger.Info("daemon update: the new daemon is ready; watching it for the stable window", "run_id", u.run.RunID, "window", stable.String())
			continue
		case !reconnectedAt.IsZero() && state != "active":
			return fmt.Errorf("the new daemon stopped after its reconnect (%s)", state)
		case !reconnectedAt.IsZero() && (mainPID != pid || nRestarts != restarts):
			return errors.New("the new daemon restarted after its reconnect")
		case !reconnectedAt.IsZero() && !fresh:
			return errors.New("the new daemon lost its panel connection after its reconnect")
		}
		if reconnectedAt.IsZero() && !now.Before(u.run.CheckDeadline) {
			return fmt.Errorf("the new daemon did not reconnect within %s", u.checkTimeout())
		}
		if !reconnectedAt.IsZero() && now.Sub(reconnectedAt) >= stable {
			return u.doctor()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the check was interrupted: %w", ctx.Err())
		case <-u.o.After(u.o.Poll):
		}
	}
}

// daemonUnit reads ActiveState, MainPID and NRestarts of the daemon unit.
func (u *updater) daemonUnit() (state, pid, restarts string) {
	out, err := u.o.System.Run(u.tools, "systemctl", "show", "--property=ActiveState", "--property=MainPID", "--property=NRestarts", u.o.DaemonUnit)
	if err != nil {
		return "unknown", "", ""
	}
	for _, line := range strings.Split(string(out), "\n") {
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

// doctor runs `halvod doctor --quick --json` and passes only on a parsed
// report without a failed check (an early exit of a broken binary never
// passes, review L7).
func (u *updater) doctor() error {
	args := append([]string{"doctor", "--quick", "--json"}, u.run.DaemonArgs...)
	out, err := u.o.System.Run(u.tools, u.o.Halvod, args...)
	if code := exitCode(err); code != 0 && code != 1 {
		return toolErr(fmt.Errorf("halvod doctor --quick: %w", err), out)
	}
	var report struct {
		Checks []struct {
			ID, Status, Detail string
		} `json:"checks"`
	}
	i := bytes.IndexByte(out, '{')
	if i < 0 || json.NewDecoder(bytes.NewReader(out[i:])).Decode(&report) != nil || len(report.Checks) == 0 {
		return toolErr(errors.New("halvod doctor --quick printed no report"), out)
	}
	for _, c := range report.Checks {
		if c.Status == "failed" {
			return fmt.Errorf("halvod doctor --quick: %s failed (%s)", c.ID, c.Detail)
		}
	}
	return nil
}

// rollback reinstalls the re-verified previous package and restarts the
// daemon (D16, D29); it runs on the never-canceled tool context (M1).
func (u *updater) rollback(failed daemonv1.UpdatePhase, code apierrors.Code, cause error) {
	u.o.Logger.Warn("daemon update failed; rolling back", "run_id", u.run.RunID, "phase", failed.String(), "error", cause.Error())
	u.run.FailedPhase, u.run.Code, u.run.Detail = failed.String(), string(code), redact(cause.Error())
	u.save(daemonv1.UpdatePhase_UPDATE_PHASE_ROLLING_BACK)
	v, err := u.o.Verifier()
	if err != nil {
		u.rollbackFailed(fmt.Errorf("release keys: %w", err))
		return
	}
	f, path, err := u.o.Dir.cacheVerify(v, u.run.Previous, u.o.Platform)
	if err != nil {
		u.rollbackFailed(fmt.Errorf("the cached package of %s failed verification: %w", u.run.Previous, err))
		return
	}
	_ = f.Close()
	if err = u.dpkgInstall(path); err != nil {
		if installed, ok := u.installedPackage(); !ok || installed != u.run.Previous {
			u.rollbackFailed(err)
			return
		}
		// dpkg failed but the previous package is installed and configured.
	}
	if out, err := u.o.System.Run(u.tools, "systemctl", "restart", u.o.DaemonUnit); err != nil {
		u.rollbackFailed(toolErr(err, out))
		return
	}
	u.run.InstalledVersion = u.run.FromVersion
	u.run.Done = true
	u.save(daemonv1.UpdatePhase_UPDATE_PHASE_ROLLED_BACK)
	u.removeResumeUnit()
	u.o.Dir.clearStaging(u.run.Updater)
	u.o.Logger.Info("daemon update rolled back", "run_id", u.run.RunID, "version", u.run.FromVersion)
}

// rollbackFailed settles ROLLBACK_FAILED with the version actually
// installed (review L5); the resume unit stays only while resumes remain.
func (u *updater) rollbackFailed(err error) {
	u.o.Logger.Error("daemon update rollback failed", "run_id", u.run.RunID, "error", err.Error())
	u.run.Detail = redact(u.run.Detail + "; rollback: " + err.Error())
	u.run.InstalledVersion = u.run.Version
	if v, ok := u.installedPackage(); ok {
		u.run.InstalledVersion = v
	} else if v != "" {
		u.run.InstalledVersion = v + " (not configured)"
	}
	u.run.Done = true
	u.save(daemonv1.UpdatePhase_UPDATE_PHASE_ROLLBACK_FAILED)
	u.removeResumeUnit()
}

// finish ends a run without a rollback (success, or a failure before the
// package changed).
func (u *updater) finish(p daemonv1.UpdatePhase, code string, cause error) {
	u.run.Done, u.run.Code = true, code
	if cause != nil {
		u.run.FailedPhase, u.run.Detail = p.String(), redact(cause.Error())
		u.run.InstalledVersion = u.run.FromVersion
	}
	u.save(p)
	u.removeResumeUnit()
	u.o.Dir.clearStaging(u.run.Updater)
	if cause != nil {
		u.o.Logger.Warn("daemon update failed before the install", "run_id", u.run.RunID, "error_code", code, "error", cause.Error())
	} else {
		u.o.Logger.Info("daemon update succeeded", "run_id", u.run.RunID, "version", u.run.Version)
	}
}

// keepNew moves the verified new package with its manifest into the cache
// (the next run's rollback package) and prunes the cache.
func (u *updater) keepNew() {
	d, run := u.o.Dir, u.run
	man, err := readRegular(d.staging, run.RunID+".manifest.json", release.MaxManifestBytes)
	var sigs []byte
	if err == nil {
		sigs, err = readRegular(d.staging, run.RunID+".manifest.json.sigs", maxSigsBytes)
	}
	if err == nil {
		err = writeAtomic(d.cache, run.Version+".manifest.json", man, 0o600)
	}
	if err == nil {
		err = writeAtomic(d.cache, run.Version+".manifest.json.sigs", sigs, 0o600)
	}
	if err == nil {
		err = d.root.Rename(stagingName+"/"+run.Artifact, cacheName+"/"+run.Version+".deb")
	}
	if err == nil {
		err = syncDir(d.cache)
	}
	if err != nil {
		// The next run fetches the installed package again (ensureCached).
		u.o.Logger.Warn("daemon update: the new package was not cached", "run_id", run.RunID, "error", err.Error())
		return
	}
	d.pruneCache(run.Version, run.FromVersion)
}
