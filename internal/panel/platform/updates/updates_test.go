package updates_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

const base = "https://example.com/r"

// fixture is a test panel whose index checks reach a fake release host
// (safehttp public client, fake resolver and dialer) signed by a key
// generated in the test.
type fixture struct {
	t     *testing.T
	key   *releasetest.Key
	clk   *clock.Manual
	web   *paneltest.FakeWeb
	p     *paneltest.Panel
	paths updates.Paths

	mu     sync.Mutex
	files  map[string][]byte
	free   uint64
	pgdump int
	noKeys bool
}

type fixtureOpts struct {
	env       map[string]string
	installed string
}

func newFixture(t *testing.T, o fixtureOpts) *fixture {
	t.Helper()
	f := &fixture{t: t, key: releasetest.NewKey(t), clk: clock.NewManual(paneltest.Epoch), files: map[string][]byte{}, free: 1 << 40, pgdump: 18}
	f.web = paneltest.NewFakeWeb(t, http.HandlerFunc(f.serve))
	f.web.PublicHost()
	dir := t.TempDir()
	f.paths = updates.Paths{RequestDir: filepath.Join(dir, "requests"), PublicDir: filepath.Join(dir, "public"), StateDir: filepath.Join(dir, "index"), DiskDir: dir}
	for _, d := range []string{f.paths.RequestDir, f.paths.PublicDir} {
		if err := os.MkdirAll(d, 0o755); err != nil { //nolint:gosec // the public directory is world-readable by design (SPEC-0012 D39)
			t.Fatal(err)
		}
	}
	if o.installed == "" {
		o.installed = "1.1.0"
	}
	f.p = paneltest.New(t, paneltest.Options{Clock: f.clk, Updates: app.UpdateOptions{
		Fetch: f.web.Config, Paths: f.paths, Installed: o.installed,
		Verifier: func() (*release.Verifier, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.noKeys {
				// Empty key slots (release_keys_missing); the production
				// slots hold a key since TASK-0334.
				return release.NewVerifier(nil, release.WithClock(f.clk.Now))
			}
			return release.NewVerifier([]release.PublicKey{f.key.PublicKey()}, release.WithClock(f.clk.Now))
		},
		Platform:    &updates.Platform{OS: "linux", Arch: "amd64", Distro: "noble"},
		Statfs:      func(string) (uint64, error) { f.mu.Lock(); defer f.mu.Unlock(); return f.free, nil },
		PgDumpMajor: func(context.Context) (int, error) { f.mu.Lock(); defer f.mu.Unlock(); return f.pgdump, nil },
		Env:         func(k string) string { return o.env[k] },
	}})
	f.setSetting("update.base_url", base)
	return f
}

func (f *fixture) setSetting(key string, v any) {
	f.t.Helper()
	if _, err := f.p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
		map[string]settings.Change{key: {Value: v}}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	data, ok := f.files[strings.TrimPrefix(r.URL.Path, "/r/")]
	f.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(data)
}

func (f *fixture) put(path string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[path] = data
}

// publish publishes the manifests of versions (contract v1.9 unless
// contracts names another) and a channel index issued at issued, valid 7
// days, with latest the last version.
func (f *fixture) publish(channel string, issued time.Time, versions ...string) map[string]release.Manifest {
	return f.publishWith(channel, issued, nil, versions...)
}

func (f *fixture) publishWith(channel string, issued time.Time, edit func(*release.Manifest), versions ...string) map[string]release.Manifest {
	f.t.Helper()
	ms := map[string][]byte{}
	out := map[string]release.Manifest{}
	for _, v := range versions {
		m := releasetest.Manifest(v, channel, []byte("deb "+v))
		if edit != nil {
			edit(&m)
		}
		data := releasetest.Marshal(m)
		ms[v] = data
		out[v] = m
		f.put("releases/"+v+"/manifest.json", data)
		f.put("releases/"+v+"/manifest.json.sigs", f.key.Sign(data))
	}
	idx := releasetest.Marshal(releasetest.Index(channel, versions[len(versions)-1], issued, 7*24*time.Hour, ms))
	f.put("channels/"+channel+".json", idx)
	f.put("channels/"+channel+".json.sigs", f.key.Sign(idx))
	return out
}

func (f *fixture) check() {
	f.t.Helper()
	if err := f.p.App.Updates.Check(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) overview(cookie string) openapi.UpdateOverview {
	f.t.Helper()
	res := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates", Cookie: cookie})
	if res.Status != http.StatusOK {
		f.t.Fatalf("getUpdates: %d %s", res.Status, res.Body)
	}
	var out openapi.UpdateOverview
	res.JSON(f.t, &out)
	return out
}

func (f *fixture) startPanel(cookie, version string) paneltest.Response {
	return f.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/updates/panel", Cookie: cookie, Body: map[string]any{"version": version}})
}

// SPEC-0012 D2, D9, D11, D32 (TASK-0114 AC-1): a check stores the verified
// index and manifest; the overview shows the available release with its
// plain-text changelog, the key IDs, the preflight, and never fetches.
// AC: SPEC-0012 AC-04
func TestCheckAndOverview(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	rootUser := f.p.CreateUser("root", true)
	root := f.p.Login(rootUser)
	ov := f.overview(root)
	if ov.Index.State != openapi.UpdateIndexNeverChecked || ov.Available != nil || ov.Preflight != nil {
		t.Fatalf("before the first check: %+v", ov.Index)
	}
	if ov.Current.Version != "1.1.0" || ov.Current.ContractVersion != "v1.11" || !ov.ReleaseKeys.Present || ov.ReleaseKeys.KeyIds[0] != f.key.KeyIDString() {
		t.Fatalf("current or keys: %+v %+v", ov.Current, ov.ReleaseKeys)
	}
	f.publish("stable", f.clk.Now().Add(-time.Hour), "1.1.0", "1.2.0")
	f.check()
	dials := len(f.web.Dials())
	ov = f.overview(root)
	if len(f.web.Dials()) != dials {
		t.Fatal("getUpdates fetched")
	}
	if ov.Index.State != openapi.UpdateIndexFresh || ov.Index.ErrorCode != nil || ov.Available == nil || ov.Available.Version != "1.2.0" || ov.Available.Changelog != "Fixes.\n" {
		t.Fatalf("after the check: %+v %+v", ov.Index, ov.Available)
	}
	if ov.Preflight == nil || !ov.Preflight.Ok || len(ov.Preflight.Checks) != 8 {
		t.Fatalf("preflight: %+v", ov.Preflight)
	}
	if ov.SelfUpdate != openapi.SelfUpdateEnabled || ov.Deployment != openapi.UpdateDeploymentPackage || ov.Maintenance {
		t.Fatalf("switches: %s %s %v", ov.SelfUpdate, ov.Deployment, ov.Maintenance)
	}
	// Preflight failures (D11, D38(15)).
	f.mu.Lock()
	f.free, f.pgdump = 10, 16
	f.mu.Unlock()
	ov = f.overview(root)
	failed := map[openapi.UpdatePreflightCheckCheck]bool{}
	for _, c := range ov.Preflight.Checks {
		if c.Status == openapi.PreflightFailed {
			failed[c.Check] = true
		}
	}
	if ov.Preflight.Ok || !failed[openapi.PreflightDiskSpace] || !failed[openapi.PreflightPgDumpVersion] || len(failed) != 2 {
		t.Fatalf("preflight failures: %v", failed)
	}
	// The index expires on the clock: expired, nothing available (D2).
	f.clk.Advance(8 * 24 * time.Hour)
	ov = f.overview(f.p.Login(rootUser))
	if ov.Index.State != openapi.UpdateIndexExpired || ov.Available != nil {
		t.Fatalf("expired: %+v", ov.Index)
	}
	// A user without admin.updates.read is refused.
	user := f.p.Login(f.p.CreateUser("plain", false))
	if res := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates", Cookie: user}); res.Status != http.StatusForbidden {
		t.Fatalf("plain user: %d %s", res.Status, res.Body)
	}
}

