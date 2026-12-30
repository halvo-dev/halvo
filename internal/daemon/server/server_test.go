package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type fakeProcess struct {
	container   runtime.Container
	history     []loggedLine
	attachments []*fakeAttachment
	exit        chan struct{}
	ignore      bool
}
type loggedLine struct {
	line string
	at   time.Time
}
type fakeRuntime struct {
	mu                            sync.Mutex
	process                       *fakeProcess
	ready                         bool
	creates, starts, kills, stops int
	signals                       []daemonv1.StopSignal // of every Signal call
	// attachErrors fails that many Attach calls (SPEC-0014 D2 tests).
	attachErrors, attaches int
	// launches are the launches of every Create call.
	launches []runtime.Launch
	// discardIOWeight drops the launch's weight like Docker without an io
	// controller (review L3).
	discardIOWeight bool
	// labeled are extra labeled containers of the inventory (D2).
	labeled []runtime.Labeled
	// lookedAhead are the server, command and image of every LookAhead call.
	lookedAhead  [][3]string
	lookAheadErr error
}
type fakeAttachment struct {
	runtime *fakeRuntime
	process *fakeProcess
	queue   chan string
	done    chan struct{}
	once    sync.Once
	buffer  bytes.Buffer
}

// OpenImage looks at an image without any file.
func (f *fakeRuntime) OpenImage(context.Context, string, string, string) (runtime.ImageView, error) {
	return emptyImage{}, nil
}

// LookAhead notes the look.
func (f *fakeRuntime) LookAhead(_ context.Context, server, command, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookedAhead = append(f.lookedAhead, [3]string{server, command, ref})
	return f.lookAheadErr
}

type emptyImage struct{}

func (emptyImage) ID() string            { return "sha256:empty" }
func (emptyImage) Close(context.Context) {}
func (emptyImage) Lstat(context.Context, string) (runtime.ImageEntry, error) {
	return runtime.ImageEntry{}, fs.ErrNotExist
}

