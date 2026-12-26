package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/install"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
)

func tail(t *testing.T, m *Manager, id string) []string {
	t.Helper()
	p, ok := m.Pipeline(id)
	if !ok {
		t.Fatal("no pipeline for", id)
	}
	return p.Tail(100)
}

func pullLines(lines []string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(s string) bool { return !strings.HasPrefix(s, install.PullPrefix) })
}

// Task: TASK-0560 AC-01, AC-03. A changed setting reaches a running server
// without a restart, and the tail stays readable after its stop.
func TestConsoleLimitsReachARunningServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.m.Close()
		h.o.ConsoleLimits = &console.Limits{}
		m, err := New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		h.m = m
		h.send(t, "create")
		h.send(t, "start")
		id := h.spec.GetServerId()
		for _, line := range []string{"one", "two", "three"} {
			h.rt.emit(line)
		}
		synctest.Wait()
		if got := tail(t, h.m, id); len(got) < 3 {
			t.Fatalf("tail = %q", got)
		}
		h.o.ConsoleLimits.Set(0, 2)
		if got := tail(t, h.m, id); !slices.Equal(got, []string{"two", "three"}) || h.rt.starts != 1 {
			t.Fatalf("tail = %q after %d starts", got, h.rt.starts)
		}
		h.rt.emit("four")
		synctest.Wait()
		h.send(t, "stop")
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatal("not stopped")
		}
		got := tail(t, h.m, id)
		if len(got) != 2 || !slices.Contains(got, "four") {
			t.Fatalf("tail after the stop = %q", got)
		}
	})
}

// progressImages reports to the output of the request like the engine does.
type progressImages struct{ fail error }

func (i progressImages) Ensure(ctx context.Context, _, ref string) (string, string, error) {
	out := console.PullOutputFrom(ctx)
	out.Progress("layer", "Pulling "+ref+" hunter2", 0, 0)
	out.Done(i.fail)
	return ref, "", i.fail
}

func progressHarness(t *testing.T, images Images) *eggHarness {
	t.Helper()
	e := newEggHarness(t, true)
	e.o.Egg.Images, e.o.Egg.InstallStream = images, &install.Stream{}
	e.restart(t)
	return e
}

// Task: TASK-0560 AC-02. A create or start pulls into the console, an install
// into its log and stream only, and hidden values stay hidden there.
func TestPullProgressLandsInTheRightOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := progressHarness(t, progressImages{})
		defer e.close()
		id := e.spec.GetServerId()
		want := install.PullPrefix + "layer: Pulling " + e.spec.GetImage() + " hunter2"
		e.installed(t)
		if got := pullLines(tail(t, e.m, id)); !slices.Equal(got, []string{want}) {
			t.Fatalf("console after create = %q", got)
		}
		e.tasks.onStart = func(*fakeTask) (int32, string, bool) { return 0, "script output\n", true }
		// This client never reads; the install must not wait for it.
		_, _, live, unsubscribe := e.o.Egg.InstallStream.Subscribe(id)
		defer unsubscribe()
		c := installCommand(id, false)
		e.submit(t, c)
		synctest.Wait()
		if r := e.result(t, c); r.Phase != "done" || r.ErrorCode != "" {
			t.Fatalf("install: %+v", r)
		}
		path, err := install.LogPath(e.logs, id, c.GetCommandId())
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Clean(path))
		if err != nil {
			t.Fatal(err)
		}
		line := install.PullPrefix + "layer: Pulling " + e.spec.GetInstall().GetImage() + " " + install.Redacted
		log := string(b)
		if strings.Count(log, "[halvo] install attempt") != 1 || strings.Count(log, line+"\n") != 1 || strings.Index(log, line) > strings.Index(log, "script output") || install.FinishedState(b) != install.StateSucceeded || strings.Contains(log, "hunter2") {
			t.Fatalf("install log:\n%s", log)
		}
		if first, second := <-live, <-live; first.State != install.StateRunning || second.Line != line {
			t.Fatalf("live events = %+v, %+v", first, second)
		}
		if got := pullLines(tail(t, e.m, id)); len(got) != 1 {
			t.Fatalf("the install wrote to the console: %q", got)
		}
		start := command(id, "start")
		e.submit(t, start)
		synctest.Wait()
		if got := pullLines(tail(t, e.m, id)); !slices.Equal(got, []string{want, want}) {
			t.Fatalf("console after start = %q (%+v)", got, e.result(t, start))
		}
	})
}

