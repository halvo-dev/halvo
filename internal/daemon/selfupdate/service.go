package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Action is the journal action of UpdateDaemon.
const Action = "update-daemon"

// Bounds of a run (D15, D16).
const (
	// CheckTimeout bounds the reconnect after the restart (a deadline, not
	// a wait: a healthy daemon is judged StableWindow after its reconnect).
	CheckTimeout = 5 * time.Minute
	// RunWindow bounds the journaled command: the fetch (≤ 10 min), the
	// swap and the check, with margin; the panel's command TTL is 1 h.
	RunWindow = time.Hour
	// UnitCheckInterval is how often an open, updater-owned run checks that
	// the updater unit still runs.
	UnitCheckInterval = 10 * time.Second
	// StaleRun settles an updater-owned run whose state has not changed for
	// this long, whatever systemctl says.
	StaleRun = 30 * time.Minute
	// SampleInterval is the UpdateStatus rate limit (≤ 1/s per run).
	SampleInterval = time.Second
	// HeartbeatInterval is how often a connected target daemon refreshes
	// the reconnect marker during the check window.
	HeartbeatInterval = 5 * time.Second
	maxUpdaterBytes   = release.MaxArtifactBytes
)

// Journal is the daemon's command journal (*store.Store).
type Journal interface {
	Accept(ctx context.Context, c *store.Command, expires time.Time) (*store.Command, bool, error)
	Command(ctx context.Context, id string) (*store.Command, error)
	Commit(ctx context.Context, server *store.Server, commands []*store.Command, event *daemonv1.ServerStateChanged) error
}

// Options configures the daemon side.
type Options struct {
	Dir     *Dir
	Journal Journal
	// Fetcher reaches --release-url; nil refuses updates (internal) with
	// FetcherErr as the detail.
	Fetcher    *Fetcher
	FetcherErr error
	// Verifier defaults to release.NewBuiltinVerifier.
	Verifier func() (*release.Verifier, error)
	System   System
	Platform Platform
	// Installed is this binary's version without the leading v.
	Installed string
	// SelfExe is the running binary the updater is copied from (D34);
	// default /proc/self/exe.
	SelfExe string
	// DaemonArgs are the flags of `halvod run`, passed to `halvod doctor
	// --quick` by the updater.
	DaemonArgs []string
	// CheckTimeout defaults to CheckTimeout (5 min).
	CheckTimeout time.Duration
	// UnitDir holds the updater's resume unit (default /etc/systemd/system).
	UnitDir string
	// Wake asks the link to flush (Reports); nil does nothing.
	Wake func()
	// PrestageDelay and PrestageInterval schedule the pre-staging of the
	// latest release (TASK-0291); a negative interval turns it off.
	PrestageDelay, PrestageInterval time.Duration
	// Disabled is the operator's --self-update disabled (TASK-0317): no
	// pre-staging and every UpdateDaemon is refused (feature_unavailable).
	// Recovery and settlement of a run started before still work.
	Disabled bool
	// FreeBytes is the free space of a file system (statfs by default).
	FreeBytes func(path string) (uint64, error)
	Now       func() time.Time
	Tick      time.Duration
	Logger    *slog.Logger
}

// Service is the daemon side of the self-update.
type Service struct {
	o Options

	submitMu sync.Mutex
	settleMu sync.Mutex
	mu       sync.Mutex
	active   string // the run this process stages
	sample   *daemonv1.UpdateStatus
	sent     *daemonv1.UpdateStatus
	sentAt   time.Time
	wokeAt   time.Time
	unitAt   time.Time
	settled  map[string]bool
	// The panel link and the reconnect heartbeat (review M3).
	connected   bool
	connectedAt time.Time
	beatAt      time.Time
	loggedAt    time.Time
	// prestaging is closed when the running pre-stage ends (TASK-0291).
	prestaging     chan struct{}
	prestageCancel context.CancelFunc

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	// savedHook runs after Submit wrote a new run's state (tests only).
	savedHook func()
}