func (f *fakeRuntime) List(context.Context) ([]runtime.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.process == nil {
		return nil, nil
	}
	return []runtime.Container{f.process.container}, nil
}
func (f *fakeRuntime) Find(_ context.Context, id string) (*runtime.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Like the Docker runtime, only the server's own container is found.
	if f.process == nil || (f.process.container.ServerID != "" && f.process.container.ServerID != id) {
		return nil, nil
	}
	c := f.process.container
	return &c, nil
}
func (f *fakeRuntime) Create(_ context.Context, s *daemonv1.ServerSpec, l runtime.Launch) (*runtime.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.launches = append(f.launches, l)
	if f.process == nil {
		f.creates++
		f.process = &fakeProcess{container: runtime.Container{ID: fmt.Sprint(s.GetServerId(), "/container-", f.creates), ServerID: s.GetServerId(), Generation: s.GetGeneration(), NetworkContainer: l.NetworkContainer, IOWeight: l.IOWeight, Mounts: l.Mounts}, exit: make(chan struct{})}
		if l.Host != nil {
			f.process.container.HostNetwork, f.process.container.CgroupParent = true, l.Host.Slice
		}
		if f.discardIOWeight {
			f.process.container.IOWeight = 0 // like Docker without a delegated io controller
		}
	}
	c := f.process.container
	return &c, nil
}
func (f *fakeRuntime) Remove(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.process != nil && f.process.container.Running {
		return runtime.Failure("server_busy")
	}
	f.process = nil
	return nil
}
func (f *fakeRuntime) Start(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	f.process.container.Running = true
	f.process.container.Pid = 4242
	f.process.container.StartedAt = time.Now()
	if f.ready {
		f.emitLocked("Halvo test server ready")
	}
	return nil
}
func (f *fakeRuntime) Attach(context.Context, string) (runtime.Attachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attaches++
	if f.attachErrors > 0 {
		f.attachErrors--
		return nil, errors.New("attach refused")
	}
	a := &fakeAttachment{runtime: f, process: f.process, queue: make(chan string, 512), done: make(chan struct{})}
	f.process.attachments = append(f.process.attachments, a)
	return a, nil
}
func (f *fakeRuntime) Logs(_ context.Context, _ string, since, until time.Time) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var lines []string
	for _, entry := range f.process.history {
		if !entry.at.Before(since) && !entry.at.After(until) {
			lines = append(lines, entry.line)
		}
	}
	return io.NopCloser(strings.NewReader(strings.Join(lines, "\n") + "\n")), nil
}
func (f *fakeRuntime) Signal(_ context.Context, _ string, s daemonv1.StopSignal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signals = append(f.signals, s)
	f.stops++
	if !f.process.ignore {
		f.exitLocked(0)
	}
	return nil
}
func (f *fakeRuntime) Kill(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kills++
	f.exitLocked(137)
	return nil
}
func (f *fakeRuntime) Wait(ctx context.Context, _ string) (int32, error) {
	f.mu.Lock()
	p := f.process
	f.mu.Unlock()
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-p.exit:
		f.mu.Lock()
		defer f.mu.Unlock()
		return p.container.ExitCode, nil
	}
}
func (f *fakeRuntime) emitLocked(line string) {
	if f.process == nil {
		return // the container was removed (DeleteServer)
	}
	f.process.history = append(f.process.history, loggedLine{line: line, at: time.Now()})
	for _, a := range f.process.attachments {
		select {
		case <-a.done:
		default:
			select {
			case a.queue <- line + "\n":
			default:
				panic("fake output overflow")
			}
		}
	}
}
func (f *fakeRuntime) emit(line string) { f.mu.Lock(); defer f.mu.Unlock(); f.emitLocked(line) }
func (f *fakeRuntime) exitLocked(code int32) {
	if f.process != nil && f.process.container.Running {
		f.process.container.Running = false
		f.process.container.ExitCode = code
		close(f.process.exit)
	}
}
func (f *fakeRuntime) exitNow(code int32) { f.mu.Lock(); defer f.mu.Unlock(); f.exitLocked(code) }
func (a *fakeAttachment) Read(p []byte) (int, error) {
	if a.buffer.Len() > 0 {
		return a.buffer.Read(p)
	}
	select {
	case <-a.done:
		return 0, io.EOF
	case line := <-a.queue:
		a.buffer.WriteString(line)
		return a.buffer.Read(p)
	case <-a.process.exit:
		// Like Docker, the stream of an exited container ends after its
		// remaining output.
		select {
		case line := <-a.queue:
			a.buffer.WriteString(line)
			return a.buffer.Read(p)
		default:
			return 0, io.EOF
		}
	}
}
func (a *fakeAttachment) CloseInput() error { return nil }
func (a *fakeAttachment) Close() error      { a.once.Do(func() { close(a.done) }); return nil }
func (a *fakeAttachment) Input(ctx context.Context, line string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f := a.runtime
	f.mu.Lock()
	defer f.mu.Unlock()
	if !a.process.container.Running {
		return runtime.Failure("server_not_running")
	}
	f.emitLocked("echo: " + line)
	switch line {
	case "ignore-stop":
		a.process.ignore = true
	case "stop":
		f.stops++
		if !a.process.ignore {
			f.exitLocked(0)
		}
	case "crash":
		f.exitLocked(3)
	}
	return nil
}

func testSpec() *daemonv1.ServerSpec {
	return &daemonv1.ServerSpec{ServerId: ids.New(ids.Server), Generation: 1, Runtime: daemonv1.EggRuntime_EGG_RUNTIME_NONE, Cpu: &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}, Image: "halvo/test-server:m1", StartupArgv: []string{"/halvo-test-server"}, Environment: map[string]string{"HALVO_TEST_GREETING": "Halvo test server"}, Limits: &daemonv1.ServerLimits{MemoryBytes: 128 << 20, CpuPercent: 100, DiskBytes: 256 << 20, Pids: 512}, Stop: &daemonv1.StopMethod{Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: "stop"}}, StopTimeoutSeconds: 30, StartupTimeoutSeconds: 30, Started: &daemonv1.StartedDetection{Substrings: []string{"Halvo test server ready"}}, ContainerPort: 25565}
}

type harness struct {
	m    *Manager
	s    *store.Store
	rt   *fakeRuntime
	spec *daemonv1.ServerSpec
	o    Options
}

