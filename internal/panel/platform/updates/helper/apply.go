package helper

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/shared/logredact"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Timeouts of D11, D15.
const (
	HealthTimeout   = 120 * time.Second
	ArtifactTimeout = 10 * time.Minute
	StallTimeout    = 60 * time.Second
	// KeepDumps and KeepCached are how many dumps and cached packages stay.
	KeepDumps  = 3
	KeepCached = 3
)

// Doer sends HTTP requests (safehttp).
type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

// Env is the helper's environment; zero members use the system.
type Env struct {
	RequestDir string
	HelperDir  string
	EnvFile    string
	// Binary is the installed /usr/bin/halvo (migrate runs it as halvo).
	Binary string
	// RootUID owns the helper directories and update.env (0; tests run
	// unprivileged and pass their own uid).
	RootUID int
	Users   func(name string) (uid, gid int, err error)
	Runner  Runner
	// Verifier returns the release verifier on the clock now (built-in
	// keys by default).
	Verifier func(now func() time.Time) (*release.Verifier, error)
	// Fetch returns the clients for the configured source: unary for the
	// index and manifests, stream for artifacts.
	Fetch func(cfg Config) (unary, stream Doer, err error)
	DB    Database
	// Installed is the installed version (the helper's own).
	Installed string
	Platform  updates.Platform
	Now       func() time.Time
	Sleep     func(ctx context.Context, d time.Duration) error
	Statfs    func(path string) (uint64, error)
	// Health replaces the loopback health client (tests).
	Health Doer
	// WatchWindow replaces WatchWindow (tests).
	WatchWindow time.Duration
	// RequestPoll replaces RequestPoll (tests).
	RequestPoll time.Duration
	// Out receives the console messages (the manual steps of D12).
	Out io.Writer
}

func (e Env) withDefaults() Env {
	if e.RequestDir == "" {
		e.RequestDir = updates.RequestDir
	}
	if e.HelperDir == "" {
		e.HelperDir = updates.HelperDir
	}
	if e.EnvFile == "" {
		e.EnvFile = updates.UpdateEnvFile
	}
	if e.Binary == "" {
		e.Binary = "/usr/bin/halvo"
	}
	if e.Users == nil {
		e.Users = LookupUser
	}
	if e.Runner == nil {
		e.Runner = ExecRunner{Users: e.Users}
	}
	if e.Verifier == nil {
		e.Verifier = func(now func() time.Time) (*release.Verifier, error) {
			return release.NewBuiltinVerifier(release.WithClock(now))
		}
	}
	if e.Fetch == nil {
		e.Fetch = defaultFetch
	}
	if e.DB == nil {
		e.DB = PGFacts
	}
	if e.Now == nil {
		e.Now = time.Now
	}
	if e.Sleep == nil {
		e.Sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
	}
	if e.Out == nil {
		e.Out = os.Stderr
	}
	if e.RequestPoll <= 0 {
		e.RequestPoll = RequestPoll
	}
	return e
}

// stepError is a failed step with its fixed error code.
type stepError struct {
	step, code string
	err        error
}

