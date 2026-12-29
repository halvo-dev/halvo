package helper_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/panel/platform/updates/helper"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
	"github.com/halvo/halvo/internal/shared/secret"
	"golang.org/x/sys/unix"
)

func mkfifo(path string) error { return unix.Mkfifo(path, 0o640) }

const (
	ownerURL   = "postgres://halvo_owner:owner-planted-secret@localhost/halvo" //nolint:gosec // a planted test value
	runtimeURL = "postgres://halvo:runtime-planted-secret@localhost/halvo"     //nolint:gosec // a planted test value
)

// world is an unprivileged helper environment: every root-only directory
// is owned by the test user (RootUID), a TLS release host signed by a test
// key, a fake runner for dpkg, systemctl, pg_dump, pg_restore and migrate,
// a fake database and health probe.
type world struct {
	t                                     *testing.T
	dir, requests, helperDir, creds, runD string
	envFile                               string
	key                                   *releasetest.Key
	srv                                   *httptest.Server
	uid, gid                              int

	// daemonPkg lists the halvod package of every release too: before the
	// panel package (daemonFirst), after it (daemonLast) or instead of it
	// (daemonOnly).
	daemonPkg int

	// owner is the owner URL in the credentials directory and database the
	// name in update.env.
	owner, database string

	mu         sync.Mutex
	files      map[string][]byte
	now        time.Time
	version    int64 // the fake database's goose version
	calls      []helper.Command
	healthy    bool
	restores   int
	sql        []string
	migrateErr error
	onRun      func(c helper.Command)
	onFetch    func(path string)
	foreignUID bool
	out        bytes.Buffer
	// unitState and unitPID answer systemctl show of the panel service
	// (the stability watch, TASK-0291); "" is active, 0 is PID 100.
	unitState string
	unitPID   int
	// rows are the fake database's data and dumped its copy in the run's
	// dump: pg_dump copies rows, pg_restore puts the copy back (TASK-0317).
	rows, dumped []string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	dir, err := os.MkdirTemp("", "halvo-helper-") // short path for unix sockets is not needed; stable root
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	w := &world{t: t, dir: dir, owner: ownerURL, database: "halvo", key: releasetest.NewKey(t), files: map[string][]byte{}, now: time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC),
		version: 92, healthy: true, uid: os.Getuid(), gid: os.Getgid()}
	w.requests = filepath.Join(dir, "update-requests")
	w.helperDir = filepath.Join(dir, "halvo-update")
	w.creds = filepath.Join(dir, "credentials")
	w.runD = filepath.Join(dir, "run")
	for _, d := range []string{w.requests, w.creds, w.runD} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, v := range map[string]string{helper.CredDatabaseURL: runtimeURL + "\n", helper.CredOwnerURL: ownerURL + "\n", helper.CredMasterKey: strings.Repeat("k", 32)} {
		if err := os.WriteFile(filepath.Join(w.creds, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w.srv = httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		data, ok := w.files[strings.TrimPrefix(r.URL.Path, "/r/")]
		hook := w.onFetch
		w.mu.Unlock()
		if hook != nil {
			hook(strings.TrimPrefix(r.URL.Path, "/r/"))
		}
		if !ok {
			http.NotFound(rw, r)
			return
		}
		_, _ = rw.Write(data)
	}))
	t.Cleanup(w.srv.Close)
	w.envFile = filepath.Join(dir, "update.env")
	w.writeEnv("HALVO_UPDATE_BASE_URL=" + w.srv.URL + "/r\nHALVO_UPDATE_CREDENTIALS_DIR=" + w.creds + "\nHALVO_UPDATE_RUNTIME_DIR=" + w.runD +
		"\nHALVO_UPDATE_HEALTH_URL=https://127.0.0.1:1\n# a comment\n")
	w.publish("1.1.0", "1.2.0")
	return w
}

func (w *world) writeEnv(s string) {
	w.t.Helper()
	if err := os.WriteFile(w.envFile, []byte(s), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) deb(v string) []byte { return []byte("debian package " + v) }

const (
	daemonFirst = 1 + iota
	daemonLast
	daemonOnly
)

// publish signs manifests of versions and the stable index (latest last).
func (w *world) publish(versions ...string) {
	ms := map[string][]byte{}
	for _, v := range versions {
		m := releasetest.Manifest(v, "stable", w.deb(v))
		w.files["releases/"+v+"/"+m.Artifacts[0].URL] = w.deb(v)
		if w.daemonPkg != 0 {
			daemon := []byte("halvod package " + v)
			d := releasetest.PackageManifest(release.PackageDaemon, v, "stable", daemon).Artifacts[0]
			w.files["releases/"+v+"/"+d.URL] = daemon
			switch w.daemonPkg {
			case daemonFirst:
				m.Artifacts = append([]release.Artifact{d}, m.Artifacts...)
			case daemonLast:
				m.Artifacts = append(m.Artifacts, d)
			case daemonOnly:
				m.Artifacts = []release.Artifact{d}
			}
		}
		data := releasetest.Marshal(m)
		ms[v] = data
		w.files["releases/"+v+"/manifest.json"] = data
		w.files["releases/"+v+"/manifest.json.sigs"] = w.key.Sign(data)
	}
	idx := releasetest.Marshal(releasetest.Index("stable", versions[len(versions)-1], w.now.Add(-time.Hour), 7*24*time.Hour, ms))
	w.files["channels/stable.json"] = idx
	w.files["channels/stable.json.sigs"] = w.key.Sign(idx)
}

// request writes request.json as the panel does.
func (w *world) request(version string) string {
	w.t.Helper()
	id := ids.New(ids.UpdateRun)
	data, _ := json.Marshal(updates.Request{RunID: id, Version: version, Channel: "stable", RequestedBy: ids.New(ids.User)})
	if err := os.WriteFile(filepath.Join(w.requests, updates.RequestFile), data, 0o640); err != nil { //nolint:gosec // the panel writes the request 0640 (D10)
		w.t.Fatal(err)
	}
	return id
}

func (w *world) clock() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.now
}

