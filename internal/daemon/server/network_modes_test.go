package server

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
)

// fakeHostNet records the calls for the network mode HOST in order.
type fakeHostNet struct {
	mu    sync.Mutex
	rt    *fakeRuntime
	calls []string
	// ports are those of the last Prepare or Reattach.
	ports                                         []runtime.PortBinding
	prepareErr, createdErr, confirmErr, reattachE error
	noGuard                                       bool // Prepare returns neither a guard nor an error
}

func (f *fakeHostNet) record(call string, ports []runtime.PortBinding) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	if ports != nil {
		f.ports = ports
	}
}

func (f *fakeHostNet) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeHostNet) Prepare(_ context.Context, id string, ports []runtime.PortBinding) (*runtime.HostNetwork, error) {
	f.record("prepare", ports)
	if f.rt.created() {
		f.record("container existed before the guard", nil)
	}
	if f.prepareErr != nil {
		return nil, f.prepareErr
	}
	if f.noGuard {
		return nil, nil
	}
	return &runtime.HostNetwork{Slice: runtime.HostSlice(id), UID: 100988, GID: 100988, Resolver: "/r", Passwd: "/p", Group: "/g"}, nil
}

func (f *fakeHostNet) Created(_ context.Context, id, slice string) error {
	f.record("created", nil)
	if slice != runtime.HostSlice(id) {
		return errors.New("slice " + slice)
	}
	return f.createdErr
}

func (f *fakeHostNet) Confirm(context.Context, string, int) error {
	f.record("confirm", nil)
	return f.confirmErr
}

func (f *fakeHostNet) Reattach(_ context.Context, id string, ports []runtime.PortBinding, slice string, _ int) error {
	f.record("reattach", ports)
	if slice != runtime.HostSlice(id) {
		return errors.New("slice " + slice)
	}
	return f.reattachE
}

func (f *fakeHostNet) Release(string) { f.record("release", nil) }

// modeHarness is a harness whose server has the network n and one allocation;
// a nil manager is a node that does not offer the mode.
func modeHarness(t *testing.T, n *daemonv1.ServerNetwork, hn *fakeHostNet, mv *fakeMacvlan) *harness {
	t.Helper()
	h := newHarness(t, true)
	h.m.Close()
	h.spec.Network = n
	h.spec.Ports = []*daemonv1.PortBinding{
		{HostIp: "203.0.113.9", HostPort: 25600, ContainerPort: 25565, Primary: true},
		{HostIp: "203.0.113.9", HostPort: 25601, ContainerPort: 25601},
	}
	h.o.Egg.Network = fakeNet{}
	h.o.Ports.HostHasAddress = func(netip.Addr) (bool, error) { return true, nil }
	if hn != nil {
		hn.rt = h.rt
		h.o.HostNetwork = hn
	}
	if mv != nil {
		mv.rt = h.rt
		h.o.Macvlan = mv
	}
	h.reopen(t)
	return h
}

func hostMode() *daemonv1.ServerNetwork {
	return &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_HOST}
}

func customMode() *daemonv1.ServerNetwork {
	return &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_CUSTOM, NetworkName: "games"}
}