func (e *stepError) Error() string { return e.step + ": " + e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

func fail(step string, code apierrors.Code, err error) error {
	return &stepError{step: step, code: string(code), err: err}
}

// helper is one run's state.
type helper struct {
	env       Env
	cfg       Config
	redact    *logredact.Redactor
	base      *Dir // /var/lib/halvo-update (root 0755, D50)
	private   *Dir // private/ (root 0700)
	staging   *Dir
	cache     *Dir
	dumps     *Dir
	public    *Dir // public (root 0755)
	unary     Doer
	stream    Doer
	creds     credentials
	verifier  *release.Verifier
	index     *release.VerifiedIndex
	before    Facts
	run       updates.StateRun
	installed string
	// manifestBytes and manifestSigs are the verified manifest of the run's
	// version (stored with its package in the cache).
	manifestBytes, manifestSigs []byte
}

type credentials struct {
	runtimeURL, ownerURL, masterKey secret.Secret
}

// open reads the configuration and opens and locks the helper's
// directories (D29, D39, D50): /var/lib/halvo-update root 0755 with
// public/ (0755: state.json and the marker, readable by the panel user) and
// private/ (0700: the journal, the index state, staging, cache and dumps).
func open(env Env) (*helper, error) {
	cfg, err := LoadConfig(env.EnvFile, env.RootUID)
	if err != nil {
		return nil, err
	}
	h := &helper{env: env, cfg: cfg, redact: logredact.New(), installed: updates.Plain(env.Installed)}
	h.redact.Add(cfg.HealthToken)
	if h.base, err = ensureDir(env.HelperDir, 0o755, env.RootUID, 0o022); err != nil {
		return nil, err
	}
	if err := h.base.lock(); err != nil {
		h.close()
		return nil, fail("preflight", apierrors.UpdateInProgress, err)
	}
	if h.public, err = h.base.sub("public", 0o755, env.RootUID, 0o022); err != nil {
		h.close()
		return nil, err
	}
	if h.private, err = h.base.sub("private", 0o700, env.RootUID, 0o077); err != nil {
		h.close()
		return nil, err
	}
	for _, d := range []struct {
		dst  **Dir
		name string
	}{{&h.staging, "staging"}, {&h.cache, "cache"}, {&h.dumps, "dumps"}} {
		if *d.dst, err = h.private.sub(d.name, 0o700, env.RootUID, 0o077); err != nil {
			h.close()
			return nil, err
		}
	}
	return h, nil
}

func (h *helper) close() {
	for _, d := range []*Dir{h.staging, h.cache, h.dumps, h.public, h.private, h.base} {
		_ = d.Close()
	}
}

// journal loads the last journaled run (nil before the first).
func (h *helper) journal() (*updates.StateRun, error) {
	data, err := h.private.readFile(updates.StateFile, updates.MaxStateBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st, err := updates.ParsePublicState(data)
	if err != nil {
		return nil, err
	}
	return st.Run, nil
}

// save journals the run (root 0600) and publishes the copy (root 0644,
// D11, D29).
func (h *helper) save() error {
	h.run.UpdatedAt = h.env.Now().UTC()
	h.run.Detail = truncate(h.redact.String(h.run.Detail), updates.MaxDetailBytes)
	data, err := json.Marshal(updates.PublicState{Schema: 1, Source: h.cfg.BaseURL, Run: &h.run})
	if err != nil {
		return err
	}
	if err := h.private.writeAtomic(updates.StateFile, data, 0o600); err != nil {
		return err
	}
	return h.public.writeAtomic(updates.StateFile, data, 0o644)
}

func (h *helper) step(name string) error {
	h.run.Step = name
	h.logf("run %s step %s", h.run.RunID, name)
	return h.save()
}

func truncate(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	for len(s) > n {
		s = strings.ToValidUTF8(s[:n], "")
	}
	return s
}

// ErrBlocked means the last run ended rollback_failed and no operator has
// resolved it yet; no new run starts on such a system (review F6).
var ErrBlocked = errors.New("helper: the last update ended rollback_failed; run `halvo update rollback` or, after repairing by hand, `halvo update resolve`")

// Apply is `halvo update apply` (D11): it first recovers a run that a
// killed helper left unfinished (review F1), then reads the request,
// journals and runs the steps, and rolls back on any failure after the
// package swap (D12). A request it has journaled already is not run twice;
// an absent request is no work. No new run follows an unresolved
// rollback_failed (review F6). The returned error is redacted (S-13) and
// also in the journal.
func Apply(ctx context.Context, env Env) (err error) {
	env = env.withDefaults()
	h, err := open(env)
	if err != nil {
		return err
	}
	defer h.close()
	defer func() { err = h.redacted(err) }()
	last, err := h.journal()
	if err != nil {
		return fmt.Errorf("helper: journal: %w", err)
	}
	if last != nil && last.State == updates.StateRunning {
		if err := h.recover(ctx, *last); err != nil {
			return err
		}
		recovered := h.run
		last = &recovered
	}
	uid, _, err := env.Users(h.cfg.User)
	if err != nil {
		return fmt.Errorf("helper: user %s: %w", h.cfg.User, err)
	}
	blocked := last != nil && last.State == updates.StateRollbackFailed && !last.Resolved
	// nothing: no request, or one already run (the panel removes it).
	nothing := func(req updates.Request, err error) bool {
		return errors.Is(err, ErrNoRequest) || err == nil && last != nil && last.RunID == req.RunID
	}
	req, err := ReadRequest(env.RequestDir, uid)
	if nothing(req, err) {
		// TASK-0301: a request written during the pre-stage is seen at
		// once (prestageRequested watches for it); halvo-update.path does
		// not start the helper again while it runs.
		if blocked || !h.prestageRequested(ctx, uid, func(r updates.Request) bool { return nothing(r, nil) }) {
			return nil
		}
		// TASK-0291: a request written in the last instant of the
		// pre-stage: look once more.
		if req, err = ReadRequest(env.RequestDir, uid); nothing(req, err) {
			return nil
		}
	}
	if err != nil {
		return err
	}
	if blocked {
		return ErrBlocked
	}
	if h.run.RunID != req.RunID || h.run.State != updates.StateRunning {
		// Not journaled yet (a run that joined a pre-stage is, TASK-0301).
		h.run = updates.StateRun{RunID: req.RunID, FromVersion: h.installed, ToVersion: req.Version, Channel: req.Channel,
			State: updates.StateRunning, Step: "preflight", StartedAt: env.Now().UTC()}
	}
	if err := h.save(); err != nil {
		return err
	}
	swapped, err := h.apply(ctx)
	if err == nil {
		return nil
	}
	h.recordFailure(err)
	if !swapped {
		h.failBeforeSwap()
		return err
	}
	if h.run.FailedStep == "check" {
		if hErr := h.failedAfterReady(ctx); hErr != nil {
			return errors.Join(err, hErr)
		}
		return err
	}
	if rbErr := h.rollback(ctx, rollbackAuto); rbErr != nil {
		return errors.Join(err, rbErr)
	}
	return err
}

// failBeforeSwap ends a run that never installed: failed, and the marker
// off only if this run created it (review F6).
func (h *helper) failBeforeSwap() {
	h.run.State = updates.StateFailed
	if h.run.MarkerCreated {
		if offErr := h.maintenanceOff(); offErr != nil {
			h.run.Detail += "\nmaintenance marker not removed: " + offErr.Error()
		}
	}
	h.finish()
}

// swapSteps are the steps at or after the package swap: a run interrupted
// there is rolled back.
// The stability watch ("check", TASK-0291) is one of them: a run whose
// watch was interrupted is rolled back like one interrupted in its health
// check.
var swapSteps = map[string]bool{"install": true, "migrate": true, "restart": true, "health": true, "check": true, "rollback": true}

// recover finishes a run a killed helper left in the journal (review F1):
// before the swap it fails (marker off if it was the run's), from the swap
// on it is rolled back with the journaled dump and schema version, and a
// run that already passed its health check succeeds (only the marker was
// left).
func (h *helper) recover(ctx context.Context, last updates.StateRun) error {
	h.run = last
	h.run.Detail = strings.TrimSpace(last.Detail + "\nthe helper was interrupted at step " + last.Step)
	if last.Step == "maintenance_off" {
		if err := h.maintenanceOff(); err != nil {
			return err
		}
		h.run.State = updates.StateSucceeded
		h.finish()
		return nil
	}
	h.run.FailedStep, h.run.ErrorCode = last.Step, string(apierrors.Internal)
	if !swapSteps[last.Step] {
		h.failBeforeSwap()
		return nil
	}
	var err error
	if h.creds, err = h.readCredentials(); err != nil {
		return err
	}
	if last.Step == "check" {
		// TASK-0317: the panel was already in use during the watch.
		if err := h.failedAfterReady(ctx); err != nil {
			return fmt.Errorf("helper: recovering the interrupted run %s: %w", last.RunID, err)
		}
		return nil
	}
	if err := h.rollback(ctx, rollbackAuto); err != nil {
		return fmt.Errorf("helper: recovering the interrupted run %s: %w", last.RunID, err)
	}
	return nil
}

// redacted scrubs err for the caller's log (S-13, review F8).
func (h *helper) redacted(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrBlocked) || errors.Is(err, ErrNoRequest) {
		return err
	}
	return redactedError{msg: h.redact.String(err.Error()), err: err}
}

// redactedError keeps errors.Is working while its text is scrubbed.
type redactedError struct {
	msg string
	err error
}

func (e redactedError) Error() string { return e.msg }
func (e redactedError) Unwrap() error { return e.err }

func (h *helper) recordFailure(err error) {
	var se *stepError
	h.run.ErrorCode = string(apierrors.Internal)
	h.run.FailedStep = h.run.Step
	if errors.As(err, &se) {
		h.run.FailedStep, h.run.ErrorCode = se.step, se.code
	}
	h.run.Detail = err.Error()
}

func (h *helper) finish() {
	t := h.env.Now().UTC()
	h.run.FinishedAt = &t
	_ = h.save()
}

// apply runs D11's steps; swapped reports whether the package swap began.
func (h *helper) apply(ctx context.Context) (swapped bool, err error) {
	m, art, err := h.preflight(ctx, h.run.ToVersion, h.run.Channel, false)
	if err != nil {
		return false, err
	}
	staged, err := h.stage(ctx, m, art)
	if err != nil {
		return false, err
	}
	_ = staged.Close()
	if err := h.step("maintenance_on"); err != nil {
		return false, err
	}
	created, err := h.maintenanceOn()
	if err != nil {
		return false, fail("maintenance_on", apierrors.Internal, err)
	}
	h.run.MarkerCreated = created
	if err := h.save(); err != nil {
		return false, err
	}
	if err := h.step("dump"); err != nil {
		return false, err
	}
	if err := h.dump(ctx); err != nil {
		return false, err
	}
	if err := h.step("cache"); err != nil {
		return false, err
	}
	if err := h.ensureCached(ctx, h.installed); err != nil {
		return false, err
	}
	if err := h.step("install"); err != nil {
		return false, err
	}
	// D48(1): the index is rechecked immediately before installing.
	if err := h.verifier.CheckIndexFresh(h.index); err != nil {
		return false, fail("install", updates.VerifierCode(err), err)
	}
	if out, err := h.env.Runner.Run(ctx, Command{Path: "/usr/bin/dpkg", Args: []string{"-i", "--force-confold", "--", filepath.Join(h.staging.Path(), stagedName(h.run.RunID))}}); err != nil {
		return true, fail("install", apierrors.Internal, fmt.Errorf("dpkg -i: %w\n%s", err, out))
	}
	if err := h.step("migrate"); err != nil {
		return true, err
	}
	h.run.MigrationsRan = true
	if err := h.save(); err != nil {
		return true, err
	}
	if err := h.migrate(ctx); err != nil {
		return true, err
	}
	if err := h.step("restart"); err != nil {
		return true, err
	}
	if out, err := h.env.Runner.Run(ctx, Command{Path: "/usr/bin/systemctl", Args: []string{"restart", h.cfg.Service}}); err != nil {
		return true, fail("restart", apierrors.Internal, fmt.Errorf("systemctl restart: %w\n%s", err, out))
	}
	if err := h.step("health"); err != nil {
		return true, err
	}
	if err := h.health(ctx); err != nil {
		return true, fail("health", apierrors.Internal, err)
	}
	if err := h.step("maintenance_off"); err != nil {
		return true, err
	}
	if err := h.maintenanceOff(); err != nil {
		return true, fail("maintenance_off", apierrors.Internal, err)
	}
	// TASK-0291: the panel answers again and is usable (the update the
	// admin waits for ends here); the stability watch keeps judging it and
	// a failure still rolls back (D12).
	h.logf("run %s ready: %s answers", h.run.RunID, h.run.ToVersion)
	if err := h.step("check"); err != nil {
		return true, err
	}
	if err := h.watch(ctx); err != nil {
		return true, checkFailed(err)
	}
	// The verified new package and its manifest become the cache entry of
	// the next run's rollback.
	if err := h.keep(m); err != nil {
		h.run.Detail = "cache: " + err.Error()
	}
	h.run.State = updates.StateSucceeded
	h.finish()
	return true, nil
}

// preflight verifies index and manifest of version and checks D11's items
// (D38(15), D49(2)); rollback allows the downgrade (D3, D12).
func (h *helper) preflight(ctx context.Context, version, channel string, rollback bool) (*release.Manifest, release.Artifact, error) {
	if err := updates.ValidVersion(version); err != nil || !updates.ValidChannel(channel) {
		return nil, release.Artifact{}, fail("preflight", apierrors.ValidationFailed, errors.New("invalid version or channel"))
	}
	var err error
	if h.verifier, err = h.env.Verifier(h.env.Now); err != nil {
		return nil, release.Artifact{}, fail("preflight", updates.VerifierCode(err), err)
	}
	if h.unary, h.stream, err = h.env.Fetch(h.cfg); err != nil {
		return nil, release.Artifact{}, fail("preflight", apierrors.Internal, err)
	}
	if err := h.verifyIndex(ctx, channel); err != nil {
		var nerr networkError
		if errors.As(err, &nerr) {
			return nil, release.Artifact{}, fail("preflight", apierrors.NetworkUnavailable, nerr.err)
		}
		return nil, release.Artifact{}, fail("preflight", updates.VerifierCode(err), err)
	}
	mj, ms, err := h.fetchPair(ctx, updates.ManifestURL(h.cfg.BaseURL, version))
	if err != nil {
		return nil, release.Artifact{}, fail("preflight", apierrors.NetworkUnavailable, err)
	}
	m, err := h.verifier.VerifyManifest(mj, ms, h.index, release.ManifestCheck{Version: version, Installed: h.installed, AllowDowngrade: rollback})
	if err != nil {
		return nil, release.Artifact{}, fail("preflight", updates.VerifierCode(err), err)
	}
	m.Changelog = "" // never journaled
	h.manifestBytes, h.manifestSigs = mj, ms
	art, ok := m.FindPackage(release.PackagePanel, h.env.Platform.OS, h.env.Platform.Arch, h.env.Platform.Distro)
	if !ok {
		return nil, release.Artifact{}, fail("preflight", apierrors.UpdateUnsupportedPlatform, fmt.Errorf("no package for %s/%s %s", h.env.Platform.OS, h.env.Platform.Arch, h.env.Platform.Distro))
	}
	if !rollback {
		if ok, err := m.AllowsUpgradeFrom(h.installed); err != nil || !ok {
			return nil, release.Artifact{}, fail("preflight", apierrors.UpdatePreflightFailed, fmt.Errorf("the release needs at least %s", m.MinUpgradeFrom))
		}
	}
	if h.creds, err = h.readCredentials(); err != nil {
		return nil, release.Artifact{}, fail("preflight", apierrors.UpdatePreflightFailed, err)
	}
	if h.before, err = h.env.DB(ctx, h.creds.ownerURL, h.cfg.Database); err != nil {
		return nil, release.Artifact{}, fail("preflight", apierrors.UpdatePreflightFailed, err)
	}
	h.run.SchemaBefore = h.before.Version
	if h.env.Statfs != nil {
		free, err := h.env.Statfs(h.env.HelperDir)
		// A pre-staged copy of the package is already on the disk
		// (TASK-0291): it is moved, not copied, so it is not counted twice.
		need := uint64(max(h.before.Size, 0)) + 2*uint64(max(art.Size, 0)) - uint64(max(h.prestagedSize(updates.Plain(m.Version), art), 0))
		if err != nil || free < need {
			return nil, release.Artifact{}, fail("preflight", apierrors.UpdatePreflightFailed, fmt.Errorf("disk space: %d bytes free, %d needed", free, need))
		}
	}
	out, err := h.env.Runner.Run(ctx, Command{Path: "/usr/bin/pg_dump", Args: []string{"--version"}})
	major, perr := updates.ParsePgDumpMajor(out)
	if err != nil || perr != nil || major < h.before.ServerMajor {
		return nil, release.Artifact{}, fail("preflight", apierrors.UpdatePreflightFailed, fmt.Errorf("pg_dump %d is older than the server %d", major, h.before.ServerMajor))
	}
	return m, art, nil
}

// networkError marks a fetch failure of verifyIndex.
type networkError struct{ err error }

func (e networkError) Error() string { return e.err.Error() }
func (e networkError) Unwrap() error { return e.err }

// verifyIndex fetches and verifies the channel index and records it in the
// helper's index state (D2, D48(4)); h.index is the verified index.
func (h *helper) verifyIndex(ctx context.Context, channel string) error {
	idx, sigs, err := h.fetchPair(ctx, updates.IndexURL(h.cfg.BaseURL, channel))
	if err != nil {
		return networkError{err}
	}
	return h.withIndexState(func(sf *release.StateFile) error {
		st, err := sf.Load()
		if err != nil {
			return err
		}
		if h.index, err = h.verifier.VerifyIndex(idx, sigs, release.IndexCheck{Channel: channel, LastIssuedAt: st.LastIssuedAt(channel)}); err != nil {
			return err
		}
		if err := sf.Record(h.index); err != nil {
			return fmt.Errorf("%w: %w", release.ErrState, err)
		}
		return nil
	})
}

func (h *helper) withIndexState(fn func(*release.StateFile) error) error {
	root, err := os.OpenRoot(h.private.Path())
	if err != nil {
		return fmt.Errorf("%w: %w", release.ErrState, err)
	}
	defer func() { _ = root.Close() }()
	sf, err := release.NewStateFile(root, "index-state.json")
	if err != nil {
		return err
	}
	return fn(sf)
}

func (h *helper) fetchPair(ctx context.Context, u string) ([]byte, []byte, error) {
	data, err := updates.Fetch(ctx, h.unary, u, release.MaxManifestBytes)
	if err != nil {
		return nil, nil, err
	}
	sigs, err := updates.Fetch(ctx, h.unary, u+".sigs", 16<<10)
	if err != nil {
		return nil, nil, err
	}
	return data, sigs, nil
}

// readCredentials reads the root-only credential files (D42, D43).
func (h *helper) readCredentials() (credentials, error) {
	dir, err := openDir(h.cfg.CredentialsDir, h.env.RootUID, 0o022)
	if err != nil {
		return credentials{}, err
	}
	defer func() { _ = dir.Close() }()
	read := func(name string, required bool) (secret.Secret, error) {
		data, err := dir.readFile(name, 4096)
		if errors.Is(err, os.ErrNotExist) && !required {
			return secret.Secret{}, nil
		}
		if err != nil {
			return secret.Secret{}, fmt.Errorf("credential %s: %w", name, err)
		}
		if name == CredMasterKey {
			return secret.FromBytes(data), nil
		}
		return secret.New(strings.TrimRight(string(data), "\r\n")), nil
	}
	var c credentials
	if c.runtimeURL, err = read(CredDatabaseURL, true); err != nil {
		return credentials{}, err
	}
	if c.ownerURL, err = read(CredOwnerURL, true); err != nil {
		return credentials{}, err
	}
	if c.masterKey, err = read(CredMasterKey, true); err != nil {
		return credentials{}, err
	}
	h.redact.Add(c.runtimeURL)
	h.redact.Add(c.ownerURL)
	for _, u := range []secret.Secret{c.runtimeURL, c.ownerURL} {
		if pc, err := updates.ParsePGConn(u); err == nil && !pc.Password.IsZero() {
			h.redact.Add(pc.Password)
		}
	}
	h.redact.Add(secret.New(hex.EncodeToString(c.masterKey.RevealBytes())))
	h.redact.Add(secret.New(base64.StdEncoding.EncodeToString(c.masterKey.RevealBytes())))
	return c, nil
}

func stagedName(runID string) string { return runID + ".deb" }

// stage downloads the artifact into staging through O_CREAT|O_EXCL|
// O_NOFOLLOW relative to the root-only directory and verifies size and
// SHA-256 on that copy (D29); it is installed only from there.
func (h *helper) stage(ctx context.Context, m *release.Manifest, art release.Artifact) (*os.File, error) {
	name := stagedName(h.run.RunID)
	if err := h.staging.remove(name); err != nil {
		return nil, fail("preflight", apierrors.Internal, err)
	}
	var f *os.File
	var err error
	if h.takePrestaged(updates.Plain(m.Version), name, art) {
		// TASK-0291: the pre-staged copy matched the fresh manifest; it is
		// verified again below on the staged file itself (D29).
		h.logf("run %s uses the pre-staged package %s", h.run.RunID, m.Version)
		if f, _, err = h.staging.open(name); err != nil {
			return nil, fail("preflight", apierrors.Internal, err)
		}
	} else {
		h.logf("run %s downloads %s", h.run.RunID, m.Version)
		if f, err = h.staging.create(name, 0o600); err != nil {
			return nil, fail("preflight", apierrors.Internal, err)
		}
		if err := h.download(ctx, updates.ArtifactURL(h.cfg.BaseURL, m.Version, art), art.Size, f); err != nil {
			_ = f.Close()
			return nil, fail("preflight", apierrors.NetworkUnavailable, err)
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, fail("preflight", apierrors.Internal, err)
	}
	if err := release.VerifyArtifact(f, art); err != nil {
		_ = f.Close()
		_ = h.staging.remove(name)
		return nil, fail("preflight", updates.VerifierCode(err), err)
	}
	h.logf("run %s verified the package (signed manifest, size, SHA-256)", h.run.RunID)
	return f, nil
}

// download streams u into dst (at most size+1 bytes) within
// ArtifactTimeout, failing after StallTimeout without progress (D15).
func (h *helper) download(ctx context.Context, u string, size int64, dst io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, ArtifactTimeout)
	defer cancel()
	stall := time.AfterFunc(StallTimeout, cancel)
	defer stall.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	res, err := h.stream.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("artifact: HTTP %d", res.StatusCode)
	}
	n, err := io.Copy(dst, &progressReader{r: io.LimitReader(res.Body, size+1), stall: stall})
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("artifact: %d bytes, want %d", n, size)
	}
	return nil
}