func newHarness(t *testing.T, ready bool) *harness {
	t.Helper()
	s, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec()
	rt := &fakeRuntime{ready: ready}
	o := Options{Store: s, Runtime: rt, Policy: testPolicy(spec.GetImage()), Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 50, nil }, 1<<30, 30<<20), GetSpec: func(context.Context, string) (*daemonv1.ServerSpec, error) {
		return proto.Clone(spec).(*daemonv1.ServerSpec), nil
	}}
	m, err := New(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return &harness{m: m, s: s, rt: rt, spec: spec, o: o}
}
func (h *harness) close() { h.m.Close(); _ = h.s.Close() }
func (h *harness) send(t *testing.T, action string) *daemonv1.Command {
	t.Helper()
	c := command(h.spec.GetServerId(), action)
	if _, err := h.m.Submit(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	select {
	case err := <-h.m.Errors:
		t.Fatal(err)
	default:
	}
	return c
}
func command(server, action string) *daemonv1.Command {
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute))}
	switch action {
	case "create":
		c.Action = &daemonv1.Command_CreateServer{CreateServer: &daemonv1.CreateServer{ServerId: server, Generation: 1}}
	case "start":
		c.Action = &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: server, Generation: 1}}
	case "stop":
		c.Action = &daemonv1.Command_StopServer{StopServer: &daemonv1.StopServer{ServerId: server}}
	}
	return c
}
func (h *harness) state(t *testing.T) daemonv1.ServerState {
	t.Helper()
	servers, err := h.s.Servers(context.Background())
	if err != nil || len(servers) != 1 {
		t.Fatalf("servers: %v %v", servers, err)
	}
	return servers[0].State
}
func (h *harness) result(t *testing.T, c *daemonv1.Command) *store.Command {
	t.Helper()
	r, err := h.s.Command(context.Background(), c.GetCommandId())
	if err != nil || r == nil {
		t.Fatalf("command: %v %v", r, err)
	}
	return r
}

// AC: SPEC-0001 AC-31
func TestEveryStateMachineCell(t *testing.T) {
	states := []string{"offline", "starting", "running", "stopping"}
	events := []string{"start", "stop", "ready", "exit", "startup_deadline", "stop_timeout"}
	for _, state := range states {
		for _, event := range events {
			t.Run(state+"/"+event, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := newHarness(t, state == "running")
					defer h.close()
					// The M1 matrix: an exit ends offline. The SPEC-0014 D1
					// crash restart is tested in spec0014_test.go.
					h.spec.CrashPolicy = &daemonv1.CrashPolicy{}
					h.send(t, "create")
					var start *daemonv1.Command
					if state != "offline" {
						start = h.send(t, "start")
					}
					if state == "stopping" {
						if err := h.m.Input(context.Background(), h.spec.GetServerId(), "ignore-stop"); err != nil {
							t.Fatal(err)
						}
						h.send(t, "stop")
					}
					before := h.state(t)
					var delivered *daemonv1.Command
					switch event {
					case "start", "stop":
						delivered = h.send(t, event)
					case "ready":
						if state != "offline" {
							h.rt.emit("Halvo test server ready")
						}
						synctest.Wait()
					case "exit":
						h.rt.exitNow(3)
						synctest.Wait()
					case "startup_deadline":
						if state == "starting" {
							synctest.Sleep(31 * time.Second)
						}
					case "stop_timeout":
						if state == "stopping" {
							synctest.Sleep(31 * time.Second)
						}
					}
					want := before
					switch state {
					case "offline":
						if event == "start" {
							want = daemonv1.ServerState_SERVER_STATE_STARTING
						}
					case "starting":
						switch event {
						case "ready":
							want = daemonv1.ServerState_SERVER_STATE_RUNNING
						case "stop", "exit": // TASK-0556: not the startup deadline
							want = daemonv1.ServerState_SERVER_STATE_OFFLINE
						}
					case "running":
						if event == "stop" || event == "exit" {
							want = daemonv1.ServerState_SERVER_STATE_OFFLINE
						}
					case "stopping":
						if event == "exit" || event == "stop_timeout" {
							want = daemonv1.ServerState_SERVER_STATE_OFFLINE
						}
					}
					if got := h.state(t); got != want {
						t.Fatalf("state %v, want %v", got, want)
					}
					if delivered != nil {
						r := h.result(t, delivered)
						if state == "stopping" && event == "start" && r.ErrorCode != "server_busy" {
							t.Fatal(r)
						}
						if state == "offline" && event == "stop" && r.Phase != "done" {
							t.Fatal("offline stop not successful")
						}
						if state == "running" && event == "start" && r.Phase != "done" {
							t.Fatal("running start not successful")
						}
						if state == "starting" && event == "start" && r.Phase == "done" {
							t.Fatal("joined start finished before ready")
						}
					}
					if start != nil && state == "starting" {
						r := h.result(t, start)
						expected, ends := map[string]string{"stop": "start_canceled", "exit": "process_exited", "ready": "", "startup_deadline": ""}[event]
						if ends != (r.Phase == "done") || r.ErrorCode != expected {
							t.Fatalf("start result %s %q, want %q", r.Phase, r.ErrorCode, expected)
						}
					}
				})
			})
		}
	}
}

