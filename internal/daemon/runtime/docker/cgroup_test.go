package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/cgroup"
)

// startedDocker is a fake Docker API with containers by ID; the value is the
// PID, 0 for a container that has ended. A list has the ones in listed, with
// their name and one label.
type startedDocker struct {
	mu         sync.Mutex
	containers map[string]int
	listed     map[string][3]string
	started    []string
	removed    []string
	created    []byte
	listStatus int
}

func (d *startedDocker) roundTrip(r *http.Request) (*http.Response, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	status := http.StatusOK
	var body string
	_, path, _ := strings.Cut(r.URL.Path, "/containers/")
	id, action, _ := strings.Cut(path, "/")
	switch {
	case path == "create":
		status = http.StatusCreated
		d.created, _ = io.ReadAll(r.Body)
		body = `{"Id":"new"}`
	case path == "json" && d.listStatus != 0:
		status, body = d.listStatus, `{"message":"no answer"}`
	case path == "json":
		var items []string
		for id, c := range d.listed {
			if strings.Contains(r.URL.Query().Get("filters"), `"`+c[1]+`"`) {
				items = append(items, fmt.Sprintf(`{"Id":%q,"Names":["/%s"],"Labels":{%q:%q}}`, id, c[0], c[1], c[2]))
			}
		}
		body = "[" + strings.Join(items, ",") + "]"
	case action == "start":
		d.started = append(d.started, id)
		status, body = http.StatusNoContent, ""
	case action == "json":
		pid, ok := d.containers[id]
		if !ok {
			status, body = http.StatusNotFound, `{"message":"No such container"}`
			break
		}
		body = fmt.Sprintf(`{"Id":"full-%s","State":{"Running":%t,"Pid":%d}}`, id, pid > 0, pid)
	case r.Method == http.MethodDelete:
		d.removed = append(d.removed, id)
		status, body = http.StatusNoContent, ""
	default:
		status, body = http.StatusNotFound, `{"message":"unexpected"}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// sealed records what the runtime asks package cgroup to do.
type sealed struct {
	mu    sync.Mutex
	calls []string
	limit time.Duration // of the last call of seal
	err   func(id string) error
}

func (s *sealed) seal(ctx context.Context, pid int, id string) error {
	end, ok := ctx.Deadline()
	if !ok {
		return errors.New("the work on a cgroup has no bound")
	}
	s.mu.Lock()
	s.limit = time.Until(end)
	s.mu.Unlock()
	return s.own(ctx, pid, id)
}

func (s *sealed) own(ctx context.Context, pid int, id string) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("the look at a cgroup has no bound")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, fmt.Sprintf("%s:%d", id, pid))
	if s.err == nil {
		return nil
	}
	return s.err(id)
}

func startedRuntime(t *testing.T, d *startedDocker, s *sealed) *Runtime {
	t.Helper()
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: dockerTransport(d.roundTrip)}))
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{client: c, sealCgroup: s.seal, ownCgroup: s.own, sealLeft: make(chan struct{}, 1)}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })
	return &out
}

// Every kind of container the daemon creates gets Docker's default read-only
// paths and its cgroup on top.
// Task: TASK-0649 AC-01
func TestContainersReadTheirCgroupOnly(t *testing.T) {
	want := []string{"/proc/bus", "/proc/fs", "/proc/irq", "/proc/sys", "/proc/sysrq-trigger", "/sys/fs/cgroup"}
	s := dockerSpec()
	r := &Runtime{config: Config{UID: 988, GID: 988, Policy: testPolicy(s.GetImage()), LogMaxSize: "10m", LogMaxFile: 3}}
	opt, err := r.createOptions(s, runtime.Launch{Command: "c", Image: s.GetImage(), Argv: []string{"/halvo-test-server"}, HeapMiB: 32}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := opt.HostConfig.ReadonlyPaths; !slices.Equal(got, want) {
		t.Errorf("server: %v", got)
	}
	host, err := taskHostConfig(runtime.TaskRequest{MemoryBytes: 1 << 30, CPUPercent: 100, Pids: 64, ReadonlyRootfs: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := host.ReadonlyPaths; !slices.Equal(got, want) {
		t.Errorf("task: %v", got)
	}
	d := &startedDocker{}
	if _, err := startedRuntime(t, d, &sealed{}).CreateSandbox(t.Context(), macvlan.SandboxSpec{
		Name: macvlan.SandboxPrefix + s.GetServerId(), ServerID: s.GetServerId(), Image: "sha256:abc", Network: macvlan.NetworkName, Address: netip.MustParseAddr("192.0.2.7"), UID: 988, GID: 988,
	}); err != nil {
		t.Fatal(err)
	}
	var created struct {
		HostConfig struct{ ReadonlyPaths, MaskedPaths []string }
	}
	if err := json.Unmarshal(d.created, &created); err != nil || !slices.Equal(created.HostConfig.ReadonlyPaths, want) || created.HostConfig.MaskedPaths != nil {
		t.Errorf("sandbox: %+v %v", created, err)
	}
}

// A start takes the cgroup of the container, found through its first process
// and its full ID, before it returns.
// Task: TASK-0649 AC-01
func TestStartTakesTheCgroup(t *testing.T) {
	for name, start := range map[string]func(*Runtime, context.Context, string) error{
		"server": (*Runtime).Start, "task": (*Runtime).StartTask, "sandbox": (*Runtime).StartSandbox,
	} {
		t.Run(name, func(t *testing.T) {
			log := captureLog(t)
			d, s := &startedDocker{containers: map[string]int{"a": 41, "ended": 0}}, &sealed{}
			r := startedRuntime(t, d, s)
			for _, id := range []string{"a", "ended", "removed"} {
				if err := start(r, t.Context(), id); err != nil {
					t.Fatal(id, err)
				}
			}
			if !slices.Equal(s.calls, []string{"full-a:41"}) || len(d.started) != 3 || len(d.removed) != 0 || log.Len() != 0 {
				t.Fatalf("sealed %v, started %v, removed %v, log %q", s.calls, d.started, d.removed, log)
			}
			if s.limit > 5*time.Second {
				t.Errorf("a start can wait %v", s.limit)
			}
		})
	}
}

// sealLeft reports whether a start asked for another round.
func sealLeft(r *Runtime) bool {
	select {
	case <-r.SealLeft():
		return true
	default:
		return false
	}
}

// A host where the cgroup cannot be taken still runs its containers, with one
// log line per daemon start and not per container. Every such start asks for
// another round, also one that was cancelled.
// Task: TASK-0649 AC-05
func TestStartWithoutTheRightToTakeTheCgroup(t *testing.T) {
	log := captureLog(t)
	d := &startedDocker{containers: map[string]int{"a": 41, "b": 42, "c": 43}, listed: map[string][3]string{"c": {"halvo-" + serverA, "halvo.server_id", serverA}}}
	s := &sealed{}
	r := startedRuntime(t, d, s)
	if err := r.Start(t.Context(), "a"); err != nil || sealLeft(r) {
		t.Fatalf("a good start: %v, or it asks for another round", err)
	}
	s.err = func(string) error { return context.Canceled }
	if err := r.Start(t.Context(), "a"); err != nil || log.Len() != 0 || !sealLeft(r) {
		t.Fatalf("a daemon that stops: %v, log %q, or no other round", err, log)
	}
	s.calls, s.err = nil, func(string) error { return errors.New("permission denied") }
	for _, id := range []string{"a", "b"} {
		if err := r.Start(t.Context(), id); err != nil {
			t.Fatal(id, err)
		}
	}
	if !sealLeft(r) || sealLeft(r) {
		t.Error("two starts ask for one round")
	}
	if err := r.SealRunning(t.Context()); err == nil {
		t.Error("SealRunning reports no error")
	}
	if len(s.calls) != 3 || len(d.removed) != 0 || sealLeft(r) {
		t.Errorf("sealed %v, removed %v", s.calls, d.removed)
	}
	if n := strings.Count(log.String(), "\n"); n != 1 || !strings.Contains(log.String(), "permission denied") || !strings.Contains(log.String(), "level=WARN") {
		t.Errorf("%d log lines: %s", n, log)
	}
}

// A container with cgroups below its own that cannot be removed does not stay.
// Task: TASK-0649 AC-02
func TestStartFailsWithCgroupsLeft(t *testing.T) {
	log := captureLog(t)
	d := &startedDocker{containers: map[string]int{"a": 41}}
	r := startedRuntime(t, d, &sealed{err: func(string) error { return errors.Join(cgroup.ErrOccupied, context.DeadlineExceeded) }})
	if err := r.Start(t.Context(), "a"); !errors.Is(err, cgroup.ErrOccupied) {
		t.Errorf("start: %v", err)
	}
	if !slices.Equal(d.removed, []string{"a"}) || log.Len() != 0 || sealLeft(r) {
		t.Errorf("removed %v, log %q", d.removed, log)
	}
}

const (
	serverA  = "srv_01mavtrpsjewstkggqmtnnk3hx"
	serverB  = "srv_01mavtrpsjewt8p5x7d2y36j3d"
	commandA = "cmd_01mavtrpsjewtsz2t470b10pgg"
)

// runningDocker has a container of every kind, one that has ended, and others
// whose label is one of Halvo's.
func runningDocker() *startedDocker {
	d := &startedDocker{containers: map[string]int{}, listed: map[string][3]string{
		"a":         {"halvo-" + serverA, "halvo.server_id", serverA},
		"b":         {"halvo-" + serverB, "halvo.server_id", serverB},
		"install":   {"halvo-" + serverA + "-install-" + commandA, "halvo.task", "true"},
		"fixup":     {"halvo-" + serverA + "-fixup-" + commandA + "-1", "halvo.task", "true"},
		"net":       {"halvo-net-" + serverA, "halvo.netns_for", serverA},
		"ended":     {"halvo-" + serverA, "halvo.server_id", serverA},
		"x-name":    {"web", "halvo.server_id", serverA},
		"x-other":   {"halvo-" + serverB, "halvo.server_id", serverA},
		"x-id":      {"halvo-web", "halvo.server_id", "web"},
		"x-task":    {"web", "halvo.task", "true"},
		"x-value":   {"halvo-" + serverA + "-install-" + commandA, "halvo.task", "x"},
		"x-attempt": {"halvo-" + serverA + "-fixup-" + commandA + "-9", "halvo.task", "true"},
		"x-net":     {"halvo-net-web", "halvo.netns_for", "web"},
		"x-netname": {"web", "halvo.netns_for", serverA},
	}}
	for id := range d.listed {
		d.containers[id] = 40 + len(id)
	}
	d.containers["ended"] = 0
	return d
}

var runningContainers = []string{"full-a:41", "full-b:41", "full-fixup:45", "full-install:47", "full-net:43"}

// The containers that run when the daemon starts are all visited: servers,
// installers, fixups and network sandboxes, and no other ones. One that fails
// does not end the round.
// Task: TASK-0649 AC-03
func TestSealRunning(t *testing.T) {
	for name, call := range map[string]func(*Runtime, context.Context) error{"seal": (*Runtime).SealRunning, "own": (*Runtime).OwnRunning} {
		t.Run(name, func(t *testing.T) {
			log := captureLog(t)
			d, s := runningDocker(), &sealed{}
			r := startedRuntime(t, d, s)
			// The daemon bounds OwnRunning as a whole.
			ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
			defer cancel()
			if err := call(r, ctx); err != nil {
				t.Fatal(err)
			}
			slices.Sort(s.calls)
			if !slices.Equal(s.calls, runningContainers) || len(d.removed) != 0 {
				t.Fatalf("visited %v, removed %v", s.calls, d.removed)
			}
			if name == "seal" && s.limit < 30*time.Second {
				t.Errorf("only %v for a container that runs", s.limit)
			}
			s.calls = nil
			s.err = func(id string) error {
				if id == "full-b" {
					return cgroup.ErrOccupied
				}
				return nil
			}
			if err := call(r, ctx); !errors.Is(err, cgroup.ErrOccupied) || !strings.Contains(err.Error(), "container b:") {
				t.Fatalf("one failure: %v", err)
			}
			lines := map[string]int{"seal": 1, "own": 0}[name]
			if len(s.calls) != len(runningContainers) || len(d.removed) != 0 || strings.Count(log.String(), "\n") != lines {
				t.Fatalf("visited %v, removed %v, log %q", s.calls, d.removed, log)
			}
			d.listStatus = http.StatusInternalServerError
			if err := call(r, ctx); err == nil {
				t.Fatal("a list without an answer is reported as done")
			}
			if _, err := r.Unsealed(t.Context()); err == nil {
				t.Fatal("the doctor gets no error for a list without an answer")
			}
		})
	}
}