// TASK-0291 AC-02: a check that finds a newer release asks the root helper
// to pre-stage it (stage.json, only version and channel, 0640, replaced
// atomically and only when it changes); nothing newer or self-update off
// withdraws the request.
// AC: SPEC-0012 AC-04
func TestCheckRequestsAPrestage(t *testing.T) {
	read := func(f *fixture) (updates.Request, os.FileInfo, error) {
		path := filepath.Join(f.paths.RequestDir, updates.StageFile)
		fi, err := os.Stat(path)
		if err != nil {
			return updates.Request{}, nil, err
		}
		data, err := os.ReadFile(path) //nolint:gosec // the test's own directory
		if err != nil {
			return updates.Request{}, nil, err
		}
		r, err := updates.ParseRequest(data)
		return r, fi, err
	}
	f := newFixture(t, fixtureOpts{})
	f.publish("stable", f.clk.Now().Add(-time.Hour), "1.1.0", "1.2.0")
	f.check()
	first, fi, err := read(f)
	if err != nil || first.Version != "1.2.0" || first.Channel != "stable" || first.RequestedBy != "" || fi.Mode().Perm() != 0o640 {
		t.Fatalf("stage.json %+v %v %v", first, fi, err)
	}
	f.check()
	if again, _, err := read(f); err != nil || again.RunID != first.RunID {
		t.Fatalf("an unchanged release rewrote stage.json: %+v %v", again, err)
	}
	if _, err := os.Stat(filepath.Join(f.paths.RequestDir, updates.RequestFile)); !os.IsNotExist(err) {
		t.Fatal("the check wrote request.json")
	}
	f.publish("stable", f.clk.Now(), "1.1.0")
	f.check()
	if _, _, err := read(f); !os.IsNotExist(err) {
		t.Fatalf("nothing newer kept stage.json: %v", err)
	}
	off := newFixture(t, fixtureOpts{env: map[string]string{"HALVO_SELF_UPDATE": "disabled"}})
	off.publish("stable", off.clk.Now().Add(-time.Hour), "1.1.0", "1.2.0")
	off.check()
	if _, _, err := read(off); !os.IsNotExist(err) {
		t.Fatalf("self-update off wrote stage.json: %v", err)
	}
}

// TASK-0119 run 11: the preflight checks the panel package even when the
// release lists halvod first, and fails the artifact check for a release
// with only the daemon package.
func TestPreflightSelectsThePanelPackage(t *testing.T) {
	daemon := func(m *release.Manifest) release.Artifact {
		return releasetest.PackageManifest(release.PackageDaemon, m.Version, m.Channel, []byte("halvod "+m.Version)).Artifacts[0]
	}
	artifactCheck := func(f *fixture, root string) openapi.UpdatePreflightCheck {
		t.Helper()
		ov := f.overview(root)
		if ov.Preflight == nil {
			t.Fatal("no preflight")
		}
		for _, c := range ov.Preflight.Checks {
			if c.Check == openapi.PreflightArtifact {
				return c
			}
		}
		t.Fatalf("no artifact check: %+v", ov.Preflight)
		return openapi.UpdatePreflightCheck{}
	}
	for name, edit := range map[string]func(*release.Manifest){
		"daemon first": func(m *release.Manifest) { m.Artifacts = append([]release.Artifact{daemon(m)}, m.Artifacts...) },
		"daemon last":  func(m *release.Manifest) { m.Artifacts = append(m.Artifacts, daemon(m)) },
	} {
		f := newFixture(t, fixtureOpts{})
		root := f.p.Login(f.p.CreateUser("root", true))
		f.publishWith("stable", f.clk.Now().Add(-time.Hour), edit, "1.1.0", "1.2.0")
		f.check()
		if c := artifactCheck(f, root); c.Status != openapi.PreflightOk || !strings.HasPrefix(c.Detail, "halvo_1.2.0_amd64.deb ") {
			t.Fatalf("%s: %+v", name, c)
		}
	}
	f := newFixture(t, fixtureOpts{})
	root := f.p.Login(f.p.CreateUser("root", true))
	f.publishWith("stable", f.clk.Now().Add(-time.Hour), func(m *release.Manifest) { m.Artifacts = []release.Artifact{daemon(m)} }, "1.1.0", "1.2.0")
	f.check()
	if c := artifactCheck(f, root); c.Status != openapi.PreflightFailed {
		t.Fatalf("daemon only: %+v", c)
	}
}