func (w *world) env() helper.Env {
	return helper.Env{
		RequestDir: w.requests, HelperDir: w.helperDir, EnvFile: w.envFile, Binary: "/usr/bin/halvo", RootUID: w.uid,
		Users: func(name string) (int, int, error) {
			if name == "halvo" && w.foreignUID {
				return w.uid + 1, w.gid, nil
			}
			return w.uid, w.gid, nil
		},
		Runner: (*fakeRunner)(w),
		Verifier: func(now func() time.Time) (*release.Verifier, error) {
			return release.NewVerifier([]release.PublicKey{w.key.PublicKey()}, release.WithClock(now))
		},
		Fetch: func(helper.Config) (helper.Doer, helper.Doer, error) { return w.srv.Client(), w.srv.Client(), nil },
		DB: func(_ context.Context, owner secret.Secret, name string) (helper.Facts, error) {
			if owner.Reveal() != w.owner || name != w.database {
				return helper.Facts{}, errors.New("wrong owner URL or database")
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			return helper.Facts{Size: 1 << 20, ServerMajor: 16, Version: w.version}, nil
		},
		Installed: "v1.1.0",
		Platform:  updates.Platform{OS: "linux", Arch: "amd64", Distro: "noble"},
		Now:       w.clock,
		Sleep: func(context.Context, time.Duration) error {
			w.mu.Lock()
			w.now = w.now.Add(2 * time.Second)
			w.mu.Unlock()
			return nil
		},
		Statfs: func(string) (uint64, error) { return 1 << 40, nil },
		Health: healthDoer{w},
		Out:    &w.out,
	}
}

type healthDoer struct{ w *world }

func (h healthDoer) Do(r *http.Request) (*http.Response, error) {
	h.w.mu.Lock()
	ok := h.w.healthy
	h.w.mu.Unlock()
	code := http.StatusOK
	if !ok {
		code = http.StatusServiceUnavailable
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}

type fakeRunner world

func (f *fakeRunner) Run(_ context.Context, c helper.Command) (string, error) {
	w := (*world)(f)
	w.mu.Lock()
	w.calls = append(w.calls, c)
	hook := w.onRun
	w.mu.Unlock()
	if hook != nil {
		hook(c)
	}
	for _, a := range append(slices.Clone(c.Args), c.Env...) {
		if strings.Contains(a, "planted-secret") {
			w.t.Errorf("a credential reached %s's argv or environment: %q", c.Path, a)
		}
	}
	switch {
	case c.Path == "/usr/bin/pg_dump" && slices.Equal(c.Args, []string{"--version"}):
		return "pg_dump (PostgreSQL) 16.4\n", nil
	case c.Path == "/usr/bin/pg_dump":
		if c.User != "postgres" || c.Stdout == nil {
			w.t.Errorf("pg_dump as %q", c.User)
		}
		if !w.markerExists() {
			w.t.Error("pg_dump ran without the maintenance marker")
		}
		w.mu.Lock()
		w.dumped = slices.Clone(w.rows)
		w.mu.Unlock()
		_, err := c.Stdout.WriteString("PGDMP dump")
		return "", err
	case c.Path == "/usr/bin/pg_restore":
		// Review F7: the dump's content is restored over the owner login's
		// own connection (password file, never a superuser session).
		if c.Stdin == nil || !w.ownerConn(c) {
			w.t.Errorf("pg_restore not as the owner login: %+v", c)
		}
		data, _ := io.ReadAll(c.Stdin)
		if string(data) != "PGDMP dump" {
			w.t.Errorf("pg_restore read %q", data)
		}
		w.mu.Lock()
		w.version = 92
		w.rows = slices.Clone(w.dumped)
		w.restores++
		w.mu.Unlock()
		return "", nil
	case c.Path == "/usr/bin/psql":
		sql, _ := io.ReadAll(c.Stdin)
		w.mu.Lock()
		w.sql = append(w.sql, string(sql))
		w.mu.Unlock()
		if strings.Contains(string(sql), "DROP DATABASE") {
			if c.User != "postgres" || !slices.Contains(c.Env, "PGDATABASE=postgres") || !slices.Contains(c.Args, "owner=halvo_owner") {
				w.t.Errorf("database recreation: %+v", c)
			}
			return "", nil
		}
		if !w.ownerConn(c) {
			w.t.Errorf("psql grant not as the owner login: %+v", c)
		}
		return "", nil
	case c.Path == "/usr/bin/halvo":
		if c.User != "halvo" || !slices.Equal(c.Args, []string{"migrate"}) {
			w.t.Errorf("migrate: %+v", c)
		}
		dir := ""
		for _, e := range c.Env {
			if v, ok := strings.CutPrefix(e, "CREDENTIALS_DIRECTORY="); ok {
				dir = v
			}
		}
		owner, err := os.ReadFile(filepath.Join(dir, helper.CredOwnerURL))
		if err != nil || string(owner) != w.owner {
			w.t.Errorf("owner credential %q %v", owner, err)
		}
		if fi, err := os.Stat(filepath.Join(dir, helper.CredMasterKey)); err != nil || fi.Mode().Perm() != 0o400 {
			w.t.Errorf("master key credential %v %v", fi, err)
		}
		w.mu.Lock()
		w.version = 93
		err = w.migrateErr
		w.mu.Unlock()
		return "migrate output with " + ownerURL, err
	case c.Path == "/usr/bin/systemctl" && len(c.Args) > 0 && c.Args[0] == "show":
		w.mu.Lock()
		state, pid := w.unitState, w.unitPID
		w.mu.Unlock()
		if state == "" {
			state = "active"
		}
		if pid == 0 {
			pid = 100
		}
		return fmt.Sprintf("ActiveState=%s\nMainPID=%d\nNRestarts=0\n", state, pid), nil
	case c.Path == "/usr/bin/dpkg", c.Path == "/usr/bin/systemctl":
		if c.User != "" {
			w.t.Errorf("%s as %q", c.Path, c.User)
		}
		return "", nil
	}
	w.t.Errorf("unexpected command %+v", c)
	return "", errors.New("unexpected")
}

// ownerConn reports whether c connects as the owner login through a
// password file that holds its password.
func (w *world) ownerConn(c helper.Command) bool {
	pass := ""
	for _, e := range c.Env {
		if v, ok := strings.CutPrefix(e, "PGPASSFILE="); ok {
			pass = v
		}
	}
	data, err := os.ReadFile(pass)
	return err == nil && strings.Contains(string(data), ":halvo_owner:owner-planted-secret") && slices.Contains(c.Env, "PGUSER=halvo_owner")
}

func (w *world) markerExists() bool {
	_, err := os.Lstat(filepath.Join(w.helperDir, "public", updates.MaintenanceFile))
	return err == nil
}

func (w *world) state() updates.PublicState {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.helperDir, "public", updates.StateFile))
	if err != nil {
		w.t.Fatal(err)
	}
	st, err := updates.ParsePublicState(data)
	if err != nil {
		w.t.Fatal(err)
	}
	return st
}

