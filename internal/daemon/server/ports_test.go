package server

import (
	"context"
	"fmt"
	"net/netip"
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
	"google.golang.org/protobuf/proto"
)

// AC-61 (D70): the shared vector and the empty set.
// AC: SPEC-0005 AC-61
func TestPortSetHashVector(t *testing.T) {
	if got := PortSetHash(nil); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatal("empty set", got)
	}
	vector := []store.Binding{
		{HostIP: "203.0.113.5", HostPort: 25566, ContainerPort: 25565, Primary: true},
		{HostIP: "2001:db8::5", HostPort: 25570, ContainerPort: 25570},
		{HostIP: "127.0.0.2", HostPort: 25571, ContainerPort: 25571},
	}
	if got := PortSetHash(vector); got != "f82245dbab4cff681ef53a46c740d0815c3565a247f516c7bd15cb962ab0e29a" {
		t.Fatal("D70 vector", got)
	}
}

type fakeNet struct{}

func (fakeNet) Require() error                             { return nil }
func (fakeNet) Gateway() (netip.Addr, error)               { return netip.MustParseAddr("10.42.0.1"), nil }
func (fakeNet) BeginStart(context.Context) (func(), error) { return func() {}, nil }

// portRuntime records the launches and reports bridge addresses.
type portRuntime struct {
	*fakeRuntime
	mu       sync.Mutex
	launches []runtime.Launch
}

func (p *portRuntime) Create(ctx context.Context, s *daemonv1.ServerSpec, l runtime.Launch) (*runtime.Container, error) {
	p.mu.Lock()
	p.launches = append(p.launches, l)
	p.mu.Unlock()
	return p.fakeRuntime.Create(ctx, s, l)
}

func (p *portRuntime) BridgeAddrs(context.Context, string) (netip.Addr, netip.Addr, error) {
	return netip.MustParseAddr("10.42.0.7"), netip.Addr{}, nil
}

func (p *portRuntime) created() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.launches)
}

type egressLog struct {
	mu      sync.Mutex
	set     map[string][2]netip.Addr
	cleared int
}

func (e *egressLog) SetEgress(id string, container, egress netip.Addr) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.set == nil {
		e.set = map[string][2]netip.Addr{}
	}
	e.set[id] = [2]netip.Addr{container, egress}
	return nil
}

func (e *egressLog) ClearEgress(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.set[id]; ok {
		e.cleared++
	}
	delete(e.set, id)
	return nil
}

type portHarness struct {
	*harness
	prt    *portRuntime
	egress *egressLog
	hosts  map[netip.Addr]bool
	own    []uint16
}

