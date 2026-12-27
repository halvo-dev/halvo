package servers_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// holdsWorld is a node with a server S on A (primary) and B, a second
// server T without allocations and the node's auto range on A's and B's
// ports only.
type holdsWorld struct {
	*aw
	s, other, a, b string
}

func newHoldsWorld(tt *testing.T) *holdsWorld {
	tt.Helper()
	w := newAW(tt, nil)
	w.mustAllocs("10.0.0.1", "25565-25566")
	h := &holdsWorld{aw: w, a: w.alloc("10.0.0.1", 25565), b: w.alloc("10.0.0.1", 25566)}
	h.s = w.mustCreateWith(explicit(h.a, h.b), nil)
	owner, _ := w.user("t-owner")
	h.other = w.mustCreateWith(nil, map[string]any{"owner_id": owner.ID})
	w.resyncSeq()
	return h
}

// assignB tries to give B to T through the admin build.
func (h *holdsWorld) assignB() paneltest.Response {
	return h.build(h.other, map[string]any{"add_ids": []string{h.b}, "primary_id": h.b})
}

func (h *holdsWorld) removeB() {
	h.t.Helper()
	wantStatus(h.t, "remove B", h.build(h.s, map[string]any{"remove_ids": []string{h.b}}), http.StatusOK, "")
}

func ports(serverID, container string, bs ...*daemonv1.PortBinding) *daemonv1.ServerPorts {
	return &daemonv1.ServerPorts{ServerId: serverID, ContainerId: container, Ports: bs}
}

// AC-43 (D59, D66): a start that fetched its spec and paused before the
// container create; B is removed; a Hello shows no container for S and the
// start as open: B stays releasing, T cannot get it, a wildcard of its port
// conflicts; only the start's terminal result releases it.
// AC: SPEC-0005 AC-43
func TestHoldPausedStartBeforeCreate(t *testing.T) {
	t.Parallel()
	h := newHoldsWorld(t)
	cmd := h.start(h.s)
	h.wantHold("pending A", h.a, h.s, "pending")
	h.wantHold("pending B", h.b, h.s, "pending")
	_ = h.spec(h.s) // the daemon fetched its spec
	h.accept(cmd)
	h.removeB()
	h.wantHold("releasing B", h.b, h.s, "releasing")
	h.helloPorts([]*daemonv1.ServerPorts{ports(h.s, "")}, cmd)
	h.wantHold("Hello without container, start open", h.b, h.s, "releasing")
	h.wantHold("A still pending", h.a, h.s, "pending")
	wantStatus(t, "assign B to T", h.assignB(), http.StatusConflict, "allocation_in_use")
	wantStatus(t, "auto onto B", h.createWith(auto("10.0.0.1", 25566, 25566, false, 1), nil), http.StatusConflict, "auto_allocation_unavailable")
	wantStatus(t, "wildcard of B's port", h.nodeAllocs("0.0.0.0", "25566"), http.StatusConflict, "allocation_conflict")
	wantStatus(t, "delete B", h.p.Do(paneltest.Request{Method: http.MethodDelete, Cookie: h.admin,
		Path: "/api/application/nodes/" + h.d.NodeID + "/allocations/" + h.b}), http.StatusConflict, "allocation_in_use")
	// The terminal (failed) result releases its holds.
	h.mustProcess(paneltest.Result(cmd, "runtime_failed"))
	h.wantHold("B after failure", h.b, "", "")
	h.wantHold("A after failure", h.a, "", "")
	wantStatus(t, "assign B to T now", h.assignB(), http.StatusOK, "")
}