func (w *world) ran(path string, args ...string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.calls {
		if c.Path == path && (args == nil || slices.Equal(c.Args, args)) {
			return true
		}
	}
	return false
}

// SPEC-0012 D11, D29, D39, D42, D43 (TASK-0114 AC-1, AC-3, AC-7): a full
// apply journals every step, dumps as postgres with the marker on, keeps
// the installed package in the cache, installs only the verified staged
// copy, migrates as halvo with the credentials in a fresh directory (never
// argv), restarts, checks health, removes the marker and caches the new
// package; the state copy is public (0644), the journal 0600.
// AC: SPEC-0012 AC-04
func TestApplySucceeds(t *testing.T) {
	w := newWorld(t)
	run := w.request("1.2.0")
	if err := helper.Apply(context.Background(), w.env()); err != nil {
		t.Fatal(err)
	}
	st := w.state()
	if st.Run == nil || st.Run.RunID != run || st.Run.State != updates.StateSucceeded || st.Run.FromVersion != "1.1.0" || st.Run.ToVersion != "1.2.0" || st.Source != w.srv.URL+"/r" {
		t.Fatalf("state: %+v %+v", st, st.Run)
	}
	if w.markerExists() {
		t.Fatal("maintenance marker left on")
	}
	staged := filepath.Join(w.helperDir, "private", "staging", run+".deb")
	if !w.ran("/usr/bin/dpkg", "-i", "--force-confold", "--", staged) {
		t.Fatalf("dpkg did not install the staged copy: %+v", w.calls)
	}
	for _, c := range [][]string{{"restart", "halvo.service"}} {
		if !w.ran("/usr/bin/systemctl", c...) {
			t.Fatalf("missing systemctl %v", c)
		}
	}
	if w.ran("/usr/bin/pg_restore") {
		t.Fatal("pg_restore after a successful run")
	}
	for name, mode := range map[string]os.FileMode{
		"private/state.json": 0o600, "public/state.json": 0o644, "private/index-state.json": 0o600,
		"private/cache/1.1.0.deb": 0o600, "private/cache/1.2.0.deb": 0o600, "private/dumps/db-1.1.0-" + run + ".dump": 0o600,
	} {
		fi, err := os.Lstat(filepath.Join(w.helperDir, name))
		if err != nil || fi.Mode().Perm() != mode || !fi.Mode().IsRegular() {
			t.Errorf("%s: %v %v", name, fi, err)
		}
	}
	for name, mode := range map[string]os.FileMode{"": 0o755, "private": 0o700, "private/staging": 0o700, "private/cache": 0o700, "private/dumps": 0o700, "public": 0o755} {
		if fi, err := os.Stat(filepath.Join(w.helperDir, name)); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("dir %q: %v %v", name, fi, err)
		}
	}
	if entries, _ := os.ReadDir(w.runD); len(entries) != 0 {
		t.Fatalf("credentials left in the runtime directory: %v", entries)
	}
	// The same request again is no work (the path unit may retrigger).
	w.calls = nil
	if err := helper.Apply(context.Background(), w.env()); err != nil || len(w.calls) != 0 {
		t.Fatalf("second apply: %v %+v", err, w.calls)
	}
}

