package server

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
)

const (
	firstBoot  = "8ffca5dc-a75c-42d6-90cf-4b9c15d9679d"
	secondBoot = "9f9d8574-14ec-4c56-892b-578f949a14fe"
	thirdBoot  = "be244e6b-7e12-4755-a808-38be1b16204f"
)

// bootHarness is a node with several servers, the network guard and a boot ID
// file that the daemon reads like the kernel's own.
type bootHarness struct {
	*harness
	node  *testNode
	specs map[string]*daemonv1.ServerSpec
	order []string
	net   *fakeNetwork
	// mu guards the panel's answers while servers run: panel fails GetSpec for
	// every server, refused for one.
	mu      sync.Mutex
	panel   error
	refused map[string]error
	logs    *syncBuffer
}

func newBootHarness(t *testing.T, servers int) *bootHarness {
	t.Helper()
	h := newHarness(t, true)
	h.m.Close()
	b := &bootHarness{harness: h, node: &testNode{servers: map[string]*fakeRuntime{}}, specs: map[string]*daemonv1.ServerSpec{}, net: &fakeNetwork{}, refused: map[string]error{}, logs: &syncBuffer{}}
	for range servers {
		spec := proto.CloneOf(h.spec)
		spec.ServerId = ids.New(ids.Server)
		b.specs[spec.GetServerId()] = spec
		b.node.servers[spec.GetServerId()] = &fakeRuntime{ready: true}
		b.order = append(b.order, spec.GetServerId())
	}
	b.o.Runtime = b.node
	b.o.Egg.Network = b.net
	b.o.Activity = &activity.Recorder{Sink: h.s}
	b.o.Logger = slog.New(slog.NewJSONHandler(b.logs, nil))
	b.o.BootIDFile = filepath.Join(t.TempDir(), "boot_id")
	b.o.GetSpec = func(_ context.Context, id string) (*daemonv1.ServerSpec, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.panel != nil {
			return nil, b.panel
		}
		if err := b.refused[id]; err != nil {
			return nil, err
		}
		return proto.CloneOf(b.specs[id]), nil
	}
	b.boot(t, firstBoot)
	b.start(t)
	return b
}