// journalSpec ends the daemon and journals the spec of the harness, as if the
// panel had sent it while the server ran.
func (h *harness) journalSpec(t *testing.T) {
	t.Helper()
	h.m.Close()
	rec := h.serverRecord(t)
	b, err := proto.Marshal(h.spec)
	if err != nil {
		t.Fatal(err)
	}
	rec.Spec = b
	if err = h.s.Commit(context.Background(), rec, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) lastLaunch() runtime.Launch {
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	return h.rt.launches[len(h.rt.launches)-1]
}

// S-15, SPEC-0017 D3: the guard is verified before the server container exists;
// the container is checked after create and after start, publishes nothing and
// joins no bridge; the guard goes after the container.
// Task: TASK-0559 AC-01, AC-02
func TestHostNetworkStartOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hn := &fakeHostNet{}
		h := modeHarness(t, hostMode(), hn, nil)
		defer h.close()
		h.wantStart(t, h.send(t, "create"), "done", "")
		if l := h.lastLaunch(); l.Host != nil || l.Network || l.NetworkContainer != "" {
			t.Fatalf("the container of the creation has a network: %+v", l)
		}
		h.wantStart(t, h.send(t, "start"), "done", "")
		if got, want := hn.seen(), []string{"release", "prepare", "created", "confirm"}; !slices.Equal(got, want) {
			t.Fatalf("calls %v, want %v", got, want)
		}
		if len(hn.ports) != 2 || hn.ports[0].HostPort != 25600 || hn.ports[1].HostPort != 25601 {
			t.Fatalf("guarded ports %+v", hn.ports)
		}
		l := h.lastLaunch()
		if l.Host == nil || l.Host.Slice != runtime.HostSlice(h.spec.GetServerId()) || l.Network || len(l.Ports) != 0 || l.NetworkContainer != "" {
			t.Fatalf("launch %+v", l)
		}
		// The panel compares the applied ports with the allocations.
		want := []store.Binding{
			{HostIP: "203.0.113.9", HostPort: 25600, ContainerPort: 25565, Primary: true},
			{HostIP: "203.0.113.9", HostPort: 25601, ContainerPort: 25601},
		}
		if got := h.serverRecord(t).Ports; !slices.Equal(got, want) {
			t.Fatalf("applied ports %+v", got)
		}
		h.send(t, "stop")
		if got := hn.seen(); got[len(got)-1] != "release" {
			t.Fatalf("guard not released after the stop: %v", got)
		}
	})
}

// A node that does not offer a mode refuses the start with
// network_mode_unavailable, and no container is made for it.
// Task: TASK-0559 Negative 1
func TestNetworkModesUnavailable(t *testing.T) {
	for name, tc := range map[string]struct {
		network *daemonv1.ServerNetwork
		hn      *fakeHostNet
		mv      *fakeMacvlan
	}{
		"host without a manager":                  {hostMode(), nil, &fakeMacvlan{}},
		"host refused by the manager":             {hostMode(), &fakeHostNet{prepareErr: runtime.Failure("network_mode_unavailable")}, nil},
		"network of the operator without manager": {customMode(), &fakeHostNet{}, nil},
		"network of the operator refused":         {customMode(), nil, &fakeMacvlan{prepareErr: runtime.Failure("network_mode_unavailable")}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := modeHarness(t, tc.network, tc.hn, tc.mv)
				defer h.close()
				h.send(t, "create")
				creates := h.rt.count(&h.rt.creates)
				h.wantStart(t, h.send(t, "start"), "done", "network_mode_unavailable")
				if h.rt.count(&h.rt.creates) != creates || h.rt.count(&h.rt.starts) != 0 {
					t.Fatal("a container was made or started without the mode")
				}
				h.wantState(t, daemonv1.ServerState_SERVER_STATE_OFFLINE)
			})
		})
	}
}

// S-15: a guard that does not verify, a container outside the guarded slice and
// a process outside it fail the start with network_guard_failed. No process
// stays, and the guard is released.
// Task: TASK-0559 AC-02
func TestHostNetworkGuardFailures(t *testing.T) {
	broken := errors.New("not in the slice")
	for name, tc := range map[string]struct {
		hn     *fakeHostNet
		starts int
	}{
		"prepare": {&fakeHostNet{prepareErr: broken}, 0},
		"nothing": {&fakeHostNet{noGuard: true}, 0},
		"created": {&fakeHostNet{createdErr: broken}, 0},
		"confirm": {&fakeHostNet{confirmErr: broken}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := modeHarness(t, hostMode(), tc.hn, nil)
				defer h.close()
				h.send(t, "create")
				h.wantStart(t, h.send(t, "start"), "done", "network_guard_failed")
				if got := h.rt.count(&h.rt.starts); got != tc.starts || h.rt.count(&h.rt.kills) != tc.starts {
					t.Fatalf("starts %d kills %d", got, h.rt.count(&h.rt.kills))
				}
				if tc.starts > 0 && h.rt.created() {
					t.Fatal("the unguarded container stays")
				}
				if got := tc.hn.seen(); got[len(got)-1] != "release" {
					t.Fatalf("guard kept: %v", got)
				}
				h.wantState(t, daemonv1.ServerState_SERVER_STATE_OFFLINE)
			})
		})
	}
}

