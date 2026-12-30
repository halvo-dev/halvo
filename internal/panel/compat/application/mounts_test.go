package application_test

import (
	"net/http"
	"testing"

	"github.com/halvo/halvo/gen/compat"
)

// AC: SPEC-0016 AC-06 (A58 to A71)
func TestReplayMounts(t *testing.T) {
	w := newWorld(t, compat.Pelican).seed()
	// Halvo refuses the directories of the system as a target.
	refused(t, w.send("A63/create", w.root, body(t, map[string]any{"target": "/proc/maps"})), http.StatusUnprocessableEntity, "ValidationException", "source")
	w.replay("A63/create")
	w.replay("A64/add")
	w.replay("A65/add")
	w.replay("A66/add")
	// Upstream accepts a server on a node that the mount is not for.
	refused(t, w.send("A66/node-not-linked", w.root, nil), http.StatusBadRequest, "DisplayException", "")
	if n := w.count(`SELECT count(*) FROM servers.server_mounts`); n != 1 {
		t.Fatalf("%d servers with the mount", n)
	}
	onlySecond := func(want object, at ...string) {
		for _, name := range at {
			want = want[name].(map[string]any) //nolint:forcetypeassert // of a recording
		}
		want["data"] = want["data"].([]any)[:1] //nolint:forcetypeassert // of a recording
	}
	firstNode := func(nodes []object) { // it had a description by then
		seeded(compat.Pelican, nodes[0])
		nodes[0]["description"] = nil
	}
	w.replayWith("A58/include", nil, func(want object) {
		onlySecond(want["data"].([]any)[0].(map[string]any), "attributes", "relationships", "servers") //nolint:forcetypeassert // of a recording
		firstNode(want.list()[0].list("relationships", "nodes"))
	})
	for _, name := range []string{"A58/list", "A59/one", "A60/list"} {
		w.replay(name)
	}
	w.replayWith("A61/list", nil, func(want object) { firstNode(want.list()) })
	if w.serversPending() {
		if res := w.send("A62/list", w.root, nil); res.Code != http.StatusNotImplemented {
			t.Errorf("servers of a mount before TASK-0528: %d", res.Code)
		}
	} else {
		w.replayWith("A62/list", nil, func(want object) { onlySecond(want) })
	}
	mountable := func(want int) {
		t.Helper()
		if n := w.count(`SELECT count(*) FROM infra.mounts WHERE user_mountable`); n != want {
			t.Errorf("%d mounts that a user may mount, want %d", n, want)
		}
	}
	answer(t, w.send("A67/update", w.root, body(t, map[string]any{"user_mountable": true})), http.StatusOK)
	mountable(1)
	w.replay("A67/update")
	mountable(0)
	w.replay("A68/in-use")

	unknown := map[string]any{"eggs": []int{1, 99}}
	refused(t, w.call("A64", http.MethodPost, "/mounts/1/eggs", unknown), http.StatusUnprocessableEntity, "ValidationException", "eggs.1")
	refused(t, w.call("A64", http.MethodPost, "/mounts/9/eggs", map[string]any{"eggs": []int{1}}), http.StatusNotFound, "NotFoundHttpException", "")

	// The last egg and the last node stay: without one, every egg and every
	// node could have the mount.
	for _, name := range []string{"A69/remove", "A70/remove"} {
		if res := w.send(name, w.root, nil); res.Code != http.StatusConflict {
			t.Errorf("%s of the last one: %d %s", name, res.Code, res.Body)
		}
	}
	w.replay("A71/remove")
	answer(t, w.call("A64", http.MethodPost, "/mounts/1/eggs", map[string]any{"eggs": []int{2, 3, 2}}), http.StatusOK)
	answer(t, w.call("A65", http.MethodPost, "/mounts/1/nodes", map[string]any{"nodes": []int{2}}), http.StatusOK)
	w.replay("A69/remove")
	w.replay("A70/remove")
	if eggs, nodes := w.count(`SELECT count(*) FROM infra.mount_eggs`), w.count(`SELECT count(*) FROM infra.mount_nodes`); eggs != 2 || nodes != 1 {
		t.Errorf("%d eggs and %d nodes", eggs, nodes)
	}
	w.replay("A68/delete")
	refused(t, w.send("A68/delete", w.root, nil), http.StatusNotFound, "NotFoundHttpException", "")
}