// AC-43: a start paused before its result; B removed; the result is lost:
// B stays unavailable until a Hello shows no binding for the start's
// (now terminal) command.
// AC: SPEC-0005 AC-43
func TestHoldLostStartResult(t *testing.T) {
	t.Parallel()
	h := newHoldsWorld(t)
	cmd := h.start(h.s)
	h.accept(cmd)
	h.removeB()
	wantStatus(t, "assign while pending", h.assignB(), http.StatusConflict, "allocation_in_use")
	// The command is reported finished in a Hello without port data (the
	// result itself was lost): conservative, nothing released.
	h.mustHello(func(r *daemonv1.HelloRequest) {
		res := paneltest.ResultMsg(cmd, "")
		r.Commands = []*daemonv1.CommandStatus{{CommandId: cmd, Result: res}}
		r.AppliedPorts = []*daemonv1.ServerPorts{ports(h.s, "c1", binding("10.0.0.1", 25565), binding("10.0.0.1", 25566))}
	})
	h.wantHold("A bound", h.a, h.s, "running")
	h.wantHold("B still bound", h.b, h.s, "releasing")
	wantStatus(t, "assign while bound", h.assignB(), http.StatusConflict, "allocation_in_use")
	// The lost stop: no offline event, the next Hello shows no container.
	h.helloPorts([]*daemonv1.ServerPorts{ports(h.s, "")})
	h.wantHold("A after Hello", h.a, "", "")
	h.wantHold("B after Hello", h.b, "", "")
	wantStatus(t, "assign after Hello", h.assignB(), http.StatusOK, "")
}

// AC-43 (D60): a matching result makes the holds running; a removal keeps
// the allocation held; the offline event frees it; a hash mismatch keeps
// the holds as they are until the next Hello.
// AC: SPEC-0005 AC-43
func TestHoldRunningAndOffline(t *testing.T) {
	t.Parallel()
	h := newHoldsWorld(t)
	gen, hash := h.specHash(h.s)
	cmd := h.start(h.s)
	h.accept(cmd)
	h.mustProcess(h.startResult(cmd, h.s, gen, hash, "c1"))
	h.wantHold("A running", h.a, h.s, "running")
	h.wantHold("B running", h.b, h.s, "running")
	if got := h.hold(h.b); str(got.Container) != "c1" {
		t.Fatalf("container %s", str(got.Container))
	}
	var list struct {
		Data []serverAllocs `json:"data"`
	}
	h.client(h.admin, http.MethodGet, h.s, "", nil).JSON(t, &list)
	if len(list.Data) != 2 || !list.Data[0].Running {
		t.Fatalf("running flag: %+v", list.Data)
	}
	h.removeB()
	h.wantHold("B removed while running", h.b, h.s, "releasing")
	if h.hold(h.b).Server != nil {
		t.Fatal("B still desired")
	}
	wantStatus(t, "assign while running", h.assignB(), http.StatusConflict, "allocation_in_use")
	h.offline(h.s)
	h.wantHold("A after offline", h.a, "", "")
	h.wantHold("B after offline", h.b, "", "")
	wantStatus(t, "assign after offline", h.assignB(), http.StatusOK, "")

	// Hash mismatch: kept pending (conservative), the Hello settles it.
	gen, _ = h.specHash(h.s)
	cmd = h.start(h.s)
	h.accept(cmd)
	h.mustProcess(h.startResult(cmd, h.s, gen, strings.Repeat("0", 64), "c2"))
	h.wantHold("A after mismatch", h.a, h.s, "pending")
	h.helloPorts([]*daemonv1.ServerPorts{ports(h.s, "c2", binding("10.0.0.1", 25565))})
	h.wantHold("A after Hello", h.a, h.s, "running")
	// A generation mismatch is a mismatch too.
	h.offline(h.s)
	gen, hash = h.specHash(h.s)
	cmd = h.start(h.s)
	h.accept(cmd)
	h.mustProcess(h.startResult(cmd, h.s, gen+1, hash, "c3"))
	h.wantHold("A after generation mismatch", h.a, h.s, "pending")
}