// TASK-0119 run 11: the release lists halvod next to the panel package; in
// either order the helper stages, installs and caches the panel package,
// and a release without one is update_unsupported_platform before any
// change.
func TestApplySelectsThePanelPackage(t *testing.T) {
	for _, order := range []int{daemonFirst, daemonLast} {
		w := newWorld(t)
		w.daemonPkg = order
		w.publish("1.1.0", "1.2.0")
		w.request("1.2.0")
		if err := helper.Apply(context.Background(), w.env()); err != nil {
			t.Fatalf("order %d: %v", order, err)
		}
		if st := w.state(); st.Run == nil || st.Run.State != updates.StateSucceeded {
			t.Fatalf("order %d: state %+v", order, st.Run)
		}
		cache, err := os.OpenRoot(filepath.Join(w.helperDir, "private", "cache"))
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range []string{"1.1.0", "1.2.0"} {
			data, err := cache.ReadFile(v + ".deb")
			if err != nil || !bytes.Equal(data, w.deb(v)) {
				t.Fatalf("order %d: cached %s = %q %v, want the panel package", order, v, data, err)
			}
		}
		_ = cache.Close()
	}
	w := newWorld(t)
	w.daemonPkg = daemonOnly
	w.publish("1.1.0", "1.2.0")
	w.request("1.2.0")
	if err := helper.Apply(context.Background(), w.env()); err == nil {
		t.Fatal("apply of a daemon-only release succeeded")
	}
	if st := w.state(); st.Run == nil || st.Run.State != updates.StateFailed || st.Run.ErrorCode != "update_unsupported_platform" || st.Run.FailedStep != "preflight" {
		t.Fatalf("daemon-only: %+v", st.Run)
	}
	if w.ran("/usr/bin/dpkg") || w.markerExists() {
		t.Fatalf("daemon-only: calls %+v marker %v", w.calls, w.markerExists())
	}
}

// SPEC-0012 D12, D38(10) (TASK-0114 AC-1): a failing migration rolls back:
// the run's dump is restored (the database equals the one before), the
// cached previous package is re-verified and installed, the service
// restarted and the marker removed; rolled_back with the failing step and
// the redacted output.
// AC: SPEC-0012 AC-04
func TestRollbackAfterFailingMigration(t *testing.T) {
	w := newWorld(t)
	w.migrateErr = errors.New("exit status 1")
	w.request("1.2.0")
	if err := helper.Apply(context.Background(), w.env()); err == nil {
		t.Fatal("apply succeeded")
	}
	st := w.state()
	if st.Run.State != updates.StateRolledBack || st.Run.FailedStep != "migrate" || st.Run.ErrorCode != "internal" {
		t.Fatalf("run: %+v", st.Run)
	}
	if strings.Contains(st.Run.Detail, "owner-planted-secret") {
		t.Fatalf("detail not redacted: %s", st.Run.Detail)
	}
	if !w.ran("/usr/bin/pg_restore") || w.version != 92 {
		t.Fatalf("database not restored (version %d)", w.version)
	}
	if !w.ran("/usr/bin/dpkg", "-i", "--force-confold", "--", filepath.Join(w.helperDir, "private", "cache", "1.1.0.deb")) {
		t.Fatal("previous package not reinstalled")
	}
	if w.markerExists() {
		t.Fatal("marker left on after a rollback")
	}
}

// SPEC-0012 D12, D38(10): a failing health check rolls back; the database
// is restored only because the new release migrated it (the previous
// binary refuses a newer schema); without a schema change nothing is
// restored.
func TestRollbackAfterFailingHealth(t *testing.T) {
	for _, migrated := range []bool{true, false} {
		w := newWorld(t)
		w.healthy = false
		w.onRun = func(c helper.Command) {
			if c.Path == "/usr/bin/dpkg" && strings.Contains(c.Args[len(c.Args)-1], "cache") {
				w.mu.Lock()
				w.healthy = true // the previous release is healthy
				w.mu.Unlock()
			}
		}
		w.request("1.2.0")
		env := w.env()
		if !migrated {
			// A release without a new migration: the fake migrate keeps the version.
			inner := env.Runner
			env.Runner = runnerFunc(func(ctx context.Context, c helper.Command) (string, error) {
				out, err := inner.Run(ctx, c)
				if c.Path == "/usr/bin/halvo" {
					w.mu.Lock()
					w.version = 92
					w.mu.Unlock()
				}
				return out, err
			})
		}
		if err := helper.Apply(context.Background(), env); err == nil {
			t.Fatal("apply succeeded")
		}
		st := w.state()
		if st.Run.State != updates.StateRolledBack || st.Run.FailedStep != "health" {
			t.Fatalf("migrated %v: %+v", migrated, st.Run)
		}
		if w.ran("/usr/bin/pg_restore") != migrated {
			t.Fatalf("migrated %v: pg_restore ran %v", migrated, w.ran("/usr/bin/pg_restore"))
		}
		if w.version != 92 {
			t.Fatalf("database version %d after rollback", w.version)
		}
	}
}

