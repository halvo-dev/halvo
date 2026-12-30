package server

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
)

var testSandbox = strings.Repeat("5a", 32)

// fakeMacvlan records the SPEC-0013 calls in order.
type fakeMacvlan struct {
	mu                                sync.Mutex
	rt                                *fakeRuntime
	calls                             []string
	ports                             []runtime.PortBinding // of the last Prepare
	prepareErr, confirmErr, reattachE error
}

func (f *fakeMacvlan) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeMacvlan) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeMacvlan) Prepare(_ context.Context, _ string, n *daemonv1.ServerNetwork, ports []runtime.PortBinding) (string, error) {
	f.record("prepare " + n.GetNetworkName() + n.GetAddressV4())
	f.mu.Lock()
	f.ports = ports
	f.mu.Unlock()
	if f.rt.created() {
		f.record("container existed before the guard")
	}
	return testSandbox, f.prepareErr
}

func (f *fakeMacvlan) Created(_ context.Context, _, networkContainer string) error {
	f.record("created " + networkContainer[:4])
	return nil
}

func (f *fakeMacvlan) Confirm(_ context.Context, _ string, pid int) error {
	f.record("confirm")
	return f.confirmErr
}

func (f *fakeMacvlan) Reattach(_ context.Context, _ string, n *daemonv1.ServerNetwork, networkContainer string, _ int) error {
	f.record("reattach " + networkContainer[:4] + " " + n.GetNetworkName() + n.GetAddressV4())
	return f.reattachE
}

func (f *fakeMacvlan) Release(string) { f.record("release") }

func (f *fakeRuntime) created() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.process != nil
}

func macvlanHarness(t *testing.T, mv *fakeMacvlan) *harness {
	t.Helper()
	s, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec()
	spec.Network = &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_MACVLAN, AddressV4: "192.168.50.130", Gateway: "192.168.50.1"}
	rt := &fakeRuntime{ready: true}
	o := Options{Store: s, Runtime: rt, Policy: testPolicy(spec.GetImage()), Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 50, nil }, 1<<30, 30<<20), GetSpec: func(context.Context, string) (*daemonv1.ServerSpec, error) {
		return proto.Clone(spec).(*daemonv1.ServerSpec), nil
	}}
	if mv != nil {
		mv.rt = rt
		o.Macvlan = mv
	}
	m, err := New(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return &harness{m: m, s: s, rt: rt, spec: spec, o: o}
}

// S-15 / T-N01, D4, D22 (Negative 1): the guard is verified before the
// server container exists; the container joins the guarded sandbox, which
// is checked after create and after start; the sandbox goes after the
// server at stop (D7).
func TestMacvlanStartOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mv := &fakeMacvlan{}
		h := macvlanHarness(t, mv)
		defer h.close()
		h.send(t, "create")
		start := h.send(t, "start")
		if r := h.result(t, start); r.Outcome != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatalf("start: %v %q", r.Outcome, r.ErrorCode)
		}
		want := []string{"release", "prepare 192.168.50.130", "created 5a5a", "confirm"}
		if got := mv.seen(); !slices.Equal(got, want) {
			t.Fatalf("calls %v, want %v", got, want)
		}
		if c, _ := h.rt.Find(context.Background(), h.spec.GetServerId()); c == nil || c.NetworkContainer != testSandbox {
			t.Fatalf("container %+v", c)
		}
		h.send(t, "stop")
		if got := mv.seen(); got[len(got)-1] != "release" {
			t.Fatalf("sandbox not released after the stop: %v", got)
		}
	})
}

// Negative 2 (T-P04): without the macvlan mode a macvlan spec never gets a
// container (macvlan_unavailable).
func TestMacvlanUnavailableWithoutMode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := macvlanHarness(t, nil)
		defer h.close()
		h.send(t, "create")
		creates := h.rt.creates
		start := h.send(t, "start")
		if r := h.result(t, start); r.ErrorCode != "macvlan_unavailable" {
			t.Fatalf("start: %v %q", r.Outcome, r.ErrorCode)
		}
		if h.rt.creates != creates || h.rt.starts != 0 {
			t.Fatalf("container created or started: %d %d", h.rt.creates, h.rt.starts)
		}
	})
}