// AC: SPEC-0001 AC-30
func TestCommandDedupOpenDonePrunedAndExpired(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, false)
		defer h.close()
		create := h.send(t, "create")
		start := h.send(t, "start")
		start.ExpiresAt = timestamppb.New(time.Now().Add(-time.Second))
		response, err := h.m.Submit(context.Background(), start)
		if err != nil || response.GetCommandAccepted() == nil || h.rt.starts != 1 {
			t.Fatal("open dedup", response, err)
		}
		h.rt.emit("Halvo test server ready")
		synctest.Wait()
		response, err = h.m.Submit(context.Background(), start)
		if err != nil || response.GetCommandResult().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal("done dedup", response, err)
		}
		h.send(t, "stop")
		before := h.rt.creates
		if err = h.s.Prune(context.Background(), time.Now().Add(8*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		create.ExpiresAt = timestamppb.New(time.Now().Add(time.Minute))
		if _, err = h.m.Submit(context.Background(), create); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if h.rt.creates != before {
			t.Fatal("pruned create created a second container")
		}
		expired := command(h.spec.GetServerId(), "start")
		expired.ExpiresAt = timestamppb.New(time.Now().Add(-time.Second))
		if _, err = h.m.Submit(context.Background(), expired); !errors.Is(err, runtime.Failure("command_expired")) {
			t.Fatal(err)
		}
	})
}

// AC: SPEC-0001 AC-30
func TestCrashWriteAheadStartAndStopUseOriginalDeadlines(t *testing.T) {
	for _, action := range []string{"create", "start", "stop"} {
		for _, point := range []string{"after:accepted", "before:" + action, "after:" + action} {
			t.Run(action+"/"+point, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := newHarness(t, false)
					defer h.close()
					if action != "create" {
						h.send(t, "create")
					}
					if action == "stop" {
						h.send(t, "start")
						if err := h.m.Input(context.Background(), h.spec.GetServerId(), "ignore-stop"); err != nil {
							t.Fatal(err)
						}
					}
					h.m.options.Hook = func(p string, c *store.Command) error {
						if p == point && c.Action == action {
							return ErrCrash
						}
						return nil
					}
					c := command(h.spec.GetServerId(), action)
					if _, err := h.m.Submit(context.Background(), c); err != nil {
						t.Fatal(err)
					}
					if err := <-h.m.Errors; !errors.Is(err, ErrCrash) {
						t.Fatal(err)
					}
					h.m.Close()
					before := h.result(t, c)
					starts := h.rt.starts
					synctest.Sleep(5 * time.Second)
					m, err := New(context.Background(), h.o)
					if err != nil {
						t.Fatal(err)
					}
					h.m = m
					synctest.Wait()
					if action == "create" {
						if r := h.result(t, c); r.Phase != "done" || h.rt.creates != 1 {
							t.Fatal("create replay", r, h.rt.creates)
						}
						return
					}
					if action == "start" {
						after := h.result(t, c)
						// SPEC-0002 D40: the start deadline is written with
						// applying_start; a crash before that phase writes it on
						// resume, capped by the execution deadline fixed at
						// acceptance. Once written it never moves.
						if before.StartDeadline.IsZero() {
							if after.StartDeadline.IsZero() || after.StartDeadline.After(before.ExecutionDeadline) || !after.ExecutionDeadline.Equal(before.ExecutionDeadline) {
								t.Fatal("start deadline not written on resume", after)
							}
							before.StartDeadline = after.StartDeadline
						}
						if !after.StartDeadline.Equal(before.StartDeadline) || h.state(t) != daemonv1.ServerState_SERVER_STATE_STARTING {
							t.Fatal("lost startup deadline/readiness", after)
						}
						if point == "after:start" && h.rt.starts != starts {
							t.Fatal("started twice after successful start")
						}
						synctest.Sleep(time.Until(before.StartDeadline) + time.Second)
						if r := h.result(t, c); r.Phase != "done" || r.ErrorCode != "" || !r.CompletedAt.Equal(before.StartDeadline) {
							t.Fatal("startup timeout reset", r)
						}
						return
					}
					if !before.KillDeadline.IsZero() {
						after := h.result(t, c)
						if !after.KillDeadline.Equal(before.KillDeadline) {
							t.Fatal("kill deadline reset")
						}
						synctest.Sleep(time.Until(before.KillDeadline) + time.Second)
					} else {
						synctest.Sleep(31 * time.Second)
					}
					synctest.Wait()
					if h.rt.kills != 1 || h.result(t, c).Phase != "done" || h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
						t.Fatal("stop did not finish at original kill deadline")
					}
				})
			})
		}
	}
}