// New returns the daemon side; Run must be started for settlement.
func New(o Options) (*Service, error) {
	if o.Dir == nil || o.Journal == nil || o.System == nil {
		return nil, errors.New("selfupdate: Dir, Journal and System are required")
	}
	if o.Verifier == nil {
		o.Verifier = func() (*release.Verifier, error) { return release.NewBuiltinVerifier() }
	}
	if o.SelfExe == "" {
		o.SelfExe = "/proc/self/exe"
	}
	if o.CheckTimeout <= 0 {
		o.CheckTimeout = CheckTimeout
	}
	if o.UnitDir == "" {
		o.UnitDir = "/etc/systemd/system"
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Tick <= 0 {
		o.Tick = time.Second
	}
	if o.PrestageDelay <= 0 {
		o.PrestageDelay = PrestageDelay
	}
	if o.PrestageInterval == 0 {
		o.PrestageInterval = PrestageInterval
	}
	if o.Disabled {
		o.PrestageInterval = -1
	}
	if o.FreeBytes == nil {
		o.FreeBytes = freeBytes
	}

	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	o.Installed = strings.TrimPrefix(o.Installed, "v")
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{o: o, settled: map[string]bool{}, ctx: ctx, cancel: cancel}, nil
}

// Close stops a staging run in progress and waits for it.
func (s *Service) Close() {
	s.cancel()
	s.wg.Wait()
}

// channelName maps the contract enum to a release channel.
func channelName(c daemonv1.ReleaseChannel) string {
	switch c {
	case daemonv1.ReleaseChannel_RELEASE_CHANNEL_STABLE:
		return release.ChannelStable
	case daemonv1.ReleaseChannel_RELEASE_CHANNEL_BETA:
		return release.ChannelBeta
	}
	return ""
}

// validVersion is a canonical SemVer without build metadata and without a
// leading v (the contract's ReleaseVersion).
func validVersion(s string) bool {
	v, err := release.ParseVersion(s)
	return err == nil && v.String() == s
}

// Submit accepts an UpdateDaemon command. It returns after the journal
// write: CommandAccepted while the run stages, or the journaled result of a
// refused or earlier delivered command.
func (s *Service) Submit(ctx context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	u := c.GetUpdateDaemon()
	if u == nil || !ids.Valid(ids.Command, c.GetCommandId()) || c.GetExpiresAt() == nil {
		return nil, runtime.Failure(string(apierrors.ValidationFailed))
	}
	s.submitMu.Lock()
	defer s.submitMu.Unlock()
	now := s.o.Now()
	expires := c.GetExpiresAt().AsTime()
	deadline := now.Add(RunWindow)
	if expires.Before(deadline) {
		deadline = expires
	}
	cmd, fresh, err := s.o.Journal.Accept(ctx, &store.Command{ID: c.GetCommandId(), Action: Action, ReceivedAt: now, ExecutionDeadline: deadline}, expires)
	if err != nil {
		return nil, err
	}
	if cmd.Action != Action {
		return nil, runtime.Failure(string(apierrors.ValidationFailed))
	}
	if !fresh {
		return report(cmd), nil
	}
	run := &RunState{RunID: u.GetRunId(), CommandID: cmd.ID, Version: u.GetVersion(), Channel: channelName(u.GetChannel()),
		FromVersion: s.o.Installed, StartedAt: now, UpdatedAt: now, CheckTimeout: Duration(s.o.CheckTimeout), DaemonArgs: s.o.DaemonArgs}
	run.setPhase(daemonv1.UpdatePhase_UPDATE_PHASE_FETCHING)
	if f := s.admit(run); f != nil {
		s.o.Logger.Warn("daemon update refused", "run_id", logID(run.RunID), "error_code", f.code)
		outcome := &daemonv1.UpdateDaemonOutcome{RunId: logID(run.RunID), FromVersion: s.o.Installed, ToVersion: s.o.Installed, Detail: redact(f.err.Error())}
		if err = s.commitResult(ctx, cmd, outcome, f.code); err != nil {
			return nil, err
		}
		return report(cmd), nil
	}
	// The run is this process's before its state exists, so Poll never
	// takes the fresh FETCHING state for an orphan of a restart.
	s.mu.Lock()
	s.active = run.RunID
	s.mu.Unlock()
	if err = s.o.Dir.Save(run); err != nil {
		s.mu.Lock()
		s.active = ""
		s.mu.Unlock()
		outcome := &daemonv1.UpdateDaemonOutcome{RunId: run.RunID, FromVersion: s.o.Installed, ToVersion: s.o.Installed, Detail: redact(err.Error())}
		if cerr := s.commitResult(ctx, cmd, outcome, string(apierrors.UpdateStateFailed)); cerr != nil {
			return nil, cerr
		}
		return report(cmd), nil
	}
	if s.savedHook != nil {
		s.savedHook()
	}
	s.mu.Lock()
	s.setSampleLocked(run)
	s.mu.Unlock()
	s.o.Logger.Info("daemon update accepted", "run_id", run.RunID, "version", run.Version, "channel", run.Channel)
	s.wg.Go(func() { s.drive(run) })
	return report(cmd), nil
}

// logID returns id if it is a valid run ID, else "" (never log a foreign
// value).
func logID(id string) string {
	if ids.Valid(ids.UpdateRun, id) {
		return id
	}
	return ""
}

// admit checks everything that refuses a run before it starts.
func (s *Service) admit(run *RunState) *failure {
	none := daemonv1.UpdatePhase_UPDATE_PHASE_UNSPECIFIED
	switch {
	case !ids.Valid(ids.UpdateRun, run.RunID):
		return fail(none, apierrors.ValidationFailed, errors.New("invalid run_id"))
	case run.Channel == "":
		return fail(none, apierrors.ValidationFailed, errors.New("channel must be stable or beta"))
	case !validVersion(run.Version):
		return fail(none, apierrors.ValidationFailed, errors.New("version must be a SemVer without build metadata and without a leading v"))
	}
	installed, err := release.ParseVersion(s.o.Installed)
	if err != nil {
		return fail(none, apierrors.ValidationFailed, fmt.Errorf("the installed halvod %q is not a release build", s.o.Installed))
	}
	if want, _ := release.ParseVersion(run.Version); want.Compare(installed) <= 0 {
		return fail(none, apierrors.ValidationFailed, fmt.Errorf("%s is not newer than the installed %s", run.Version, installed))
	}
	if s.o.Disabled {
		return fail(none, apierrors.FeatureUnavailable, errors.New("self-update is disabled on this node (HALVOD_SELF_UPDATE=disabled); update its packages by hand"))
	}
	if s.o.Platform.OS != "linux" {
		return fail(none, apierrors.UpdateUnsupportedPlatform, fmt.Errorf("self-update needs Linux with systemd, not %s", s.o.Platform.OS))
	}
	if _, err = s.o.Verifier(); err != nil {
		return verifierFailure(none, err)
	}
	if s.o.Fetcher == nil {
		detail := errors.New("no release source configured")
		if s.o.FetcherErr != nil {
			detail = s.o.FetcherErr
		}
		return fail(none, apierrors.Internal, detail)
	}
	s.mu.Lock()
	active := s.active
	s.mu.Unlock()
	if active != "" {
		return fail(none, apierrors.UpdateInProgress, fmt.Errorf("run %s is in progress", active))
	}
	open, err := s.o.Dir.Load()
	if err != nil {
		return fail(none, apierrors.UpdateStateFailed, err)
	}
	if open != nil && !open.Done {
		return fail(none, apierrors.UpdateInProgress, fmt.Errorf("run %s is in progress", open.RunID))
	}
	return nil
}

// drive stages the run and starts the updater unit; a failure settles the
// run here.
func (s *Service) drive(run *RunState) {
	defer func() {
		s.mu.Lock()
		s.active = ""
		s.mu.Unlock()
	}()
	// TASK-0291: a pre-stage never shares the cache with a run.
	s.cancelPrestage()
	f := s.stage(s.ctx, run)
	if f == nil {
		return
	}
	s.o.Logger.Warn("daemon update failed before the swap", "run_id", run.RunID, "error_code", f.code, "phase", f.phase.String())
	run.Done, run.Code, run.Detail, run.InstalledVersion = true, f.code, redact(f.err.Error()), run.FromVersion
	run.setPhase(f.phase)
	run.FailedPhase = f.phase.String()
	run.UpdatedAt = s.o.Now()
	if err := s.o.Dir.Save(run); err != nil {
		s.o.Logger.Error("daemon update state not saved", "run_id", run.RunID, "error", err.Error())
	}
	s.o.Dir.clearStaging()
	s.settle(s.ctx, run)
}

func (s *Service) phase(run *RunState, p daemonv1.UpdatePhase) *failure {
	run.setPhase(p)
	run.UpdatedAt = s.o.Now()
	if err := s.o.Dir.Save(run); err != nil {
		return fail(p, apierrors.UpdateStateFailed, err)
	}
	s.mu.Lock()
	s.setSampleLocked(run)
	s.mu.Unlock()
	return nil
}

// stage fetches and verifies the release, keeps the previous package,
// copies the updater and starts the transient unit (D15, D16, D34).
func (s *Service) stage(ctx context.Context, run *RunState) *failure {
	fetching := daemonv1.UpdatePhase_UPDATE_PHASE_FETCHING
	d := s.o.Dir
	d.clearStaging()
	v, err := s.o.Verifier()
	if err != nil {
		return verifierFailure(fetching, err)
	}
	sf, err := d.IndexState()
	if err != nil {
		return fail(fetching, apierrors.UpdateStateFailed, err)
	}
	state, err := sf.Load()
	if err != nil {
		return fail(fetching, apierrors.UpdateStateFailed, err)
	}
	idxData, idxSigs, err := s.o.Fetcher.Pair(ctx, IndexURL(s.o.Fetcher.Base, run.Channel), release.MaxIndexBytes)
	if err != nil {
		return fail(fetching, apierrors.Internal, err)
	}
	vi, err := v.VerifyIndex(idxData, idxSigs, release.IndexCheck{Channel: run.Channel, LastIssuedAt: state.LastIssuedAt(run.Channel)})
	if err != nil {
		return verifierFailure(fetching, err)
	}
	// D48(4): any persistence error leaves the index untrusted.
	if err = sf.Record(vi); err != nil {
		return fail(fetching, apierrors.UpdateStateFailed, err)
	}
	mData, mSigs, err := s.o.Fetcher.Pair(ctx, ManifestURL(s.o.Fetcher.Base, run.Version), release.MaxManifestBytes)
	if err != nil {
		return fail(fetching, apierrors.Internal, err)
	}
	m, err := v.VerifyManifest(mData, mSigs, vi, release.ManifestCheck{Version: run.Version, Installed: run.FromVersion})
	if err != nil {
		return verifierFailure(fetching, err)
	}
	if ok, err := m.AllowsUpgradeFrom(run.FromVersion); err != nil || !ok {
		return fail(fetching, apierrors.ValidationFailed, fmt.Errorf("%s needs at least %s installed", m.Version, m.MinUpgradeFrom))
	}
	art, ok := SelectArtifact(m, s.o.Platform)
	if !ok {
		return fail(fetching, apierrors.UpdateUnsupportedPlatform, fmt.Errorf("release %s has no package for %s/%s %s", m.Version, s.o.Platform.OS, s.o.Platform.Arch, s.o.Platform.Distro))
	}
	if f := s.ensureCached(ctx, v, run.FromVersion); f != nil {
		return f
	}
	run.Previous = run.FromVersion
	for name, data := range map[string][]byte{run.RunID + ".index.json": idxData, run.RunID + ".index.json.sigs": idxSigs, run.RunID + ".manifest.json": mData, run.RunID + ".manifest.json.sigs": mSigs} {
		if err = writeAtomic(d.staging, name, data, 0o600); err != nil {
			return fail(fetching, apierrors.Internal, err)
		}
	}
	run.Artifact, run.BytesTotal = run.RunID+".deb", uint64(art.Size) //nolint:gosec // the manifest bounds the size
	// TASK-0291: a pre-staged package that matches the fresh manifest is
	// moved into staging instead of being downloaded again; the staged copy
	// is verified below like a download.
	if d.takePrestaged(run.Version, run.Artifact, art) {
		run.Prestaged, run.BytesDone = true, run.BytesTotal
		s.o.Logger.Info("daemon update: using the pre-staged package", "run_id", run.RunID, "version", run.Version)
	}
	if f := s.phase(run, fetching); f != nil {
		return f
	}
	var pkg *os.File
	if run.Prestaged {
		if pkg, err = d.staging.OpenFile(run.Artifact, os.O_RDONLY|oNoFollow, 0); err != nil {
			return fail(fetching, apierrors.Internal, err)
		}
		defer func() { _ = pkg.Close() }()
	} else {
		if pkg, err = createExcl(d.staging, run.Artifact, 0o600); err != nil {
			return fail(fetching, apierrors.Internal, err)
		}
		defer func() { _ = pkg.Close() }()
		err = s.o.Fetcher.Download(ctx, ArtifactURL(s.o.Fetcher.Base, run.Version, art), art.Size, pkg, func(n int64) {
			s.mu.Lock()
			run.BytesDone = uint64(n) //nolint:gosec // n ≥ 0
			s.setSampleLocked(run)
			s.mu.Unlock()
		})
		if err != nil {
			if errors.Is(err, release.ErrArtifactSize) {
				return verifierFailure(fetching, err)
			}
			return fail(fetching, apierrors.Internal, err)
		}
	}
	run.FetchedAt = s.o.Now()
	verifying := daemonv1.UpdatePhase_UPDATE_PHASE_VERIFYING
	if f := s.phase(run, verifying); f != nil {
		return f
	}
	// D29: signature and SHA-256 are checked on the staged copy itself.
	if err = pkg.Sync(); err == nil {
		_, err = pkg.Seek(0, io.SeekStart)
	}
	if err != nil {
		return fail(verifying, apierrors.Internal, err)
	}
	if err = release.VerifyArtifact(pkg, art); err != nil {
		return verifierFailure(verifying, err)
	}
	run.Updater = "halvod-updater-" + run.RunID
	if run.UpdaterSHA256, err = copyUpdater(s.o.SelfExe, d.staging, run.Updater); err != nil {
		return fail(verifying, apierrors.Internal, err)
	}
	staged := daemonv1.UpdatePhase_UPDATE_PHASE_STAGED
	if err = v.CheckIndexFresh(vi); err != nil {
		return verifierFailure(staged, err)
	}
	if f := s.phase(run, staged); f != nil {
		return f
	}
	if err = ctx.Err(); err != nil {
		return fail(staged, apierrors.Internal, err)
	}
	// L1: the unit runs exactly the hashed copy.
	if err = checkUpdater(d.staging, run.Updater, run.UpdaterSHA256); err != nil {
		return fail(staged, apierrors.Internal, err)
	}
	// M1: SIGTERM reaches only the updater (never dpkg), and the updater has
	// time to finish an install or a rollback before systemd kills it.
	out, err := s.o.System.Run(ctx, "systemd-run", "--unit="+UpdaterUnit+run.RunID, "--description=Halvo daemon update "+run.RunID,
		"--collect", "--quiet", "--property=Type=exec", "--property=KillMode=mixed", "--property=TimeoutStopSec=1200", "--",
		d.StagingPath(run.Updater), "update", "apply", "--update-dir", d.Path(), "--run-id", run.RunID)
	if err != nil {
		return fail(staged, apierrors.Internal, toolErr(err, out))
	}
	s.o.Logger.Info("daemon update staged; the updater unit swaps the package", "run_id", run.RunID, "unit", UpdaterUnit+run.RunID)
	return nil
}

// copyUpdater copies the running halvod (D34: the known-good binary judges
// the new one) into the staging directory, executable for root only.
// It returns the SHA-256 of the bytes read, checked against a second read
// of the source and of the copy (review L1).
func copyUpdater(selfExe string, staging *os.Root, name string) (string, error) {
	src, err := os.Open(selfExe) //nolint:gosec // the running binary (/proc/self/exe), not a user value
	if err != nil {
		return "", err
	}
	defer func() { _ = src.Close() }()
	dst, err := createExcl(staging, name, 0o700)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, maxUpdaterBytes+1))
	if err == nil && n > maxUpdaterBytes {
		err = errors.New("selfupdate: the running halvod is too large to copy")
	}
	if err == nil {
		err = dst.Sync()
	}
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if err == nil {
		var again string
		if _, err = src.Seek(0, io.SeekStart); err == nil {
			again, err = hashReader(io.LimitReader(src, maxUpdaterBytes+1))
		}
		if err == nil && again != sum {
			err = errors.New("selfupdate: the running halvod changed while it was copied")
		}
	}
	if err == nil {
		err = checkUpdater(staging, name, sum)
	}
	if err != nil {
		_ = staging.Remove(name)
		return "", err
	}
	return sum, nil
}