type runnerFunc func(ctx context.Context, c helper.Command) (string, error)

func (f runnerFunc) Run(ctx context.Context, c helper.Command) (string, error) { return f(ctx, c) }

// SPEC-0012 D12, D29 (TASK-0114 AC-3, negative 3; review F5): the cached
// previous package is re-verified before the rollback install; a replaced
// cache entry is never installed but fetched and verified again.
func TestRollbackRefetchesReplacedCache(t *testing.T) {
	w := newWorld(t)
	w.migrateErr = errors.New("exit status 1")
	cached := filepath.Join(w.helperDir, "private", "cache", "1.1.0.deb")
	w.onRun = func(c helper.Command) {
		if c.Path == "/usr/bin/dpkg" && strings.Contains(c.Args[len(c.Args)-1], "staging") {
			_ = os.Remove(cached)
			_ = os.WriteFile(cached, []byte("evil package 1.1.0"), 0o600)
		}
		if c.Path == "/usr/bin/dpkg" && c.Args[len(c.Args)-1] == cached {
			if data, _ := os.ReadFile(cached); string(data) != string(w.deb("1.1.0")) { //nolint:gosec // test path
				t.Errorf("dpkg -i got %q", data)
			}
		}
	}
	w.request("1.2.0")
	if err := helper.Apply(context.Background(), w.env()); err == nil {
		t.Fatal("apply succeeded")
	}
	if st := w.state(); st.Run.State != updates.StateRolledBack || w.markerExists() {
		t.Fatalf("run %+v marker %v", st.Run, w.markerExists())
	}
}

