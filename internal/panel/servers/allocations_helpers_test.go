package servers_test

import (
	"context"
	"net/http"
	"net/netip"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// aw is the SPEC-0005 allocation test world (TASK-0043): a resource world
// (rw) with a fake hostname resolver and helpers for allocations, holds
// and start results.
type aw struct {
	*rw
	res *fakeResolver
	seq uint64
}

// fakeResolver answers LookupNetIP from a fixed table (no DNS in tests).
type fakeResolver struct {
	mu    sync.Mutex
	hosts map[string][]netip.Addr
	calls int
}

func (f *fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if a, ok := f.hosts[host]; ok {
		return a, nil
	}
	return nil, &netError{}
}

type netError struct{}

func (*netError) Error() string { return "no such host" }

func newAW(t *testing.T, mut func(s *daemonv1.SystemInfo)) *aw {
	t.Helper()
	res := &fakeResolver{hosts: map[string][]netip.Addr{}}
	sys := paneltest.System()
	if mut != nil {
		mut(sys)
	}
	w := &aw{rw: newRW(t, sys, paneltest.Options{Resolver: res}), res: res}
	// These allocation rule tests define their own pools. First-Hello
	// defaults are covered separately by TestFirstNodeServerGetsDefaultGamePort.
	w.exec("DELETE FROM infra.allocations WHERE node_id = $1", w.d.NodeID)
	return w
}

// nodeAllocs posts an AllocationCreateRequest.
func (w *aw) nodeAllocs(ip string, ports ...string) paneltest.Response {
	w.t.Helper()
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + w.d.NodeID + "/allocations", Cookie: w.admin,
		Body: map[string]any{"ip": ip, "ports": ports, "alias": nil}})
}

func (w *aw) mustAllocs(ip string, ports ...string) {
	w.t.Helper()
	if res := w.nodeAllocs(ip, ports...); res.Status != http.StatusCreated {
		w.t.Fatalf("create allocations %s %v: %d %s", ip, ports, res.Status, res.Body)
	}
}

// alloc returns the ID of the allocation (ip, port) of the node.
func (w *aw) alloc(ip string, port int) string {
	w.t.Helper()
	var id string
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT id FROM infra.allocations WHERE node_id = $1 AND ip = $2 AND port = $3",
		w.d.NodeID, ip, port).Scan(&id); err != nil {
		w.t.Fatalf("allocation %s:%d: %v", ip, port, err)
	}
	return id
}

// hold is the stored desired holder and hold of an allocation.
type hold struct {
	Server, HoldServer, State, Command, Container *string
	Notes                                         *string
}