// networkRuntime reports another network than the one the launch asked for,
// right away or only once the container runs.
type networkRuntime struct {
	*fakeRuntime
	change func(*runtime.Container)
	late   bool
}

func (r networkRuntime) Create(ctx context.Context, s *daemonv1.ServerSpec, l runtime.Launch) (*runtime.Container, error) {
	c, err := r.fakeRuntime.Create(ctx, s, l)
	if err == nil && !r.late {
		r.change(c)
	}
	return c, err
}

func (r networkRuntime) Find(ctx context.Context, id string) (*runtime.Container, error) {
	c, err := r.fakeRuntime.Find(ctx, id)
	if c != nil && c.Running && r.late {
		r.change(c)
	}
	return c, err
}

// S-15: a container that Docker reports in another network than the guarded one
// never starts, and one that is there after the start is killed.
// Task: TASK-0559 AC-02
func TestNetworkOfTheContainerIsChecked(t *testing.T) {
	for name, tc := range map[string]struct {
		network *daemonv1.ServerNetwork
		change  func(*runtime.Container)
	}{
		"host mode without the host network": {hostMode(), func(c *runtime.Container) { c.HostNetwork = false }},
		"host mode in another slice":         {hostMode(), func(c *runtime.Container) { c.CgroupParent = "halvo.slice" }},
		"custom mode in the host network":    {customMode(), func(c *runtime.Container) { c.HostNetwork = true }},
		"custom mode in another sandbox":     {customMode(), func(c *runtime.Container) { c.NetworkContainer = strings.Repeat("6b", 32) }},
	} {
		for _, late := range []bool{false, true} {
			if name == "custom mode in the host network" && late || name == "custom mode in another sandbox" && !late {
				continue // Docker cannot report both networks; the sandbox itself is checked in network/macvlan
			}
			t.Run(fmt.Sprintf("%s, late %t", name, late), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := modeHarness(t, tc.network, &fakeHostNet{}, &fakeMacvlan{})
					defer h.close()
					h.send(t, "create")
					h.m.Close()
					h.o.Runtime = networkRuntime{h.rt, tc.change, late}
					h.reopen(t)
					h.wantStart(t, h.send(t, "start"), "done", "network_guard_failed")
					want := 0
					if late {
						want = 1
					}
					if starts, kills := h.rt.count(&h.rt.starts), h.rt.count(&h.rt.kills); starts != want || kills != want {
						t.Fatalf("starts %d, kills %d", starts, kills)
					}
				})
			})
		}
	}
}