// SPEC-0012 D12 (review F5): when the replaced cache entry cannot be fetched
// again, the run is rollback_failed, the marker stays on, and the printed
// steps name the cause, restore the dump through root's shell into a
// recreated database and never tell root to install the refused file.
func TestRollbackFailedManualSteps(t *testing.T) {
	w := newWorld(t)
	w.migrateErr = errors.New("exit status 1")
	cached := filepath.Join(w.helperDir, "private", "cache", "1.1.0.deb")
	w.onRun = func(c helper.Command) {
		if c.Path == "/usr/bin/dpkg" && strings.Contains(c.Args[len(c.Args)-1], "staging") {
			_ = os.Remove(cached)
			_ = os.WriteFile(cached, []byte("evil package 1.1.0"), 0o600)
			w.mu.Lock()
			w.files = map[string][]byte{} // the release host is gone
			w.mu.Unlock()
		}
	}
	run := w.request("1.2.0")
	if err := helper.Apply(context.Background(), w.env()); err == nil {
		t.Fatal("apply succeeded")
	}
	st := w.state()
	if st.Run.State != updates.StateRollbackFailed || !w.markerExists() {
		t.Fatalf("run %+v marker %v", st.Run, w.markerExists())
	}
	if w.ran("/usr/bin/dpkg", "-i", "--force-confold", "--", cached) {
		t.Fatal("the replaced cache entry was installed")
	}
	out := w.out.String()
	for _, want := range []string{"Cause: ", "did not verify: do not install it", "halvo update rollback", "< " + w.helperDir + "/private/dumps/db-1.1.0-" + run + ".dump", "DROP DATABASE", "halvo update resolve"} {
		if !strings.Contains(out, want) {
			t.Errorf("manual steps without %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "dpkg -i "+cached) || strings.Contains(out, "planted-secret") {
		t.Fatalf("manual steps:\n%s", out)
	}
}

// SPEC-0012 D10, D39 (TASK-0114 AC-4, negative 1, 4): a symlinked request
// directory, a symlinked, oversized, malformed or foreign-owned request.json
// are refused before anything is created; nothing is followed, the target
// stays untouched, no state and no marker exist.
func TestRequestRefusals(t *testing.T) {
	cases := map[string]func(w *world){
		"symlinked request.json": func(w *world) {
			target := filepath.Join(w.dir, "victim.json")
			data, _ := json.Marshal(updates.Request{RunID: ids.New(ids.UpdateRun), Version: "1.2.0", Channel: "stable"})
			_ = os.WriteFile(target, data, 0o640) //nolint:gosec // as the panel writes it
			_ = os.Symlink(target, filepath.Join(w.requests, updates.RequestFile))
		},
		"symlinked request directory": func(w *world) {
			real := filepath.Join(w.dir, "elsewhere")
			_ = os.MkdirAll(real, 0o700)
			data, _ := json.Marshal(updates.Request{RunID: ids.New(ids.UpdateRun), Version: "1.2.0", Channel: "stable"})
			_ = os.WriteFile(filepath.Join(real, updates.RequestFile), data, 0o640) //nolint:gosec // as the panel writes it
			_ = os.RemoveAll(w.requests)
			_ = os.Symlink(real, w.requests)
		},
		"oversized": func(w *world) {
			_ = os.WriteFile(filepath.Join(w.requests, updates.RequestFile), bytes.Repeat([]byte(" "), updates.MaxRequestBytes+1), 0o640) //nolint:gosec // as the panel writes it
		},
		"malformed": func(w *world) {
			_ = os.WriteFile(filepath.Join(w.requests, updates.RequestFile), []byte(`{"run_id":"x","version":"1.2.0; rm -rf /","channel":"stable"}`), 0o640) //nolint:gosec // as the panel writes it
		},
		"extra member": func(w *world) {
			_ = os.WriteFile(filepath.Join(w.requests, updates.RequestFile), []byte(`{"run_id":"`+ids.New(ids.UpdateRun)+`","version":"1.2.0","channel":"stable","requested_by":"","url":"https://evil"}`), 0o640) //nolint:gosec // as the panel writes it
		},
		"foreign owner": func(w *world) {
			w.request("1.2.0")
			w.foreignUID = true
		},
		"fifo": func(w *world) {
			if err := mkfifo(filepath.Join(w.requests, updates.RequestFile)); err != nil {
				w.t.Fatalf("mkfifo: %v", err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			setup(w)
			err := helper.Apply(context.Background(), w.env())
			if !errors.Is(err, helper.ErrRequestRefused) {
				t.Fatalf("err %v", err)
			}
			if _, err := os.Stat(filepath.Join(w.helperDir, "public", updates.StateFile)); !os.IsNotExist(err) {
				t.Fatal("a refused request was journaled")
			}
			if w.markerExists() || len(w.calls) != 0 {
				t.Fatalf("marker %v calls %+v", w.markerExists(), w.calls)
			}
		})
	}
	// No request: nothing to do.
	w := newWorld(t)
	if err := helper.Apply(context.Background(), w.env()); err != nil || len(w.calls) != 0 {
		t.Fatalf("no request: %v %+v", err, w.calls)
	}
}

// SPEC-0012 D29, D39 (TASK-0114 AC-4, negative 3, 4): symlinks planted at
// the maintenance marker, the staged artifact and the dump never make the
// helper write through them: each is removed with unlinkat and replaced by
// the helper's own file; a symlink at the old /var/lib/halvo/maintenance
// place is never touched; the victims keep their bytes.
func TestPlantedSymlinksAreNotFollowed(t *testing.T) {
	w := newWorld(t)
	run := w.request("1.2.0")
	victim := filepath.Join(w.dir, "victim")
	if err := os.WriteFile(victim, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"public", "private/staging", "private/dumps"} {
		if err := os.MkdirAll(filepath.Join(w.helperDir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Chmod(w.helperDir, 0o755)                          //nolint:gosec // the helper directory's mode (D50)
	_ = os.Chmod(filepath.Join(w.helperDir, "public"), 0o755) //nolint:gosec // the public directory's mode (D50)
	old := filepath.Join(w.dir, "halvo")
	_ = os.MkdirAll(old, 0o755) //nolint:gosec // the old /var/lib/halvo place
	links := []string{
		filepath.Join(w.helperDir, "public", updates.MaintenanceFile),
		filepath.Join(w.helperDir, "private", "staging", run+".deb"),
		filepath.Join(w.helperDir, "private", "dumps", "db-1.1.0-"+run+".dump"),
		filepath.Join(old, "maintenance"),
	}
	for _, l := range links {
		if err := os.Symlink(victim, l); err != nil {
			t.Fatal(err)
		}
	}
	sawMarker := false
	w.onRun = func(c helper.Command) {
		if c.Path == "/usr/bin/pg_dump" && len(c.Args) > 1 {
			fi, err := os.Lstat(links[0])
			sawMarker = err == nil && fi.Mode().IsRegular()
		}
	}
	if err := helper.Apply(context.Background(), w.env()); err != nil {
		t.Fatal(err)
	}
	if !sawMarker {
		t.Fatal("the marker was not a regular file during the dump")
	}
	if data, _ := os.ReadFile(victim); string(data) != "precious" { //nolint:gosec // test path
		t.Fatalf("victim changed: %q", data)
	}
	if fi, err := os.Lstat(links[3]); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link at the old marker place was touched")
	}
	fi, err := os.Lstat(filepath.Join(w.helperDir, "private", "dumps", "db-1.1.0-"+run+".dump"))
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("dump: %v %v", fi, err)
	}
}

// SPEC-0012 D48(1), D49(4) (TASK-0114 AC-1): an index that expires while
// the run is under way is caught by the recheck immediately before the
// install: failed with update_index_expired before the swap, marker off.
// A downgrade request is refused by the verifier (validation_failed).
// AC: SPEC-0012 AC-04
func TestIndexExpiresBeforeInstall(t *testing.T) {
	w := newWorld(t)
	// The clock passes the index deadline while the cache entry of the
	// installed version downloads (after every other verification).
	w.onFetch = func(path string) {
		if strings.HasSuffix(path, "_1.1.0_amd64.deb") {
			w.mu.Lock()
			w.now = w.now.Add(8 * 24 * time.Hour)
			w.mu.Unlock()
		}
	}
	w.request("1.2.0")
	if err := helper.Apply(context.Background(), w.env()); err == nil {
		t.Fatal("apply succeeded")
	}
	st := w.state()
	if st.Run.State != updates.StateFailed || st.Run.ErrorCode != "update_index_expired" || st.Run.FailedStep != "install" || w.markerExists() {
		t.Fatalf("run %+v marker %v", st.Run, w.markerExists())
	}
	if w.ran("/usr/bin/dpkg") {
		t.Fatal("installed after the index expired")
	}

	w = newWorld(t)
	w.request("1.1.0")
	_ = helper.Apply(context.Background(), w.env())
	if st := w.state(); st.Run.State != updates.StateFailed || st.Run.ErrorCode != "validation_failed" {
		t.Fatalf("downgrade: %+v", st.Run)
	}
}

// SPEC-0012 D42 (TASK-0114 AC-6): update.env must be root's 0600 regular
// file and is read only through the bounded parser; unknown keys and a
// non-https source are refused.
func TestUpdateEnvRefusals(t *testing.T) {
	w := newWorld(t)
	w.request("1.2.0")
	_ = os.Chmod(w.envFile, 0o644) //nolint:gosec // the refused mode under test
	if err := helper.Apply(context.Background(), w.env()); err == nil {
		t.Fatal("a 0644 update.env was read")
	}
	_ = os.Chmod(w.envFile, 0o600)
	for _, content := range []string{
		"HALVO_UPDATE_BASE_URL=http://releases.example.com\n",
		"HALVO_UPDATE_BASE_URL=https://r.example.com\nHALVO_DATABASE_URL=postgres://x\n",
		"HALVO_UPDATE_BASE_URL=https://r.example.com\nHALVO_UPDATE_HEALTH_URL=http://10.0.0.1:8443\n",
		"HALVO_UPDATE_BASE_URL=https://r.example.com\nHALVO_UPDATE_DATABASE=--help\n",
	} {
		w.writeEnv(content)
		if err := helper.Apply(context.Background(), w.env()); err == nil {
			t.Fatalf("accepted %q", content)
		}
	}
	// TASK-0135 review L5: the D43 directory checks of envfile apply too:
	// update.env in a directory others can write is refused.
	w.writeEnv("HALVO_UPDATE_BASE_URL=" + w.srv.URL + "/r\n")
	dir := filepath.Dir(w.envFile)
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil { //nolint:gosec // the refused mode under test
		t.Fatal(err)
	}
	if _, err := helper.LoadConfig(w.envFile, os.Getuid()); err == nil || !strings.Contains(err.Error(), "writable by group or others") {
		t.Fatalf("update.env in a world-writable directory: %v", err)
	}
	if err := os.Chmod(dir, st.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(w.dir, "link.env")
	_ = os.Symlink(w.envFile, link)
	env := w.env()
	env.EnvFile = link
	if err := helper.Apply(context.Background(), env); err == nil {
		t.Fatal("a symlinked update.env was read")
	}
}

// SPEC-0012 D12 (TASK-0114 AC-1; review F2): `halvo update rollback` of a
// succeeded run reinstalls the re-verified previous package and keeps the
// database when the schema did not change; when it changed, the dump is
// restored only with --restore-database (refused otherwise, naming the
// dump's age).
// AC: SPEC-0012 AC-04
func TestRollbackCommand(t *testing.T) {
	for _, migrated := range []bool{false, true} {
		w := newWorld(t)
		env := w.env()
		inner := env.Runner
		env.Runner = runnerFunc(func(ctx context.Context, c helper.Command) (string, error) {
			out, err := inner.Run(ctx, c)
			if c.Path == "/usr/bin/halvo" && !migrated {
				w.mu.Lock()
				w.version = 92 // a release without a new migration
				w.mu.Unlock()
			}
			return out, err
		})
		w.request("1.2.0")
		if err := helper.Apply(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		w.calls, w.restores = nil, 0
		err := helper.Rollback(context.Background(), env, helper.RollbackOptions{})
		if migrated {
			if err == nil || !strings.Contains(err.Error(), "--restore-database") || len(w.calls) != 0 {
				t.Fatalf("schema changed, no flag: %v %+v", err, w.calls)
			}
			if err := helper.Rollback(context.Background(), env, helper.RollbackOptions{RestoreDatabase: true}); err != nil {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		st := w.state()
		if st.Run.State != updates.StateRolledBack || w.markerExists() {
			t.Fatalf("migrated %v: run %+v marker %v", migrated, st.Run, w.markerExists())
		}
		if (w.restores == 1) != migrated || !w.ran("/usr/bin/dpkg", "-i", "--force-confold", "--", filepath.Join(w.helperDir, "private", "cache", "1.1.0.deb")) {
			t.Fatalf("migrated %v: restores %d calls %+v", migrated, w.restores, w.calls)
		}
	}
	// Without any run there is nothing to roll back.
	if err := helper.Rollback(context.Background(), newWorld(t).env(), helper.RollbackOptions{}); err == nil {
		t.Fatal("rollback without a run")
	}
}

// crash is the panic a test runner hook raises to kill the helper.
type crash struct{}

// SPEC-0012 D11, D12 (review F1): a helper killed after the package swap
// leaves the run running; the next start recovers it first (rolled back
// with the journaled dump and schema version, marker off) and only then
// looks at requests; one killed before the swap fails with the marker off.
func TestInterruptedRunIsRecovered(t *testing.T) {
	for _, at := range []string{"migrate", "dump"} {
		w := newWorld(t)
		w.onRun = func(c helper.Command) {
			if at == "migrate" && c.Path == "/usr/bin/halvo" || at == "dump" && c.Path == "/usr/bin/pg_dump" && len(c.Args) > 1 {
				w.onRun = nil
				panic(crash{})
			}
		}
		run := w.request("1.2.0")
		func() {
			defer func() {
				if r := recover(); r != (crash{}) {
					t.Fatalf("no crash: %v", r)
				}
			}()
			_ = helper.Apply(context.Background(), w.env())
		}()
		if st := w.state(); st.Run.State != updates.StateRunning || st.Run.Step != at || !w.markerExists() {
			t.Fatalf("%s: after the crash %+v", at, st.Run)
		}
		w.calls, w.restores = nil, 0
		if err := helper.Apply(context.Background(), w.env()); err != nil {
			t.Fatalf("%s: recovery: %v", at, err)
		}
		st := w.state()
		want := updates.StateRolledBack
		if at == "dump" {
			want = updates.StateFailed
		}
		if st.Run.RunID != run || st.Run.State != want || st.Run.FailedStep != at || w.markerExists() || !strings.Contains(st.Run.Detail, "interrupted at step "+at) {
			t.Fatalf("%s: recovered %+v marker %v", at, st.Run, w.markerExists())
		}
		if at == "migrate" && (w.restores != 1 || !w.ran("/usr/bin/dpkg", "-i", "--force-confold", "--", filepath.Join(w.helperDir, "private", "cache", "1.1.0.deb"))) {
			t.Fatalf("not rolled back: %d %+v", w.restores, w.calls)
		}
		if at == "dump" && w.ran("/usr/bin/dpkg") {
			t.Fatal("a run interrupted before the swap installed something")
		}
	}
}

// SPEC-0012 D12 (review F6): after rollback_failed no new run starts until
// `halvo update rollback` or `halvo update resolve`; the refused run is not
// journaled, so the failed run's journal (dump, from_version) and its
// marker stay. A run fails before the swap without removing a marker it
// did not create.
func TestRollbackFailedBlocksNewRuns(t *testing.T) {
	w := newWorld(t)
	w.migrateErr = errors.New("exit status 1")
	w.healthy = false
	first := w.request("1.2.0")
	_ = helper.Apply(context.Background(), w.env())
	if st := w.state(); st.Run.State != updates.StateRollbackFailed || !w.markerExists() {
		t.Fatalf("setup: %+v", st.Run)
	}
	w.migrateErr, w.healthy, w.calls = nil, true, nil
	w.request("1.2.0")
	if err := helper.Apply(context.Background(), w.env()); !errors.Is(err, helper.ErrBlocked) || len(w.calls) != 0 {
		t.Fatalf("new run after rollback_failed: %v %+v", err, w.calls)
	}
	if st := w.state(); st.Run.RunID != first || !w.markerExists() {
		t.Fatalf("journal or marker changed: %+v", st.Run)
	}
	if err := helper.Resolve(context.Background(), w.env()); err != nil {
		t.Fatal(err)
	}
	if st := w.state(); !st.Run.Resolved || w.markerExists() {
		t.Fatalf("resolve: %+v", st.Run)
	}
	// An operator's marker is not this run's: a pre-swap failure keeps it.
	if err := os.WriteFile(filepath.Join(w.helperDir, "public", updates.MaintenanceFile), nil, 0o644); err != nil { //nolint:gosec // public by design
		t.Fatal(err)
	}
	w.mu.Lock()
	w.files = map[string][]byte{} // the release host is gone: preflight fails
	w.mu.Unlock()
	if err := helper.Apply(context.Background(), w.env()); err == nil {
		t.Fatal("apply succeeded")
	}
	if st := w.state(); st.Run.State != updates.StateFailed || !w.markerExists() {
		t.Fatalf("pre-swap failure: %+v marker %v", st.Run, w.markerExists())
	}
}

// S-13 (review F8): the error Apply returns for the log is redacted like
// the journal.
func TestApplyErrorIsRedacted(t *testing.T) {
	w := newWorld(t)
	w.migrateErr = errors.New("exit status 1")
	w.request("1.2.0")
	err := helper.Apply(context.Background(), w.env())
	if err == nil || strings.Contains(err.Error(), "planted-secret") || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("returned error: %v", err)
	}
}