type progressReader struct {
	r     io.Reader
	stall *time.Timer
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.stall.Reset(StallTimeout)
	}
	return n, err
}

// maintenanceOn creates the marker with O_CREAT|O_EXCL|O_NOFOLLOW relative
// to the public directory fd (D39) and reports whether it created it. An
// existing regular marker (an operator's) stays and is not this run's; any
// other entry at the name is removed with unlinkat (never followed) and the
// marker is created.
func (h *helper) maintenanceOn() (bool, error) {
	f, err := h.public.create(updates.MaintenanceFile, 0o644)
	if err == nil {
		return true, f.Close()
	}
	if cur, _, oerr := h.public.open(updates.MaintenanceFile); oerr == nil {
		return false, cur.Close()
	}
	if err := h.public.remove(updates.MaintenanceFile); err != nil {
		return false, err
	}
	f, err = h.public.create(updates.MaintenanceFile, 0o644)
	if err != nil {
		return false, err
	}
	return true, f.Close()
}

// maintenanceOff removes the marker with unlinkat (D39).
func (h *helper) maintenanceOff() error { return h.public.remove(updates.MaintenanceFile) }

func (h *helper) dumpName() string {
	return "db-" + h.run.FromVersion + "-" + h.run.RunID + ".dump"
}

// dump runs pg_dump -Fc as postgres into a file the helper created in the
// root-only dumps directory (D11, D29); the last KeepDumps stay.
func (h *helper) dump(ctx context.Context) error {
	name := h.dumpName()
	if err := h.dumps.remove(name); err != nil {
		return fail("dump", apierrors.Internal, err)
	}
	f, err := h.dumps.create(name, 0o600)
	if err != nil {
		return fail("dump", apierrors.Internal, err)
	}
	defer func() { _ = f.Close() }()
	out, err := h.env.Runner.Run(ctx, Command{User: h.cfg.PostgresUser, Path: "/usr/bin/pg_dump", Args: []string{"-Fc", "--no-password", "--", h.cfg.Database}, Stdout: f})
	if err != nil {
		return fail("dump", apierrors.Internal, fmt.Errorf("pg_dump: %w\n%s", err, out))
	}
	if err := f.Sync(); err != nil {
		return fail("dump", apierrors.Internal, err)
	}
	h.run.Dump = name
	if err := h.save(); err != nil {
		return err
	}
	return h.prune(h.dumps, ".dump", KeepDumps, name)
}