func TestRestartFindsReadyLineDuringDowntimeAndReattaches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, false)
		defer h.close()
		h.send(t, "create")
		start := h.send(t, "start")
		h.m.Close()
		h.rt.emit("Halvo test server ready")
		synctest.Sleep(35 * time.Second)
		m, err := New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		h.m = m
		synctest.Wait()
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || h.result(t, start).Phase != "done" || h.rt.starts != 1 {
			t.Fatal("historical readiness was lost")
		}
		servers, _, err := h.m.Hello(context.Background())
		if err != nil || servers[0].GetState() != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatal(servers, err)
		}
		p, _ := h.m.Pipeline(h.spec.GetServerId())
		_, _, live, release := p.Subscribe()
		defer release()
		h.rt.emit("after restart")
		synctest.Wait()
		if len(live) == 0 {
			t.Fatal("console did not resume")
		}
	})
}

// AC: SPEC-0001 AC-29
func TestHostilePanelNeverReachesRuntime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, false)
		defer h.close()
		h.spec.Environment["LD_PRELOAD"] = "hostile"
		c := h.send(t, "create")
		if h.result(t, c).ErrorCode != "validation_failed" || h.rt.creates != 0 {
			t.Fatal("hostile panel reached Docker")
		}
	})
}

// A started line counts after the start deadline as well (TASK-0556), also when
// it was printed while the daemon was down.
func TestReadyPrintedAfterOriginalDeadlineDuringDowntime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, false)
		defer h.close()
		h.send(t, "create")
		start := h.send(t, "start")
		h.m.Close()
		synctest.Sleep(31 * time.Second)
		h.rt.emit("Halvo test server ready")
		m, err := New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		h.m = m
		synctest.Wait()
		if r := h.result(t, start); r.Phase != "done" || r.ErrorCode != "" || r.ReadyAt.IsZero() || h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatal("late historical readiness was lost", r, h.state(t))
		}
	})
}