// SPEC-0012 D49(4), D48 (TASK-0114 AC-1, D48): every verifier error maps to
// its fixed code; a fetch failure is unreachable and keeps the last index.
// AC: SPEC-0012 AC-04
func TestCheckVerifierCodes(t *testing.T) {
	type tc struct {
		name  string
		setup func(f *fixture)
		state openapi.UpdateIndexStateState
		code  string
	}
	now := paneltest.Epoch
	cases := []tc{
		{"expired", func(f *fixture) { f.publish("stable", now.Add(-8*24*time.Hour), "1.2.0") }, openapi.UpdateIndexExpired, "update_index_expired"},
		{"from the future", func(f *fixture) { f.publish("stable", now.Add(25*time.Hour), "1.2.0") }, openapi.UpdateIndexInvalid, "update_index_from_future"},
		{"rollback", func(f *fixture) {
			f.publish("stable", now.Add(-time.Hour), "1.2.0")
			f.check()
			f.publish("stable", now.Add(-2*time.Hour), "1.2.0")
		}, openapi.UpdateIndexInvalid, "update_index_rollback"},
		{"not in index", func(f *fixture) {
			f.publish("stable", now.Add(-time.Hour), "1.2.0")
			other := releasetest.Marshal(releasetest.Manifest("1.2.0", "stable", []byte("other")))
			f.put("releases/1.2.0/manifest.json", other)
			f.put("releases/1.2.0/manifest.json.sigs", f.key.Sign(other))
		}, openapi.UpdateIndexInvalid, "release_not_in_index"},
		{"channel mismatch", func(f *fixture) {
			idx := releasetest.Marshal(releasetest.Index("beta", "1.2.0", now.Add(-time.Hour), 24*time.Hour, map[string][]byte{"1.2.0": []byte("x")}))
			f.put("channels/stable.json", idx)
			f.put("channels/stable.json.sigs", f.key.Sign(idx))
		}, openapi.UpdateIndexInvalid, "release_mismatch"},
		{"bad signature", func(f *fixture) {
			f.publish("stable", now.Add(-time.Hour), "1.2.0")
			f.put("channels/stable.json.sigs", releasetest.NewKey(f.t).Sign(f.files["channels/stable.json"]))
		}, openapi.UpdateIndexInvalid, "release_signature_invalid"},
		{"keys missing", func(f *fixture) {
			f.publish("stable", now.Add(-time.Hour), "1.2.0")
			f.noKeys = true
		}, openapi.UpdateIndexInvalid, "release_keys_missing"},
		{"state not recorded", func(f *fixture) {
			f.publish("stable", now.Add(-time.Hour), "1.2.0")
			if err := os.WriteFile(f.paths.StateDir, []byte("not a directory"), 0o600); err != nil {
				f.t.Fatal(err)
			}
		}, openapi.UpdateIndexInvalid, "update_state_failed"},
		{"unreachable", func(f *fixture) {}, openapi.UpdateIndexUnreachable, "network_unavailable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, fixtureOpts{})
			root := f.p.Login(f.p.CreateUser("root", true))
			c.setup(f)
			f.check()
			ov := f.overview(root)
			if ov.Index.State != c.state || ov.Index.ErrorCode == nil || *ov.Index.ErrorCode != c.code || ov.Available != nil {
				t.Fatalf("%+v (code %v), want %s %s", ov.Index, deref(ov.Index.ErrorCode), c.state, c.code)
			}
		})
	}
	// Unreachable after a fresh check keeps the accepted index.
	f := newFixture(t, fixtureOpts{})
	root := f.p.Login(f.p.CreateUser("root", true))
	f.publish("stable", now.Add(-time.Hour), "1.2.0")
	f.check()
	f.mu.Lock()
	f.files = map[string][]byte{}
	f.mu.Unlock()
	f.check()
	ov := f.overview(root)
	if ov.Index.State != openapi.UpdateIndexUnreachable || ov.Index.IssuedAt == nil {
		t.Fatalf("unreachable after fresh: %+v", ov.Index)
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// SPEC-0012 D10, D29, D47(5), D48, D49(2) (TASK-0114 AC-1, AC-8): a start
// needs sudo and a session, re-verifies the stored index, writes only
// request.json {run_id, version, channel, requested_by} (0640, ≤ 4 KiB),
// records admin:update.start and refuses a second open run.
// AC: SPEC-0012 AC-04
func TestStartPanelUpdate(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	rootUser := f.p.CreateUser("root", true)
	f.publish("stable", f.clk.Now().Add(-time.Hour), "1.1.0", "1.2.0")
	f.check()

	if res := f.startPanel(f.p.Login(rootUser), "1.2.0"); res.Status != http.StatusForbidden || res.Code() != "sudo_required" {
		t.Fatalf("without sudo: %d %s", res.Status, res.Body)
	}
	key := applicationKey(t, f.p, rootUser, permissions.AdminUpdatesManage)
	if res := f.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/updates/panel", Headers: key, Body: map[string]any{"version": "1.2.0"}}); res.Status != http.StatusForbidden || res.Code() != "api_key_not_allowed" {
		t.Fatalf("application key: %d %s", res.Status, res.Body)
	}
	sudo := f.p.SudoLogin(rootUser)
	for _, v := range []string{"1.3.0", "1.1.0", "v1.2.0", "1.2.0+build"} {
		if res := f.startPanel(sudo, v); res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" {
			t.Fatalf("version %s: %d %s", v, res.Status, res.Body)
		}
	}
	res := f.startPanel(sudo, "1.2.0")
	if res.Status != http.StatusAccepted {
		t.Fatalf("start: %d %s", res.Status, res.Body)
	}
	var run openapi.UpdateRun
	res.JSON(t, &run)
	if run.State != openapi.UpdateRunRequested || run.Target != openapi.UpdateTargetPanel || run.ToVersion != "1.2.0" || deref(run.FromVersion) != "1.1.0" || run.Channel != "stable" {
		t.Fatalf("run: %+v", run)
	}
	path := filepath.Join(f.paths.RequestDir, updates.RequestFile)
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o640 || fi.Size() > updates.MaxRequestBytes {
		t.Fatalf("request.json: %v %v", fi, err)
	}
	data, _ := os.ReadFile(path) //nolint:gosec // test path
	req, err := updates.ParseRequest(data)
	if err != nil || req.RunID != run.Id || req.Version != "1.2.0" || req.Channel != "stable" || req.RequestedBy != rootUser.ID {
		t.Fatalf("request %s: %v", data, err)
	}
	var keys map[string]any
	_ = json.Unmarshal(data, &keys)
	if len(keys) != 4 {
		t.Fatalf("request members: %v", keys)
	}
	activitytest.AssertRecorded(t, f.p.Pool, genactivity.AdminUpdateStart, activitytest.HasSubject("update_run", run.Id),
		activitytest.Props(map[string]any{"from_version": "1.1.0", "to_version": "1.2.0"}))
	if res := f.startPanel(sudo, "1.2.0"); res.Status != http.StatusConflict || res.Code() != "update_in_progress" {
		t.Fatalf("second start: %d %s", res.Status, res.Body)
	}
	got := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates/runs/" + run.Id, Cookie: sudo})
	if got.Status != http.StatusOK {
		t.Fatalf("getUpdateRun: %d %s", got.Status, got.Body)
	}
}

