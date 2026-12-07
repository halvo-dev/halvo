package helper_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/panel/platform/updates/helper"
	"github.com/halvo/halvo/internal/shared/ids"
)

// stage writes stage.json as the panel's index check does (TASK-0291).
func (w *world) stage(version string) {
	w.t.Helper()
	data, _ := json.Marshal(updates.Request{RunID: ids.New(ids.UpdateRun), Version: version, Channel: "stable"})
	if err := os.WriteFile(filepath.Join(w.requests, updates.StageFile), data, 0o640); err != nil { //nolint:gosec // the panel writes it 0640 like request.json
		w.t.Fatal(err)
	}
}

// fetches counts the release host requests whose path has prefix.
func (w *world) countFetches(prefix string) func() int {
	n := 0
	w.onFetch = func(p string) {
		if strings.HasPrefix(p, prefix) && !strings.Contains(p, "manifest.json") {
			w.mu.Lock()
			n++
			w.mu.Unlock()
		}
	}
	return func() int {
		w.mu.Lock()
		defer w.mu.Unlock()
		return n
	}
}

func (w *world) cached(name string) bool {
	_, err := os.Lstat(filepath.Join(w.helperDir, "private", "cache", name))
	return err == nil
}

// TASK-0291 AC-02: a stage request downloads and verifies the new package
// and the rollback package into the root-only cache and changes nothing
// else: no install, no dump, no marker, no service action, no journaled run.
// An update to that version then installs the pre-staged copy without
// downloading it again.
// AC: SPEC-0012 AC-04
func TestStageRequestPrestagesThenApplyUsesIt(t *testing.T) {
	w := newWorld(t)
	downloads := w.countFetches("releases/1.2.0/")
	w.stage("1.2.0")
	if err := helper.Apply(context.Background(), w.env()); err != nil {
		t.Fatal(err)
	}
	if len(w.calls) != 0 || w.markerExists() {
		t.Fatalf("the pre-stage ran %+v (marker %v)", w.calls, w.markerExists())
	}
	if _, err := os.Lstat(filepath.Join(w.helperDir, "public", updates.StateFile)); err == nil {
		t.Fatal("the pre-stage journaled a run")
	}
	for _, n := range []string{"1.2.0.deb", "1.2.0.manifest.json", "1.2.0.manifest.json.sigs", "1.1.0.deb"} {
		if !w.cached(n) {
			t.Fatalf("%s not cached", n)
		}
	}
	if downloads() != 1 || !strings.Contains(w.out.String(), "pre-staged 1.2.0") {
		t.Fatalf("downloads %d, log %q", downloads(), w.out.String())
	}
	// A second trigger finds the verified copy and downloads nothing.
	if err := helper.Apply(context.Background(), w.env()); err != nil || downloads() != 1 {
		t.Fatalf("second pre-stage: %v, %d downloads", err, downloads())
	}
	w.request("1.2.0")
	if err := helper.Apply(context.Background(), w.env()); err != nil {
		t.Fatal(err)
	}
	if st := w.state(); st.Run == nil || st.Run.State != updates.StateSucceeded {
		t.Fatalf("state %+v", st.Run)
	}
	if downloads() != 1 || !strings.Contains(w.out.String(), "uses the pre-staged package") {
		t.Fatalf("the update downloaded the pre-staged package again (%d downloads)", downloads())
	}
}