func newPortHarness(t *testing.T) *portHarness {
	t.Helper()
	h := newHarness(t, true)
	h.m.Close()
	p := &portHarness{harness: h, prt: &portRuntime{fakeRuntime: h.rt}, egress: &egressLog{}, hosts: map[netip.Addr]bool{netip.MustParseAddr("203.0.113.9"): true}}
	h.o.Runtime = p.prt
	h.o.Egg.Network = fakeNet{}
	h.o.Ports = PortOptions{BridgeIPv6: false, Egress: p.egress, OwnPorts: func() []uint16 { return p.own },
		HostHasAddress: func(a netip.Addr) (bool, error) { return a.IsUnspecified() || a.IsLoopback() || p.hosts[a], nil }}
	h.spec.Ports = []*daemonv1.PortBinding{
		{HostIp: "203.0.113.9", HostPort: 25600, ContainerPort: 25565, Primary: true},
		{HostIp: "127.0.0.2", HostPort: 25601, ContainerPort: 25601},
	}
	m, err := New(context.Background(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	h.m = m
	return p
}

var publishedBindings = []store.Binding{
	{HostIP: "203.0.113.9", HostPort: 25600, ContainerPort: 25565, Primary: true},
	{HostIP: "127.0.0.2", HostPort: 25601, ContainerPort: 25601},
}

// AC-53: the start path publishes the validated bindings, reports the exact
// applied_port_set and applied_ports, and sets and clears egress with the
// container.
// AC: SPEC-0005 AC-53
func TestStartPublishesBindings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPortHarness(t)
		defer p.close()
		p.spec.EgressIp = "203.0.113.9"
		p.send(t, "create")
		start := p.result(t, p.send(t, "start"))
		want(t, start, "done", "")
		// CreateServer and the start's recreate both carry the bindings.
		last := p.prt.launches[len(p.prt.launches)-1]
		if p.prt.created() != 2 || len(last.Ports) != 2 || last.Ports[0].HostIP != netip.MustParseAddr("203.0.113.9") {
			t.Fatal("launch ports", p.prt.launches)
		}
		set := start.Result().GetStart().GetAppliedPortSet()
		if set.GetSha256() != PortSetHash(publishedBindings) || set.GetGeneration() != p.spec.GetGeneration() {
			t.Fatal("applied_port_set", set)
		}
		hello, err := p.m.HelloSnapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		ports := hello.GetAppliedPorts()
		if len(ports) != 1 || ports[0].GetContainerId() == "" || PortSetHash(storeFromProto(ports[0].GetPorts())) != set.GetSha256() {
			t.Fatal("applied_ports", ports)
		}
		p.egress.mu.Lock()
		rule := p.egress.set[p.spec.GetServerId()]
		p.egress.mu.Unlock()
		if rule != [2]netip.Addr{netip.MustParseAddr("10.42.0.7"), netip.MustParseAddr("203.0.113.9")} {
			t.Fatal("egress rule", rule)
		}
		p.send(t, "stop")
		hello, _ = p.m.HelloSnapshot(context.Background())
		if ports = hello.GetAppliedPorts(); len(ports) != 1 || ports[0].GetContainerId() != "" || len(ports[0].GetPorts()) != 0 {
			t.Fatal("applied_ports after stop", ports)
		}
		if p.egress.cleared != 1 {
			t.Fatal("egress not cleared with the container")
		}
	})
}

// A port changes while the node works on new limits, so the panel gives the port
// the generation that the update names as its new one. The node keeps the spec of
// before the update, whether it applied the limits or not, so the start of that
// generation loads the port.
//
// Task: TASK-0719 AC-01
func TestStartAfterAnUpdateLoadsThePortOfItsGeneration(t *testing.T) {
	for _, tt := range []struct {
		what      string
		memory    uint64
		code      string
		restarted bool // the daemon, between the two
	}{
		{"limits applied", 256 << 20, "", false},
		{"limits applied, daemon restarted", 256 << 20, "", true},
		{"limits refused", 1, "validation_failed", false},
	} {
		t.Run(tt.what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPortHarness(t)
				defer p.close()
				p.send(t, "create")
				limits := proto.Clone(p.spec.GetLimits()).(*daemonv1.ServerLimits)
				limits.MemoryBytes = tt.memory
				update := updateCommand(p.spec.GetServerId(), limits, nil) // from generation 1 to 2
				p.spec.Generation = 2
				p.spec.Ports = append(p.spec.Ports, &daemonv1.PortBinding{HostIp: "127.0.0.2", HostPort: 25602, ContainerPort: 25602})
				start := command(p.spec.GetServerId(), "start")
				start.GetStartServer().Generation = 2
				for i, c := range []*daemonv1.Command{update, start} {
					if i == 1 && tt.restarted {
						p.m.Close()
						m, err := New(t.Context(), p.o)
						if err != nil {
							t.Fatal(err)
						}
						p.m = m
					}
					if _, err := p.m.Submit(t.Context(), c); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
				}
				want(t, p.result(t, update), "done", tt.code)
				want(t, p.result(t, start), "done", "")
				bindings := append(slices.Clone(publishedBindings), store.Binding{HostIP: "127.0.0.2", HostPort: 25602, ContainerPort: 25602})
				if set := p.result(t, start).Result().GetStart().GetAppliedPortSet(); set.GetSha256() != PortSetHash(bindings) || set.GetGeneration() != 2 {
					t.Errorf("the start used %v, want the ports of generation 2", set)
				}
				if last := p.prt.launches[len(p.prt.launches)-1]; len(last.Ports) != 3 {
					t.Errorf("the container publishes %v, want three ports", last.Ports)
				}
			})
		})
	}
}