// AC-43 (D59): a late success of an old start after the server was started
// again with another container is ignored and logged.
// AC: SPEC-0005 AC-43
func TestHoldStaleResultIgnored(t *testing.T) {
	t.Parallel()
	h := newHoldsWorld(t)
	gen, hash := h.specHash(h.s)
	old := h.start(h.s)
	h.accept(old)
	// The old start is lost (sweep after its deadline).
	h.p.Clock.Advance(3 * time.Minute)
	if err := h.p.App.Servers.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, code := h.p.Command(old); st != "failed" || str(code) != "command_lost" {
		t.Fatalf("old start: %s %s", st, str(code))
	}
	// D44, D66: a local command_lost proves nothing; A stays held by the
	// old start until a Hello shows no binding and the command finished.
	h.wantHold("A after lost", h.a, h.s, "pending")
	h.mustHello(nil) // the node is online again: no binding, the command is not open
	h.resyncSeq()
	h.wantHold("A after the Hello", h.a, "", "")
	cur := h.start(h.s)
	h.accept(cur)
	h.mustProcess(h.startResult(cur, h.s, gen, hash, "c-new"))
	h.wantHold("A running new", h.a, h.s, "running")
	// The late success of the old start.
	h.mustProcess(h.startResult(old, h.s, gen, hash, "c-old"))
	if got := h.hold(h.a); str(got.Container) != "c-new" || str(got.Command) != cur {
		t.Fatalf("stale result changed the hold: %s %s", str(got.Container), str(got.Command))
	}
	if !strings.Contains(h.p.Logs.String(), "stale start result ignored") {
		t.Fatalf("stale result not logged:\n%s", h.p.Logs.String())
	}
}

// AC-43 (D44, D60): after a daemon restart the Hello replaces the holds:
// the new container's bindings are running, a hold of a terminal command
// without a binding is released; a start expired before acceptance frees
// its pending holds.
// AC: SPEC-0005 AC-43
func TestHoldDaemonRestart(t *testing.T) {
	t.Parallel()
	h := newHoldsWorld(t)
	gen, hash := h.specHash(h.s)
	cmd := h.start(h.s)
	h.accept(cmd)
	h.mustProcess(h.startResult(cmd, h.s, gen, hash, "c1"))
	h.helloPorts([]*daemonv1.ServerPorts{ports(h.s, "c9", binding("10.0.0.1", 25565))})
	if got := h.hold(h.a); str(got.State) != "running" || str(got.Container) != "c9" {
		t.Fatalf("A: %s %s", str(got.State), str(got.Container))
	}
	h.wantHold("B released", h.b, "", "")
	// A server with no entry has no container.
	h.helloPorts(nil)
	h.wantHold("A without entry", h.a, "", "")

	// command_expired before acceptance is terminal.
	cmd = h.start(h.s)
	h.p.Clock.Advance(2 * time.Minute)
	if err := h.p.App.Servers.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, code := h.p.Command(cmd); st != "expired" || str(code) != "command_expired" {
		t.Fatalf("start: %s %s", st, str(code))
	}
	h.wantHold("A after expiry", h.a, "", "")
}

