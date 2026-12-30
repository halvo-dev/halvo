package server

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// fakeMounter stages the first mount and skips the rest.
type fakeMounter struct {
	mu        sync.Mutex
	prepared  [][]string
	released  int
	verified  []int
	staged    []string // of the last check
	invisible string   // a target the container does not see
	complete  bool     // stages every mount
}

func (f *fakeMounter) Resolve(ctx context.Context, _ string, specs []*daemonv1.Mount, open func(context.Context) (runtime.ImageView, error)) (map[string]string, error) {
	view, err := open(ctx)
	if err != nil {
		return nil, err
	}
	view.Close(ctx)
	at := map[string]string{}
	for _, m := range specs {
		at[m.GetMountId()] = m.GetTargetPath()
	}
	return at, nil
}

func (f *fakeMounter) DataTargets([]*daemonv1.Mount, map[string]string) []string { return nil }

func (f *fakeMounter) Prepare(serverID string, specs []*daemonv1.Mount, at map[string]string, _ func(string) bool) ([]runtime.Mount, []*daemonv1.SkippedMount) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for _, m := range specs {
		names = append(names, m.GetMountId())
	}
	f.prepared = append(f.prepared, names)
	if len(specs) == 0 {
		return nil, nil
	}
	if f.complete {
		var binds []runtime.Mount
		for _, m := range specs {
			binds = append(binds, runtime.Mount{Source: "/state/mounts/" + serverID + "/" + m.GetMountId(), Target: at[m.GetMountId()], ReadOnly: m.GetReadOnly()})
		}
		return binds, nil
	}
	binds := []runtime.Mount{{Source: "/state/mounts/" + serverID + "/" + specs[0].GetMountId(), Target: at[specs[0].GetMountId()], ReadOnly: true}}
	var skipped []*daemonv1.SkippedMount
	for _, m := range specs[1:] {
		skipped = append(skipped, &daemonv1.SkippedMount{MountId: m.GetMountId(), Reason: "mount_shares_filesystem"})
	}
	return binds, skipped
}

func (f *fakeMounter) Verify(_ string, pid int, staged []string, binds []runtime.Mount) []*daemonv1.SkippedMount {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verified, f.staged = append(f.verified, pid), staged
	var out []*daemonv1.SkippedMount
	for _, b := range binds {
		if b.Target == f.invisible {
			out = append(out, &daemonv1.SkippedMount{MountId: b.Source[strings.LastIndex(b.Source, "/")+1:], Reason: "mount_invalid"})
		}
	}
	return out
}

func (f *fakeMounter) Release(string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released++
	return nil
}

// launchRecorder keeps the launches the actor created containers with.
type launchRecorder struct {
	*fakeRuntime
	mu       sync.Mutex
	launches []runtime.Launch
}

func (r *launchRecorder) Create(ctx context.Context, s *daemonv1.ServerSpec, l runtime.Launch) (*runtime.Container, error) {
	r.mu.Lock()
	r.launches = append(r.launches, l)
	r.mu.Unlock()
	return r.fakeRuntime.Create(ctx, s, l)
}

func mountsHarness(t *testing.T, m Mounter) (*harness, *launchRecorder) {
	t.Helper()
	return mountsHarnessReady(t, m, true)
}