// checkUpdater re-hashes the staged updater copy.
func checkUpdater(staging *os.Root, name, want string) error {
	f, err := staging.OpenFile(name, os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	got, err := hashReader(io.LimitReader(f, maxUpdaterBytes+1))
	if err != nil {
		return err
	}
	if got != want {
		return errors.New("selfupdate: the staged updater differs from the running halvod")
	}
	return nil
}

func hashReader(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ensureCached makes sure the installed version's verified package is in the
// cache, fetching it from the release source if not; without it there is no
// rollback, so the run is refused.
func (s *Service) ensureCached(ctx context.Context, v *release.Verifier, version string) *failure {
	fetching := daemonv1.UpdatePhase_UPDATE_PHASE_FETCHING
	d := s.o.Dir
	if f, _, err := d.cacheVerify(v, version, s.o.Platform); err == nil {
		_ = f.Close()
		return nil
	}
	mData, mSigs, err := s.o.Fetcher.Pair(ctx, ManifestURL(s.o.Fetcher.Base, version), release.MaxManifestBytes)
	if err != nil {
		return fail(fetching, apierrors.Internal, fmt.Errorf("previous package: %w", err))
	}
	m, err := v.VerifyCachedManifest(mData, mSigs, version)
	if err != nil {
		return verifierFailure(fetching, fmt.Errorf("previous package: %w", err))
	}
	art, ok := SelectArtifact(m, s.o.Platform)
	if !ok {
		return fail(fetching, apierrors.UpdateUnsupportedPlatform, fmt.Errorf("the installed release %s has no package for this platform", version))
	}
	if err = d.cachePackage(ctx, s.o.Fetcher, version, art, mData, mSigs); err != nil {
		if errors.Is(err, release.ErrArtifactSize) || errors.Is(err, release.ErrArtifactDigest) {
			return verifierFailure(fetching, fmt.Errorf("previous package: %w", err))
		}
		return fail(fetching, apierrors.Internal, fmt.Errorf("previous package: %w", err))
	}
	return nil
}

// cacheVerify opens the cached package of version and re-verifies it against
// the SHA-256 in its stored signed manifest (D29); the file is returned at
// offset 0 with its absolute path (inside the root-only cache directory).
func (d *Dir) cacheVerify(v *release.Verifier, version string, p Platform) (*os.File, string, error) {
	if !validVersion(version) {
		return nil, "", fmt.Errorf("selfupdate: invalid cached version %q", version)
	}
	mData, err := readRegular(d.cache, version+".manifest.json", release.MaxManifestBytes)
	if err != nil {
		return nil, "", err
	}
	mSigs, err := readRegular(d.cache, version+".manifest.json.sigs", maxSigsBytes)
	if err != nil {
		return nil, "", err
	}
	m, err := v.VerifyCachedManifest(mData, mSigs, version)
	if err != nil {
		return nil, "", err
	}
	art, ok := SelectArtifact(m, p)
	if !ok {
		return nil, "", fmt.Errorf("selfupdate: cached release %s has no package for this platform", version)
	}
	name := version + ".deb"
	fi, err := d.cache.Lstat(name)
	if err != nil {
		return nil, "", err
	}
	if !fi.Mode().IsRegular() {
		return nil, "", fmt.Errorf("selfupdate: cached %s is not a regular file", name)
	}
	f, err := d.cache.OpenFile(name, os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return nil, "", err
	}
	if err = release.VerifyArtifact(f, art); err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		_ = f.Close()
		return nil, "", err
	}
	return f, d.cachePath(name), nil
}

// setSampleLocked records the progress sample of an open run.
func (s *Service) setSampleLocked(run *RunState) {
	sample := &daemonv1.UpdateStatus{RunId: run.RunID, Version: run.Version, Phase: run.phase(), BytesDone: run.BytesDone, BytesTotal: run.BytesTotal}
	if proto.Equal(sample, s.sample) {
		return
	}
	s.sample = sample
	now := s.o.Now()
	if s.o.Wake != nil && now.Sub(s.wokeAt) >= SampleInterval {
		s.wokeAt = now
		s.o.Wake()
	}
}

// Reports returns the current UpdateStatus sample when it changed, at most
// once per SampleInterval (D16: never a result).
func (s *Service) Reports() []*daemonv1.ConnectRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.o.Now()
	if s.sample == nil || proto.Equal(s.sample, s.sent) || now.Sub(s.sentAt) < SampleInterval {
		return nil
	}
	s.sent, s.sentAt = s.sample, now
	return []*daemonv1.ConnectRequest{{Msg: &daemonv1.ConnectRequest_UpdateStatus{UpdateStatus: proto.CloneOf(s.sample)}}}
}

