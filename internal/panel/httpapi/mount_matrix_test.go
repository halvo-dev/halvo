package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0011 (TASK-0106): the matrix requests of the nine mount operations.
// Every write changes something on each call, so it records its event
// (SPEC-0008 D56): updateMount renames to a fresh name, setServerMounts and
// setServerMount flip the current state, deleteMount deletes a fresh mount
// enabled on the matrix server (so the conflict matrix of D29 finds the
// server transferring), createMount first removes the mounts earlier calls
// created (the 256-mount quota stays out of reach).

type mountFixtures struct {
	get, update, assign, toggle string
}

var (
	mountFixturesMu  sync.Mutex
	mountFixtureSet  = map[*world]*mountFixtures{}
	mountFixtureNext = map[*world]int{}
)

func (w *world) insertMount(name, target string, userMountable bool) string {
	id := ids.New(ids.Mount)
	w.exec(`INSERT INTO infra.mounts (id, name, description, source_path, target_path, read_only, user_mountable, created_at)
		VALUES ($1, $2, '', '/srv/halvo/mounts/matrix', $3, true, $4, now())`, id, name, target, userMountable)
	return id
}

func (w *world) mounts() *mountFixtures {
	mountFixturesMu.Lock()
	defer mountFixturesMu.Unlock()
	if f := mountFixtureSet[w]; f != nil {
		return f
	}
	f := &mountFixtures{
		get:    w.insertMount("matrix-get", "/mnt/matrix-get", false),
		update: w.insertMount("matrix-update", "/mnt/matrix-update", false),
		assign: w.insertMount("matrix-assign", "/mnt/matrix-assign", false),
		toggle: w.insertMount("matrix-toggle", "/mnt/matrix-toggle", true),
	}
	mountFixtureSet[w] = f
	return f
}

func (w *world) mountSeq() int {
	mountFixturesMu.Lock()
	defer mountFixturesMu.Unlock()
	mountFixtureNext[w]++
	return mountFixtureNext[w]
}

func (w *world) mountEnabled(server, mount string) bool {
	var on bool
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT EXISTS(SELECT 1 FROM servers.server_mounts WHERE server_id=$1 AND mount_id=$2)`,
		server, mount).Scan(&on); err != nil {
		w.p.T.Fatal(err)
	}
	return on
}

func (w *world) mountRequests() map[string]func(string, paneltest.User) paneltest.Request {
	admin := "/api/application/mounts"
	return map[string]func(string, paneltest.User) paneltest.Request{
		"listMounts": func(c string, _ paneltest.User) paneltest.Request {
			w.mounts()
			return paneltest.Request{Method: http.MethodGet, Path: admin + "?limit=10", Cookie: c}
		},
		"createMount": func(c string, _ paneltest.User) paneltest.Request {
			w.exec(`DELETE FROM infra.mounts WHERE name LIKE 'matrix-new-%'`)
			n := w.mountSeq()
			return paneltest.Request{Method: http.MethodPost, Path: admin, Cookie: c, Body: map[string]any{
				"name": fmt.Sprintf("matrix-new-%d", n), "source_path": "/srv/halvo/mounts/new", "target_path": fmt.Sprintf("/mnt/new-%d", n),
				"node_ids": []string{w.nodeID}, "egg_ids": []string{}}}
		},
		"getMount": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: admin + "/" + w.mounts().get, Cookie: c}
		},
		"updateMount": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPatch, Path: admin + "/" + w.mounts().update, Cookie: c,
				Body: map[string]any{"name": fmt.Sprintf("matrix-update-%d", w.mountSeq())}}
		},
		"deleteMount": func(c string, _ paneltest.User) paneltest.Request {
			// The fresh mounts of refused calls (403, 404) go first.
			w.exec(`DELETE FROM infra.mounts WHERE name LIKE 'matrix-delete-%'`)
			n := w.mountSeq()
			id := w.insertMount(fmt.Sprintf("matrix-delete-%d", n), fmt.Sprintf("/mnt/delete-%d", n), false)
			w.exec(`INSERT INTO servers.server_mounts (server_id, mount_id, enabled_by, created_at) VALUES ($1, $2, 'admin', now())`, w.serverID, id)
			return paneltest.Request{Method: http.MethodDelete, Path: admin + "/" + id, Cookie: c}
		},
		"listAdminServerMounts": func(c string, _ paneltest.User) paneltest.Request {
			w.mounts()
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + w.serverID + "/mounts", Cookie: c}
		},
		"setServerMounts": func(c string, _ paneltest.User) paneltest.Request {
			f := w.mounts()
			set := []string{f.assign}
			if w.mountEnabled(w.serverID, f.assign) {
				set = []string{}
			}
			return paneltest.Request{Method: http.MethodPut, Path: "/api/application/servers/" + w.serverID + "/mounts", Cookie: c,
				Body: map[string]any{"mount_ids": set}}
		},
		"listServerMounts": func(c string, _ paneltest.User) paneltest.Request {
			w.mounts()
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + w.serverID + "/mounts", Cookie: c}
		},
		"setServerMount": func(c string, _ paneltest.User) paneltest.Request {
			f := w.mounts()
			return paneltest.Request{Method: http.MethodPut, Path: "/api/client/servers/" + w.serverID + "/mounts/" + f.toggle, Cookie: c,
				Body: map[string]any{"enabled": !w.mountEnabled(w.serverID, f.toggle)}}
		},
	}
}
