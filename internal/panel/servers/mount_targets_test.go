package servers_test

import (
	"net/http"
	"slices"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// runtimeOf is a runtime report of d, as NodeLink applies it.
func runtimeOf(t *testing.T, p *paneltest.Panel, d *paneltest.Daemon, r *daemonv1.NodeRuntimeReport) {
	t.Helper()
	msg := &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: r}}
	if _, err := p.App.NodeLink.Process(t.Context(), d.NodeID, int64(d.Epoch), msg); err != nil { //nolint:gosec // epoch ≥ 1
		t.Fatal(err)
	}
}

// A target outside /mnt/ needs a node with NodeLink v1.13, one in the data
// directory of the server also the consent of the node's operator. An admin and
// a user get the same answer, and nothing is stored that the daemon would skip.
//
// Task: TASK-0535 AC-02
func TestMountTargetsOfTheNode(t *testing.T) {
	negotiateV113(t)
	w := newMW(t)
	srv := w.newServer()
	mount := func(name, target string) string {
		t.Helper()
		return w.mount(map[string]any{"name": name, "source_path": "/srv/halvo/mounts/" + name, "target_path": target, "user_mountable": true})
	}
	below, outside, data := mount("below", "/mnt/maps"), mount("outside", "/data/maps"), mount("data", "/home/container/maps")
	check := func(what string, allowed map[string]bool) {
		t.Helper()
		for id, ok := range allowed {
			status, code := http.StatusOK, ""
			if !ok {
				status, code = http.StatusConflict, "mount_not_allowed"
			}
			gen := w.gen(srv)
			wantStatus(t, what+", admin", w.setMounts(srv, id), status, code)
			wantSet := []string{id}
			if !ok {
				wantSet = nil
			}
			if got := w.enabled(srv); !slices.Equal(got, wantSet) || len(w.specMounts(srv)) != len(wantSet) || (w.gen(srv) != gen) != ok {
				t.Errorf("%s: the server has %v at generation %d after %d", what, got, w.gen(srv), gen)
			}
			wantStatus(t, what+", none", w.setMounts(srv), http.StatusOK, "")
			wantStatus(t, what+", user", w.toggle(w.ownerSession, srv, id, true), status, code)
			if got := w.enabled(srv); !slices.Equal(got, wantSet) {
				t.Errorf("%s: a user enabled %v", what, got)
			}
			wantStatus(t, what+", none again", w.setMounts(srv), http.StatusOK, "")
			// The mount enabled on the server from its own side (TASK-0529).
			err := w.p.App.Servers.AddMountServers(t.Context(), paneltest.Subject(w.root), id, []string{srv})
			if ok && err != nil {
				t.Errorf("%s, from the mount: %v", what, err)
			} else if !ok {
				wantProblem(t, what+", from the mount", err, apierrors.MountNotAllowed)
			}
			if got := w.enabled(srv); !slices.Equal(got, wantSet) {
				t.Errorf("%s: the mount is enabled on %v", what, got)
			}
			wantStatus(t, what+", none at the end", w.setMounts(srv), http.StatusOK, "")
		}
	}
	check("an older node", map[string]bool{below: true, outside: false, data: false})
	w.d.Contract = "v1.13"
	w.d.MustHello(t)
	check("no report", map[string]bool{below: true, outside: true, data: false})
	runtimeOf(t, w.p, w.d, &daemonv1.NodeRuntimeReport{HostNetworkAllowed: true})
	check("no consent", map[string]bool{below: true, outside: true, data: false})
	runtimeOf(t, w.p, w.d, &daemonv1.NodeRuntimeReport{DataMountTargetsAllowed: true})
	check("consent", map[string]bool{below: true, outside: true, data: true})
	w.d.Contract = "v1.12"
	w.d.MustHello(t)
	check("a node that went back", map[string]bool{below: true, outside: false, data: false})

	// A mount that no longer fits its node can always be taken away.
	w.exec(`INSERT INTO servers.server_mounts (server_id, mount_id, enabled_by, created_at) VALUES ($1, $2, 'user', now())`, srv, data)
	wantStatus(t, "disable", w.toggle(w.ownerSession, srv, data, false), http.StatusOK, "")
	if got := w.enabled(srv); len(got) != 0 {
		t.Errorf("still enabled: %v", got)
	}
}