func (w *aw) hold(id string) hold {
	w.t.Helper()
	var h hold
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT server_id, hold_server_id, hold_state, hold_command_id, hold_container_id, notes
		FROM infra.allocations WHERE id = $1`, id).Scan(&h.Server, &h.HoldServer, &h.State, &h.Command, &h.Container, &h.Notes); err != nil {
		w.t.Fatal(err)
	}
	return h
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// wantHold asserts the hold of an allocation ("" state = none).
func (w *aw) wantHold(what, id, server, state string) {
	w.t.Helper()
	h := w.hold(id)
	if state == "" {
		if h.State != nil || h.HoldServer != nil {
			w.t.Fatalf("%s: hold %s/%s, want none", what, str(h.HoldServer), str(h.State))
		}
		return
	}
	if str(h.State) != state || str(h.HoldServer) != server {
		w.t.Fatalf("%s: hold %s/%s, want %s/%s", what, str(h.HoldServer), str(h.State), server, state)
	}
}

// createWith creates a ready server with the given allocations member.
func (w *aw) createWith(allocs map[string]any, extra map[string]any) paneltest.Response {
	w.t.Helper()
	body := map[string]any{"limits": limits(512, 50, 1024)}
	if allocs != nil {
		body["allocations"] = allocs
	}
	for k, v := range extra {
		body[k] = v
	}
	return w.create(body)
}

func (w *aw) mustCreateWith(allocs map[string]any, extra map[string]any) string {
	w.t.Helper()
	res := w.createWith(allocs, extra)
	if res.Status != http.StatusCreated {
		w.t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	id := serverID(w.t, res)
	w.exec("UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline', install_state = 'succeeded' WHERE id = $1", id)
	return id
}

func explicit(primary string, additional ...string) map[string]any {
	if additional == nil {
		additional = []string{}
	}
	return map[string]any{"primary_id": primary, "additional_ids": additional}
}

func auto(ip any, lo, hi any, dedicated bool, count int) map[string]any {
	return map[string]any{"auto": map[string]any{"ip": ip, "port_start": lo, "port_end": hi, "dedicated_ip": dedicated, "count": count}}
}

// build sends an admin build with the server's current generation.
func (w *aw) build(serverID string, body map[string]any) paneltest.Response {
	w.t.Helper()
	full := map[string]any{"expected_generation": w.config(serverID), "add_ids": []string{}, "remove_ids": []string{}}
	for k, v := range body {
		full[k] = v
	}
	return w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + serverID + "/allocations", Cookie: w.admin, Body: full})
}

// client sends a client allocation request as cookie.
func (w *aw) client(cookie, method, serverID, suffix string, body any) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: method, Path: "/api/client/servers/" + serverID + "/allocations" + suffix, Cookie: cookie, Body: body})
}

// start queues a start as the admin and returns its command ID.
func (w *aw) start(serverID string) string {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + serverID + "/power", Cookie: w.admin,
		Body: map[string]string{"action": "start"}})
	if res.Status != http.StatusAccepted {
		w.t.Fatalf("start: %d %s", res.Status, res.Body)
	}
	return commandID(w.t, res)
}

// spec reads the server's spec through GetServer as the node.
func (w *aw) spec(serverID string) *daemonv1.ServerSpec {
	w.t.Helper()
	res, err := w.d.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: serverID})
	if err != nil {
		w.t.Fatalf("GetServer: %v", err)
	}
	return res.GetServer()
}

// startResult is a successful start result with a port-set reference and
// container ID ("" ref hash: none).
func (w *aw) startResult(cmdID, serverID string, gen uint64, hash, container string) *daemonv1.ConnectRequest {
	r := paneltest.ResultMsg(cmdID, "")
	r.Start = &daemonv1.StartOutcome{Applied: running(serverID, 512, 50, daemonv1.CpuMode_CPU_MODE_SHARED)}
	r.Start.Applied.ContainerId = container
	if hash != "" {
		r.Start.AppliedPortSet = &daemonv1.PortSetRef{Generation: gen, Sha256: hash}
	}
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: r}}
}

// accept marks a command accepted.
func (w *aw) accept(cmdID string) {
	w.t.Helper()
	if err := w.process(paneltest.Accepted(cmdID, w.p.Clock.Now().Add(time.Minute))); err != nil {
		w.t.Fatal(err)
	}
}

func (w *aw) mustProcess(msg *daemonv1.ConnectRequest) {
	w.t.Helper()
	if err := w.process(msg); err != nil {
		w.t.Fatal(err)
	}
}

// offline sends the server's offline event (the next event seq).
func (w *aw) offline(serverID string) {
	w.t.Helper()
	w.seq++
	w.mustProcess(paneltest.Event(w.d.Epoch, w.seq, serverID, daemonv1.ServerState_SERVER_STATE_OFFLINE))
}

// helloPorts sends a Hello with applied_ports (and open commands).
func (w *aw) helloPorts(ports []*daemonv1.ServerPorts, open ...string) {
	w.t.Helper()
	w.mustHello(func(r *daemonv1.HelloRequest) {
		r.AppliedPorts = ports
		for _, id := range open {
			r.Commands = append(r.Commands, &daemonv1.CommandStatus{CommandId: id, Open: true,
				ExecutionDeadline: timestamppb.New(w.p.Clock.Now().Add(time.Minute))})
		}
	})
	w.resyncSeq()
}

// resyncSeq continues the event seq at the node's acked cursor.
func (w *aw) resyncSeq() {
	_, seq := w.p.Cursor(w.d.NodeID)
	w.seq = uint64(seq) //nolint:gosec // seq ≥ 0
}

func binding(ip string, port uint32) *daemonv1.PortBinding {
	return &daemonv1.PortBinding{HostIp: ip, HostPort: port, ContainerPort: port}
}

// specHash is the PortSetRef hash of the server's current spec.
func (w *aw) specHash(serverID string) (uint64, string) {
	w.t.Helper()
	s := w.spec(serverID)
	return s.GetGeneration(), servers.PortSetHash(s.GetPorts())
}

// user creates a non-root user (an owner) and returns its session.
func (w *aw) user(name string) (paneltest.User, string) {
	u := w.p.CreateUser(name, false)
	return u, w.p.Login(u)
}