// SPEC-0012 D9, D14, D48, D11 (TASK-0114 AC-1): disabled by env and in
// Compose (503 feature_unavailable, the notice stays), an index that
// expired since the check (503 update_index_expired, D48(1)) and a failing
// preflight (409 update_preflight_failed) write nothing.
// AC: SPEC-0012 AC-04
func TestStartPanelUpdateRefusals(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"env":     {"HALVO_SELF_UPDATE": "disabled"},
		"compose": {"HALVO_DEPLOYMENT": "compose"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, fixtureOpts{env: env})
			root := f.p.CreateUser("root", true)
			f.publish("stable", f.clk.Now().Add(-time.Hour), "1.2.0")
			f.check()
			sudo := f.p.SudoLogin(root)
			ov := f.overview(sudo)
			if ov.SelfUpdate == openapi.SelfUpdateEnabled || ov.Available == nil {
				t.Fatalf("notice: %s %v", ov.SelfUpdate, ov.Available)
			}
			if res := f.startPanel(sudo, "1.2.0"); res.Status != http.StatusServiceUnavailable || res.Code() != "feature_unavailable" {
				t.Fatalf("%d %s", res.Status, res.Body)
			}
		})
	}
	f := newFixture(t, fixtureOpts{})
	root := f.p.CreateUser("root", true)
	f.publish("stable", f.clk.Now().Add(-time.Hour), "1.2.0")
	f.check()
	sudo := f.p.SudoLogin(root)
	f.mu.Lock()
	f.free = 1
	f.mu.Unlock()
	if res := f.startPanel(sudo, "1.2.0"); res.Status != http.StatusConflict || res.Code() != "update_preflight_failed" {
		t.Fatalf("preflight: %d %s", res.Status, res.Body)
	}
	f.mu.Lock()
	f.free = 1 << 40
	f.mu.Unlock()
	f.clk.Advance(7*24*time.Hour - 50*time.Minute)
	sudo = f.p.SudoLogin(root)
	if res := f.startPanel(sudo, "1.2.0"); res.Status != http.StatusServiceUnavailable || res.Code() != "update_index_expired" {
		t.Fatalf("expired: %d %s", res.Status, res.Body)
	}
	if _, err := os.Stat(filepath.Join(f.paths.RequestDir, updates.RequestFile)); !os.IsNotExist(err) {
		t.Fatal("a refused start wrote request.json")
	}
}

// SPEC-0012 D13, D49(1) (TASK-0114 AC-1): while the helper's marker exists,
// everything except the public and session-establishing classes is 503
// maintenance with Retry-After, unless the session's user holds
// admin.updates.manage; an application key holding it is not exempt.
// AC: SPEC-0012 AC-04
func TestMaintenanceMode(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	rootUser := f.p.CreateUser("root", true)
	plainUser := f.p.CreateUser("plain", false)
	key := applicationKey(t, f.p, rootUser, permissions.AdminUpdatesManage, permissions.AdminUpdatesRead)
	marker := filepath.Join(f.paths.PublicDir, updates.MaintenanceFile)
	if err := os.WriteFile(marker, nil, 0o644); err != nil { //nolint:gosec // the marker is public by design
		t.Fatal(err)
	}
	// Sign-in still works for everyone.
	plain := f.p.Login(plainUser)
	root := f.p.Login(rootUser)
	res := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: plain})
	if res.Status != http.StatusServiceUnavailable || res.Code() != "maintenance" || res.Header.Get("Retry-After") == "" {
		t.Fatalf("plain user: %d %s %v", res.Status, res.Body, res.Header)
	}
	if res := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates", Cookie: root}); res.Status != http.StatusOK {
		t.Fatalf("root admin: %d %s", res.Status, res.Body)
	}
	var ov openapi.UpdateOverview
	f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates", Cookie: root}).JSON(t, &ov)
	if !ov.Maintenance {
		t.Fatal("overview without maintenance")
	}
	if res := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates", Headers: key}); res.Status != http.StatusServiceUnavailable || res.Code() != "maintenance" {
		t.Fatalf("application key: %d %s", res.Status, res.Body)
	}
	if res := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/health/live"}); res.Status != http.StatusOK {
		t.Fatalf("/health/live: %d", res.Status)
	}
	for _, path := range []string{"/branding/logo.png", "/health"} {
		if res := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: path}); res.Code() == "maintenance" {
			t.Fatalf("%s in maintenance: %d %s", path, res.Status, res.Body)
		}
	}
	// A role holder with admin.updates.manage bypasses too.
	holder := f.p.CreateUser("holder", false)
	grantRole(t, f.p, rootUser, holder, permissions.AdminUpdatesManage)
	if res := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates", Cookie: f.p.Login(holder)}); res.Status != http.StatusOK {
		t.Fatalf("holder: %d %s", res.Status, res.Body)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if res := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: plain}); res.Status != http.StatusOK {
		t.Fatalf("after maintenance: %d %s", res.Status, res.Body)
	}
	// After rollback_failed the marker stays on (D12): once the session
	// expired, the admin signs in again and reads the update state.
	if err := os.WriteFile(marker, nil, 0o644); err != nil { //nolint:gosec // the marker is public by design
		t.Fatal(err)
	}
	f.clk.Advance(31 * 24 * time.Hour)
	if res := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates", Cookie: root}); res.Status != http.StatusUnauthorized {
		t.Fatalf("expired session: %d %s", res.Status, res.Body)
	}
	if res := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates", Cookie: f.p.Login(rootUser)}); res.Status != http.StatusOK {
		t.Fatalf("admin after a fresh login: %d %s", res.Status, res.Body)
	}
}

