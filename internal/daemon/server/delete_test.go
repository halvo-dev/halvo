package server

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// deleteFakes stand in for file operations, the authority, the root
// registry, the migration job and the data directory, and record the order
// of their calls.
type deleteFakes struct {
	mu         sync.Mutex
	calls      []string
	exists     bool
	purgeSteps int
	purged     int
	deprovFail int
	// deprovPending answers quota.ErrReleasePending that many times.
	deprovPending int
	blockPurge    bool
	workersGate   chan struct{}
}

func (f *deleteFakes) record(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *deleteFakes) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *deleteFakes) count(s string) int {
	n := 0
	for _, c := range f.list() {
		if c == s {
			n++
		}
	}
	return n
}

func (f *deleteFakes) CancelServer(ctx context.Context, _ string) error {
	if f.workersGate != nil {
		select {
		case <-f.workersGate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.record("workers")
	return nil
}
func (f *deleteFakes) CloseServer(string) { f.record("sessions") }
func (f *deleteFakes) Retire(context.Context, string) error {
	f.record("retire")
	return nil
}
func (f *deleteFakes) CancelForDelete(context.Context, string) error {
	f.record("migration")
	return nil
}
func (f *deleteFakes) Leftovers(ctx context.Context, _ string, staging func(context.Context) error) error {
	f.record("leftovers")
	return staging(ctx)
}
func (f *deleteFakes) Exists(string) (bool, error) { return f.exists, nil }
func (f *deleteFakes) Purge(ctx context.Context, _ string, c fs.PurgeCursor, _ fs.PurgeBudget) (fs.PurgeCursor, bool, error) {
	f.mu.Lock()
	block := f.blockPurge
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return c, false, ctx.Err()
	}
	f.record("purge")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.purged++
	return c, f.purged >= f.purgeSteps, nil
}
func (f *deleteFakes) PurgeStaging(context.Context, string, fs.PurgeCursor, fs.PurgeBudget) (fs.PurgeCursor, bool, error) {
	f.record("staging")
	return fs.PurgeCursor{}, true, nil
}
func (f *deleteFakes) Deprovision(context.Context, string) error {
	f.record("deprovision")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deprovFail > 0 {
		f.deprovFail--
		return errors.New("umount: device busy")
	}
	if f.deprovPending > 0 {
		f.deprovPending--
		return quota.ErrReleasePending
	}
	return nil
}

type deleteHarness struct {
	*harness
	f      *deleteFakes
	hooks  []string
	hookMu sync.Mutex
}

func newDeleteHarness(t *testing.T, ready bool) *deleteHarness {
	t.Helper()
	h := newHarness(t, ready)
	h.m.Close()
	d := &deleteHarness{harness: h, f: &deleteFakes{exists: true, purgeSteps: 3}}
	h.o.Delete = DeleteOptions{Workers: d.f, Sessions: d.f, Roots: d.f, Migration: d.f, Data: d.f, Forget: func(string) { d.f.record("forget") }}
	h.o.Hook = d.hook
	m, err := New(context.Background(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	h.m = m
	return d
}

func (d *deleteHarness) hook(point string, _ *store.Command) error {
	if strings.HasPrefix(point, "before:delete:") {
		d.hookMu.Lock()
		d.hooks = append(d.hooks, strings.TrimPrefix(point, "before:delete:"))
		d.hookMu.Unlock()
	}
	return nil
}

func (d *deleteHarness) reopen(t *testing.T) {
	t.Helper()
	m, err := New(context.Background(), d.o)
	if err != nil {
		t.Fatal(err)
	}
	d.m = m
	settle()
}

// settle lets the deletion's waits (exit confirmation, backoff) run on the
// synctest clock.
func settle() {
	synctest.Sleep(time.Minute)
}

func (d *deleteHarness) deleteNow(t *testing.T, server string) *store.Command {
	t.Helper()
	c := d.submit(t, lifecycleCommand(server, "delete", 0))
	settle()
	return d.result(t, c)
}

func (d *deleteHarness) deletion(t *testing.T) *store.Deletion {
	t.Helper()
	rec, err := d.s.Deletion(context.Background(), d.spec.GetServerId())
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func (d *deleteHarness) gone(t *testing.T) {
	t.Helper()
	servers, err := d.s.Servers(context.Background())
	if err != nil || len(servers) != 0 {
		t.Fatal("server row left", servers, err)
	}
	rows, err := d.s.ServerRows(context.Background(), d.spec.GetServerId())
	if err != nil || rows {
		t.Fatal("local rows left", err)
	}
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	if d.rt.process != nil {
		t.Fatal("container left")
	}
}

var wantCalls = []string{"migration", "workers", "sessions", "retire", "leftovers", "staging", "purge", "purge", "purge", "deprovision", "forget"}

// AC-30, AC-58: a running server with an open start is deleted in the
// phase order; the start fails start_canceled; every later command fails
// server_deleting; a second DeleteServer succeeds untouched.
// AC: SPEC-0005 AC-30
// AC: SPEC-0005 AC-58
func TestDeletePhaseOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDeleteHarness(t, false)
		defer d.close()
		d.send(t, "create")
		start := d.send(t, "start")
		if d.state(t) != daemonv1.ServerState_SERVER_STATE_STARTING {
			t.Fatal("not starting")
		}
		del := d.deleteNow(t, d.spec.GetServerId())
		want(t, del, "done", "")
		want(t, d.result(t, start), "done", "start_canceled")
		if got := d.f.list(); !slices.Equal(got, wantCalls) {
			t.Fatal("call order", got)
		}
		if !slices.Equal(d.hooks, deletionPhases) {
			t.Fatal("phase order", d.hooks)
		}
		rec := d.deletion(t)
		if rec.Phase != PhaseDone || !rec.ContentsDone || rec.Attempts != 1 {
			t.Fatal("record", rec)
		}
		d.gone(t)
		creates := d.rt.creates
		for range 5 { // nothing recreates a container or a root (AC-58)
			for _, action := range []string{"create", "start", "restart", "install", "stop", "kill"} {
				want(t, d.do(t, action, 1), "done", "server_deleting")
			}
		}
		if d.rt.creates != creates {
			t.Fatal("a container was recreated after data_removed")
		}
		want(t, d.deleteNow(t, d.spec.GetServerId()), "done", "")
		if d.f.count("deprovision") != 1 {
			t.Fatal("a second DeleteServer re-ran a phase")
		}
	})
}

// S-04, D47: a server ID this node holds nothing of succeeds untouched.
func TestDeleteUnknownServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDeleteHarness(t, true)
		defer d.close()
		d.f.exists = false
		other := ids.New(ids.Server)
		c := d.submit(t, lifecycleCommand(other, "delete", 0))
		want(t, d.result(t, c), "done", "")
		if calls := d.f.list(); len(calls) != 0 {
			t.Fatal("touched", calls)
		}
		if rec, _ := d.s.Deletion(context.Background(), other); rec != nil {
			t.Fatal("a record was written for an unknown server")
		}
	})
}