// A failed pull fails the install with its own code, and its log still ends
// with the finish marker.
func TestFailedPullKeepsItsCode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := progressHarness(t, progressImages{})
		defer e.close()
		e.installed(t)
		e.o.Egg.Images = progressImages{fail: image.ErrPullFailed}
		e.restart(t)
		c := installCommand(e.spec.GetServerId(), false)
		e.submit(t, c)
		synctest.Wait()
		r := e.result(t, c)
		if r.ErrorCode != runtime.Code(image.ErrPullFailed) || r.Install == nil || !slices.Contains(r.Install.LogTail, install.PullPrefix+"failed") {
			t.Fatalf("%+v, outcome %+v", r, r.Install)
		}
	})
}

// A log that cannot be written never fails the pull.
func TestUnwritableInstallLogDoesNotFailThePull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := progressHarness(t, progressImages{})
		defer e.close()
		if err := os.WriteFile(e.logs, nil, 0o600); err != nil { // a file, not a directory
			t.Fatal(err)
		}
		e.installed(t)
		c := installCommand(e.spec.GetServerId(), false)
		e.submit(t, c)
		synctest.Wait()
		if len(e.tasks.creates) != 1 {
			t.Fatalf("no installer after the pull: %+v", e.result(t, c))
		}
	})
}

// sharedEngine pulls one image under test control.
type sharedEngine struct {
	present map[string]bool
	release chan struct{}
	pulls   int
}

func (e *sharedEngine) Present(_ context.Context, ref string) (bool, error) {
	return e.present[ref], nil
}
func (e *sharedEngine) Pull(ctx context.Context, _ string, _ *image.Credential) error {
	e.pulls++
	out := console.PullOutputFrom(ctx)
	out.Progress("layer", "Downloading", 0, 0)
	<-e.release
	out.Progress("", "Status: Downloaded", 0, 0)
	out.Done(nil)
	return nil
}
func (e *sharedEngine) Tag(_ context.Context, _, ref string) error { e.present[ref] = true; return nil }

type sharedRegistry struct{}

func (sharedRegistry) Check(context.Context, image.Reference, int64) (image.Checked, error) {
	return image.Checked{Digest: "sha256:" + strings.Repeat("a", 64), Compressed: 1}, nil
}

type sharedDisk struct{}

func (sharedDisk) Hold(context.Context, string, uint64) error { return nil }
func (sharedDisk) Unhold(string)                              {}

// Task: TASK-0560. Two servers of different tenants need the same image: the
// pull writes only to the server that started it, not to the one that waits.
func TestSharedPullWritesOnlyToTheServerThatPulls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		policy, err := runtime.NewPolicy(nil, []string{"registry.example/games/"})
		if err != nil {
			t.Fatal(err)
		}
		engine := &sharedEngine{present: map[string]bool{}, release: make(chan struct{})}
		e.o.Policy = policy
		e.o.Egg.Images = &image.Puller{Set: policy.Images, Engine: engine, Registry: sharedRegistry{}, Disk: sharedDisk{}}
		specs := map[string]*daemonv1.ServerSpec{}
		var servers []string
		for range 2 {
			s := proto.CloneOf(e.spec)
			s.ServerId, s.Image, s.Install = ids.New(ids.Server), "registry.example/games/paper:1", nil
			specs[s.GetServerId()] = s
			servers = append(servers, s.GetServerId())
		}
		e.o.GetSpec = func(_ context.Context, id string) (*daemonv1.ServerSpec, error) {
			if s := specs[id]; s != nil {
				return proto.CloneOf(s), nil
			}
			return nil, errors.New("unknown server")
		}
		e.restart(t)
		var commands []*daemonv1.Command
		for _, id := range servers {
			c := command(id, "create")
			commands = append(commands, c)
			e.submit(t, c)
			synctest.Wait()
		}
		if r := e.result(t, commands[1]); r.Phase != "pulling" {
			t.Fatalf("the second server does not wait for the pull: %+v", r)
		}
		synctest.Sleep(console.PullInterval)
		close(engine.release)
		synctest.Wait()
		if engine.pulls != 1 {
			t.Fatalf("%d pulls", engine.pulls)
		}
		want := []string{install.PullPrefix + "layer: Downloading", install.PullPrefix + "Status: Downloaded"}
		if got := tail(t, e.m, servers[0]); !slices.Equal(got, want) {
			t.Fatalf("output of the pulling server = %q", got)
		}
		if got := tail(t, e.m, servers[1]); len(got) != 0 {
			t.Fatalf("the waiting server got %q", got)
		}
		if r := e.result(t, commands[1]); r.Phase == "pulling" {
			t.Fatalf("the waiting server did not go on: %+v", r)
		}
		synctest.Sleep(time.Second)
	})
}
