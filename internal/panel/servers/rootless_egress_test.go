package servers_test

import (
	"net/http"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

const (
	noDockerMode = daemonv1.DockerMode_DOCKER_MODE_UNSPECIFIED
	rootDocker   = daemonv1.DockerMode_DOCKER_MODE_ROOT
	rootless     = daemonv1.DockerMode_DOCKER_MODE_ROOTLESS
)

// reportDocker lets d say how its Docker runs, as a node with NodeLink v1.13.
func reportDocker(t *testing.T, d *paneltest.Daemon, mode daemonv1.DockerMode) {
	t.Helper()
	info := d.SystemInfo
	if info == nil {
		info = paneltest.System()
	}
	d.Contract, d.SystemInfo = "v1.13", proto.CloneOf(info)
	d.SystemInfo.DockerMode = mode
	d.MustHello(t)
}

// A rootless Docker has no outgoing address per server, so the panel refuses
// what the node would refuse at the start. A server that has it already, from
// the time before, stays editable, and it can be switched off. A node that has
// not reported its mode is one whose Docker runs as root.
//
// Task: TASK-0731 AC-02
func TestForcedEgressOnARootlessNode(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.mustAllocs("203.0.113.5", "30000-30009")
	force := func(on bool) map[string]any { return map[string]any{"force_outgoing_ip": on} }
	port := func(n int) map[string]any { return explicit(w.alloc("203.0.113.5", n)) }
	forced := func(srv string) bool { return w.adminServer(srv)["force_outgoing_ip"] == true }

	before := w.mustCreateWith(port(30000), force(true)) // the node has not reported it
	reportDocker(t, w.d, noDockerMode)
	w.mustCreateWith(port(30001), force(true))
	reportDocker(t, w.d, rootDocker)
	w.mustCreateWith(port(30002), force(true))

	reportDocker(t, w.d, rootless)
	stored := w.count(`SELECT count(*) FROM servers.servers`)
	wantField(t, "a new server", w.createWith(port(30003), force(true)), "/force_outgoing_ip")
	if n := w.count(`SELECT count(*) FROM servers.servers`); n != stored {
		t.Error("a refused create stored a server")
	}
	plain := w.mustCreateWith(port(30003), nil)
	generation := w.config(plain)
	wantField(t, "a change", w.build(plain, map[string]any{"force_outgoing_ip": true, "allocation_limit": 3}), "/force_outgoing_ip")
	if forced(plain) || w.config(plain) != generation {
		t.Error("a refused change changed the server")
	}
	okStatus(t, "another change", w.build(plain, map[string]any{"force_outgoing_ip": false, "allocation_limit": 3}), http.StatusOK)

	// The form sends the whole state, also what stays as it is.
	next := w.alloc("203.0.113.5", 30004)
	okStatus(t, "a server that has it", w.build(before, map[string]any{"force_outgoing_ip": true, "add_ids": []string{next}, "primary_id": next, "allocation_limit": 4}), http.StatusOK)
	if !forced(before) {
		t.Error("an unchanged setting is lost")
	}
	okStatus(t, "switching it off", w.build(before, force(false)), http.StatusOK)
	wantField(t, "switching it on again", w.build(before, force(true)), "/force_outgoing_ip")
	reportDocker(t, w.d, rootDocker)
	okStatus(t, "after the change to a Docker with root", w.build(before, force(true)), http.StatusOK)
}

// force switches the forced outgoing IP of a server.
func (w *tw) force(srv string, on bool) {
	w.t.Helper()
	okStatus(w.t, "forced egress", w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + srv + "/allocations", Cookie: w.admin,
		Body: map[string]any{"expected_generation": configGeneration(w.t, w.p, srv), "add_ids": []string{}, "remove_ids": []string{}, "force_outgoing_ip": on}}), http.StatusOK)
}

// forcedServer creates a server on the source node with a forced outgoing IP.
// Its port is outside the default game range, which is on the wildcard address.
func (w *tw) forcedServer() string {
	w.t.Helper()
	w.allocs(w.src.NodeID, "40000")
	srv := w.server(w.src.NodeID, w.allocID(w.src.NodeID, 40000))
	w.force(srv, true)
	return srv
}

// A server with a forced outgoing IP does not move to a rootless node, alone or
// with others: the refusal names the server and reserves nothing.
//
// Task: TASK-0731 AC-02
func TestTransferForcedEgressToARootlessNode(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	srv := w.forcedServer()
	batch := func() paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/transfers/batch", Cookie: w.admin,
			Body: map[string]any{"server_ids": []string{w.srv, srv}, "target_node_id": w.dst.NodeID, "allocation_strategy": map[string]any{"auto": autoAny()}}})
	}
	reportDocker(t, w.dst, rootless)
	for what, res := range map[string]paneltest.Response{"one server": w.start(srv, nil), "two servers": batch()} {
		wantField(t, what, res, "/force_outgoing_ip")
		var refusal struct {
			Detail string `json:"detail"`
		}
		if res.JSON(t, &refusal); !strings.Contains(refusal.Detail, srv) || strings.Contains(refusal.Detail, w.srv) {
			t.Errorf("%s: %s", what, res.Body)
		}
	}
	if n := w.n(`SELECT count(*) FROM servers.transfers`) + w.n(`SELECT count(*) FROM infra.allocations WHERE node_id = $1 AND hold_state IS NOT NULL`, w.dst.NodeID); n != 0 {
		t.Error("a refused transfer reserved something")
	}
	w.force(srv, false)
	okStatus(t, "without forced egress", batch(), http.StatusAccepted)
}

// The other nodes take a server with a forced outgoing IP as before.
//
// Task: TASK-0731 AC-02
func TestTransferForcedEgressToOtherNodes(t *testing.T) {
	t.Parallel()
	for name, mode := range map[string]daemonv1.DockerMode{"not reported": noDockerMode, "as root": rootDocker} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newTW(t)
			srv := w.forcedServer()
			reportDocker(t, w.dst, mode)
			okStatus(t, "transfer", w.start(srv, nil), http.StatusAccepted)
		})
	}
}