// A quarantine stops a server in host mode within the time of a safety stop and
// reports the guard as the reason. A server that still reaches the network is
// killed at once, also while it already stops.
// Task: TASK-0559 AC-02
func TestHostNetworkQuarantine(t *testing.T) {
	for name, tc := range map[string]struct {
		cutOff, stopping bool
		want             time.Duration
	}{
		"cut off":                    {true, false, safetyStopTimeout},
		"cut off while it stops":     {true, true, safetyStopTimeout},
		"not cut off":                {false, false, 0},
		"not cut off while it stops": {false, true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hn := &fakeHostNet{}
				h := modeHarness(t, hostMode(), hn, nil)
				defer h.close()
				h.spec.StopTimeoutSeconds = 600
				h.send(t, "create")
				h.send(t, "start")
				if err := h.m.Input(context.Background(), h.spec.GetServerId(), "ignore-stop"); err != nil {
					t.Fatal(err)
				}
				if tc.stopping {
					h.submit(t, lifecycleCommand(h.spec.GetServerId(), "stop", 1))
					synctest.Sleep(time.Second)
				}
				h.m.QuarantineHostNetwork(h.spec.GetServerId(), tc.cutOff)
				if tc.want > 0 {
					synctest.Sleep(tc.want - time.Millisecond)
					h.wantState(t, daemonv1.ServerState_SERVER_STATE_STOPPING)
				}
				synctest.Sleep(time.Millisecond)
				if e := lastEvent(t, h); e.GetState() != daemonv1.ServerState_SERVER_STATE_OFFLINE || e.GetExitReason() != daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED {
					t.Fatalf("event %v", e)
				}
				if got := hn.seen(); got[len(got)-1] != "release" {
					t.Fatalf("guard kept: %v", got)
				}
			})
		})
	}
}

// After a daemon restart the server is verified by the network it runs in, with
// the ports it was started with, also when the panel changed both meanwhile. A
// server that is not verified is killed.
// Task: TASK-0559 AC-02
func TestHostNetworkReattach(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*harness)
		up     bool
	}{
		"verified":           {func(*harness) {}, true},
		"not verified":       {func(h *harness) { h.o.HostNetwork.(*fakeHostNet).reattachE = errors.New("no guard") }, false},
		"mode not available": {func(h *harness) { h.o.HostNetwork = nil }, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hn := &fakeHostNet{}
				h := modeHarness(t, hostMode(), hn, &fakeMacvlan{})
				defer h.close()
				h.send(t, "create")
				h.send(t, "start")
				// The next start is on the bridge and has another port.
				h.spec.Generation++
				h.spec.Network, h.spec.Ports = nil, []*daemonv1.PortBinding{{HostIp: "203.0.113.9", HostPort: 25700, ContainerPort: 25565, Primary: true}}
				h.journalSpec(t)
				hn.ports = nil
				tc.change(h)
				h.reopen(t)
				synctest.Wait()
				if tc.up {
					h.wantState(t, daemonv1.ServerState_SERVER_STATE_RUNNING)
					if len(hn.ports) != 2 || hn.ports[0].HostPort != 25600 || hn.ports[1].HostPort != 25601 {
						t.Fatalf("verified for the ports %+v", hn.ports)
					}
					return
				}
				if e := lastEvent(t, h); e.GetState() != daemonv1.ServerState_SERVER_STATE_OFFLINE || e.GetExitReason() != daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED || h.rt.count(&h.rt.kills) == 0 {
					t.Fatalf("event %v kills %d", e, h.rt.count(&h.rt.kills))
				}
			})
		})
	}
}

// A server in a network of the operator starts through the sandbox; its ports
// are published by the sandbox, not by the server container.
// Task: TASK-0559 AC-01
func TestCustomNetworkStartOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mv := &fakeMacvlan{}
		h := modeHarness(t, customMode(), &fakeHostNet{}, mv)
		defer h.close()
		h.send(t, "create")
		h.wantStart(t, h.send(t, "start"), "done", "")
		if got, want := mv.seen(), []string{"release", "prepare games", "created 5a5a", "confirm"}; !slices.Equal(got, want) {
			t.Fatalf("calls %v, want %v", got, want)
		}
		if len(mv.ports) != 2 || mv.ports[0].HostPort != 25600 {
			t.Fatalf("ports of the sandbox %+v", mv.ports)
		}
		if l := h.lastLaunch(); l.NetworkContainer != testSandbox || l.Host != nil || l.Network || len(l.Ports) != 0 {
			t.Fatalf("launch %+v", l)
		}
		if got := h.serverRecord(t).Ports; len(got) != 2 || got[0].HostPort != 25600 {
			t.Fatalf("applied ports %+v", got)
		}
	})
}