// TASK-0291 AC-05 (verify before use): a pre-staged package that does not
// match the freshly verified manifest is removed and never installed; the
// update downloads and verifies the package itself.
// AC: SPEC-0012 AC-04
func TestPrestagedCopyIsVerifiedBeforeUse(t *testing.T) {
	w := newWorld(t)
	downloads := w.countFetches("releases/1.2.0/")
	w.stage("1.2.0")
	if err := helper.Apply(context.Background(), w.env()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(w.helperDir, "private", "cache", "1.2.0.deb")
	evil := []byte(strings.ToUpper(string(w.deb("1.2.0"))))
	if err := os.WriteFile(path, evil, 0o600); err != nil {
		t.Fatal(err)
	}
	run := w.request("1.2.0")
	if err := helper.Apply(context.Background(), w.env()); err != nil {
		t.Fatal(err)
	}
	if downloads() != 2 || strings.Contains(w.out.String(), "uses the pre-staged package") {
		t.Fatalf("the tampered copy was used (downloads %d)", downloads())
	}
	// The cache now holds the verified package the update installed.
	data, err := os.ReadFile(path) //nolint:gosec // the test's own helper directory
	if err != nil || string(data) != string(w.deb("1.2.0")) {
		t.Fatalf("cached 1.2.0 = %q, %v", data, err)
	}
	if st := w.state(); st.Run.RunID != run || st.Run.State != updates.StateSucceeded {
		t.Fatalf("state %+v", st.Run)
	}
}

// TASK-0291 AC-05 (cleanup, disk bound): only one pre-staged release stays,
// a stage request for a version that is not newer drops it, and nothing is
// fetched without twice the package plus the reserve free.
// AC: SPEC-0012 AC-04
func TestPrestageCleanupAndDiskBound(t *testing.T) {
	t.Run("a newer release replaces the older pre-stage", func(t *testing.T) {
		w := newWorld(t)
		w.stage("1.2.0")
		if err := helper.Apply(context.Background(), w.env()); err != nil {
			t.Fatal(err)
		}
		w.publish("1.1.0", "1.2.0", "1.3.0")
		w.stage("1.3.0")
		if err := helper.Apply(context.Background(), w.env()); err != nil {
			t.Fatal(err)
		}
		if w.cached("1.2.0.deb") || w.cached("1.2.0.manifest.json") || !w.cached("1.3.0.deb") || !w.cached("1.1.0.deb") {
			t.Fatal("want only the installed 1.1.0 and the pre-staged 1.3.0")
		}
	})
	t.Run("a version that is not newer drops the pre-stage", func(t *testing.T) {
		w := newWorld(t)
		w.stage("1.2.0")
		if err := helper.Apply(context.Background(), w.env()); err != nil {
			t.Fatal(err)
		}
		part := filepath.Join(w.helperDir, "private", "cache", "1.4.0.deb.part")
		if err := os.WriteFile(part, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		w.stage("1.1.0")
		if err := helper.Apply(context.Background(), w.env()); err != nil {
			t.Fatal(err)
		}
		if w.cached("1.2.0.deb") || w.cached("1.4.0.deb.part") || !w.cached("1.1.0.deb") {
			t.Fatal("the pre-stage was not dropped")
		}
	})
	t.Run("too little free disk", func(t *testing.T) {
		w := newWorld(t)
		downloads := w.countFetches("releases/")
		env := w.env()
		env.Statfs = func(string) (uint64, error) { return helper.PrestageReserve, nil }
		w.stage("1.2.0")
		if err := helper.Apply(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		if downloads() != 0 || w.cached("1.2.0.deb") || w.cached("1.2.0.deb.part") || !strings.Contains(w.out.String(), "not enough free disk space") {
			t.Fatalf("downloads %d, log %q", downloads(), w.out.String())
		}
	})
	t.Run("a symlinked stage request is refused", func(t *testing.T) {
		w := newWorld(t)
		target := filepath.Join(w.dir, "elsewhere.json")
		if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(w.requests, updates.StageFile)); err != nil {
			t.Fatal(err)
		}
		if err := helper.Apply(context.Background(), w.env()); err != nil {
			t.Fatal(err)
		}
		if w.cached("1.2.0.deb") || !strings.Contains(w.out.String(), "stage request refused") {
			t.Fatalf("log %q", w.out.String())
		}
	})
}

// TASK-0291 AC-03, AC-05: the panel is usable once it answers (maintenance
// off), then watched; a crash, a stop or a panel that stops answering during
// the watch still rolls the update back (failed step check). The release
// keeps the schema; one that changed it is held instead (TASK-0317,
// TestWriteAfterReadySurvivesFailedWatch).
// AC: SPEC-0012 AC-04
func TestWatchFailureAfterReadyRollsBack(t *testing.T) {
	for name, fault := range map[string]func(w *world){
		"restart": func(w *world) { w.unitPID = 200 },
		"stopped": func(w *world) { w.unitState = "failed" },
		"silent":  func(w *world) { w.healthy = false },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			shows := 0
			readyMarker := false
			w.onRun = func(c helper.Command) {
				if c.Path == "/usr/bin/systemctl" && len(c.Args) > 0 && c.Args[0] == "stop" {
					// The rollback stops the broken version; the previous
					// one is healthy again.
					w.mu.Lock()
					w.healthy, w.unitState = true, ""
					w.mu.Unlock()
				}
				if c.Path != "/usr/bin/systemctl" || len(c.Args) == 0 || c.Args[0] != "show" {
					return
				}
				shows++
				if shows == 3 {
					readyMarker = w.markerExists()
					w.mu.Lock()
					fault(w)
					w.mu.Unlock()
				}
			}
			w.request("1.2.0")
			if err := helper.Apply(context.Background(), keepSchema(w, w.env())); err == nil {
				t.Fatal("apply succeeded")
			}
			if readyMarker {
				t.Fatal("maintenance mode was still on during the watch")
			}
			st := w.state()
			if st.Run.State != updates.StateRolledBack || st.Run.FailedStep != "check" {
				t.Fatalf("state %+v", st.Run)
			}
			if !w.ran("/usr/bin/dpkg", "-i", "--force-confold", "--", filepath.Join(w.helperDir, "private", "cache", "1.1.0.deb")) {
				t.Fatal("the previous package was not reinstalled")
			}
		})
	}
}