func storeFromProto(b []*daemonv1.PortBinding) []store.Binding {
	var out []store.Binding
	for _, p := range b {
		out = append(out, store.Binding{HostIP: p.GetHostIp(), HostPort: p.GetHostPort(), ContainerPort: p.GetContainerPort(), Primary: p.GetPrimary()})
	}
	return out
}

// AC-53: an address not on the host fails allocation_unavailable before the
// container exists; a binding on the daemon's own port, IPv6 without bridge
// IPv6 and an egress address that is not the primary's fail
// validation_failed before any Docker call.
// AC: SPEC-0005 AC-53
func TestStartRefusesBeforeDocker(t *testing.T) {
	cases := []struct {
		name string
		edit func(p *portHarness)
		code string
	}{
		{"address not on the host", func(p *portHarness) { delete(p.hosts, netip.MustParseAddr("203.0.113.9")) }, "allocation_unavailable"},
		{"own API port", func(p *portHarness) { p.own = []uint16{25601} }, "validation_failed"},
		{"IPv6 without bridge IPv6", func(p *portHarness) {
			p.spec.Ports = append(p.spec.Ports, &daemonv1.PortBinding{HostIp: "2001:db8::9", HostPort: 25602, ContainerPort: 25602})
		}, "validation_failed"},
		{"egress not the primary", func(p *portHarness) { p.spec.EgressIp = "198.51.100.4" }, "validation_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPortHarness(t)
				defer p.close()
				tc.edit(p)
				p.spec.Generation = 2
				r := p.do(t, "start", 2)
				want(t, r, "done", tc.code)
				if p.prt.created() != 0 {
					t.Fatal("a container was created")
				}
			})
		})
	}
}

// AC-55, AC-59 (D67): a start whose node total of published bindings would
// exceed 4 000 fails node_capacity_exceeded before Docker.
// AC: SPEC-0005 AC-55
// AC: SPEC-0005 AC-59
func TestNodeBindingLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPortHarness(t)
		defer p.close()
		other := &store.Server{ID: ids.New(ids.Server), State: daemonv1.ServerState_SERVER_STATE_RUNNING, ContainerID: "other"}
		spec := testSpec()
		spec.ServerId = other.ID
		other.Spec, _ = proto.Marshal(spec)
		for i := range NodeBindingLimit - 1 {
			other.Ports = append(other.Ports, store.Binding{HostIP: "0.0.0.0", HostPort: uint32(30000 + i), ContainerPort: uint32(30000 + i)})
		}
		if err := p.s.Commit(context.Background(), other, nil, nil); err != nil {
			t.Fatal(err)
		}
		p.spec.Generation = 2
		want(t, p.do(t, "start", 2), "done", "node_capacity_exceeded")
		if p.prt.created() != 0 {
			t.Fatal("a container was created over the node limit")
		}
		// One binding fits exactly: 3 999 + 1 = 4 000.
		p.spec.Ports = p.spec.Ports[:1]
		p.spec.Generation = 3
		want(t, p.do(t, "start", 3), "done", "")
	})
}