func mountsHarnessReady(t *testing.T, m Mounter, ready bool) (*harness, *launchRecorder) {
	t.Helper()
	h := newHarness(t, ready)
	h.m.Close()
	rec := &launchRecorder{fakeRuntime: h.rt}
	h.o.Runtime, h.o.Mounts = rec, m
	manager, err := New(context.Background(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	h.m = manager
	h.spec.Mounts = []*daemonv1.Mount{
		{MountId: ids.New(ids.Mount), SourcePath: "/srv/mounts/maps", TargetPath: "/mnt/maps", ReadOnly: true},
		{MountId: ids.New(ids.Mount), SourcePath: "/srv/mounts/data", TargetPath: "/mnt/data"},
	}
	return h, rec
}

func skippedOf(t *testing.T, c *store.Command) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, s := range c.Result().GetStart().GetSkippedMounts() {
		out[s.GetMountId()] = s.GetReason()
	}
	return out
}

// AC-06 (SPEC-0011 D19, D31): every start stages the spec's mounts before
// the container create, binds the staged ones, reports the refused ones in
// StartOutcome.skipped_mounts (also from the running plan after a daemon
// restart) and releases the staging when the container stops.
// AC: SPEC-0011 AC-06
func TestStartStagesAndReportsMounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mounter := &fakeMounter{}
		h, rec := mountsHarness(t, mounter)
		defer h.close()
		h.send(t, "create")
		start := h.send(t, "start")
		r := h.result(t, start)
		want(t, r, "done", "")
		data := h.spec.GetMounts()[1].GetMountId()
		if got := skippedOf(t, r); len(got) != 1 || got[data] != "mount_shares_filesystem" {
			t.Fatalf("skipped_mounts %v", got)
		}
		// Only the start's container stages (review L5): the CreateServer
		// container gets no mounts.
		if len(mounter.prepared) != 1 || !slices.Equal(mounter.prepared[0], []string{h.spec.GetMounts()[0].GetMountId(), data}) {
			t.Fatalf("prepared %v", mounter.prepared)
		}
		last := rec.launches[len(rec.launches)-1]
		if len(rec.launches) != 2 || len(rec.launches[0].Mounts) != 0 || len(last.Mounts) != 1 || last.Mounts[0].Target != "/mnt/maps" || !last.Mounts[0].ReadOnly {
			t.Fatalf("launch mounts %+v", rec.launches)
		}
		plan, err := h.s.RunningPlan(context.Background(), h.spec.GetServerId())
		if err != nil || plan == nil || !slices.Equal(plan.SkippedMounts, []store.SkippedMount{{MountID: data, Reason: "mount_shares_filesystem"}}) {
			t.Fatalf("running plan %+v %v", plan, err)
		}
		released := mounter.released
		h.send(t, "stop")
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE || mounter.released <= released {
			t.Fatalf("stop: state %v, released %d → %d", h.state(t), released, mounter.released)
		}
	})
}

// Review M1: a start resumed after a daemon restart in waiting_ready
// (its cgroup apply rewrites the running plan) and a running container
// without a plan both still report the skipped mounts: they are journaled
// with the container's record, not kept in actor memory.
func TestSkippedMountsSurviveADaemonRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mounter := &fakeMounter{}
		h, rec := mountsHarnessReady(t, mounter, false)
		defer h.close()
		h.send(t, "create")
		start := h.send(t, "start")
		if r := h.result(t, start); r.Phase != "waiting_ready" {
			t.Fatalf("start phase %s", r.Phase)
		}
		data := h.spec.GetMounts()[1].GetMountId()
		h.m.Close()
		manager, err := New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		h.m = manager
		synctest.Wait()
		plan, err := h.s.RunningPlan(context.Background(), h.spec.GetServerId())
		if err != nil || plan == nil || !slices.Equal(plan.SkippedMounts, []store.SkippedMount{{MountID: data, Reason: "mount_shares_filesystem"}}) {
			t.Fatalf("running plan after the restart %+v %v", plan, err)
		}
		h.rt.emit("Halvo test server ready")
		synctest.Wait()
		r := h.result(t, start)
		want(t, r, "done", "")
		if got := skippedOf(t, r); len(got) != 1 || got[data] != "mount_shares_filesystem" {
			t.Fatalf("skipped_mounts after the restart %v", got)
		}
		if len(mounter.prepared) != 1 || len(rec.launches) != 2 {
			t.Fatalf("the resume staged or created again: %v %d", mounter.prepared, len(rec.launches))
		}
		// A running container whose plan is gone (started by an earlier
		// daemon) gets its plan rebuilt with the journaled skipped mounts.
		h.m.Close()
		if err = h.s.SetRunningPlan(context.Background(), h.spec.GetServerId(), nil); err != nil {
			t.Fatal(err)
		}
		if h.m, err = New(context.Background(), h.o); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		plan, err = h.s.RunningPlan(context.Background(), h.spec.GetServerId())
		if err != nil || plan == nil || !slices.Equal(plan.SkippedMounts, []store.SkippedMount{{MountID: data, Reason: "mount_shares_filesystem"}}) {
			t.Fatalf("rebuilt plan %+v %v", plan, err)
		}
	})
}