// Connected runs after an authenticated Hello: while a run is open and this
// daemon is its target version, it writes the reconnect marker the updater
// judges by; the current sample is sent again on the new stream.
func (s *Service) Connected(context.Context) {
	s.mu.Lock()
	s.sent = nil
	s.connected = true
	s.connectedAt = s.o.Now()
	s.beatAt = time.Time{}
	s.mu.Unlock()
	if run, err := s.o.Dir.Load(); err == nil && s.heartbeat(run) {
		s.o.Logger.Info("daemon update: reconnected with the new version", "run_id", run.RunID, "version", s.o.Installed)
	}
}

// Disconnected runs when the panel session ends: the heartbeat stops, so an
// updater judging this daemon sees the lost connection (review M3).
func (s *Service) Disconnected() {
	s.mu.Lock()
	s.connected = false
	s.mu.Unlock()
}

// heartbeat refreshes the reconnect marker of an open swap whose target is
// this daemon, at most every HeartbeatInterval, while it is connected.
func (s *Service) heartbeat(run *RunState) bool {
	if run == nil || run.Done || run.Version != s.o.Installed {
		return false
	}
	switch run.phase() {
	case daemonv1.UpdatePhase_UPDATE_PHASE_INSTALLING, daemonv1.UpdatePhase_UPDATE_PHASE_RESTARTING, daemonv1.UpdatePhase_UPDATE_PHASE_CHECKING:
	default:
		return false
	}
	now := s.o.Now()
	s.mu.Lock()
	ok := s.connected && (s.beatAt.IsZero() || now.Sub(s.beatAt) >= HeartbeatInterval)
	at := s.connectedAt
	if ok {
		s.beatAt = now
	}
	s.mu.Unlock()
	if !ok {
		return false
	}
	if err := s.o.Dir.SaveReconnect(&Reconnect{RunID: run.RunID, Version: s.o.Installed, At: at, Seen: now, PID: os.Getpid()}); err != nil {
		s.o.Logger.Error("daemon update reconnect marker not written", "run_id", run.RunID, "error", err.Error())
		return false
	}
	return true
}

