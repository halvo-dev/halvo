package updates

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/atomicfile"
	"github.com/halvo/halvo/internal/shared/release"
)

// Environment switches (D9, D14, D42): both disable self-update (the notice
// stays).
const (
	EnvSelfUpdate = "HALVO_SELF_UPDATE"
	EnvDeployment = "HALVO_DEPLOYMENT"
)

// Settings reads the update settings (settings.Service).
type Settings interface {
	String(ctx context.Context, q db.DBTX, key gensettings.Key) (string, error)
}

// Doer sends the outbound fetches (safehttp.Doer).
type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

// Platform is the panel host's OS, architecture and distribution codename
// for the D11 preflight item artifact.
type Platform struct {
	OS, Arch, Distro string
}

// Paths are the directories of D10, D29, D39; zero members use the fixed
// layout (tests point them at temporary directories).
type Paths struct {
	// RequestDir is the halvo-owned request directory.
	RequestDir string
	// PublicDir is the helper's public directory (state copy, marker).
	PublicDir string
	// StateDir holds the panel's own index state (the monotonic issued_at
	// of its checks outside the database, D38(8)).
	StateDir string
	// DiskDir is where the preflight measures free space (the file system
	// of /var/lib/halvo-update).
	DiskDir string
}

func (p Paths) withDefaults() Paths {
	if p.RequestDir == "" {
		p.RequestDir = RequestDir
	}
	if p.PublicDir == "" {
		p.PublicDir = PublicDir
	}
	if p.StateDir == "" {
		p.StateDir = "/var/lib/halvo/update-index"
	}
	if p.DiskDir == "" {
		p.DiskDir = "/var/lib"
	}
	return p
}

// Deps are the service's collaborators.
type Deps struct {
	Pool     *pgxpool.Pool
	Clock    clock.Clock
	Logger   *slog.Logger
	Authz    *authz.Authorizer
	Recorder *activity.Recorder
	Settings Settings
	// Fetch sends the channel index and manifest requests (safehttp).
	Fetch Doer
	// Verifier returns the release verifier; nil uses the built-in keys
	// (release.NewBuiltinVerifier on Clock; tests inject keys).
	Verifier func() (*release.Verifier, error)
	Paths    Paths
	// Env is the process environment (HALVO_SELF_UPDATE, HALVO_DEPLOYMENT).
	Env func(string) string
	// Installed and Contract are the running panel's version and NodeLink
	// contract (internal/shared/version, infra.ContractVersion).
	Installed, Contract string
	// Platform defaults to this process's OS and architecture and the
	// /etc/os-release codename.
	Platform *Platform
	// Statfs returns the free bytes at path; nil uses the system call.
	Statfs func(path string) (uint64, error)
	// PgDumpMajor returns the major version of the pg_dump the helper runs;
	// nil runs `pg_dump --version`.
	PgDumpMajor func(ctx context.Context) (int, error)
	// Send queues a command on the node's stream of exactly epoch
	// (nodelink.Registry.SendEpoch).
	Send func(ctx context.Context, node string, epoch int64, cmd *daemonv1.Command) error
}

// Service is the panel side of the self-update.
type Service struct {
	Deps
	platform Platform
}