// boot gives the host another boot ID, as the kernel does.
func (b *bootHarness) boot(t *testing.T, id string) {
	t.Helper()
	if err := os.WriteFile(b.o.BootIDFile, []byte(id+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (b *bootHarness) start(t *testing.T) {
	t.Helper()
	m, err := New(context.Background(), b.o)
	if err != nil {
		t.Fatal(err)
	}
	b.m = m
	synctest.Wait()
}

// restartHost is a reboot as the staging node showed it: the daemon stops
// first, Docker then ends every container with SIGTERM, and the new daemon
// finds a firewall that is gone (it quarantines) and no panel yet.
func (b *bootHarness) restartHost(t *testing.T, id string) {
	t.Helper()
	b.m.Close()
	for _, rt := range b.node.servers {
		rt.exitNow(143)
	}
	b.boot(t, id)
	b.net.down.Store(true)
	b.start(t)
	b.m.Quarantine(context.Background())
	synctest.Wait()
}

func (b *bootHarness) starts(id string) int {
	rt := b.node.servers[id]
	return rt.count(&rt.starts)
}

func (b *bootHarness) record(t *testing.T, id string) *store.Server {
	t.Helper()
	servers, err := b.s.Servers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range servers {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("no record of %s", id)
	return nil
}

// reached counts the reported transitions of a server to running.
func (b *bootHarness) reached(t *testing.T, id string) int {
	t.Helper()
	events, err := b.s.Events(context.Background(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.GetServerId() == id && e.GetState() == daemonv1.ServerState_SERVER_STATE_RUNNING {
			n++
		}
	}
	return n
}

// After a restart of the host, the servers that were up start again, once,
// one after the other, and only when the panel's settings opened the firewall
// guard, however late that is. A server that was stopped or crash-locked stays
// down. Nothing of it is a crash.
//
// Task: TASK-0557 AC-02
func TestTASK0557HostRestartStartsTheServersThatWereUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBootHarness(t, 6)
		defer b.close()
		up, stopped, locked, never := b.order[:3], b.order[3], b.order[4], b.order[5]
		b.node.servers[up[2]].ready = false // still starting when the host goes down
		b.specs[up[1]].CrashPolicy = &daemonv1.CrashPolicy{}
		for _, id := range b.order {
			submitNode(t, b.harness, id, "create")
			if id != never {
				submitNode(t, b.harness, id, "start")
			}
		}
		submitNode(t, b.harness, stopped, "stop")
		b.node.servers[locked].exitNow(1)
		synctest.Wait()
		b.node.servers[locked].exitNow(1)
		synctest.Wait()
		if !b.record(t, locked).Crash.Locked {
			t.Fatal("setup: not crash-locked")
		}
		crashes := len(decisions(t, b.harness))
		before, running := map[string]int{}, map[string]int{}
		for _, id := range b.order {
			before[id], running[id] = b.starts(id), b.reached(t, id)
		}

		b.restartHost(t, secondBoot)
		// The panel is away for a long time: the servers wait for it.
		synctest.Sleep(3 * time.Hour)
		for _, id := range b.order {
			if got := b.record(t, id); b.starts(id) != before[id] || got.State != daemonv1.ServerState_SERVER_STATE_OFFLINE || got.StartAfterBoot != slices.Contains(up, id) {
				t.Fatalf("without the panel: %d starts, %v, waiting %v", b.starts(id)-before[id], got.State, got.StartAfterBoot)
			}
		}
		late := b.node.servers[up[2]]
		late.mu.Lock()
		late.ready = true
		late.mu.Unlock()
		b.net.down.Store(false)
		started := func() (n int) {
			for _, id := range b.order {
				n += b.starts(id) - before[id]
			}
			return n
		}
		synctest.Sleep(bootStartRetry)
		for want := 1; want <= len(up); want++ {
			if got := started(); got != want {
				t.Fatalf("%d servers started, want %d: they must start one after the other", got, want)
			}
			synctest.Sleep(BootStartInterval)
		}
		synctest.Sleep(time.Hour)
		check := func(when string) {
			t.Helper()
			for _, id := range b.order {
				want, state := 0, daemonv1.ServerState_SERVER_STATE_OFFLINE
				if slices.Contains(up, id) {
					want, state = 1, daemonv1.ServerState_SERVER_STATE_RUNNING
				}
				got := b.record(t, id)
				if n := b.starts(id) - before[id]; n != want || got.State != state || b.reached(t, id)-running[id] != want || got.StartAfterBoot {
					t.Errorf("%s: %d starts, state %v, %d times running; want %d and %v", when, n, got.State, b.reached(t, id)-running[id], want, state)
				}
				if (got.Crash != nil) != (id == locked) {
					t.Errorf("%s: a crash was recorded: %+v", when, got.Crash)
				}
			}
			if got := len(decisions(t, b.harness)); got != crashes {
				t.Errorf("%s: %d server:crashed events, want %d", when, got, crashes)
			}
		}
		check("after the host restart")
		if !b.record(t, locked).Crash.Locked {
			t.Error("the crash lock is gone")
		}
		// The daemon restarts on the same boot: nothing starts, nothing stops.
		b.m.Close()
		b.start(t)
		synctest.Sleep(time.Hour)
		check("after a daemon restart")
	})
}

// Without another boot ID nothing changes: a server that ended while the
// daemon was away is a crash, decided at once, as before. The same holds for a
// record of an older daemon and for a host whose boot ID cannot be read.
//
// Task: TASK-0557 AC-02
func TestTASK0557OnlyAnotherBootIsAHostRestart(t *testing.T) {
	for name, prepare := range map[string]func(*testing.T, *bootHarness){
		"same boot": func(*testing.T, *bootHarness) {},
		"record of an older daemon": func(t *testing.T, b *bootHarness) {
			record := b.record(t, b.order[0])
			record.BootID = ""
			if err := b.s.Commit(context.Background(), record, nil, nil); err != nil {
				t.Fatal(err)
			}
			b.boot(t, secondBoot)
		},
		"no boot ID": func(t *testing.T, b *bootHarness) {
			if err := os.Remove(b.o.BootIDFile); err != nil {
				t.Fatal(err)
			}
		},
		"no valid boot ID": func(t *testing.T, b *bootHarness) { b.boot(t, "unknown") },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBootHarness(t, 1)
				defer b.close()
				id := b.order[0]
				submitNode(t, b.harness, id, "create")
				submitNode(t, b.harness, id, "start")
				b.m.Close()
				b.node.servers[id].exitNow(143)
				prepare(t, b)
				b.start(t)
				if got := decisions(t, b.harness); !slices.Equal(got, []string{activity.DecisionRestarted}) || b.starts(id) != 2 || b.record(t, id).StartAfterBoot {
					t.Fatalf("decisions %v, %d starts, waiting %v", got, b.starts(id), b.record(t, id).StartAfterBoot)
				}
			})
		})
	}
}