// AC-30: a crash injected after every phase resumes to the same end state
// and never re-enters a phase.
// AC: SPEC-0005 AC-30
func TestDeleteCrashAfterEveryPhase(t *testing.T) {
	for _, phase := range deletionPhases {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newDeleteHarness(t, true)
				defer d.close()
				d.running(t)
				d.m.options.Hook = func(p string, c *store.Command) error {
					_ = d.hook(p, c)
					if p == "after:delete:"+phase {
						return ErrCrash
					}
					return nil
				}
				c := lifecycleCommand(d.spec.GetServerId(), "delete", 0)
				if _, err := d.m.Submit(context.Background(), c); err != nil {
					t.Fatal(err)
				}
				if err := <-d.m.Errors; !errors.Is(err, ErrCrash) {
					t.Fatal(err)
				}
				d.m.Close()
				before := d.result(t, c)
				d.o.Hook = d.hook
				d.reopen(t)
				after := d.result(t, c)
				want(t, after, "done", "")
				if !after.ExecutionDeadline.Equal(before.ExecutionDeadline) {
					t.Fatal("the attempt window moved")
				}
				for _, p := range deletionPhases {
					if n := slices.Index(d.hooks, p); n < 0 || slices.Index(d.hooks[n+1:], p) >= 0 {
						t.Fatal("phase entered not exactly once", p, d.hooks)
					}
				}
				if d.f.count("deprovision") != 1 || d.deletion(t).Phase != PhaseDone {
					t.Fatal("end state", d.f.list())
				}
				d.gone(t)
			})
		})
	}
}