// SPEC-0012 D12 (TASK-0114 AC-1): the helper's public state is imported:
// a finished run updates its row (also a run the restored database does not
// know), the detail is redacted again and the finished request is removed.
// AC: SPEC-0012 AC-04
func TestImportPublicState(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	rootUser := f.p.CreateUser("root", true)
	f.publish("stable", f.clk.Now().Add(-time.Hour), "1.2.0")
	f.check()
	sudo := f.p.SudoLogin(rootUser)
	res := f.startPanel(sudo, "1.2.0")
	var run openapi.UpdateRun
	res.JSON(t, &run)
	done := f.clk.Now().UTC()
	write := func(r updates.StateRun) {
		t.Helper()
		data, err := json.Marshal(updates.PublicState{Schema: 1, Source: base, Run: &r})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.paths.PublicDir, updates.StateFile), data, 0o644); err != nil { //nolint:gosec // public copy
			t.Fatal(err)
		}
	}
	write(updates.StateRun{RunID: run.Id, FromVersion: "1.1.0", ToVersion: "1.2.0", Channel: "stable", State: "rolled_back", Step: "rollback",
		FailedStep: "migrate", ErrorCode: "internal", Detail: "migrate failed: postgres://halvo_owner:hunter2@localhost/halvo", StartedAt: done, UpdatedAt: done, FinishedAt: &done})
	got := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates/runs/" + run.Id, Cookie: sudo})
	var r openapi.UpdateRun
	got.JSON(t, &r)
	if r.State != openapi.UpdateRunRolledBack || r.FailedStep == nil || *r.FailedStep != "migrate" || r.FinishedAt == nil || strings.Contains(deref(r.Detail), "hunter2") {
		t.Fatalf("imported run: %+v detail %q", r, deref(r.Detail))
	}
	if _, err := os.Stat(filepath.Join(f.paths.RequestDir, updates.RequestFile)); !os.IsNotExist(err) {
		t.Fatalf("finished request kept: %v", err)
	}
	// A run the database does not know (a restored dump) is inserted.
	lost := ids.New(ids.UpdateRun)
	write(updates.StateRun{RunID: lost, FromVersion: "1.1.0", ToVersion: "1.2.0", Channel: "stable", State: "succeeded", Step: "maintenance_off",
		StartedAt: done, UpdatedAt: done, FinishedAt: &done})
	got = f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates/runs/" + lost, Cookie: sudo})
	got.JSON(t, &r)
	if got.Status != http.StatusOK || r.State != openapi.UpdateRunSucceeded || r.RequestedBy != nil {
		t.Fatalf("restored run: %d %s", got.Status, got.Body)
	}
	// A symlinked or damaged copy is never imported.
	if err := os.Remove(filepath.Join(f.paths.PublicDir, updates.StateFile)); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "x.json")
	linked := ids.New(ids.UpdateRun)
	if err := os.WriteFile(target, []byte(`{"schema":1,"source":"","run":{"run_id":"`+linked+`","to_version":"1.2.0","channel":"stable","state":"running"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(f.paths.PublicDir, updates.StateFile)); err != nil {
		t.Fatal(err)
	}
	if got := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates/runs/" + linked, Cookie: sudo}); got.Status != http.StatusNotFound {
		t.Fatalf("symlinked state imported: %d %s", got.Status, got.Body)
	}
}

// applicationKey creates an application key of root with scopes.
func applicationKey(t *testing.T, p *paneltest.Panel, root paneltest.User, scopes ...permissions.Permission) map[string]string {
	t.Helper()
	list := make([]string, 0, len(scopes))
	for _, s := range scopes {
		list = append(list, string(s))
	}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: p.SudoLogin(root),
		Body: map[string]any{"description": "updates", "scopes": list}})
	if res.Status != http.StatusCreated {
		t.Fatalf("create application key: %d %s", res.Status, res.Body)
	}
	var out struct {
		Key string `json:"key"`
	}
	res.JSON(t, &out)
	return map[string]string{"Authorization": "Bearer " + out.Key}
}

// grantRole gives user a role with the admin permissions perms.
func grantRole(t *testing.T, p *paneltest.Panel, root, user paneltest.User, perms ...permissions.Permission) {
	t.Helper()
	list := make([]string, 0, len(perms))
	for _, s := range perms {
		list = append(list, string(s))
	}
	ctx := context.Background()
	role, err := p.App.Roles.Create(ctx, paneltest.Subject(root), authz.RoleInput{Name: ptr("Updaters"), Permissions: &list})
	if err != nil {
		t.Fatal(err)
	}
	res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/users/" + user.ID, Cookie: p.SudoLogin(root),
		Body: map[string]any{"role_ids": []string{role.ID}}})
	if res.Status != http.StatusOK {
		t.Fatalf("assign role: %d %s", res.Status, res.Body)
	}
}

func ptr[T any](v T) *T { return &v }

// nextUpdate waits for the next UpdateDaemon on s.
func nextUpdate(t *testing.T, s *paneltest.Stream) *daemonv1.Command {
	t.Helper()
	for {
		msg, err := s.NextIgnoringNodeSettings(t)
		if err != nil {
			t.Fatal(err)
		}
		if cmd := msg.GetCommand(); cmd.GetUpdateDaemon() != nil {
			return cmd
		}
	}
}

// SPEC-0012 D15–D17, D41, D47(5), D49(2) (TASK-0114 AC-2, AC-5): node
// updates start atomically for v1.9 nodes only, at most 3 run at once,
// UpdateDaemon carries run, version and channel, samples and results are
// bound to the node that got the command (S-04), a result frees a slot and
// a release with a newer contract waits for the panel (update_panel_first).
func TestNodeUpdates(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	rootUser := f.p.CreateUser("root", true)
	sudo := f.p.SudoLogin(rootUser)
	f.publish("stable", f.clk.Now().Add(-time.Hour), "1.1.0", "1.2.0")
	f.check()
	var daemons []*paneltest.Daemon
	var streams []*paneltest.Stream
	for _, name := range []string{"a", "b", "c", "d"} {
		d := f.p.EnrollNode("node-" + name)
		d.MustHello(t)
		daemons = append(daemons, d)
		streams = append(streams, d.Connect(t))
	}
	for _, s := range streams {
		if err := s.Send(paneltest.Heartbeat()); err != nil {
			t.Fatal(err)
		}
	}
	// TASK-0508: both supported minors (v1.11, v1.10) know
	// UpdateDaemon; a node whose last Hello was v1.8 does not.
	prev := f.p.EnrollNode("node-prev")
	prev.Contract = "v1.10"
	prev.MustHello(t)
	old := f.p.EnrollNode("node-old")
	old.MustHello(t)
	if _, err := f.p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET contract_version = 'v1.8' WHERE id = $1`, old.NodeID); err != nil {
		t.Fatal(err)
	}
	start := func(version string, nodes ...*paneltest.Daemon) paneltest.Response {
		ids := make([]string, 0, len(nodes))
		for _, d := range nodes {
			ids = append(ids, d.NodeID)
		}
		return f.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/updates/nodes", Cookie: sudo, Body: map[string]any{"node_ids": ids, "version": version}})
	}
	if res := start("1.2.0", old); res.Status != http.StatusConflict || res.Code() != "conflict" {
		t.Fatalf("v1.8 node: %d %s", res.Status, res.Body)
	}
	if res := start("1.2.0", daemons[0], old); res.Status != http.StatusConflict {
		t.Fatalf("mixed: %d %s", res.Status, res.Body)
	}
	var none int
	_ = f.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM updates.runs`).Scan(&none)
	if none != 0 {
		t.Fatalf("a refused start left %d runs", none)
	}
	if res := f.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/updates/nodes", Cookie: f.p.Login(rootUser),
		Body: map[string]any{"node_ids": []string{daemons[0].NodeID}, "version": "1.2.0"}}); res.Code() != "sudo_required" {
		t.Fatalf("without sudo: %d %s", res.Status, res.Body)
	}
	res := start("1.2.0", daemons...)
	if res.Status != http.StatusAccepted {
		t.Fatalf("start: %d %s", res.Status, res.Body)
	}
	var list openapi.UpdateRunList
	res.JSON(t, &list)
	if len(list.Data) != 4 {
		t.Fatalf("runs: %+v", list)
	}
	states := map[openapi.UpdateRunState]int{}
	for i, r := range list.Data {
		states[r.State]++
		if r.NodeId == nil || *r.NodeId != daemons[i].NodeID || r.ToVersion != "1.2.0" || r.Target != openapi.UpdateTargetNode {
			t.Fatalf("run %d: %+v", i, r)
		}
		activitytest.AssertOne(t, f.p.Pool, genactivity.AdminUpdateNodeStart, activitytest.HasSubject("update_run", r.Id),
			activitytest.HasSubject("node", daemons[i].NodeID), activitytest.Prop("to_version", "1.2.0"))
	}
	if states[openapi.UpdateRunRunning] != 3 || states[openapi.UpdateRunRequested] != 1 {
		t.Fatalf("concurrency: %v", states)
	}
	if res := start("1.2.0", daemons[0]); res.Status != http.StatusConflict || res.Code() != "update_in_progress" {
		t.Fatalf("second run: %d %s", res.Status, res.Body)
	}
	cmds := make([]*daemonv1.Command, 3)
	for i := range 3 {
		cmds[i] = nextUpdate(t, streams[i])
		u := cmds[i].GetUpdateDaemon()
		if u.GetRunId() != list.Data[i].Id || u.GetVersion() != "1.2.0" || u.GetChannel() != daemonv1.ReleaseChannel_RELEASE_CHANNEL_STABLE {
			t.Fatalf("command %d: %v", i, u)
		}
	}
	runState := func(id string) (string, int64) {
		var st string
		var done int64
		if err := f.p.Pool.QueryRow(context.Background(), `SELECT state, bytes_done FROM updates.runs WHERE id = $1`, id).Scan(&st, &done); err != nil {
			t.Fatal(err)
		}
		return st, done
	}
	// S-04: node b reports progress and a result for node a's run: dropped.
	sample := func(run string, done uint64) *daemonv1.ConnectRequest {
		return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_UpdateStatus{UpdateStatus: &daemonv1.UpdateStatus{
			RunId: run, Version: "1.2.0", Phase: daemonv1.UpdatePhase_UPDATE_PHASE_FETCHING, BytesDone: done, BytesTotal: 100}}}
	}
	success := func(cmd *daemonv1.Command) *daemonv1.ConnectRequest {
		r := paneltest.ResultMsg(cmd.GetCommandId(), "")
		r.UpdateDaemon = &daemonv1.UpdateDaemonOutcome{RunId: cmd.GetUpdateDaemon().GetRunId(), FromVersion: "1.1.0", ToVersion: "1.2.0",
			PhaseReached: daemonv1.UpdatePhase_UPDATE_PHASE_SUCCEEDED}
		return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: r}}
	}
	epochB := int64(daemons[1].Epoch) //nolint:gosec // enrollment epochs are small
	err := db.InTx(context.Background(), f.p.Pool, func(tx pgx.Tx) error {
		if err := f.p.App.Updates.ApplyUpdateStatusTx(context.Background(), tx, daemons[1].NodeID, epochB, sample(list.Data[0].Id, 50).GetUpdateStatus()); err != nil {
			return err
		}
		found, err := f.p.App.Updates.ApplyResultTx(context.Background(), tx, daemons[1].NodeID, epochB, success(cmds[0]).GetCommandResult())
		if found {
			t.Error("node b settled node a's run")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if st, done := runState(list.Data[0].Id); st != "running" || done != 0 {
		t.Fatalf("another node's reports applied: %s %d", st, done)
	}
	// The daemon acknowledges UpdateDaemon on the stream (D16): an open
	// entry of the run, never an unknown servers command.
	if err := streams[0].Send(paneltest.Accepted(cmds[0].GetCommandId(), f.clk.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := streams[0].Send(sample(list.Data[0].Id, 40)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, done := runState(list.Data[0].Id); return done == 40 })
	if err := streams[0].Send(success(cmds[0])); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { st, _ := runState(list.Data[0].Id); return st == "succeeded" })
	for line := range strings.SplitSeq(f.p.Logs.String(), "\n") {
		if strings.Contains(line, cmds[0].GetCommandId()) && strings.Contains(line, "dropped") {
			t.Fatalf("UpdateDaemon report dropped: %s", line)
		}
	}
	// The slot is free: the waiting run is sent.
	if err := f.p.App.Updates.Dispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if u := nextUpdate(t, streams[3]).GetUpdateDaemon(); u.GetRunId() != list.Data[3].Id {
		t.Fatalf("fourth node got %v", u)
	}
	// Node b settles through Hello after its restart: rolled back.
	failed := paneltest.ResultMsg(cmds[1].GetCommandId(), "update_index_expired")
	failed.UpdateDaemon = &daemonv1.UpdateDaemonOutcome{RunId: list.Data[1].Id, FromVersion: "1.1.0", ToVersion: "1.1.0",
		PhaseReached: daemonv1.UpdatePhase_UPDATE_PHASE_ROLLED_BACK, FailedPhase: daemonv1.UpdatePhase_UPDATE_PHASE_CHECKING, Detail: "token=abcdefghijklmnop"}
	if _, err := daemons[1].Hello(nil, []*daemonv1.CommandStatus{{CommandId: cmds[1].GetCommandId(), Result: failed}}); err != nil {
		t.Fatal(err)
	}
	var run openapi.UpdateRun
	f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates/runs/" + list.Data[1].Id, Cookie: sudo}).JSON(t, &run)
	if run.State != openapi.UpdateRunRolledBack || deref(run.ErrorCode) != "update_index_expired" || run.FailedStep == nil || *run.FailedStep != "check" ||
		strings.Contains(deref(run.Detail), "abcdefghijklmnop") {
		t.Fatalf("rolled back run: %+v %q", run, deref(run.Detail))
	}
	// Overview: compatibility per node (D41).
	if _, err := f.p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET contract_version = 'v1.7' WHERE id = $1`, daemons[2].NodeID); err != nil {
		t.Fatal(err)
	}
	ov := f.overview(sudo)
	compat := map[string]openapi.NodeUpdateStateCompatibility{}
	for _, n := range ov.Nodes {
		compat[n.NodeId] = n.Compatibility
	}
	if compat[daemons[0].NodeID] != openapi.NodeContractCurrent || compat[prev.NodeID] != openapi.NodeContractPrevious ||
		compat[old.NodeID] != openapi.NodeContractOutdated || compat[daemons[2].NodeID] != openapi.NodeContractOutdated {
		t.Fatalf("compatibility: %v", compat)
	}
	// D17: a release with a newer contract than the panel's.
	f.publishWith("stable", f.clk.Now().Add(-30*time.Minute), func(m *release.Manifest) { m.ContractVersion = "v1.12" }, "1.1.0", "1.3.0")
	f.check()
	if res := start("1.3.0", daemons[0]); res.Status != http.StatusConflict || res.Code() != "update_panel_first" {
		t.Fatalf("panel first: %d %s", res.Status, res.Body)
	}
}