// The first start of this daemon on a node of an older one remembers the boot,
// so that the next restart of the host is seen.
//
// Task: TASK-0557 AC-02
func TestTASK0557RecordOfAnOlderDaemonLearnsTheBoot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBootHarness(t, 1)
		defer b.close()
		id := b.order[0]
		submitNode(t, b.harness, id, "create")
		submitNode(t, b.harness, id, "start")
		b.m.Close()
		record := b.record(t, id)
		record.BootID = ""
		if err := b.s.Commit(context.Background(), record, nil, nil); err != nil {
			t.Fatal(err)
		}
		b.start(t)
		b.restartHost(t, secondBoot)
		b.net.down.Store(false)
		synctest.Sleep(bootStartRetry)
		if b.starts(id) != 2 || len(decisions(t, b.harness)) != 0 {
			t.Fatalf("%d starts, crashes %v", b.starts(id), decisions(t, b.harness))
		}
	})
}

// The panel's current spec decides, not the one stored before the restart: a
// server that was suspended, set to autostart = false or deleted meanwhile
// stays down. A panel that does not answer yet is asked again.
//
// Task: TASK-0557 AC-02
func TestTASK0557HostRestartAsksThePanelFirst(t *testing.T) {
	for name, c := range map[string]struct {
		change  func(*daemonv1.ServerSpec)
		refused error
		starts  int
		log     string
	}{
		"unchanged":       {starts: 1},
		"autostart":       {change: func(s *daemonv1.ServerSpec) { s.Autostart = proto.Bool(true) }, starts: 1},
		"no autostart":    {change: func(s *daemonv1.ServerSpec) { s.Autostart = proto.Bool(false) }},
		"suspended":       {change: func(s *daemonv1.ServerSpec) { s.Suspended = true }, log: "server_suspended"},
		"deleted":         {refused: runtime.Failure("not_found"), log: "not_found"},
		"crash policy no": {change: func(s *daemonv1.ServerSpec) { s.CrashPolicy = &daemonv1.CrashPolicy{} }, starts: 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBootHarness(t, 1)
				defer b.close()
				id := b.order[0]
				submitNode(t, b.harness, id, "create")
				submitNode(t, b.harness, id, "start")
				b.restartHost(t, secondBoot)
				b.mu.Lock()
				if c.change != nil {
					c.change(b.specs[id])
					b.specs[id].Generation++
				}
				b.refused[id] = c.refused
				b.panel = errors.New("panel unreachable")
				b.mu.Unlock()
				b.net.down.Store(false)
				synctest.Sleep(time.Minute)
				if !b.record(t, id).StartAfterBoot || b.starts(id) != 1 {
					t.Fatal("not waiting for the panel")
				}
				b.mu.Lock()
				b.panel = nil
				b.mu.Unlock()
				synctest.Sleep(time.Minute)
				record := b.record(t, id)
				if got := b.starts(id) - 1; got != c.starts || record.StartAfterBoot || record.Crash != nil {
					t.Fatalf("%d starts, want %d; record %+v", got, c.starts, record)
				}
				if logged := strings.Contains(b.logs.String(), `"server not started after the host restart"`); logged != (c.log != "") || !strings.Contains(b.logs.String(), c.log) {
					t.Errorf("log, want %q: %s", c.log, b.logs.String())
				}
			})
		})
	}
}

// A power action that arrives while the server waits decides: a stop or a kill
// keeps it down, a start replaces the daemon's own.
//
// Task: TASK-0557 AC-02
func TestTASK0557PowerActionReplacesTheWaitingStart(t *testing.T) {
	for action, starts := range map[string]int{"stop": 0, "kill": 0, "start": 1, "restart": 1} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBootHarness(t, 2)
				defer b.close()
				first, id := b.order[0], b.order[1]
				for _, server := range b.order {
					submitNode(t, b.harness, server, "create")
					submitNode(t, b.harness, server, "start")
				}
				b.restartHost(t, secondBoot)
				// The next slot is a minute away, so both servers wait.
				b.m.bootSlot(time.Now().Add(time.Minute))
				b.net.down.Store(false)
				synctest.Sleep(bootStartRetry)
				if b.starts(first) != 1 || b.starts(id) != 1 {
					t.Fatal("setup: a server did not wait for its slot")
				}
				c := lifecycleCommand(id, action, 1)
				if _, err := b.m.Submit(context.Background(), c); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if got := b.result(t, c); got.Phase != "done" || got.ErrorCode != "" {
					t.Fatalf("%s: %+v", action, got)
				}
				synctest.Sleep(time.Hour)
				if got := b.starts(id) - 1; got != starts || b.record(t, id).StartAfterBoot || b.starts(first) != 2 {
					t.Fatalf("%d starts, want %d; the other server %d", got, starts, b.starts(first)-1)
				}
			})
		})
	}
}