// prune keeps the newest keep entries with suffix (and always the named
// one).
func (h *helper) prune(d *Dir, suffix string, keep int, always string) error {
	names, err := d.names()
	if err != nil {
		return err
	}
	type entry struct {
		name string
		mod  time.Time
	}
	var list []entry
	for _, n := range names {
		if !strings.HasSuffix(n, suffix) || n == always {
			continue
		}
		f, _, err := d.open(n)
		if err != nil {
			continue
		}
		fi, err := f.Stat()
		_ = f.Close()
		if err == nil {
			list = append(list, entry{n, fi.ModTime()})
		}
	}
	slices.SortFunc(list, func(a, b entry) int { return b.mod.Compare(a.mod) })
	for i, e := range list {
		if i+1 >= keep {
			_ = d.remove(e.name)
			if suffix == ".deb" {
				_ = d.remove(strings.TrimSuffix(e.name, ".deb") + ".manifest.json")
				_ = d.remove(strings.TrimSuffix(e.name, ".deb") + ".manifest.json.sigs")
			}
		}
	}
	return nil
}

// cacheVerify re-verifies the cached package of version against the
// SHA-256 in its stored signed manifest (D29) and returns the open file.
func (h *helper) cacheVerify(version string) (*os.File, error) {
	mj, err := h.cache.readFile(version+".manifest.json", release.MaxManifestBytes)
	if err != nil {
		return nil, err
	}
	ms, err := h.cache.readFile(version+".manifest.json.sigs", 16<<10)
	if err != nil {
		return nil, err
	}
	if h.verifier == nil {
		if h.verifier, err = h.env.Verifier(h.env.Now); err != nil {
			return nil, err
		}
	}
	m, err := h.verifier.VerifyCachedManifest(mj, ms, version)
	if err != nil {
		return nil, err
	}
	art, ok := m.FindPackage(release.PackagePanel, h.env.Platform.OS, h.env.Platform.Arch, h.env.Platform.Distro)
	if !ok {
		return nil, fmt.Errorf("cached manifest %s has no package for this platform", version)
	}
	f, _, err := h.cache.open(version + ".deb")
	if err != nil {
		return nil, err
	}
	if err := release.VerifyArtifact(f, art); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// ensureCached makes sure the installed version's package is cached and
// verifies (the rollback target, D11, D12): a missing or damaged entry is
// fetched and verified against the same accepted index.
func (h *helper) ensureCached(ctx context.Context, version string) error {
	fetched, err := h.cachePrevious(ctx, version)
	if err != nil || !fetched {
		return err
	}
	h.run.Cached = version
	return h.save()
}

// cachePrevious caches version's verified package if it is missing or
// damaged (fetched reports a download); it never touches the journal.
func (h *helper) cachePrevious(ctx context.Context, version string) (fetched bool, err error) {
	if f, err := h.cacheVerify(version); err == nil {
		return false, f.Close()
	}
	return true, h.fetchCached(ctx, version)
}

// fetchCached fetches and verifies version's manifest and package into the
// cache against the accepted index.
func (h *helper) fetchCached(ctx context.Context, version string) error {
	mj, ms, err := h.fetchPair(ctx, updates.ManifestURL(h.cfg.BaseURL, version))
	if err != nil {
		return fail("cache", apierrors.NetworkUnavailable, err)
	}
	m, err := h.verifier.VerifyManifest(mj, ms, h.index, release.ManifestCheck{Version: version, Installed: h.installed, AllowDowngrade: true})
	if err != nil {
		return fail("cache", updates.VerifierCode(err), err)
	}
	art, ok := m.FindPackage(release.PackagePanel, h.env.Platform.OS, h.env.Platform.Arch, h.env.Platform.Distro)
	if !ok {
		return fail("cache", apierrors.UpdateUnsupportedPlatform, errors.New("no cached package for the installed version"))
	}
	for _, n := range []string{version + ".deb", version + ".manifest.json", version + ".manifest.json.sigs"} {
		if err := h.cache.remove(n); err != nil {
			return fail("cache", apierrors.Internal, err)
		}
	}
	f, err := h.cache.create(version+".deb", 0o600)
	if err != nil {
		return fail("cache", apierrors.Internal, err)
	}
	defer func() { _ = f.Close() }()
	if err := h.download(ctx, updates.ArtifactURL(h.cfg.BaseURL, version, art), art.Size, f); err != nil {
		return fail("cache", apierrors.NetworkUnavailable, err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fail("cache", apierrors.Internal, err)
	}
	if err := release.VerifyArtifact(f, art); err != nil {
		return fail("cache", updates.VerifierCode(err), err)
	}
	if err := h.cache.writeAtomic(version+".manifest.json", mj, 0o600); err != nil {
		return fail("cache", apierrors.Internal, err)
	}
	if err := h.cache.writeAtomic(version+".manifest.json.sigs", ms, 0o600); err != nil {
		return fail("cache", apierrors.Internal, err)
	}
	return nil
}

// keep moves the verified staged package into the cache with its manifest.
func (h *helper) keep(m *release.Manifest) error {
	v := updates.Plain(m.Version)
	if err := h.cache.writeAtomic(v+".manifest.json", h.manifestBytes, 0o600); err != nil {
		return err
	}
	if err := h.cache.writeAtomic(v+".manifest.json.sigs", h.manifestSigs, 0o600); err != nil {
		return err
	}
	if err := renameBetween(h.staging, stagedName(h.run.RunID), h.cache, v+".deb"); err != nil {
		return err
	}
	return h.prune(h.cache, ".deb", KeepCached, v+".deb")
}