// Review L6: the started container's binds are verified once; a bind the
// container does not see (dockerd in another mount namespace) is reported
// as skipped with mount_invalid.
func TestStartReportsInvisibleMounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mounter := &fakeMounter{invisible: "/mnt/maps"}
		h, _ := mountsHarness(t, mounter)
		defer h.close()
		h.send(t, "create")
		r := h.result(t, h.send(t, "start"))
		want(t, r, "done", "")
		got := skippedOf(t, r)
		if len(got) != 2 || got[h.spec.GetMounts()[0].GetMountId()] != "mount_invalid" || got[h.spec.GetMounts()[1].GetMountId()] != "mount_shares_filesystem" {
			t.Fatalf("skipped_mounts %v", got)
		}
		if !slices.Equal(mounter.verified, []int{4242}) {
			t.Fatalf("verified %v", mounter.verified)
		}
	})
}

// The check gets the mounts that the start staged, and only these, also when
// Docker names no mount of the container at all.
//
// Task: TASK-0558 AC-02, TASK-0585 AC-01
func TestStartChecksTheMountsItStaged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mounter := &fakeMounter{}
		h, rec := mountsHarness(t, mounter)
		defer h.close()
		h.m.Close()
		h.o.Runtime = unnamedMounts{rec}
		var err error
		if h.m, err = New(context.Background(), h.o); err != nil {
			t.Fatal(err)
		}
		h.send(t, "create")
		want(t, h.result(t, h.send(t, "start")), "done", "")
		if !slices.Equal(mounter.verified, []int{4242}) || !slices.Equal(mounter.staged, []string{h.spec.GetMounts()[0].GetMountId()}) {
			t.Fatalf("verified %v with %v", mounter.verified, mounter.staged)
		}
	})
}

// unnamedMounts is a Docker that does not name the mounts of its containers.
type unnamedMounts struct{ *launchRecorder }

func (r unnamedMounts) Find(ctx context.Context, id string) (*runtime.Container, error) {
	c, err := r.launchRecorder.Find(ctx, id)
	if c != nil {
		c.Mounts = nil
	}
	return c, err
}

// D16: without a mount stager (no --mount-root) every mount is skipped
// with mount_invalid and no bind reaches the container.
func TestStartWithoutMounter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, rec := mountsHarness(t, nil)
		defer h.close()
		h.send(t, "create")
		r := h.result(t, h.send(t, "start"))
		want(t, r, "done", "")
		got := skippedOf(t, r)
		if len(got) != 2 || got[h.spec.GetMounts()[0].GetMountId()] != "mount_invalid" || got[h.spec.GetMounts()[1].GetMountId()] != "mount_invalid" {
			t.Fatalf("skipped_mounts %v", got)
		}
		if len(rec.launches) != 2 || len(rec.launches[1].Mounts) != 0 {
			t.Fatalf("launch mounts %+v", rec.launches)
		}
	})
}

// The console names a skipped mount by its target, and by its ID when the panel
// sent a target that is no path.
//
// Task: TASK-0558 AC-02
func TestAttackConsoleNamesSkippedMounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _ := mountsHarness(t, nil)
		defer h.close()
		h.spec.Mounts[1].TargetPath = "/mnt/\x1b[2Jx\nforged"
		h.send(t, "create")
		want(t, h.result(t, h.send(t, "start")), "done", "")
		var got []string
		for _, line := range tail(t, h.m, h.spec.GetServerId()) {
			if strings.HasPrefix(line, "[halvo]") {
				got = append(got, line)
			}
		}
		if !slices.Equal(got, []string{"[halvo] mount /mnt/maps skipped: mount_invalid", "[halvo] mount " + h.spec.GetMounts()[1].GetMountId() + " skipped: mount_invalid"}) {
			t.Fatalf("console %q", got)
		}
	})
}