func FuzzCommand(f *testing.F) {
	consoleSeed, err := proto.Marshal(consoleCommand(ids.New(ids.Server), "say scheduled", "fuzz-console-step"))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(consoleSeed)
	for _, action := range []string{"create", "start", "stop"} {
		b, err := proto.Marshal(command(ids.New(ids.Server), action))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	// SPEC-0005: RestartServer, KillServer and DeleteServer.
	for _, action := range []string{"restart", "kill", "delete"} {
		b, err := proto.Marshal(lifecycleCommand(ids.New(ids.Server), action, 1))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		var c daemonv1.Command
		if proto.Unmarshal(data, &c) != nil {
			return
		}
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, false)
			defer h.close()
			h.send(t, "create")
			switch action := c.GetAction().(type) {
			case *daemonv1.Command_CreateServer:
				action.CreateServer.ServerId = h.spec.GetServerId()
			case *daemonv1.Command_StartServer:
				action.StartServer.ServerId = h.spec.GetServerId()
			case *daemonv1.Command_StopServer:
				action.StopServer.ServerId = h.spec.GetServerId()
			case *daemonv1.Command_RestartServer:
				action.RestartServer.ServerId = h.spec.GetServerId()
			case *daemonv1.Command_KillServer:
				action.KillServer.ServerId = h.spec.GetServerId()
			case *daemonv1.Command_DeleteServer:
				action.DeleteServer.ServerId = h.spec.GetServerId()
			case *daemonv1.Command_SendConsoleCommand:
				action.SendConsoleCommand.ServerId = h.spec.GetServerId()
			}
			type deadlines struct{ start, kill, execution time.Time }
			recorded := map[string]deadlines{}
			finished := map[string]*store.Command{}
			states := map[string]daemonv1.ServerState{}
			var eventCursor uint64
			check := func() {
				events, err := h.s.Events(context.Background(), eventCursor, 1000)
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range events {
					from, to := states[event.GetServerId()], event.GetState()
					if !legalTransition(from, to) {
						t.Fatalf("illegal transition %v -> %v at event %d", from, to, event.GetSeq())
					}
					states[event.GetServerId()] = to
					eventCursor = event.GetSeq()
				}
				records, err := h.s.Servers(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				for _, record := range records {
					if record.State < daemonv1.ServerState_SERVER_STATE_OFFLINE || record.State > daemonv1.ServerState_SERVER_STATE_STOPPING {
						t.Fatal("state escaped table")
					}
				}
				commands, err := h.s.Commands(context.Background(), time.Time{}, 1000)
				if err != nil {
					t.Fatal(err)
				}
				for _, command := range commands {
					if command.Action == "start" && command.Phase == "done" && command.Outcome == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
						// TASK-0556: a server that is not ready ends its start at the deadline.
						expired := !command.StartDeadline.IsZero() && !command.CompletedAt.Before(command.StartDeadline)
						if command.ReadyAt.IsZero() && !expired || command.ContainerID == "" {
							t.Fatal("start succeeded without readiness for its container", command)
						}
					}
					if command.Action == "stop" && (command.Phase == "applying_stop" || command.Phase == "stopping") && command.KillDeadline.IsZero() {
						t.Fatal("stop lacks kill deadline")
					}
					if old := finished[command.ID]; old != nil && (old.Phase != command.Phase || old.Outcome != command.Outcome || old.ErrorCode != command.ErrorCode || !old.CompletedAt.Equal(command.CompletedAt)) {
						t.Fatal("finished result changed", old, command)
					}
					if command.Phase == "done" {
						finished[command.ID] = command
					}
					old, seen := recorded[command.ID]
					if seen && ((!old.start.IsZero() && command.StartDeadline.After(old.start)) || (!old.kill.IsZero() && command.KillDeadline.After(old.kill)) || (!old.execution.IsZero() && command.ExecutionDeadline.After(old.execution))) {
						t.Fatal("deadline extended")
					}
					recorded[command.ID] = deadlines{command.StartDeadline, command.KillDeadline, command.ExecutionDeadline}
				}
				select {
				case err := <-h.m.Errors:
					t.Fatal(err)
				default:
				}
			}
			for i := 0; i < min(len(data), 8); i++ {
				delivery := &c
				if i > 0 {
					// Mix hostile wire input with valid state-machine actions,
					// duplicate deliveries, expiry edges and restart recovery.
					delivery = command(h.spec.GetServerId(), []string{"create", "start", "stop"}[int(data[i])%3])
					if data[i]&16 != 0 {
						delivery.ExpiresAt = timestamppb.New(time.Now().Add(-time.Second))
					}
				}
				_, _ = h.m.Submit(context.Background(), delivery)
				synctest.Wait()
				check()
				if data[i]&1 != 0 {
					_, _ = h.m.Submit(context.Background(), delivery)
					synctest.Wait()
					check()
				}
				if data[i]&2 != 0 {
					h.rt.emit("Halvo test server ready")
					synctest.Wait()
				}
				if data[i]&4 != 0 {
					h.rt.exitNow(3)
					synctest.Wait()
				}
				if data[i]&8 != 0 {
					synctest.Sleep(31 * time.Second)
				}
				if data[i]&32 != 0 {
					h.m.Close()
					var err error
					h.m, err = New(context.Background(), h.o)
					if err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
				}
				check()
			}
		})
	})
}

func legalTransition(from, to daemonv1.ServerState) bool {
	switch from {
	case daemonv1.ServerState_SERVER_STATE_UNSPECIFIED:
		return to == daemonv1.ServerState_SERVER_STATE_OFFLINE
	case daemonv1.ServerState_SERVER_STATE_OFFLINE:
		return to == daemonv1.ServerState_SERVER_STATE_STARTING
	case daemonv1.ServerState_SERVER_STATE_STARTING:
		return to == daemonv1.ServerState_SERVER_STATE_RUNNING || to == daemonv1.ServerState_SERVER_STATE_STOPPING || to == daemonv1.ServerState_SERVER_STATE_OFFLINE
	case daemonv1.ServerState_SERVER_STATE_RUNNING:
		return to == daemonv1.ServerState_SERVER_STATE_STOPPING || to == daemonv1.ServerState_SERVER_STATE_OFFLINE
	case daemonv1.ServerState_SERVER_STATE_STOPPING:
		return to == daemonv1.ServerState_SERVER_STATE_OFFLINE
	default:
		return false
	}
}