// AC-57 (D62): a failing step is retried at most 3 times with backoff
// 1 s, 4 s, 16 s; the attempt fails with the step's code and the cursor
// unchanged; a new command ID resumes at the cursor.
// AC: SPEC-0005 AC-57
func TestDeleteStepRetriesBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDeleteHarness(t, true)
		defer d.close()
		d.running(t)
		d.f.deprovFail = 100
		started := time.Now()
		first := d.deleteNow(t, d.spec.GetServerId())
		want(t, first, "done", "storage_failed")
		if n := d.f.count("deprovision"); n != 1+DeleteStepRetries {
			t.Fatal("deprovision calls", n)
		}
		if elapsed := time.Since(started); elapsed < 21*time.Second {
			t.Fatal("backoff not applied", elapsed)
		}
		rec := d.deletion(t)
		if rec.Phase != PhaseDataRemoved || !rec.ContentsDone || rec.LastError != "storage_failed" {
			t.Fatal("cursor after the failed attempt", rec)
		}
		want(t, d.do(t, "start", 1), "done", "server_deleting")
		d.f.mu.Lock()
		d.f.deprovFail = 0
		d.f.mu.Unlock()
		purges := d.f.count("purge")
		want(t, d.deleteNow(t, d.spec.GetServerId()), "done", "")
		if d.f.count("purge") != purges || d.deletion(t).Attempts != 2 || d.deletion(t).Phase != PhaseDone {
			t.Fatal("resume did not continue from the cursor", d.f.list())
		}
		d.gone(t)
	})
}

// The observation of the server is lost while its deletion makes the last
// attempt at a step. The actor replaces its record and the command then; the
// deletion goes on without reading them, which the race detector checks.
//
// Task: TASK-0558 AC-02
func TestDeleteWhileTheObservationIsLost(t *testing.T) {
	for name, fail := range map[string]int{"succeeds": 1, "fails": 1 + DeleteStepRetries} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newDeleteHarness(t, true)
				defer d.close()
				d.running(t)
				d.m.Close()
				d.f.deprovFail = fail
				lost, last := make(chan struct{}), min(fail, DeleteStepRetries)
				d.o.Hook = func(point string, _ *store.Command) error {
					if point == "delete-step:storage_failed" && d.f.count("deprovision") == last {
						d.m.mu.Lock()
						a := d.m.actors[d.spec.GetServerId()]
						d.m.mu.Unlock()
						began := make(chan struct{})
						go func() { defer close(lost); loseObservation(t, a, func() { close(began) }) }()
						<-began // the deletion cannot end while the actor is busy
					}
					return nil
				}
				d.reopen(t)
				c := d.deleteNow(t, d.spec.GetServerId())
				<-lost
				want(t, c, "done", map[string]string{"succeeds": "", "fails": "storage_failed"}[name])
			})
		})
	}
}

// AC-57 (D62): an attempt past its window fails server_delete_timeout with
// the cursor unchanged; a crash inside the attempt keeps its deadline; a
// new command ID opens a new window and completes.
// AC: SPEC-0005 AC-57
func TestDeleteAttemptWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDeleteHarness(t, true)
		defer d.close()
		d.running(t)
		d.f.blockPurge = true
		d.m.options.Hook = func(p string, c *store.Command) error {
			_ = d.hook(p, c)
			if p == "after:delete:"+PhaseContainersRemoved {
				return ErrCrash
			}
			return nil
		}
		accepted := time.Now()
		c := lifecycleCommand(d.spec.GetServerId(), "delete", 0)
		if _, err := d.m.Submit(context.Background(), c); err != nil {
			t.Fatal(err)
		}
		if err := <-d.m.Errors; !errors.Is(err, ErrCrash) {
			t.Fatal(err)
		}
		d.m.Close()
		before := d.result(t, c)
		if !before.ExecutionDeadline.Equal(accepted.Add(DeleteAttemptWindow)) {
			t.Fatal("attempt_deadline", before.ExecutionDeadline.Sub(accepted))
		}
		d.o.Hook = d.hook
		d.reopen(t)
		synctest.Sleep(time.Until(before.ExecutionDeadline) + time.Second)
		after := d.result(t, c)
		want(t, after, "done", "server_delete_timeout")
		if !after.ExecutionDeadline.Equal(before.ExecutionDeadline) {
			t.Fatal("the window moved across the crash")
		}
		rec := d.deletion(t)
		if rec.Phase != PhaseContainersRemoved || rec.ContentsDone || rec.LastError != "server_delete_timeout" {
			t.Fatal("cursor after the timeout", rec)
		}
		d.f.mu.Lock()
		d.f.blockPurge = false
		d.f.mu.Unlock()
		next := d.deleteNow(t, d.spec.GetServerId())
		want(t, next, "done", "")
		if !next.ExecutionDeadline.After(before.ExecutionDeadline) {
			t.Fatal("no new window")
		}
		d.gone(t)
	})
}