// A spec with more than 32 mounts or an invalid or duplicate mount ID is
// refused before any effect (SPEC-0011 D19, T-P04).
func TestPolicyRefusesManipulatedMounts(t *testing.T) {
	p := testPolicy("halvo/test-server:m1")
	ok := testSpec()
	ok.Mounts = []*daemonv1.Mount{{MountId: ids.New(ids.Mount), SourcePath: "/x/../etc", TargetPath: "/etc"}}
	if err := p.Validate(ok); err != nil {
		t.Fatalf("path rules belong to the stager (skip, not refuse): %v", err)
	}
	id := ids.New(ids.Mount)
	for name, mounts := range map[string][]*daemonv1.Mount{
		"invalid ID":   {{MountId: "mnt_../x", SourcePath: "/srv/a", TargetPath: "/mnt/a"}},
		"wrong prefix": {{MountId: ids.New(ids.Server), SourcePath: "/srv/a", TargetPath: "/mnt/a"}},
		"duplicate":    {{MountId: id, SourcePath: "/srv/a", TargetPath: "/mnt/a"}, {MountId: id, SourcePath: "/srv/b", TargetPath: "/mnt/b"}},
		"nil":          {nil},
		"33 mounts": func() []*daemonv1.Mount {
			var out []*daemonv1.Mount
			for range runtime.MaxMounts + 1 {
				out = append(out, &daemonv1.Mount{MountId: ids.New(ids.Mount), SourcePath: "/srv/a", TargetPath: "/mnt/a"})
			}
			return out
		}(),
	} {
		s := testSpec()
		s.Mounts = mounts
		if err := p.Validate(s); runtime.Code(err) != "validation_failed" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The runtime report names the mounts that the last start left out, also after
// a start that the daemon made by itself, here after a crash, which no outcome of
// a command covers. The list stays for a stopped server and for the next daemon,
// and is empty after a start with all of them.
//
// Task: TASK-0677 AC-01
func TestSkippedMountsInTheRuntimeReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mounter := &fakeMounter{complete: true}
		h, _ := mountsHarness(t, mounter)
		defer h.close()
		h.spec.CrashPolicy = crashPolicyOf(0, 0)
		maps, data := h.spec.GetMounts()[0].GetMountId(), h.spec.GetMounts()[1].GetMountId()
		wantSkipped := func(when string, want ...string) {
			t.Helper()
			synctest.Wait()
			var got []string
			reports := h.m.ServerRuntime(true)
			for _, s := range reports[0].GetSkippedMounts() {
				got = append(got, s.GetMountId()+" "+s.GetReason())
			}
			if len(reports) != 1 || !slices.Equal(got, want) {
				t.Fatalf("%s: %v, want %v", when, reports, want)
			}
		}
		mounts := func(complete bool, invisible string) {
			mounter.mu.Lock()
			defer mounter.mu.Unlock()
			mounter.complete, mounter.invisible = complete, invisible
		}
		h.send(t, "create")
		want(t, h.result(t, h.send(t, "start")), "done", "")
		wantSkipped("a start with all of them")

		h.m.ServerRuntime(false)
		mounts(false, "/mnt/maps")
		h.rt.exitNow(1)
		synctest.Sleep(time.Minute)
		if changed := h.m.ServerRuntime(false); len(changed) != 1 {
			t.Fatalf("the news is not sent: %v", changed)
		}
		wantSkipped("the start after a crash", data+" mount_shares_filesystem", maps+" mount_invalid")

		h.send(t, "stop")
		wantSkipped("stopped", data+" mount_shares_filesystem", maps+" mount_invalid")
		h.restartDaemon(t)
		wantSkipped("the next daemon", data+" mount_shares_filesystem", maps+" mount_invalid")

		mounts(true, "")
		want(t, h.result(t, h.send(t, "start")), "done", "")
		wantSkipped("a start with all of them again")
	})
}