// The networks of the operator are IPv4 only (SPEC-0017 D4), so an IPv6
// allocation is refused there. A server in the network of the host needs no
// IPv6 on the bridge for one.
// Task: TASK-0559 AC-01
func TestNetworkModesIPv6Allocation(t *testing.T) {
	for name, tc := range map[string]struct {
		network *daemonv1.ServerNetwork
		bridge6 bool
		code    string
	}{
		"host":   {hostMode(), false, ""},
		"custom": {customMode(), true, "validation_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := modeHarness(t, tc.network, &fakeHostNet{}, &fakeMacvlan{})
				defer h.close()
				h.spec.Ports = []*daemonv1.PortBinding{{HostIp: "2001:db8::9", HostPort: 25600, ContainerPort: 25565, Primary: true}}
				h.m.Close()
				h.o.Ports.BridgeIPv6 = tc.bridge6
				h.reopen(t)
				h.send(t, "create")
				h.wantStart(t, h.send(t, "start"), "done", tc.code)
			})
		})
	}
}

// In host mode the startup line and the configuration files see the address and
// the port of the primary allocation, because nothing is mapped (SPEC-0017 D3);
// in every other mode the wildcard and the container port.
// Task: TASK-0559 AC-01
func TestTemplateEndpoint(t *testing.T) {
	for name, tc := range map[string]struct {
		network *daemonv1.ServerNetwork
		want    []string
	}{
		"bridge": {nil, []string{"game", "0.0.0.0", "25565"}},
		"custom": {customMode(), []string{"game", "0.0.0.0", "25565"}},
		"host":   {hostMode(), []string{"game", "203.0.113.9", "25600"}},
	} {
		t.Run(name, func(t *testing.T) {
			spec := testSpec()
			spec.Network = tc.network
			spec.Ports = []*daemonv1.PortBinding{{HostIp: "203.0.113.9", HostPort: 25600, ContainerPort: 25565, Primary: true}}
			spec.StartupArgv = []string{"game", "{{server.ip}}", "{{server.container_port}}"}
			got, err := renderStartup(spec, "", resources.Plan{})
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("argv %q %v, want %q", got, err, tc.want)
			}
		})
	}
}

// The counters in the network of the host are those of the node with the
// traffic of all servers, so a server in host mode reports none.
// Task: TASK-0559 AC-01
func TestHostNetworkCounters(t *testing.T) {
	for name, want := range map[string]uint64{"bridge": 1000, "host": 0} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				u := newUpdateHarness(t)
				defer u.close()
				u.running(t)
				u.rt.mu.Lock()
				u.rt.process.container.HostNetwork = name == "host"
				u.rt.mu.Unlock()
				mo := u.m.NewMonitor()
				mo.Proc = fstest.MapFS{"4242/net/dev": {Data: []byte(netDevFile(1000, 2000))}}
				mo.Tick(context.Background())
				r := mo.Report(context.Background(), nil, func(context.Context) (*daemonv1.NodeResources, []*daemonv1.MigrationStatus) {
					return &daemonv1.NodeResources{}, nil
				})
				if len(r.GetServers()) != 1 || r.GetServers()[0].GetNetworkRxBytes() != want {
					t.Fatalf("resources %v", r.GetServers())
				}
			})
		})
	}
}