// A node that runs as a Docker image is refused before a run exists, and with
// it the whole request, like a node that is too old. A run that already waited
// when its node changed to the image fails with the same code and is never
// sent. A node that reported nothing or runs as a service is updated.
//
// Task: TASK-0685 AC-02
func TestNodeUpdatesOfAnImage(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	sudo := f.p.SudoLogin(f.p.CreateUser("root", true))
	f.publish("stable", f.clk.Now().Add(-time.Hour), "1.1.0", "1.2.0")
	f.check()
	deployment := func(d *paneltest.Daemon, value any) {
		t.Helper()
		if _, err := f.p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET deployment = $2 WHERE id = $1`, d.NodeID, value); err != nil {
			t.Fatal(err)
		}
	}
	image, unknown, native := f.p.EnrollNode("image"), f.p.EnrollNode("unknown"), f.p.EnrollNode("native")
	for _, d := range []*paneltest.Daemon{image, unknown, native} {
		d.MustHello(t)
	}
	deployment(image, "image")
	deployment(native, "native")
	start := func(nodes ...*paneltest.Daemon) paneltest.Response {
		var ids []string
		for _, d := range nodes {
			ids = append(ids, d.NodeID)
		}
		return f.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/updates/nodes", Cookie: sudo, Body: map[string]any{"node_ids": ids, "version": "1.2.0"}})
	}
	for _, nodes := range [][]*paneltest.Daemon{{image}, {unknown, image, native}} {
		if res := start(nodes...); res.Status != http.StatusServiceUnavailable || res.Code() != "feature_unavailable" || !strings.Contains(string(res.Body), "Node image runs as a Docker image") {
			t.Errorf("%d nodes with an image: %d %s", len(nodes), res.Status, res.Body)
		}
	}
	var runs int
	if err := f.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM updates.runs`).Scan(&runs); err != nil || runs != 0 {
		t.Fatalf("a refused start left %d runs (%v)", runs, err)
	}

	// Both nodes are offline, so their runs wait.
	f.clk.Advance(infra.OnlineWindow + time.Second)
	res := start(unknown, native)
	if res.Status != http.StatusAccepted {
		t.Fatalf("start: %d %s", res.Status, res.Body)
	}
	var list openapi.UpdateRunList
	res.JSON(t, &list)
	deployment(native, "image")
	if err := f.p.App.Updates.Dispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range list.Data {
		var run openapi.UpdateRun
		f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates/runs/" + r.Id, Cookie: sudo}).JSON(t, &run)
		got[*run.NodeId] = string(run.State) + " " + deref(run.ErrorCode)
		if *run.NodeId == native.NodeID && (run.FinishedAt == nil || run.FailedStep == nil || *run.FailedStep != "fetch") {
			t.Errorf("the refused run is not finished: %+v", run)
		}
	}
	if want := map[string]string{unknown.NodeID: "requested <nil>", native.NodeID: "failed feature_unavailable"}; !maps.Equal(got, want) {
		t.Errorf("waiting runs %v, want %v", got, want)
	}
	var commands int
	if err := f.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM updates.runs WHERE command_id IS NOT NULL`).Scan(&commands); err != nil || commands != 0 {
		t.Errorf("%d runs were sent (%v)", commands, err)
	}
}

// StartNodes locks the nodes in ID order, like every other transaction that
// takes several nodes, and answers in the order of the request.
// Task: TASK-0635 AC-01
func TestStartNodesLockOrder(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	sudo := f.p.SudoLogin(f.p.CreateUser("root", true))
	f.publish("stable", f.clk.Now().Add(-time.Hour), "1.1.0", "1.2.0")
	f.check()
	var nodes []string
	for _, name := range []string{"node-a", "node-b"} {
		d := f.p.EnrollNode(name)
		d.MustHello(t)
		nodes = append(nodes, d.NodeID)
	}
	slices.Sort(nodes)
	tx, err := f.p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	lock := func(node string) error {
		_, err := tx.Exec(context.Background(), `SELECT 1 FROM infra.nodes WHERE id = $1 FOR UPDATE`, node)
		return err
	}
	if err := lock(nodes[0]); err != nil {
		t.Fatal(err)
	}
	started, done := make(chan paneltest.Response, 1), make(chan struct{})
	go func() {
		started <- f.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/updates/nodes", Cookie: sudo,
			Body: map[string]any{"node_ids": []string{nodes[1], nodes[0]}, "version": "1.2.0"}})
		close(done)
	}()
	f.p.WaitReadyOrBlocked(t, done)
	if err := lock(nodes[1]); err != nil {
		t.Errorf("the second node: %v", err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	paneltest.Wait(t, done)
	res := <-started
	if res.Status != http.StatusAccepted {
		t.Fatalf("start: %d %s (deadlock logged: %t)", res.Status, res.Body, strings.Contains(f.p.Logs.String(), "deadlock detected"))
	}
	var list openapi.UpdateRunList
	res.JSON(t, &list)
	if len(list.Data) != 2 || *list.Data[0].NodeId != nodes[1] || *list.Data[1].NodeId != nodes[0] {
		t.Errorf("runs %+v, want them in the order of the request", list.Data)
	}
	// The dispatcher sends equally old runs in ID order.
	if list.Data[0].Id >= list.Data[1].Id {
		t.Errorf("run IDs %s, %s are not in the order of the request", list.Data[0].Id, list.Data[1].Id)
	}
}

// waitFor polls cond (the stream is processed asynchronously).
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached within 20 s")
		}
		runtime.Gosched()
	}
}

// Review F3, F4, F6: the request appears only complete (no temporary file
// left), a write failure fails the committed run, a request the helper never
// journals expires after 10 minutes with the reason (and no longer blocks),
// and an unresolved rollback_failed fails the preflight.
func TestRequestLifecycle(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	rootUser := f.p.CreateUser("root", true)
	f.publish("stable", f.clk.Now().Add(-time.Hour), "1.1.0", "1.2.0")
	f.check()
	var run openapi.UpdateRun
	res := f.startPanel(f.p.SudoLogin(rootUser), "1.2.0")
	res.JSON(t, &run)
	if res.Status != http.StatusAccepted {
		t.Fatalf("start: %d %s", res.Status, res.Body)
	}
	// request.json next to the check's stage request (TASK-0291).
	if entries, _ := os.ReadDir(f.paths.RequestDir); len(entries) != 2 || entries[0].Name() != updates.RequestFile || entries[1].Name() != updates.StageFile {
		t.Fatalf("request directory: %v", entries)
	}
	// F3: never journaled → expired after 10 min, request removed.
	f.clk.Advance(11 * time.Minute)
	sudo := f.p.SudoLogin(rootUser)
	var got openapi.UpdateRun
	f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates/runs/" + run.Id, Cookie: sudo}).JSON(t, &got)
	if got.State != openapi.UpdateRunFailed || deref(got.ErrorCode) != "command_expired" || !strings.Contains(deref(got.Detail), "halvo-update.service") {
		t.Fatalf("expired run: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(f.paths.RequestDir, updates.RequestFile)); !os.IsNotExist(err) {
		t.Fatal("the expired request was kept")
	}
	// F6: an unresolved rollback_failed blocks the preflight.
	done := f.clk.Now().UTC()
	write := func(resolved bool) {
		data, _ := json.Marshal(updates.PublicState{Schema: 1, Source: base, Run: &updates.StateRun{RunID: ids.New(ids.UpdateRun), FromVersion: "1.1.0",
			ToVersion: "1.2.0", Channel: "stable", State: "rollback_failed", Step: "rollback", StartedAt: done, UpdatedAt: done, FinishedAt: &done, Resolved: resolved}})
		if err := os.WriteFile(filepath.Join(f.paths.PublicDir, updates.StateFile), data, 0o644); err != nil { //nolint:gosec // public copy
			t.Fatal(err)
		}
	}
	write(false)
	if res := f.startPanel(sudo, "1.2.0"); res.Status != http.StatusConflict || res.Code() != "update_preflight_failed" {
		t.Fatalf("after rollback_failed: %d %s", res.Status, res.Body)
	}
	ov := f.overview(sudo)
	blocked := false
	for _, c := range ov.Preflight.Checks {
		blocked = blocked || c.Check == openapi.PreflightNoOtherRun && c.Status == openapi.PreflightFailed && strings.Contains(c.Detail, "halvo update resolve")
	}
	if !blocked {
		t.Fatalf("preflight: %+v", ov.Preflight)
	}
	write(true)
	// F4: a request that cannot be written fails the committed run.
	if err := os.RemoveAll(f.paths.RequestDir); err != nil {
		t.Fatal(err)
	}
	if res := f.startPanel(sudo, "1.2.0"); res.Status != http.StatusInternalServerError {
		t.Fatalf("unwritable request: %d %s", res.Status, res.Body)
	}
	var open int
	if err := f.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM updates.runs WHERE state IN ('requested', 'running')`).Scan(&open); err != nil || open != 0 {
		t.Fatalf("open runs after a write failure: %d %v", open, err)
	}
	_ = os.MkdirAll(f.paths.RequestDir, 0o750)
	if res := f.startPanel(sudo, "1.2.0"); res.Status != http.StatusAccepted {
		t.Fatalf("start after resolve: %d %s", res.Status, res.Body)
	}
}