// What the journal of the last boot says: an open start counts as up, an open
// stop, kill or deletion as down.
//
// Task: TASK-0557 AC-02
func TestTASK0557UpBeforeTheHostRestart(t *testing.T) {
	const offline, starting, running, stopping = daemonv1.ServerState_SERVER_STATE_OFFLINE, daemonv1.ServerState_SERVER_STATE_STARTING, daemonv1.ServerState_SERVER_STATE_RUNNING, daemonv1.ServerState_SERVER_STATE_STOPPING
	for _, c := range []struct {
		state daemonv1.ServerState
		open  []string
		up    bool
	}{
		{offline, nil, false}, {starting, nil, true}, {running, nil, true}, {stopping, nil, false},
		{offline, []string{"start"}, true}, {stopping, []string{"restart"}, true}, {running, []string{"backup"}, true},
		{running, []string{"stop"}, false}, {running, []string{"start", "stop"}, false}, {running, []string{"kill"}, false},
		{stopping, []string{"stop", "restart"}, false}, {running, []string{"delete"}, false}, {offline, []string{"install"}, false},
	} {
		a := &actor{record: &store.Server{State: c.state}, pending: []*store.Command{{Action: "stop", Phase: "done"}}}
		for _, action := range c.open {
			a.pending = append(a.pending, &store.Command{Action: action, Phase: "accepted"})
		}
		if got := a.upBeforeBoot(); got != c.up {
			t.Errorf("%v with open %v: up %v, want %v", c.state, c.open, got, c.up)
		}
	}
}

// A daemon restart in the middle of such a start does not lose it: the guard
// refuses starts again until the panel is back, and then it runs.
//
// Task: TASK-0557 AC-02
func TestTASK0557DaemonRestartKeepsTheStartAfterBoot(t *testing.T) {
	for _, phase := range []string{"accepted", "pulling", "configuring"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBootHarness(t, 1)
				defer b.close()
				id := b.order[0]
				submitNode(t, b.harness, id, "create")
				b.m.Close()
				open := &store.Command{ID: bootStartPrefix + id + "-x", ServerID: id, Action: "start", Generation: 1, Phase: phase, ReceivedAt: time.Now(), ExecutionDeadline: time.Now().Add(time.Hour)}
				if err := b.s.Commit(context.Background(), b.record(t, id), []*store.Command{open}, nil); err != nil {
					t.Fatal(err)
				}
				b.net.down.Store(true)
				b.start(t)
				b.m.Quarantine(context.Background())
				synctest.Sleep(time.Hour)
				if !b.record(t, id).StartAfterBoot || b.starts(id) != 0 {
					t.Fatalf("lost: %+v", b.record(t, id))
				}
				b.net.down.Store(false)
				synctest.Sleep(bootStartRetry)
				if b.starts(id) != 1 || b.record(t, id).State != daemonv1.ServerState_SERVER_STATE_RUNNING {
					t.Fatalf("%d starts, %v", b.starts(id), b.record(t, id).State)
				}
			})
		})
	}
}

// A second restart of the host while the server still waits keeps it waiting.
//
// Task: TASK-0557 AC-02
func TestTASK0557TwoHostRestartsInARow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBootHarness(t, 1)
		defer b.close()
		id := b.order[0]
		submitNode(t, b.harness, id, "create")
		submitNode(t, b.harness, id, "start")
		b.restartHost(t, secondBoot)
		b.restartHost(t, thirdBoot)
		b.net.down.Store(false)
		synctest.Sleep(bootStartRetry)
		if b.starts(id) != 2 || b.record(t, id).State != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatalf("%d starts, %v", b.starts(id), b.record(t, id).State)
		}
	})
}

// The node's disk reserve refuses a start after a host restart like any other.
//
// Task: TASK-0557 AC-02
func TestTASK0557HostRestartRespectsAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBootHarness(t, 1)
		defer b.close()
		id := b.order[0]
		submitNode(t, b.harness, id, "create")
		submitNode(t, b.harness, id, "start")
		b.restartHost(t, secondBoot)
		b.o.Admission.Free = func(context.Context) (uint64, error) { return 1, nil }
		b.o.Admission.Release(id)
		b.net.down.Store(false)
		synctest.Sleep(time.Hour)
		if b.starts(id) != 1 || !strings.Contains(b.logs.String(), `"error_code":"disk_reserve_exceeded"`) {
			t.Fatalf("%d starts: %s", b.starts(id), b.logs.String())
		}
	})
}