// AC-55 (daemon part, D60): 100 servers, 4 000 bindings, 1 000 commands with
// maximal install tails and start outcomes with maximal argv: HelloRequest
// ≤ 1 MiB, the never-truncated sections complete, the truncation flags set.
// AC: SPEC-0005 AC-55
func TestHelloBudgetAtMaximum(t *testing.T) {
	db, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	var serverIDs []string
	for i := range store.ServerLimit {
		s := &store.Server{ID: ids.New(ids.Server), State: daemonv1.ServerState_SERVER_STATE_RUNNING, ContainerID: strings.Repeat(fmt.Sprint(i%10), 64)}
		spec := testSpec()
		spec.ServerId = s.ID
		s.Spec, _ = proto.Marshal(spec)
		for j := range NodeBindingLimit / store.ServerLimit {
			s.Ports = append(s.Ports, store.Binding{HostIP: "2001:db8:ffff:ffff:ffff:ffff:ffff:" + fmt.Sprintf("%04x", i), HostPort: uint32(20000 + j), ContainerPort: uint32(20000 + j)})
		}
		if err = db.Commit(ctx, s, nil, nil); err != nil {
			t.Fatal(err)
		}
		serverIDs = append(serverIDs, s.ID)
	}
	line := strings.Repeat("t", 81)
	tail := make([]string, 100)
	for i := range tail {
		tail[i] = line
	}
	outcome, _ := proto.Marshal(&daemonv1.StartOutcome{EffectiveArgv: []string{strings.Repeat("a", 16<<10-1)}})
	now := time.Now()
	var commands []*store.Command
	exit := int32(0)
	for i := range 1000 {
		c := &store.Command{ID: ids.New(ids.Command), ServerID: serverIDs[i%100], Generation: 1, ReceivedAt: now, ExecutionDeadline: now.Add(time.Hour), Phase: "done", Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, CompletedAt: now.Add(-time.Duration(1000-i) * time.Second)}
		if i%2 == 0 {
			c.Action, c.Install = "install", &store.InstallOutcome{ExitCode: &exit, LogTail: tail}
		} else {
			c.Action, c.StartOutcome = "restart", outcome
		}
		commands = append(commands, c)
	}
	if err = db.Commit(ctx, nil, commands, nil); err != nil {
		t.Fatal(err)
	}
	m := &Manager{options: Options{Store: db}}
	r, err := m.HelloSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The HelloExtra sections at their bounds.
	for _, id := range serverIDs {
		r.AppliedResources = append(r.AppliedResources, &daemonv1.AppliedResources{ServerId: id, ContainerId: strings.Repeat("c", 64), Cpuset: make([]uint32, 64)})
		r.Migrations = append(r.Migrations, &daemonv1.MigrationStatus{ServerId: id, ErrorCode: "storage_migration_timeout"})
	}
	r.System = &daemonv1.SystemInfo{Os: "linux", ApiPort: 8443, BridgeIpv6: true}
	BoundHello(r)
	if size := proto.Size(r); size > HelloMaxBytes {
		t.Fatalf("HelloRequest is %d bytes", size)
	}
	bindings := 0
	for _, sp := range r.GetAppliedPorts() {
		bindings += len(sp.GetPorts())
	}
	if len(r.GetAppliedPorts()) != 100 || bindings != NodeBindingLimit || len(r.GetServers()) != 100 || len(r.GetAppliedResources()) != 100 || len(r.GetMigrations()) != 100 {
		t.Fatal("a never-truncated section was cut", len(r.GetAppliedPorts()), bindings, len(r.GetServers()))
	}
	never := proto.Size(&daemonv1.HelloRequest{Servers: r.GetServers(), AppliedResources: r.GetAppliedResources(), Migrations: r.GetMigrations(), AppliedPorts: r.GetAppliedPorts()})
	if never > 512<<10 {
		t.Fatalf("never-truncated sections are %d bytes", never)
	}
	if !r.GetTruncation().GetCommandEntries() || !r.GetTruncation().GetStartOutcomeArgv() {
		t.Fatal("truncation flags", r.GetTruncation())
	}
	tails, argv := 0, 0
	for _, st := range r.GetCommands() {
		for _, l := range st.GetResult().GetInstall().GetLogTail() {
			tails += len(l)
		}
		argv += startBytes(st)
	}
	if tails > HelloTailBytes || argv > 64<<10 {
		t.Fatal("section budgets", tails, argv)
	}
}