// Run settles finished runs and samples updater-owned ones until ctx ends.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(s.o.Tick)
	defer ticker.Stop()
	if s.o.PrestageInterval > 0 {
		done := make(chan struct{})
		defer func() { <-done }()
		go func() { defer close(done); s.prestageLoop(ctx) }()
	}
	for {
		s.Poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Poll is one Run iteration.
func (s *Service) Poll(ctx context.Context) {
	s.mu.Lock()
	active := s.active
	pending := s.sample != nil && !proto.Equal(s.sample, s.sent)
	s.mu.Unlock()
	if pending && s.o.Wake != nil {
		s.o.Wake()
	}
	run, err := s.o.Dir.Load()
	if err != nil {
		// L4: once a minute, not every tick.
		if now := s.o.Now(); now.Sub(s.loggedAt) >= time.Minute {
			s.loggedAt = now
			s.o.Logger.Error("daemon update state unreadable; updates are refused until it is fixed", "error", err.Error())
		}
		return
	}
	if run == nil || run.RunID == active {
		return
	}
	s.heartbeat(run)
	if !run.Done {
		s.mu.Lock()
		s.setSampleLocked(run)
		s.mu.Unlock()
		s.checkOrphan(ctx, run)
		if !run.Done {
			return
		}
	}
	s.settle(ctx, run)
}

// checkOrphan settles an open run nobody drives: a daemon-owned phase after
// a daemon restart, or an updater-owned phase whose unit has ended.
func (s *Service) checkOrphan(ctx context.Context, run *RunState) {
	now := s.o.Now()
	reason := ""
	switch run.phase() {
	case daemonv1.UpdatePhase_UPDATE_PHASE_UNSPECIFIED, daemonv1.UpdatePhase_UPDATE_PHASE_FETCHING, daemonv1.UpdatePhase_UPDATE_PHASE_VERIFYING:
		reason = "the run was interrupted by a daemon restart"
	default:
		if now.Sub(run.UpdatedAt) >= StaleRun {
			reason = "the updater made no progress for 30 minutes"
		} else if now.Sub(s.unitAt) >= UnitCheckInterval {
			s.unitAt = now
			if !s.unitEnded(ctx, run.RunID) {
				return
			}
			// The updater may have written its result just before it ended.
			again, err := s.o.Dir.Load()
			if err != nil || again == nil || again.RunID != run.RunID {
				return
			}
			if again.Done {
				*run = *again
				return
			}
			// M2: a swap that changed the package is resumed by the
			// persistent resume unit, never left unjudged.
			if again.PackageChanged && again.Resumes < MaxResumes && s.resumeUnitInstalled() {
				out, err := s.o.System.Run(ctx, "systemctl", "start", "--no-block", ResumeUnit)
				if err == nil {
					s.o.Logger.Warn("daemon update: the updater ended mid-swap; resuming", "run_id", run.RunID, "phase", again.Phase)
					return
				}
				s.o.Logger.Error("daemon update resume unit not started", "run_id", run.RunID, "error", toolErr(err, out).Error())
			}
			reason = "the updater unit ended without a result"
		}
	}
	if reason == "" {
		return
	}
	p := run.phase()
	run.Done, run.Code, run.Detail, run.FailedPhase, run.UpdatedAt = true, string(apierrors.Internal), reason, p.String(), now
	if p == daemonv1.UpdatePhase_UPDATE_PHASE_ROLLING_BACK {
		run.setPhase(daemonv1.UpdatePhase_UPDATE_PHASE_ROLLBACK_FAILED)
	}
	run.InstalledVersion = s.o.Installed
	s.o.Logger.Warn("daemon update settled without a result", "run_id", run.RunID, "phase", p.String(), "reason", reason)
	if err := s.o.Dir.Save(run); err != nil {
		s.o.Logger.Error("daemon update state not saved", "run_id", run.RunID, "error", err.Error())
	}
	if p <= daemonv1.UpdatePhase_UPDATE_PHASE_STAGED {
		s.o.Dir.clearStaging()
	}
}

// unitEnded reports an updater unit that is neither active nor activating;
// an unknown answer (no systemctl) is not an end.
func (s *Service) unitEnded(ctx context.Context, runID string) bool {
	for _, unit := range []string{UpdaterUnit + runID + ".service", ResumeUnit} {
		_, err := s.o.System.Run(ctx, "systemctl", "is-active", "--quiet", unit)
		if code := exitCode(err); code != 3 && code != 4 {
			return false
		}
	}
	return true
}

// resumeUnitInstalled reports the persistent resume unit file.
func (s *Service) resumeUnitInstalled() bool {
	fi, err := os.Lstat(filepath.Join(s.o.UnitDir, ResumeUnit))
	return err == nil && fi.Mode().IsRegular()
}

// settle journals the result of a finished run once; the staging goroutine
// and Poll may both reach it.
func (s *Service) settle(ctx context.Context, run *RunState) {
	s.settleMu.Lock()
	defer s.settleMu.Unlock()
	s.mu.Lock()
	if s.settled[run.RunID] {
		s.mu.Unlock()
		return
	}
	if s.sample != nil && s.sample.GetRunId() == run.RunID {
		s.sample, s.sent = nil, nil
	}
	s.mu.Unlock()
	cmd, err := s.o.Journal.Command(ctx, run.CommandID)
	if err != nil {
		s.o.Logger.Error("daemon update journal unreadable", "run_id", run.RunID, "error", err.Error())
		return
	}
	if cmd != nil && cmd.Action == Action && cmd.Phase != "done" {
		if err = s.commitResult(ctx, cmd, run.Outcome(), run.Code); err != nil {
			s.o.Logger.Error("daemon update result not journaled", "run_id", run.RunID, "error", err.Error())
			return
		}
		s.o.Logger.Info("daemon update settled", "run_id", run.RunID, "phase", run.Phase, "error_code", run.Code)
	}
	s.mu.Lock()
	s.settled[run.RunID] = true
	s.mu.Unlock()
}

// Outcome is the contract outcome of a finished run.
func (s *RunState) Outcome() *daemonv1.UpdateDaemonOutcome {
	to := s.InstalledVersion
	if to == "" {
		to = s.FromVersion
		if s.phase() == daemonv1.UpdatePhase_UPDATE_PHASE_SUCCEEDED {
			to = s.Version
		}
	}
	return &daemonv1.UpdateDaemonOutcome{RunId: s.RunID, FromVersion: s.FromVersion, ToVersion: to, PhaseReached: s.phase(),
		FailedPhase: daemonv1.UpdatePhase(daemonv1.UpdatePhase_value[s.FailedPhase]), Detail: redact(s.Detail)}
}

func (s *Service) commitResult(ctx context.Context, cmd *store.Command, outcome *daemonv1.UpdateDaemonOutcome, code string) error {
	data, err := proto.Marshal(outcome)
	if err != nil {
		return err
	}
	cmd.Phase, cmd.CompletedAt, cmd.ErrorCode, cmd.UpdateDaemon = "done", s.o.Now(), code, data
	cmd.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED
	if code == "" && outcome.GetPhaseReached() == daemonv1.UpdatePhase_UPDATE_PHASE_SUCCEEDED {
		cmd.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED
	} else if code == "" {
		cmd.ErrorCode = string(apierrors.Internal)
	}
	return s.o.Journal.Commit(ctx, nil, []*store.Command{cmd}, nil)
}

// report is the stream answer for a journaled command.
func report(c *store.Command) *daemonv1.ConnectRequest {
	if c.Phase == "done" {
		return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: c.Result()}}
	}
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandAccepted{CommandAccepted: &daemonv1.CommandAccepted{CommandId: c.ID, ExecutionDeadline: timestamppb.New(c.ExecutionDeadline)}}}
}