// SPEC-0017 D3: a server that holds a port the daemon needs is stopped with its
// own reason and stays down until a person starts it, also over a restart of
// the daemon or of the node.
// Task: TASK-0559 AC-02
func TestStopForPort(t *testing.T) {
	check := func(t *testing.T, h *harness, starts int) {
		t.Helper()
		synctest.Sleep(5 * time.Minute)
		rec := h.serverRecord(t)
		if rec.State != daemonv1.ServerState_SERVER_STATE_OFFLINE || h.rt.count(&h.rt.starts) != starts {
			t.Fatalf("state %v starts %d", rec.State, h.rt.count(&h.rt.starts))
		}
		if rec.Crash == nil || !rec.Crash.Locked || rec.Crash.Decision != activity.DecisionCrashLocked || rec.StartAfterBoot {
			t.Fatalf("not locked: %+v", rec)
		}
		events, err := h.s.Events(context.Background(), 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(events, func(e *daemonv1.ServerStateChanged) bool {
			return e.GetState() == daemonv1.ServerState_SERVER_STATE_OFFLINE && e.GetExitReason() == daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT
		}) {
			t.Fatalf("no event names the port: %v", events)
		}
	}
	setup := func(t *testing.T) *harness {
		h := modeHarness(t, hostMode(), &fakeHostNet{}, nil)
		h.spec.StopTimeoutSeconds = 600
		h.send(t, "create")
		h.send(t, "start")
		return h
	}
	t.Run("stops and locks", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := setup(t)
			defer h.close()
			if err := h.m.StopForPort(context.Background(), h.spec.GetServerId()); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			check(t, h, 1)
			pipeline, _ := h.m.Pipeline(h.spec.GetServerId())
			if lines := strings.Join(pipeline.Tail(100), "\n"); !strings.Contains(lines, "held a port that Halvo needs") {
				t.Fatalf("the console says nothing: %q", lines)
			}
			h.restartDaemon(t)
			check(t, h, 1)
			// A person starts it again.
			h.wantStart(t, h.send(t, "start"), "done", "")
		})
	})
	t.Run("a server that ignores the stop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := setup(t)
			defer h.close()
			if err := h.m.Input(context.Background(), h.spec.GetServerId(), "ignore-stop"); err != nil {
				t.Fatal(err)
			}
			if err := h.m.StopForPort(context.Background(), h.spec.GetServerId()); err != nil {
				t.Fatal(err)
			}
			synctest.Sleep(safetyStopTimeout + time.Second)
			if h.rt.count(&h.rt.kills) != 1 {
				t.Fatal("not killed after the time of a safety stop")
			}
			check(t, h, 1)
		})
	})
	t.Run("the daemon ends during the stop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := setup(t)
			defer h.close()
			if err := h.m.Input(context.Background(), h.spec.GetServerId(), "ignore-stop"); err != nil {
				t.Fatal(err)
			}
			if err := h.m.StopForPort(context.Background(), h.spec.GetServerId()); err != nil {
				t.Fatal(err)
			}
			h.m.Close()
			h.rt.exitNow(1)
			h.reopen(t)
			check(t, h, 1)
		})
	})
}

// The allocations of the node are the ports of every spec and, while a server
// is up, those it was started with; what a start refuses is left out.
// Task: TASK-0559 AC-02
func TestAllocations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := modeHarness(t, hostMode(), &fakeHostNet{}, nil)
		defer h.close()
		list := func() []string {
			t.Helper()
			got, err := Allocations(context.Background(), h.s)
			if err != nil {
				t.Fatal(err)
			}
			out := []string{}
			for _, ap := range got {
				out = append(out, ap.String())
			}
			slices.Sort(out)
			return slices.Compact(out)
		}
		h.send(t, "create")
		if got, want := list(), []string{"203.0.113.9:25600", "203.0.113.9:25601"}; !slices.Equal(got, want) {
			t.Fatalf("allocations %v, want %v", got, want)
		}
		h.send(t, "start")
		h.spec.Generation++
		h.spec.Ports = []*daemonv1.PortBinding{{HostIp: "203.0.113.9", HostPort: 25700, ContainerPort: 25565, Primary: true}}
		h.journalSpec(t)
		if got, want := list(), []string{"203.0.113.9:25600", "203.0.113.9:25601", "203.0.113.9:25700"}; !slices.Equal(got, want) {
			t.Fatalf("while it runs %v, want %v", got, want)
		}
		h.reopen(t)
		h.send(t, "stop")
		if got, want := list(), []string{"203.0.113.9:25700"}; !slices.Equal(got, want) {
			t.Fatalf("after the stop %v, want %v", got, want)
		}
	})
}