// D6, D22, D28: a guard that does not verify, or a server process outside
// the guarded netns, fails the start with network_guard_failed; the
// process is killed and its sandbox released.
func TestMacvlanGuardFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mv := &fakeMacvlan{prepareErr: runtime.Failure("network_guard_failed")}
		h := macvlanHarness(t, mv)
		defer h.close()
		h.send(t, "create")
		creates := h.rt.creates
		if r := h.result(t, h.send(t, "start")); r.ErrorCode != "network_guard_failed" {
			t.Fatalf("prepare failure: %q", r.ErrorCode)
		}
		if h.rt.creates != creates || h.rt.starts != 0 {
			t.Fatal("container created without a guard")
		}
		mv.prepareErr, mv.confirmErr = nil, runtime.Failure("network_guard_failed")
		if r := h.result(t, h.send(t, "start")); r.ErrorCode != "network_guard_failed" {
			t.Fatalf("confirm failure: %q", r.ErrorCode)
		}
		if h.rt.kills == 0 || h.rt.created() {
			t.Fatalf("process not killed and removed: kills %d", h.rt.kills)
		}
		if got := mv.seen(); got[len(got)-1] != "release" {
			t.Fatalf("sandbox kept: %v", got)
		}
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			t.Fatal("server not offline")
		}
	})
}

// D6, D32(1): a guard quarantine stops the server and reports
// EXIT_REASON_NETWORK_GUARD_FAILED.
func TestMacvlanQuarantineExitReason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mv := &fakeMacvlan{}
		h := macvlanHarness(t, mv)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		h.m.QuarantineNetwork(h.spec.GetServerId())
		h.m.QuarantineNetwork("srv_01m834d12we2e8b2v8d8353hd0") // unknown: ignored
		synctest.Wait()
		e := lastEvent(t, h)
		if e.GetState() != daemonv1.ServerState_SERVER_STATE_OFFLINE || e.GetExitReason() != daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED {
			t.Fatalf("event %v", e)
		}
		if got := mv.seen(); got[len(got)-1] != "release" {
			t.Fatalf("sandbox kept: %v", got)
		}
	})
}

// D7: after a daemon restart a running macvlan server is re-verified
// before it is reported; a failed reattach kills it with
// EXIT_REASON_NETWORK_GUARD_FAILED.
func TestMacvlanReattach(t *testing.T) {
	for _, fail := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			mv := &fakeMacvlan{}
			h := macvlanHarness(t, mv)
			defer h.close()
			h.send(t, "create")
			h.send(t, "start")
			h.m.Close()
			if fail {
				mv.reattachE = runtime.Failure("network_guard_failed")
			}
			m, err := New(context.Background(), h.o)
			if err != nil {
				t.Fatal(err)
			}
			h.m = m
			synctest.Wait()
			if !slices.Contains(mv.seen(), "reattach 5a5a 192.168.50.130") {
				t.Fatalf("no reattach: %v", mv.seen())
			}
			state := h.state(t)
			if !fail {
				if state != daemonv1.ServerState_SERVER_STATE_RUNNING {
					t.Fatalf("state %v", state)
				}
				return
			}
			e := lastEvent(t, h)
			if state != daemonv1.ServerState_SERVER_STATE_OFFLINE || e.GetExitReason() != daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED || h.rt.kills == 0 {
				t.Fatalf("state %v event %v kills %d", state, e, h.rt.kills)
			}
			if got := mv.seen(); got[len(got)-1] != "release" {
				t.Fatalf("sandbox kept: %v", got)
			}
		})
	}
}

// Review F12: a guard quarantine during a user stop still reports
// EXIT_REASON_NETWORK_GUARD_FAILED, and the next exit does not.
func TestMacvlanQuarantineDuringUserStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mv := &fakeMacvlan{}
		h := macvlanHarness(t, mv)
		defer h.close()
		h.send(t, "create")
		h.send(t, "start")
		if err := h.m.Input(context.Background(), h.spec.GetServerId(), "ignore-stop"); err != nil {
			t.Fatal(err)
		}
		h.send(t, "stop")
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_STOPPING {
			t.Fatalf("state %v", h.state(t))
		}
		h.m.QuarantineNetwork(h.spec.GetServerId())
		synctest.Wait()
		h.rt.exitNow(0)
		synctest.Wait()
		if e := lastEvent(t, h); e.GetState() != daemonv1.ServerState_SERVER_STATE_OFFLINE || e.GetExitReason() != daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED {
			t.Fatalf("event %v", e)
		}
		h.send(t, "start")
		h.send(t, "stop")
		if e := lastEvent(t, h); e.GetExitReason() != daemonv1.ExitReason_EXIT_REASON_STOPPED {
			t.Fatalf("next exit %v", e)
		}
	})
}