// The kernel's own file on Linux; what is no boot ID is none.
//
// Task: TASK-0557 AC-02
func TestTASK0557ReadBootID(t *testing.T) {
	first, err := readBootID(kernelBootID)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := os.Stat(kernelBootID); e == nil {
		if again, err := readBootID(kernelBootID); err != nil || first == "" || again != first {
			t.Fatalf("the kernel's boot ID: %q, then %q, %v", first, again, err)
		}
	} else if first != "" {
		t.Fatalf("a boot ID without the file: %q", first)
	}
	path := filepath.Join(t.TempDir(), "boot_id")
	for content, want := range map[string]string{firstBoot + "\n": firstBoot, "": "", "x": "", firstBoot + "\n" + secondBoot: ""} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := readBootID(path); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", content, got, err)
		}
	}
}

// A start that was open when the host went down (one of the panel, or the
// restart of a crash that still waited for its backoff) fails while the guard
// is closed. The server still comes back, once.
//
// Task: TASK-0557 AC-02
func TestTASK0557HostRestartDuringAnOpenStart(t *testing.T) {
	for _, c := range []struct{ name, id string }{{"panel", ids.New(ids.Command)}, {"crash", ""}} {
		for _, late := range []time.Duration{0, crashBackoffMax + time.Hour} {
			t.Run(c.name+"/"+late.String(), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newBootHarness(t, 1)
					defer b.close()
					id := b.order[0]
					b.specs[id].CrashPolicy = crashPolicyOf(0, 0)
					submitNode(t, b.harness, id, "create")
					b.m.Close()
					record, open := b.record(t, id), &store.Command{ID: c.id, ServerID: id, Action: "start", Generation: 1, Phase: "accepted", ReceivedAt: time.Now(), ExecutionDeadline: time.Now().Add(24 * time.Hour)}
					if c.id == "" {
						open.ID = crashStartPrefix + id + "-x"
						record.Crash = &store.Crash{At: time.Now(), ExitCode: 1, Decision: activity.DecisionRestarted, Backoff: crashBackoffMax}
					}
					if err := b.s.Commit(context.Background(), record, []*store.Command{open}, nil); err != nil {
						t.Fatal(err)
					}
					b.boot(t, secondBoot)
					b.net.down.Store(true)
					b.start(t)
					b.m.Quarantine(context.Background())
					synctest.Sleep(late)
					if b.starts(id) != 0 {
						t.Fatal("started behind a closed guard")
					}
					b.net.down.Store(false)
					synctest.Sleep(2 * crashBackoffMax)
					if b.starts(id) != 1 || b.record(t, id).State != daemonv1.ServerState_SERVER_STATE_RUNNING || b.record(t, id).StartAfterBoot {
						t.Fatalf("%d starts, %+v", b.starts(id), b.record(t, id))
					}
				})
			})
		}
	}
}

// A guard that is open at once lets the start from before the restart run in
// its own time; the daemon does not start the server ahead of it.
//
// Task: TASK-0557 AC-02
func TestTASK0557HostRestartKeepsTheCrashBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBootHarness(t, 1)
		defer b.close()
		id := b.order[0]
		b.specs[id].CrashPolicy = crashPolicyOf(0, 0)
		submitNode(t, b.harness, id, "create")
		b.m.Close()
		record := b.record(t, id)
		record.Crash = &store.Crash{At: time.Now(), ExitCode: 1, Decision: activity.DecisionRestarted, Backoff: crashBackoffMax}
		open := &store.Command{ID: crashStartPrefix + id + "-x", ServerID: id, Action: "start", Generation: 1, Phase: "accepted", ReceivedAt: time.Now(), ExecutionDeadline: time.Now().Add(time.Hour)}
		if err := b.s.Commit(context.Background(), record, []*store.Command{open}, nil); err != nil {
			t.Fatal(err)
		}
		b.boot(t, secondBoot)
		b.start(t)
		synctest.Sleep(crashBackoffMax - time.Second)
		if b.starts(id) != 0 {
			t.Fatal("started before the end of the backoff")
		}
		synctest.Sleep(time.Second + bootStartRetry)
		if b.starts(id) != 1 || b.record(t, id).State != daemonv1.ServerState_SERVER_STATE_RUNNING || b.record(t, id).StartAfterBoot {
			t.Fatalf("%d starts, %+v", b.starts(id), b.record(t, id))
		}
	})
}