// A new target of a mount must fit the node of every server that has it, and
// the node such a server is moving to; otherwise the change is refused as a
// whole.
//
// Task: TASK-0535 AC-02, negative case 1
func TestMountTargetChangeFitsTheServers(t *testing.T) {
	negotiateV113(t)
	w := newMW(t)
	srv := w.newServer()
	m := w.mount(map[string]any{"name": "maps", "target_path": "/mnt/maps"})
	target := func() string {
		return *w.text(`SELECT target_path FROM infra.mounts WHERE id = $1`, m)
	}
	change := func(what, path string, ok bool) {
		t.Helper()
		before, gen := target(), w.gen(srv)
		res := w.do(w.admin, http.MethodPatch, "/api/application/mounts/"+m, map[string]any{"target_path": path})
		if ok {
			wantStatus(t, what, res, http.StatusOK, "")
			return
		}
		wantStatus(t, what, res, http.StatusUnprocessableEntity, "mount_invalid")
		if target() != before || w.gen(srv) != gen {
			t.Errorf("%s: a refusal changed the target to %s", what, target())
		}
	}
	change("no server has it", "/data/maps", true)
	change("back", "/mnt/maps", true)
	wantStatus(t, "assign", w.setMounts(srv, m), http.StatusOK, "")
	change("an older node", "/data/maps", false)
	w.d.Contract = "v1.13"
	w.d.MustHello(t)
	change("a forbidden path", "/proc/maps", false)
	change("no consent", "/home/container/maps", false)
	change("a node with v1.13", "/data/maps", true)
	runtimeOf(t, w.p, w.d, &daemonv1.NodeRuntimeReport{DataMountTargetsAllowed: true})
	change("consent", "/home/container/maps", true)
	change("back again", "/mnt/maps", true)
	trf := w.transferring(srv)
	change("the older node it moves to", "/data/maps", false)
	w.exec(`UPDATE servers.transfers SET state = 'canceled', finished_at = now() WHERE id = $1`, trf)
	change("after the transfer", "/data/maps", true)
}

// During a transfer a change of a mount is checked on the source and on the
// target for itself: the path counts where the mount applies after the change,
// and also a path that stays, where the change brings the mount to a node. A
// mount that applies as before is not checked again.
//
// Task: TASK-0535 AC-02, negative case 1
func TestMountChangeDuringATransferFitsBothNodes(t *testing.T) {
	negotiateV113(t)
	w := newMW(t)
	w.d.Contract = "v1.13"
	w.d.MustHello(t)
	source, target := []string{w.d.NodeID}, []string{w.otherNode} // the target is an older node
	change := func(what, srv, m string, body map[string]any, ok bool) {
		t.Helper()
		stored := func() string {
			return *w.text(`SELECT concat_ws(' ', target_path, (SELECT string_agg(node_id, ',') FROM infra.mount_nodes WHERE mount_id = m.id),
 (SELECT generation FROM servers.servers WHERE id = $2)) FROM infra.mounts m WHERE id = $1`, m, srv)
		}
		before := stored()
		res := w.do(w.admin, http.MethodPatch, "/api/application/mounts/"+m, body)
		if ok {
			wantStatus(t, what, res, http.StatusOK, "")
			return
		}
		wantStatus(t, what, res, http.StatusUnprocessableEntity, "mount_invalid")
		if after := stored(); after != before {
			t.Errorf("%s: a refusal changed %s to %s", what, before, after)
		}
	}
	moving := func(mounts ...string) string {
		t.Helper()
		srv := w.newServer()
		wantStatus(t, "assign", w.setMounts(srv, mounts...), http.StatusOK, "")
		w.transferring(srv)
		return srv
	}
	here := w.mount(map[string]any{"name": "here", "source_path": "/srv/halvo/mounts/here", "target_path": "/data/here", "node_ids": source})
	srv := moving(here)
	change("a new path for the source only", srv, here, map[string]any{"target_path": "/data/there"}, true)
	change("the same path for the target too", srv, here, map[string]any{"node_ids": []string{}}, false)

	maps := w.mount(map[string]any{"name": "maps", "target_path": "/mnt/maps"})
	srv = moving(maps)
	change("a new path for the target only", srv, maps, map[string]any{"target_path": "/data/maps", "node_ids": target}, false)
	change("a new path and no longer for the target", srv, maps, map[string]any{"target_path": "/data/maps", "node_ids": source}, true)

	a, b := w.mount(map[string]any{"name": "a", "target_path": "/mnt/a"}), w.mount(map[string]any{"name": "b", "target_path": "/mnt/b"})
	srv = moving(a, b)
	change("an overlap on the target only", srv, a, map[string]any{"target_path": "/mnt/b/a", "node_ids": target}, false)

	w.d.Contract = "v1.12"
	w.d.MustHello(t)
	srv = w.newServer()
	w.exec(`INSERT INTO servers.server_mounts (server_id, mount_id, enabled_by, created_at) VALUES ($1, $2, 'admin', now())`, srv, here)
	change("a restriction on a node that went back", srv, here, map[string]any{"user_mountable": true}, true)
}