// TASK-0291: a helper killed during the stability watch is rolled back at
// its next start, like one killed during the health check, when the
// release kept the schema (TASK-0317: otherwise it is held,
// TestInterruptedWatchKeepsWrites).
func TestInterruptedWatchIsRolledBack(t *testing.T) {
	w := newWorld(t)
	w.onRun = func(c helper.Command) {
		if c.Path == "/usr/bin/systemctl" && len(c.Args) > 0 && c.Args[0] == "show" {
			w.onRun = nil
			panic(crash{})
		}
	}
	w.request("1.2.0")
	env := keepSchema(w, w.env())
	func() {
		defer func() {
			if r := recover(); r != (crash{}) {
				t.Fatalf("no crash: %v", r)
			}
		}()
		_ = helper.Apply(context.Background(), env)
	}()
	if st := w.state(); st.Run.State != updates.StateRunning || st.Run.Step != "check" || w.markerExists() {
		t.Fatalf("after the crash %+v marker %v", st.Run, w.markerExists())
	}
	if err := helper.Apply(context.Background(), env); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if st := w.state(); st.Run.State != updates.StateRolledBack || st.Run.FailedStep != "check" {
		t.Fatalf("recovered %+v", st.Run)
	}
}

// TASK-0291 (fresh-VM finding): halvo-update.path does not start the helper
// again for a request written while it pre-stages, so the helper looks for
// a new request after the pre-stage and runs it.
func TestRequestWrittenDuringPrestageIsApplied(t *testing.T) {
	w := newWorld(t)
	w.stage("1.2.0")
	var run string
	w.onFetch = func(p string) {
		if strings.HasSuffix(p, ".deb") && run == "" {
			run = w.request("1.2.0")
		}
	}
	if err := helper.Apply(context.Background(), w.env()); err != nil {
		t.Fatal(err)
	}
	if st := w.state(); st.Run == nil || st.Run.RunID != run || st.Run.State != updates.StateSucceeded {
		t.Fatalf("the request written during the pre-stage was not applied: %+v", st.Run)
	}
}

// waitUntil waits up to 10 s for cond (checked every millisecond); the
// release host's handler uses it to hold a download until the helper
// reacted.
func waitUntil(cond func() bool) bool {
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case <-deadline.C:
			return false
		case <-tick.C:
		}
	}
	return true
}