// AC-43 (S-04): applied_ports and StartOutcome.applied_port_set for another
// node's server change nothing.
// AC: SPEC-0005 AC-43
func TestHoldForeignNode(t *testing.T) {
	t.Parallel()
	h := newHoldsWorld(t)
	gen, hash := h.specHash(h.s)
	cmd := h.start(h.s)
	h.accept(cmd)
	other := h.p.EnrollNode("foreign")
	other.MustHello(t)
	// A Hello of the other node naming S's allocations and container.
	if _, err := other.Client().Hello(context.Background(), &daemonv1.HelloRequest{Version: "t", ContractVersion: paneltest.ContractVersion,
		EnrollmentEpoch: other.Epoch, System: paneltest.System(),
		AppliedPorts: []*daemonv1.ServerPorts{ports(h.s, "evil", binding("10.0.0.1", 25565), binding("10.0.0.1", 25566))}}); err != nil {
		t.Fatal(err)
	}
	h.wantHold("A after foreign Hello", h.a, h.s, "pending")
	if got := h.hold(h.a); got.Container != nil {
		t.Fatalf("foreign container stored: %s", str(got.Container))
	}
	// A start result of S's command through the other node's stream.
	if _, err := h.p.App.NodeLink.Process(context.Background(), other.NodeID, int64(other.Epoch), h.startResult(cmd, h.s, gen, hash, "evil")); err != nil { //nolint:gosec // epoch ≥ 1
		t.Fatal(err)
	}
	h.wantHold("A after foreign result", h.a, h.s, "pending")
	if !strings.Contains(h.p.Logs.String(), "applied_ports for a server of another node dropped") {
		t.Fatal("foreign applied_ports not logged")
	}
	// Malformed applied_ports are refused (S-07).
	for name, p := range map[string]*daemonv1.ServerPorts{
		"name":          ports(h.s, "c", binding("play.example", 25565)),
		"not canonical": ports(h.s, "c", binding("10.0.0.01", 25565)),
		"low port":      ports(h.s, "c", binding("10.0.0.1", 80)),
		"no container":  ports(h.s, "", binding("10.0.0.1", 25565)),
	} {
		_, err := h.hello(func(r *daemonv1.HelloRequest) { r.AppliedPorts = []*daemonv1.ServerPorts{p} })
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// A malformed container ID in a Hello says nothing about the containers of its
// server: the ports stay held, and the entries around it count. Without an entry
// the server would have no container, and another server could get a port that is
// still bound.
// Task: TASK-0661 AC-01
func TestHoldMalformedContainer(t *testing.T) {
	t.Parallel()
	h := newHoldsWorld(t)
	h.mustAllocs("10.0.0.1", "25600-25601")
	c, d := h.alloc("10.0.0.1", 25600), h.alloc("10.0.0.1", 25601)
	third := h.mustCreateWith(explicit(d), nil)
	h.resyncSeq()
	wantStatus(t, "C for T", h.build(h.other, map[string]any{"add_ids": []string{c}, "primary_id": c}), http.StatusOK, "")
	container := func(what, id, server, want string) {
		t.Helper()
		h.wantHold(what, id, server, "running")
		if got := h.hold(id); str(got.Container) != want {
			t.Errorf("%s: container %s, want %s", what, str(got.Container), want)
		}
	}
	all := func(s, others string) []*daemonv1.ServerPorts {
		return []*daemonv1.ServerPorts{ports(h.other, others, binding("10.0.0.1", 25600)),
			ports(h.s, s, binding("10.0.0.1", 25565), binding("10.0.0.1", 25566)), ports(third, others, binding("10.0.0.1", 25601))}
	}
	h.helloPorts(all("c1", "c1"))
	h.removeB()
	h.helloPorts(all("raw-value\x00", "c2"))
	container("T", c, h.other, "c2")
	container("third", d, third, "c2")
	container("A", h.a, h.s, "c1")
	h.wantHold("B", h.b, h.s, "releasing")
	wantStatus(t, "assign B to T", h.assignB(), http.StatusConflict, "allocation_in_use")
	if logs := h.p.Logs.String(); strings.Contains(logs, "raw-value") || strings.Count(logs, `"applied_ports.container_id"`) != 1 {
		t.Errorf("want one summary without the value:\n%s", logs)
	}
	// The next good Hello decides.
	h.helloPorts(all("", "c2")[:1])
	h.wantHold("A without a container", h.a, "", "")
	h.wantHold("B without a container", h.b, "", "")
}

// A start result with a malformed container ID settles the command; its holds
// wait for the Hello, as after any result that does not match them.
// Task: TASK-0661 AC-01
func TestHoldMalformedContainerOfAStartResult(t *testing.T) {
	t.Parallel()
	h := newHoldsWorld(t)
	gen, hash := h.specHash(h.s)
	cmd := h.start(h.s)
	h.accept(cmd)
	h.mustProcess(h.startResult(cmd, h.s, gen, hash, "raw-value\x00"))
	if st, _ := h.p.Command(cmd); st != "succeeded" {
		t.Fatalf("start is %s, want succeeded", st)
	}
	h.wantHold("A", h.a, h.s, "pending")
	h.helloPorts([]*daemonv1.ServerPorts{ports(h.s, "c1", binding("10.0.0.1", 25565), binding("10.0.0.1", 25566))})
	h.wantHold("A after the Hello", h.a, h.s, "running")
}

func (h *holdsWorld) budgetHello(cmd string) *daemonv1.HelloRequest {
	req := &daemonv1.HelloRequest{Version: "t", ContractVersion: paneltest.ContractVersion, EnrollmentEpoch: h.d.Epoch, System: paneltest.System(),
		Truncation: &daemonv1.HelloTruncation{CommandEntries: true, StartOutcomeArgv: true}}
	// S binds A in its container; the other 99 entries are unknown
	// servers (dropped), together 4 000 bindings.
	req.AppliedPorts = append(req.AppliedPorts, ports(h.s, "c1", binding("10.0.0.1", 25565)))
	for i := range 99 {
		e := ports(ids.New(ids.Server), "c")
		n := 40
		if i < 39 {
			n = 41 // 39 × 41 + 60 × 40 + S's 1 = 4 000
		}
		for j := range n {
			e.Ports = append(e.Ports, binding("10.200.0.1", uint32(30000+i*50+j)))
		}
		req.AppliedPorts = append(req.AppliedPorts, e)
	}
	// The finished start of S with an argv the flag says was cut.
	r := paneltest.ResultMsg(cmd, "")
	r.Start = &daemonv1.StartOutcome{EffectiveArgv: []string{}, ArgvTruncated: true}
	req.Commands = []*daemonv1.CommandStatus{{CommandId: cmd, Result: r}}
	return req
}

// Task: TASK-0351 AC-04
// Near-1-MiB HTTP/2 success case.
func TestHelloLargePayload(t *testing.T) {
	t.Parallel()
	h := newHoldsWorld(t)
	gen, hash := h.specHash(h.s)
	cmd := h.start(h.s)
	h.accept(cmd)
	h.mustProcess(h.startResult(cmd, h.s, gen, hash, "c1"))
	req := h.budgetHello(cmd)
	// An unknown protobuf field fills the HTTP/2 body without adding command
	// rows to reconcile under the unary request deadline.
	padding := protowire.AppendTag(nil, 1000, protowire.BytesType)
	req.ProtoReflect().SetUnknown(protowire.AppendBytes(padding, make([]byte, 920<<10)))
	size := proto.Size(req)
	if size < 900<<10 || size > 1<<20-4<<10 {
		t.Fatalf("Hello size %d, want just below 1 MiB", size)
	}
	started := time.Now()
	resp, err := h.d.Client().Hello(t.Context(), req)
	// This transport case should never add command lookups just to fill the wire payload.
	const droppedCommands = "invalid Hello command entry discarded (summary)"
	dropped := strings.Contains(h.p.Logs.String(), droppedCommands)
	if err != nil {
		t.Fatalf("Hello of %d bytes after %s (unknown command warning: %t): %v", size, time.Since(started), dropped, err)
	}
	if dropped {
		t.Fatalf("Hello of %d bytes reconciled unknown commands in %s", size, time.Since(started))
	}
	if got := resp.GetEnrollmentEpoch(); got != h.d.Epoch {
		t.Fatalf("Hello enrollment epoch = %d, want %d", got, h.d.Epoch)
	}
}

// AC: SPEC-0005 AC-55
// Task: TASK-0351 AC-04
// Security: S-07 budget rejection and truncated-Hello state preservation.
func TestHelloBudgetSecurity(t *testing.T) {
	t.Parallel()
	h := newHoldsWorld(t)
	gen, hash := h.specHash(h.s)
	cmd := h.start(h.s)
	h.accept(cmd)
	h.mustProcess(h.startResult(cmd, h.s, gen, hash, "c1"))
	before := h.server(h.s)["effective_startup"]
	req := h.budgetHello(cmd)
	// State preservation needs one truncated command and the real server's
	// port set; the transport's large-message behavior is tested separately.
	req.AppliedPorts = req.AppliedPorts[:1]
	if _, err := h.d.Client().Hello(context.Background(), req); err != nil {
		t.Fatalf("truncated Hello: %v", err)
	}
	h.wantHold("A after truncated Hello", h.a, h.s, "running")
	h.wantHold("B after truncated Hello", h.b, "", "")
	if after := h.server(h.s)["effective_startup"]; after == nil && before != nil {
		t.Fatal("a truncated start-outcome section cleared the effective startup")
	}
	// Exactly 4 000 compact, valid bindings are accepted; one more is refused.
	req = h.budgetHello(cmd)
	req.Commands = nil
	// Compact but valid bindings keep this policy rejection below 64 KiB,
	// independently of the multi-frame HTTP/2 success case.
	for _, entry := range req.AppliedPorts {
		for _, port := range entry.Ports {
			port.HostIp, port.HostPort, port.ContainerPort = "::", 1024, 1
		}
	}
	if size := proto.Size(req); size > 60<<10 {
		t.Fatalf("compact budget request is %d bytes", size)
	}
	if _, err := h.d.Client().Hello(context.Background(), req); err != nil {
		t.Fatalf("4 000 bindings: %v", err)
	}
	req.AppliedPorts[98].Ports = append(req.AppliedPorts[98].Ports, binding("::", 1024))
	if size := proto.Size(req); size >= 64<<10 {
		t.Fatalf("over-budget request is %d bytes", size)
	}
	if _, err := h.d.Client().Hello(context.Background(), req); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("4 001 bindings: %v", err)
	}
}

// AC-55: a start-outcome section flagged as truncated never replaces the
// stored effective startup.
// AC: SPEC-0005 AC-55
func TestHelloTruncatedArgvKeepsStartup(t *testing.T) {
	t.Parallel()
	h := newHoldsWorld(t)
	cmd := h.start(h.s)
	h.accept(cmd)
	r := paneltest.ResultMsg(cmd, "")
	r.Start = &daemonv1.StartOutcome{EffectiveArgv: []string{"java", "-jar", "server.jar"}}
	h.mustProcess(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: r}})
	es, _ := h.server(h.s)["effective_startup"].(map[string]any)
	if es == nil {
		t.Fatal("no effective startup")
	}
	cmd = h.start(h.s)
	r = paneltest.ResultMsg(cmd, "")
	r.Start = &daemonv1.StartOutcome{EffectiveArgv: []string{}, ArgvTruncated: true}
	h.mustHello(func(req *daemonv1.HelloRequest) {
		req.Truncation = &daemonv1.HelloTruncation{StartOutcomeArgv: true}
		req.Commands = []*daemonv1.CommandStatus{{CommandId: cmd, Result: r}}
	})
	got, _ := h.server(h.s)["effective_startup"].(map[string]any)
	if got == nil || len(got["argv"].([]any)) != 3 {
		t.Fatalf("effective startup after a truncated Hello: %v", got)
	}
	if st, _ := h.p.Command(cmd); st != "succeeded" {
		t.Fatalf("the command itself is applied: %s", st)
	}
}

// AC-61 (D70): the PortSetRef encoding vector and the empty set.
// AC: SPEC-0005 AC-61
func TestPortSetHashVector(t *testing.T) {
	t.Parallel()
	empty := servers.PortSetHash(nil)
	if empty != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("empty: %s", empty)
	}
	v := servers.PortSetHash([]*daemonv1.PortBinding{
		{HostIp: "203.0.113.5", HostPort: 25566, ContainerPort: 25565, Primary: true},
		{HostIp: "2001:db8::5", HostPort: 25570, ContainerPort: 25570},
		{HostIp: "127.0.0.2", HostPort: 25571, ContainerPort: 25571},
	})
	if v != "f82245dbab4cff681ef53a46c740d0815c3565a247f516c7bd15cb962ab0e29a" {
		t.Fatalf("vector: %s", v)
	}
}