// A server moves only to a node that accepts the targets of the mounts it has
// there; a mount that does not apply on the target does not count.
//
// Task: TASK-0535 AC-02
func TestTransferOfMountTargets(t *testing.T) {
	negotiateV113(t)
	w := newTW(t)
	w.src.Contract = "v1.13"
	w.src.MustHello(t)
	runtimeOf(t, w.p, w.src, &daemonv1.NodeRuntimeReport{DataMountTargetsAllowed: true})
	do := func(method, path string, body map[string]any, status int) paneltest.Response {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: method, Path: path, Cookie: w.admin, Body: body})
		if res.Status != status {
			t.Fatalf("%s %s: %d %s", method, path, res.Status, res.Body)
		}
		return res
	}
	mount := func(target string, nodes ...string) string {
		t.Helper()
		var m struct {
			ID string `json:"id"`
		}
		do(http.MethodPost, "/api/application/mounts", map[string]any{"name": target, "source_path": "/srv/halvo/mounts/x", "target_path": target,
			"node_ids": append([]string{}, nodes...)}, http.StatusCreated).JSON(t, &m)
		return m.ID
	}
	set := func(ids ...string) {
		t.Helper()
		do(http.MethodPut, "/api/application/servers/"+w.srv+"/mounts", map[string]any{"mount_ids": ids}, http.StatusOK)
	}
	refused := func(what string, status int, code string) {
		t.Helper()
		wantStatus(t, what, w.start(w.srv, nil), status, code)
		if n := w.n(`SELECT count(*) FROM servers.transfers`); n != 0 {
			t.Errorf("%s: a transfer was stored", what)
		}
	}
	outside, data, here := mount("/data/maps"), mount("/home/container/maps"), mount("/data/here", w.src.NodeID)
	set(outside, here)
	refused("a target outside /mnt/ on an older node", http.StatusServiceUnavailable, "transfer_target_unavailable")
	set(data)
	refused("the data directory on an older node", http.StatusConflict, "mount_not_allowed")
	w.dst.Contract = "v1.13"
	w.dst.MustHello(t)
	refused("the data directory without a report", http.StatusConflict, "mount_not_allowed")
	runtimeOf(t, w.p, w.dst, &daemonv1.NodeRuntimeReport{HostNetworkAllowed: true})
	refused("the data directory without the consent", http.StatusConflict, "mount_not_allowed")
	runtimeOf(t, w.p, w.dst, &daemonv1.NodeRuntimeReport{DataMountTargetsAllowed: true})
	set(outside, data, here)
	stream := w.dst.Connect(t)
	id := w.mustStart()
	var got []string
	for _, m := range w.deliver(stream, w.cmd(id, "prepare_command_id")).GetPrepareTransferIn().GetServerSpec().GetMounts() {
		got = append(got, m.GetTargetPath())
	}
	slices.Sort(got)
	if want := []string{"/data/maps", "/home/container/maps"}; !slices.Equal(got, want) {
		t.Errorf("the target gets the mounts %v, want %v", got, want)
	}
}

// Only the mount that applies on an older target decides: the server moves
// without the one that is for its source alone.
//
// Task: TASK-0535 AC-02
func TestTransferLeavesMountsOfTheSourceBehind(t *testing.T) {
	negotiateV113(t)
	w := newTW(t)
	w.src.Contract = "v1.13"
	w.src.MustHello(t)
	var m struct {
		ID string `json:"id"`
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/mounts", Cookie: w.admin,
		Body: map[string]any{"name": "here", "source_path": "/srv/halvo/mounts/x", "target_path": "/data/here", "node_ids": []string{w.src.NodeID}}})
	okStatus(t, "mount", res, http.StatusCreated)
	res.JSON(t, &m)
	okStatus(t, "enable", w.p.Do(paneltest.Request{Method: http.MethodPut, Path: "/api/application/servers/" + w.srv + "/mounts", Cookie: w.admin,
		Body: map[string]any{"mount_ids": []string{m.ID}}}), http.StatusOK)
	w.mustStart()
}