// TASK-0301: an update request for another release, written while the
// helper pre-stages, stops the pre-stage at once (the download of the
// pre-staged release is canceled mid-transfer) and the update runs right
// away instead of waiting for the pre-stage's download to finish.
// Task: TASK-0301 AC-03
func TestRequestForAnotherReleaseStopsThePrestage(t *testing.T) {
	w := newWorld(t)
	w.publish("1.1.0", "1.2.0", "1.3.0")
	w.stage("1.2.0")
	var run string
	released := make(chan struct{})
	held := make(chan bool, 1)
	w.onFetch = func(p string) {
		if !strings.HasPrefix(p, "releases/1.2.0/") || !strings.HasSuffix(p, ".deb") {
			return
		}
		w.mu.Lock()
		first := run == ""
		if first {
			run = "pending"
		}
		w.mu.Unlock()
		if !first {
			return
		}
		id := w.request("1.3.0")
		w.mu.Lock()
		run = id
		w.mu.Unlock()
		// Hold the pre-stage's download: only a canceled pre-stage lets
		// the update go on before the deadline.
		select {
		case <-released:
			held <- false
		case <-time.After(10 * time.Second):
			held <- true
		}
	}
	env := w.env()
	env.RequestPoll = time.Millisecond
	err := helper.Apply(context.Background(), env)
	close(released)
	if err != nil {
		t.Fatal(err)
	}
	if <-held {
		t.Fatal("the update waited for the pre-stage's download")
	}
	w.mu.Lock()
	run = strings.Clone(run)
	w.mu.Unlock()
	if st := w.state(); st.Run == nil || st.Run.RunID != run || st.Run.ToVersion != "1.3.0" || st.Run.State != updates.StateSucceeded {
		t.Fatalf("the request was not applied: %+v", st.Run)
	}
	if !strings.Contains(w.out.String(), "pre-staging 1.2.0 stopped: run "+run+" requests 1.3.0") {
		t.Fatalf("log %q", w.out.String())
	}
	if w.cached("1.2.0.deb") || w.cached("1.2.0.deb.part") {
		t.Fatal("the stopped pre-stage left its package in the cache")
	}
}

// TASK-0301: an update request for the release being pre-staged is
// journaled at once (step preflight, so the run shows its download instead
// of waiting as requested), and the pre-stage's download continues as the
// update's: the package is downloaded once, then verified again and
// installed.
// Task: TASK-0301 AC-03
func TestRequestForTheStagedReleaseJoinsThePrestage(t *testing.T) {
	w := newWorld(t)
	w.stage("1.2.0")
	var run string
	journaled := false
	debs := 0
	w.onFetch = func(p string) {
		if !strings.HasPrefix(p, "releases/1.2.0/") || !strings.HasSuffix(p, ".deb") {
			return
		}
		w.mu.Lock()
		debs++
		first := debs == 1
		w.mu.Unlock()
		if !first {
			return
		}
		id := w.request("1.2.0")
		// The run is journaled while the pre-stage still downloads.
		ok := waitUntil(func() bool {
			data, err := os.ReadFile(filepath.Join(w.helperDir, "public", updates.StateFile))
			if err != nil {
				return false
			}
			st, err := updates.ParsePublicState(data)
			return err == nil && st.Run != nil && st.Run.RunID == id && st.Run.State == updates.StateRunning && st.Run.Step == "preflight"
		})
		w.mu.Lock()
		run, journaled = id, ok
		w.mu.Unlock()
	}
	env := w.env()
	env.RequestPoll = time.Millisecond
	if err := helper.Apply(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !journaled {
		t.Fatal("the run was not journaled during the pre-stage")
	}
	if st := w.state(); st.Run == nil || st.Run.RunID != run || st.Run.State != updates.StateSucceeded {
		t.Fatalf("the request was not applied: %+v", st.Run)
	}
	out := w.out.String()
	joins := strings.Index(out, "run "+run+" joins the pre-stage of 1.2.0")
	staged := strings.Index(out, "pre-staged 1.2.0")
	if joins < 0 || staged < joins || !strings.Contains(out, "uses the pre-staged package") || debs != 1 {
		t.Fatalf("%d downloads, log %q", debs, out)
	}
}