// AC-58 (D63): drained starts only after every worker confirmed; the
// container-create fence refuses a create after workers_stopped.
// AC: SPEC-0005 AC-58
func TestDeleteWorkerFenceBeforeDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDeleteHarness(t, true)
		defer d.close()
		d.running(t)
		d.f.workersGate = make(chan struct{})
		c := d.submit(t, lifecycleCommand(d.spec.GetServerId(), "delete", 0))
		if calls := d.f.list(); slices.Contains(calls, "sessions") || slices.Contains(calls, "retire") {
			t.Fatal("drained before the workers confirmed", calls)
		}
		a := d.m.actors[d.spec.GetServerId()]
		var fenced bool
		var createErr error
		if err := a.call(context.Background(), func() error {
			fenced = a.createFenced
			_, createErr = a.createContainer("probe", &mountPoints{})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !fenced || createErr == nil || !strings.Contains(createErr.Error(), "server_deleting") {
			t.Fatal("container-create fence", fenced, createErr)
		}
		close(d.f.workersGate)
		settle()
		want(t, d.result(t, c), "done", "")
		if got := d.f.list(); !slices.Equal(got, wantCalls) {
			t.Fatal("call order", got)
		}
	})
}

// AC-30: an open UpdateResources finishes first (fenced waits for it).
// AC: SPEC-0005 AC-30
func TestDeleteWaitsForOpenUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDeleteHarness(t, true)
		defer d.close()
		d.running(t)
		a := d.m.actors[d.spec.GetServerId()]
		update := &store.Command{ID: ids.New(ids.Command), ServerID: d.spec.GetServerId(), Action: "update", Phase: "applying", ReceivedAt: time.Now(), ExecutionDeadline: time.Now().Add(time.Minute)}
		if err := a.call(context.Background(), func() error { a.pending = append(a.pending, update); return nil }); err != nil {
			t.Fatal(err)
		}
		c := d.submit(t, lifecycleCommand(d.spec.GetServerId(), "delete", 0))
		synctest.Sleep(5 * time.Second)
		if len(d.f.list()) != 0 {
			t.Fatal("deletion went on with an open update", d.f.list())
		}
		if err := a.call(context.Background(), func() error { done(update, ""); return nil }); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(time.Second)
		want(t, d.result(t, c), "done", "")
	})
}

// Attack corpus (S-04, S-06, T-P01): hostile commands against a server
// being deleted or deleted never reach the runtime or the data directory:
// every command fails server_deleting, a manipulated spec pulled for it is
// never loaded, an unknown server's delete touches nothing, and a delete
// for another server leaves this one alone.
func TestAttackDeletionFence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDeleteHarness(t, true)
		defer d.close()
		d.running(t)
		other := ids.New(ids.Server)
		d.f.exists = false
		want(t, d.deleteNow(t, other), "done", "")
		if len(d.f.list()) != 0 || d.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatal("a delete of another server touched this one", d.f.list())
		}
		d.f.exists = true
		want(t, d.deleteNow(t, d.spec.GetServerId()), "done", "")
		// The panel now serves a hostile spec (host port 80, a foreign
		// image): it is never pulled for a deleted server.
		d.spec.Ports = []*daemonv1.PortBinding{{HostIp: "0.0.0.0", HostPort: 80, ContainerPort: 80, Primary: true}}
		d.spec.Image, d.spec.Generation = "evil/image:latest", 9
		creates := d.rt.creates
		for _, action := range []string{"create", "start", "restart", "install", "stop", "kill"} {
			want(t, d.do(t, action, 9), "done", "server_deleting")
		}
		if d.rt.creates != creates || d.f.count("deprovision") != 1 {
			t.Fatal("a hostile command reached the runtime or the data directory")
		}
	})
}

// Codex review R5 (regression): a quota project the kernel still charges
// after the root is gone is not a completed release; the step retries
// until Deprovision frees the row, then the deletion completes.
func TestDeleteRetriesPendingQuotaRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDeleteHarness(t, true)
		defer d.close()
		d.running(t)
		d.f.deprovPending = 2
		want(t, d.deleteNow(t, d.spec.GetServerId()), "done", "")
		if n := d.f.count("deprovision"); n != 3 {
			t.Fatal("deprovision calls", n)
		}
		if d.deletion(t).Phase != PhaseDone {
			t.Fatal("record", d.deletion(t))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		d := newDeleteHarness(t, true)
		defer d.close()
		d.running(t)
		d.f.deprovPending = 100 // still charged after every retry
		want(t, d.deleteNow(t, d.spec.GetServerId()), "done", "storage_failed")
		if rec := d.deletion(t); rec.Phase != PhaseDataRemoved || !rec.ContentsDone {
			t.Fatal("quota_released reported while the release is pending", rec)
		}
		d.f.mu.Lock()
		d.f.deprovPending = 0
		d.f.mu.Unlock()
		want(t, d.deleteNow(t, d.spec.GetServerId()), "done", "")
		if d.deletion(t).Phase != PhaseDone {
			t.Fatal("a new attempt did not finish the release")
		}
	})
}