// cachePackage downloads art of version into the cache under a partial
// name, verifies size and SHA-256 on that copy, stores the signed manifest
// next to it and renames it into place (the cache entry format of keepNew
// and ensureCached).
func (d *Dir) cachePackage(ctx context.Context, fetcher *Fetcher, version string, art release.Artifact, mData, mSigs []byte) error {
	part := version + ".deb.part"
	f, err := createExcl(d.cache, part, 0o600)
	if err != nil {
		return err
	}
	err = fetcher.Download(ctx, ArtifactURL(fetcher.Base, version, art), art.Size, f, nil)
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
		err = writeAtomic(d.cache, version+".manifest.json", mData, 0o600)
	}
	if err == nil {
		err = writeAtomic(d.cache, version+".manifest.json.sigs", mSigs, 0o600)
	}
	if err == nil {
		err = d.cache.Rename(part, version+".deb")
	}
	if err == nil {
		err = syncDir(d.cache)
	}
	if err != nil {
		_ = d.cache.Remove(part)
	}
	return err
}

// takePrestaged moves a pre-staged package of version into the staging
// directory as name when it matches art of the freshly verified manifest
// (size and SHA-256, checked on the cached file before the move); the
// staged copy is verified again by the caller (D29). It reports whether the
// package was taken; a mismatch removes the cache entry.
func (d *Dir) takePrestaged(version, name string, art release.Artifact) bool {
	fi, err := d.cache.Lstat(version + ".deb")
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != art.Size {
		return false
	}
	f, err := d.cache.OpenFile(version+".deb", os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return false
	}
	err = release.VerifyArtifact(f, art)
	_ = f.Close()
	if err == nil {
		_ = d.staging.Remove(name)
		err = d.root.Rename(cacheName+"/"+version+".deb", stagingName+"/"+name)
	}
	for _, n := range []string{version + ".manifest.json", version + ".manifest.json.sigs"} {
		_ = d.cache.Remove(n)
	}
	if err != nil {
		_ = d.cache.Remove(version + ".deb")
		return false
	}
	_ = syncDir(d.staging)
	_ = syncDir(d.cache)
	return true
}