// New returns the service.
func New(d Deps) (*Service, error) {
	if d.Pool == nil || d.Settings == nil || d.Authz == nil {
		return nil, errors.New("updates: missing dependency")
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Env == nil {
		d.Env = os.Getenv
	}
	if d.Verifier == nil {
		clk := d.Clock
		d.Verifier = func() (*release.Verifier, error) { return release.NewBuiltinVerifier(release.WithClock(clk.Now)) }
	}
	if d.Statfs == nil {
		d.Statfs = statfsFree
	}
	if d.PgDumpMajor == nil {
		d.PgDumpMajor = pgDumpMajor
	}
	d.Paths = d.Paths.withDefaults()
	s := &Service{Deps: d}
	if d.Platform != nil {
		s.platform = *d.Platform
	} else {
		s.platform = Platform{OS: runtime.GOOS, Arch: runtime.GOARCH, Distro: osCodename("/etc/os-release")}
	}
	return s, nil
}

// SelfUpdate is the D9/D14 switch: enabled, disabled_env or
// disabled_compose.
func (s *Service) SelfUpdate() openapi.UpdateOverviewSelfUpdate {
	switch {
	case s.Env(EnvDeployment) == "compose":
		return openapi.SelfUpdateDisabledCompose
	case s.Env(EnvSelfUpdate) == "disabled":
		return openapi.SelfUpdateDisabledEnv
	default:
		return openapi.SelfUpdateEnabled
	}
}

func (s *Service) deployment() openapi.UpdateOverviewDeployment {
	if s.Env(EnvDeployment) == "compose" {
		return openapi.UpdateDeploymentCompose
	}
	return openapi.UpdateDeploymentPackage
}

func (s *Service) installed() string { return Reportable(s.Installed) }

func (s *Service) channel(ctx context.Context) (string, error) {
	ch, err := s.Settings.String(ctx, nil, gensettings.UpdateChannel)
	if err != nil {
		return "", err
	}
	if !ValidChannel(ch) {
		return release.ChannelStable, nil
	}
	return ch, nil
}

func (s *Service) check(ctx context.Context, subj authz.Subject, p permissions.Permission) error {
	if err := nodescope.Independent(ctx, s.Authz, subj, p); err != nil {
		if errors.Is(err, nodescope.ErrDenied) {
			return problem.New(apierrors.Forbidden, "Missing permission "+string(p)+".")
		}
		return err
	}
	return nil
}

// Overview implements getUpdates (admin.updates.read): it never fetches.
func (s *Service) Overview(ctx context.Context, subj authz.Subject) (openapi.UpdateOverview, error) {
	if err := s.check(ctx, subj, permissions.AdminUpdatesRead); err != nil {
		return openapi.UpdateOverview{}, err
	}
	s.ImportState(ctx)
	ch, err := s.channel(ctx)
	if err != nil {
		return openapi.UpdateOverview{}, err
	}
	out := openapi.UpdateOverview{
		Deployment: s.deployment(), SelfUpdate: s.SelfUpdate(), Channel: openapi.ReleaseChannel(ch),
		Current:     openapi.InstalledVersion{Version: s.installed(), ContractVersion: s.Contract},
		ReleaseKeys: s.releaseKeys(),
		Maintenance: s.Maintenance(),
		Runs:        []openapi.UpdateRun{},
		Nodes:       []openapi.NodeUpdateState{},
	}
	st, err := s.loadIndex(ctx, s.Pool)
	if err != nil {
		return openapi.UpdateOverview{}, err
	}
	out.Index = st.api(s.Clock.Now(), ch)
	if rel, m := s.available(st, ch); rel != nil {
		out.Available = rel
		pf, err := s.Preflight(ctx, m)
		if err != nil {
			return openapi.UpdateOverview{}, err
		}
		out.Preflight = &pf
	}
	if out.Runs, err = s.listRuns(ctx, subj, 20); err != nil {
		return openapi.UpdateOverview{}, err
	}
	if out.Nodes, err = s.nodeStates(ctx, subj); err != nil {
		return openapi.UpdateOverview{}, err
	}
	return out, nil
}

func (s *Service) releaseKeys() openapi.ReleaseKeys {
	out := openapi.ReleaseKeys{KeyIds: []string{}}
	v, err := s.Verifier()
	if err != nil {
		return out
	}
	for _, id := range v.KeyIDs() {
		out.KeyIds = append(out.KeyIds, id.String())
	}
	out.Present = len(out.KeyIds) > 0
	return out
}

// available is the newest release of a fresh index newer than the
// installed version, with its verified manifest.
func (s *Service) available(st storedIndex, ch string) (*openapi.UpdateRelease, *release.Manifest) {
	if st.State != string(openapi.UpdateIndexFresh) || st.Channel != ch || st.Manifest == nil || !s.Clock.Now().Before(st.ExpiresAt) {
		return nil, nil
	}
	m := st.Manifest
	newer, err := newerThan(m.Version, s.installed())
	if err != nil || !newer {
		return nil, nil
	}
	return &openapi.UpdateRelease{
		Version: Plain(m.Version), Channel: openapi.ReleaseChannel(m.Channel), ReleasedAt: m.ReleasedAt.UTC(),
		ContractVersion: m.ContractVersion, MinUpgradeFrom: Plain(m.MinUpgradeFrom), Changelog: m.Changelog,
	}, m
}

func newerThan(v, installed string) (bool, error) {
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

// Preflight is the panel update preflight (D11, D38(15), D49(2)) for m.
func (s *Service) Preflight(ctx context.Context, m *release.Manifest) (openapi.UpdatePreflight, error) {
	now := s.Clock.Now().UTC()
	out := openapi.UpdatePreflight{CheckedAt: now, Ok: true, Checks: []openapi.UpdatePreflightCheck{}}
	add := func(c openapi.UpdatePreflightCheckCheck, ok bool, detail string) {
		st := openapi.PreflightOk
		if !ok {
			st, out.Ok = openapi.PreflightFailed, false
		}
		detail = truncateUTF8(detail, 512)
		out.Checks = append(out.Checks, openapi.UpdatePreflightCheck{Check: c, Status: st, Detail: detail})
	}
	art, found := m.FindPackage(release.PackagePanel, s.platform.OS, s.platform.Arch, s.platform.Distro)
	if found {
		add(openapi.PreflightArtifact, true, fmt.Sprintf("%s (%d bytes)", art.Name, art.Size))
	} else {
		add(openapi.PreflightArtifact, false, fmt.Sprintf("The release has no package for %s/%s %s.", s.platform.OS, s.platform.Arch, s.platform.Distro))
	}
	if ok, err := m.AllowsUpgradeFrom(s.installed()); err != nil || !ok {
		add(openapi.PreflightMinUpgradeFrom, false, fmt.Sprintf("The release needs at least %s; installed is %s.", Plain(m.MinUpgradeFrom), s.installed()))
	} else {
		add(openapi.PreflightMinUpgradeFrom, true, "Installed "+s.installed()+" ≥ "+Plain(m.MinUpgradeFrom)+".")
	}
	var dbSize int64
	dbErr := s.Pool.QueryRow(ctx, `SELECT pg_database_size(current_database())`).Scan(&dbSize)
	free, fsErr := s.Statfs(s.Paths.DiskDir)
	need := uint64(max(dbSize, 0)) + 2*uint64(max(art.Size, 0))
	switch {
	case dbErr != nil || fsErr != nil:
		add(openapi.PreflightDiskSpace, false, "The free disk space or the database size cannot be measured.")
	case free < need:
		add(openapi.PreflightDiskSpace, false, fmt.Sprintf("%d bytes free, %d needed (twice the package plus the database).", free, need))
	default:
		add(openapi.PreflightDiskSpace, true, fmt.Sprintf("%d bytes free, %d needed.", free, need))
	}
	var serverNum int
	srvErr := s.Pool.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&serverNum)
	dumpMajor, dumpErr := s.PgDumpMajor(ctx)
	switch {
	case srvErr != nil || dumpErr != nil:
		add(openapi.PreflightPgDumpVersion, false, "pg_dump is not available.")
	case dumpMajor < serverNum/10000:
		add(openapi.PreflightPgDumpVersion, false, fmt.Sprintf("pg_dump %d is older than the server %d.", dumpMajor, serverNum/10000))
	default:
		add(openapi.PreflightPgDumpVersion, true, fmt.Sprintf("pg_dump %d, server %d.", dumpMajor, serverNum/10000))
	}
	var open bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM updates.runs WHERE target = 'panel' AND state IN ('requested', 'running'))`).Scan(&open); err != nil {
		return openapi.UpdatePreflight{}, err
	}
	// Review F6: an unresolved rollback_failed blocks new runs until an
	// operator runs `halvo update rollback` or `halvo update resolve`.
	blocked := false
	if pub, err := s.readPublicState(); err == nil && pub.Run != nil && pub.Run.State == StateRollbackFailed && !pub.Run.Resolved {
		blocked = true
	}
	switch {
	case open:
		add(openapi.PreflightNoOtherRun, false, "Another panel update is in progress.")
	case blocked:
		add(openapi.PreflightNoOtherRun, false, "The last update ended rollback_failed; run `halvo update rollback` or, after repairing by hand, `halvo update resolve` as root.")
	default:
		add(openapi.PreflightNoOtherRun, true, "No other update runs.")
	}
	keys := s.releaseKeys()
	add(openapi.PreflightReleaseKeys, keys.Present, map[bool]string{true: "Release keys are built in.", false: "The panel has no built-in release key."}[keys.Present])
	su := s.SelfUpdate()
	add(openapi.PreflightSelfUpdate, su == openapi.SelfUpdateEnabled, map[bool]string{true: "Self-update is enabled.", false: "Self-update is disabled (" + string(su) + ")."}[su == openapi.SelfUpdateEnabled])
	base, err := s.Settings.String(ctx, nil, gensettings.UpdateBaseUrl)
	if err != nil {
		return openapi.UpdatePreflight{}, err
	}
	if pub, err := s.readPublicState(); err == nil && pub.Source != "" && pub.Source != base {
		add(openapi.PreflightReleaseSource, false, "update.base_url differs from the root helper's source in /etc/halvo/update.env.")
	} else {
		add(openapi.PreflightReleaseSource, true, "The release source matches the root helper's.")
	}
	return out, nil
}

// requireSudoSession is the start operations' rule: a session in sudo mode;
// an API key has no sudo ticket (403 api_key_not_allowed).
func (s *Service) requireSudoSession(ctx context.Context) error {
	if sudo, err := sudoSession(ctx, s.Clock.Now()); err != nil || !sudo {
		if err == nil {
			err = errSudoRequired
		}
		return err
	}
	return nil
}

// StartPanel implements startPanelUpdate (D10–D13, D29, D39, D48, D49).
func (s *Service) StartPanel(ctx context.Context, subj authz.Subject, version string) (openapi.UpdateRun, error) {
	if err := s.check(ctx, subj, permissions.AdminUpdatesManage); err != nil {
		return openapi.UpdateRun{}, err
	}
	if err := s.requireSudoSession(ctx); err != nil {
		return openapi.UpdateRun{}, err
	}
	if ValidVersion(version) != nil {
		return openapi.UpdateRun{}, problem.Validation(problem.Field("/version", apierrors.ValidationFailed))
	}
	if s.SelfUpdate() != openapi.SelfUpdateEnabled {
		return openapi.UpdateRun{}, problem.New(apierrors.FeatureUnavailable, "Self-update is disabled on this panel.")
	}
	ch, err := s.channel(ctx)
	if err != nil {
		return openapi.UpdateRun{}, err
	}
	m, err := s.recheck(ctx, ch, version)
	if err != nil {
		return openapi.UpdateRun{}, err
	}
	if newer, err := newerThan(m.Version, s.installed()); err != nil || !newer {
		return openapi.UpdateRun{}, problem.Validation(problem.Field("/version", apierrors.ValidationFailed))
	}
	pf, err := s.Preflight(ctx, m)
	if err != nil {
		return openapi.UpdateRun{}, err
	}
	if !pf.Ok {
		for _, c := range pf.Checks {
			if c.Check == openapi.PreflightNoOtherRun && c.Status == openapi.PreflightFailed && strings.HasPrefix(c.Detail, "Another") {
				return openapi.UpdateRun{}, problem.New(apierrors.UpdateInProgress, "Another panel update is in progress.")
			}
		}
		return openapi.UpdateRun{}, problem.New(apierrors.UpdatePreflightFailed, "The update preflight failed.")
	}
	now := s.Clock.Now().UTC().Truncate(time.Microsecond)
	run := Run{ID: newRunID(), Target: "panel", FromVersion: ptr(s.installed()), ToVersion: Plain(m.Version), Channel: ch,
		State: StateRequested, RequestedBy: ptr(subj.UserID), CreatedAt: now, UpdatedAt: now}
	if subj.UserID == "" {
		run.RequestedBy = nil
	}
	// A pending request (one the helper has not picked up) is an open run.
	if s.requestPending() {
		return openapi.UpdateRun{}, problem.New(apierrors.UpdateInProgress, "A panel update request is pending.")
	}
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := insertRun(ctx, tx, run); err != nil {
			if db.IsUniqueViolation(err) {
				return problem.New(apierrors.UpdateInProgress, "Another panel update is in progress.")
			}
			return err
		}
		p, err := activity.Properties(adminUpdateStartProps(*run.FromVersion, run.ToVersion))
		if err != nil {
			return err
		}
		return s.record(ctx, tx, activity.With(activity.Origin(ctx, subj), adminUpdateStart, p, subject("update_run", run.ID)))
	})
	if err != nil {
		return openapi.UpdateRun{}, err
	}
	// Review F4: the request appears only after COMMIT, complete and in one
	// step (written to a temporary name, then linked to request.json), so the
	// helper never starts for a rolled-back run or reads a partial file. A
	// failure here fails the committed run in a second transaction.
	if err := s.writeRequest(Request{RunID: run.ID, Version: run.ToVersion, Channel: ch, RequestedBy: subj.UserID}); err != nil {
		s.failRun(context.WithoutCancel(ctx), run.ID, apierrors.Internal, "The update request could not be written: "+err.Error())
		return openapi.UpdateRun{}, err
	}
	return run.API(), nil
}

// failRun ends an open panel run (failed) with code and detail.
func (s *Service) failRun(ctx context.Context, id string, code apierrors.Code, detail string) {
	now := s.Clock.Now().UTC().Truncate(time.Microsecond)
	if _, err := s.Pool.Exec(ctx, `UPDATE updates.runs SET state = 'failed', error_code = $2, detail = $3, updated_at = $4, finished_at = $4
		WHERE id = $1 AND state IN ('requested', 'running')`, id, string(code), truncateUTF8(detail, MaxDetailBytes), now); err != nil {
		s.Logger.ErrorContext(ctx, "Update run not failed", "run_id", id, "error", err.Error())
	}
}

// recheck re-verifies the stored index and the manifest of version from the
// stored bytes immediately before a start (D48(1), D49(4)): signature,
// freshness on the current clock, the panel's own high-water mark and the
// manifest's listing in the index. A version that is not the stored latest
// is fetched and verified against the same index.
func (s *Service) recheck(ctx context.Context, ch, version string) (*release.Manifest, error) {
	v, err := s.Verifier()
	if err != nil {
		return nil, verifierProblem(err)
	}
	st, err := s.loadIndex(ctx, s.Pool)
	if err != nil {
		return nil, err
	}
	if st.IndexJSON == nil || st.Channel != ch {
		return nil, problem.New(apierrors.UpdateIndexExpired, "No update information for this channel; check for updates first.")
	}
	var last release.IndexState
	if err := s.withIndexState(func(sf *release.StateFile) error {
		var err error
		last, err = sf.Load()
		return err
	}); err != nil {
		return nil, verifierProblem(err)
	}
	vi, err := v.VerifyIndex(st.IndexJSON, st.IndexSigs, release.IndexCheck{Channel: ch, LastIssuedAt: last.LastIssuedAt(ch)})
	if err != nil {
		return nil, verifierProblem(err)
	}
	mj, ms := st.ManifestJSON, st.ManifestSigs
	if st.Manifest == nil || Plain(st.Manifest.Version) != version {
		ix := vi.Index()
		if _, ok := ix.Lookup(version); !ok {
			return nil, problem.Validation(problem.Field("/version", apierrors.ValidationFailed))
		}
		base, err := s.Settings.String(ctx, nil, gensettings.UpdateBaseUrl)
		if err != nil {
			return nil, err
		}
		if mj, ms, err = s.fetchPair(ctx, ManifestURL(base, version)); err != nil {
			// Not network_unavailable (decision 3): the start operations'
			// x-halvo-errors do not list it, so an unverifiable manifest is
			// release_signature_invalid there.
			return nil, problem.New(apierrors.ReleaseSignatureInvalid, "The release manifest could not be fetched.")
		}
	}
	m, err := v.VerifyManifest(mj, ms, vi, release.ManifestCheck{Version: version, Installed: s.installed(), AllowDowngrade: true})
	if err != nil {
		return nil, verifierProblem(err)
	}
	if err := v.CheckIndexFresh(vi); err != nil {
		return nil, verifierProblem(err)
	}
	return m, nil
}

// requestTemp is the temporary name of a request being written.
const requestTemp = ".request.json.tmp"

// requestPending reports whether request.json exists.
func (s *Service) requestPending() bool {
	_, err := os.Lstat(filepath.Join(s.Paths.RequestDir, RequestFile))
	return err == nil
}

// writeRequest writes request.json (≤ 4 KiB, 0640, D10) atomically: the
// bytes go to a temporary name (O_EXCL, fsync) that is then hard-linked to
// request.json, which fails if one exists, so the name appears only
// complete (review F4); the directory is synced.
func (s *Service) writeRequest(r Request) error {
	data, err := marshalRequest(r)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(s.Paths.RequestDir)
	if err != nil {
		return fmt.Errorf("updates: request directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	_ = root.Remove(requestTemp)
	f, err := root.OpenFile(requestTemp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return fmt.Errorf("updates: create request: %w", err)
	}
	defer func() { _ = root.Remove(requestTemp) }()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("updates: write request: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("updates: sync request: %w", err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := root.Link(requestTemp, RequestFile); err != nil {
		if errors.Is(err, os.ErrExist) {
			return problem.New(apierrors.UpdateInProgress, "A panel update request is pending.")
		}
		return fmt.Errorf("updates: publish request: %w", err)
	}
	if d, err := root.Open("."); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// writeStage writes stage.json (≤ 4 KiB, 0640) atomically
// (internal/shared/atomicfile: a synced temporary file renamed over it), so
// halvo-update.path sees one complete change. A pending request for the same version and channel is
// kept as it is (no needless helper start).
func (s *Service) writeStage(r Request) error {
	root, err := os.OpenRoot(s.Paths.RequestDir)
	if err != nil {
		return fmt.Errorf("updates: request directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	if f, err := root.Open(StageFile); err == nil {
		data := make([]byte, MaxRequestBytes+1)
		n, _ := f.Read(data)
		_ = f.Close()
		if cur, err := ParseRequest(data[:n]); err == nil && cur.Version == r.Version && cur.Channel == r.Channel {
			return nil
		}
	}
	data, err := marshalRequest(r)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(root, StageFile, data, 0o640); err != nil {
		return fmt.Errorf("updates: publish stage request: %w", err)
	}
	return nil
}

// removeStage withdraws a stage request (nothing newer to pre-stage).
func (s *Service) removeStage() {
	if root, err := os.OpenRoot(s.Paths.RequestDir); err == nil {
		_ = root.Remove(StageFile)
		_ = root.Close()
	}
}

// removeRequest removes request.json if it is runID's (the panel removes a
// finished request, D39).
func (s *Service) removeRequest(runID string) {
	root, err := os.OpenRoot(s.Paths.RequestDir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(RequestFile)
	if err != nil {
		return
	}
	data := make([]byte, MaxRequestBytes+1)
	n, _ := f.Read(data)
	_ = f.Close()
	if r, err := ParseRequest(data[:n]); err == nil && r.RunID == runID {
		_ = root.Remove(RequestFile)
	}
}

// Run reads one run (getUpdateRun, admin.updates.read); a node run of a
// node the caller cannot read is 404.
func (s *Service) Run(ctx context.Context, subj authz.Subject, id string) (openapi.UpdateRun, error) {
	if err := s.check(ctx, subj, permissions.AdminUpdatesRead); err != nil {
		return openapi.UpdateRun{}, err
	}
	s.ImportState(ctx)
	r, err := getRun(ctx, s.Pool, id)
	if errors.Is(err, errRunNotFound) {
		return openapi.UpdateRun{}, problem.New(apierrors.NotFound, "No such update run.")
	}
	if err != nil {
		return openapi.UpdateRun{}, err
	}
	if r.NodeID != nil {
		if err := nodescope.CheckNode(ctx, s.Authz, subj, permissions.AdminNodesRead, *r.NodeID); err != nil {
			if errors.Is(err, nodescope.ErrDenied) || errors.Is(err, nodescope.ErrOtherNode) {
				return openapi.UpdateRun{}, problem.New(apierrors.NotFound, "No such update run.")
			}
			return openapi.UpdateRun{}, err
		}
	}
	return r.API(), nil
}

// listRuns returns the latest n runs the caller may see: panel runs and the
// runs of nodes with admin.nodes.read.
func (s *Service) listRuns(ctx context.Context, subj authz.Subject, n int) ([]openapi.UpdateRun, error) {
	where, args := "node_id IS NULL", []any{n}
	if sc, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminNodesRead); err == nil {
		filter, fargs := authz.NodeFilterSQL(sc, "node_id", 2)
		where = "(node_id IS NULL OR " + filter + ")"
		args = append(args, fargs...)
	} else if !errors.Is(err, nodescope.ErrDenied) {
		return nil, err
	}
	runs, err := queryRuns(ctx, s.Pool, "WHERE "+where+" ORDER BY created_at DESC, id DESC LIMIT $1", args...)
	if err != nil {
		return nil, err
	}
	out := make([]openapi.UpdateRun, 0, len(runs))
	for _, r := range runs {
		out = append(out, r.API())
	}
	return out, nil
}

// withIndexState runs fn on the panel's own index state (D38(8)).
func (s *Service) withIndexState(fn func(*release.StateFile) error) error {
	if err := os.MkdirAll(s.Paths.StateDir, 0o700); err != nil {
		return fmt.Errorf("%w: %w", errStateRecord, err)
	}
	root, err := os.OpenRoot(filepath.Clean(s.Paths.StateDir))
	if err != nil {
		return fmt.Errorf("%w: %w", errStateRecord, err)
	}
	defer func() { _ = root.Close() }()
	sf, err := release.NewStateFile(root, "index-state.json")
	if err != nil {
		return err
	}
	return fn(sf)
}

func ptr[T any](v T) *T { return &v }

// unique reports whether the IDs are unique.
func unique(list []string) bool {
	c := slices.Clone(list)
	slices.Sort(c)
	return len(slices.Compact(c)) == len(list)
}
