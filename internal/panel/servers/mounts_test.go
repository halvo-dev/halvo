package servers_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// mw is the SPEC-0011 mount test world (TASK-0106): a lifecycle world with
// two eggs and a second node.
type mw struct {
	*lw
	eggA, eggB, otherNode string
}

func newMW(t *testing.T) *mw {
	t.Helper()
	w := &mw{lw: newLW(t)}
	a, b := paneltest.EggDefinition(), paneltest.EggDefinition()
	a.Name, b.Name = "Mount egg A", "Mount egg B"
	w.eggA, w.eggB = w.p.CreateEgg(w.root, a).ID, w.p.CreateEgg(w.root, b).ID
	w.otherNode, _ = w.p.CreateNode("other")
	return w
}

func (w *mw) newServer() string {
	return w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": w.eggA, "skip_install": true})
}

// mount creates a mount through the API and returns its ID.
func (w *mw) mount(body map[string]any) string {
	w.t.Helper()
	if _, ok := body["source_path"]; !ok {
		body["source_path"] = "/srv/halvo/mounts/" + strings.TrimPrefix(body["target_path"].(string), "/mnt/")
	}
	res := w.do(w.admin, http.MethodPost, "/api/application/mounts", body)
	wantStatus(w.t, "create mount", res, http.StatusCreated, "")
	var m struct {
		ID string `json:"id"`
	}
	res.JSON(w.t, &m)
	return m.ID
}

type serverMountView struct {
	MountID       string  `json:"mount_id"`
	Name          string  `json:"name"`
	TargetPath    string  `json:"target_path"`
	UserMountable bool    `json:"user_mountable"`
	Enabled       bool    `json:"enabled"`
	SkippedReason *string `json:"skipped_reason"`
}

func (w *mw) list(cookie, path string) map[string]serverMountView {
	w.t.Helper()
	res := w.do(cookie, http.MethodGet, path, nil)
	wantStatus(w.t, "list "+path, res, http.StatusOK, "")
	if strings.Contains(string(res.Body), "source_path") || strings.Contains(string(res.Body), "/srv/halvo") {
		w.t.Fatalf("a host path in a server's mount list: %s", res.Body)
	}
	var body struct {
		Data []serverMountView `json:"data"`
	}
	res.JSON(w.t, &body)
	out := map[string]serverMountView{}
	for _, m := range body.Data {
		out[m.MountID] = m
	}
	return out
}

func (w *mw) setMounts(srv string, mountIDs ...string) paneltest.Response {
	if mountIDs == nil {
		mountIDs = []string{}
	}
	return w.do(w.admin, http.MethodPut, w.adminPath(srv, "/mounts"), map[string]any{"mount_ids": mountIDs})
}

func (w *mw) toggle(cookie, srv, mount string, on bool) paneltest.Response {
	return w.do(cookie, http.MethodPut, w.clientPath(srv, "/mounts/"+mount), map[string]any{"enabled": on})
}

func (w *mw) enabled(srv string) []string {
	w.t.Helper()
	var out []string
	rows, err := w.p.Pool.Query(w.t.Context(), `SELECT mount_id FROM servers.server_mounts WHERE server_id = $1 ORDER BY mount_id`, srv)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func (w *mw) running(srv string) {
	w.exec(`UPDATE servers.servers SET runtime_state = 'running', observed_generation = generation WHERE id = $1`, srv)
}

func (w *mw) specMounts(srv string) []string {
	w.t.Helper()
	var out []string
	for _, m := range w.spec(srv).GetMounts() {
		out = append(out, m.GetMountId()+"|"+m.GetSourcePath()+"|"+m.GetTargetPath()+"|"+fmt.Sprint(m.GetReadOnly()))
	}
	return out
}

// SPEC-0011 AC-04, D15, D17, D19, D32 (TASK-0106 AC-1, AC-4): admin
// assignment within the node and egg restrictions, overlap refusal, the
// client view and user toggling with and without server.mounts.update,
// config_pending_restart, ServerSpec.mounts and the two server events.
// AC: SPEC-0011 AC-04
func TestServerMounts(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv := w.newServer()
	all := w.mount(map[string]any{"name": "all", "target_path": "/mnt/all", "user_mountable": true})
	admin := w.mount(map[string]any{"name": "admin only", "target_path": "/mnt/admin", "read_only": false})
	eggA := w.mount(map[string]any{"name": "egg a", "target_path": "/mnt/egga", "user_mountable": true, "egg_ids": []string{w.eggA}})
	eggB := w.mount(map[string]any{"name": "egg b", "target_path": "/mnt/eggb", "user_mountable": true, "egg_ids": []string{w.eggB}})
	other := w.mount(map[string]any{"name": "other node", "target_path": "/mnt/other", "user_mountable": true, "node_ids": []string{w.otherNode}})
	here := w.mount(map[string]any{"name": "this node", "target_path": "/mnt/here", "node_ids": []string{w.d.NodeID}})
	inner := w.mount(map[string]any{"name": "inner", "target_path": "/mnt/all/inner", "user_mountable": true})

	// The admin view: every fitting mount, none enabled.
	view := w.list(w.admin, w.adminPath(srv, "/mounts"))
	for _, id := range []string{all, admin, eggA, here, inner} {
		if m, ok := view[id]; !ok || m.Enabled {
			t.Fatalf("admin view misses %s or shows it enabled: %+v", id, view)
		}
	}
	if _, ok := view[eggB]; ok {
		t.Fatal("a mount of another egg fits")
	}
	if _, ok := view[other]; ok {
		t.Fatal("a mount of another node fits")
	}

	// Assignment: restrictions (409), overlap (422), set, unchanged set.
	wantStatus(t, "other egg", w.setMounts(srv, all, eggB), http.StatusConflict, "mount_not_allowed")
	wantStatus(t, "other node", w.setMounts(srv, other), http.StatusConflict, "mount_not_allowed")
	wantStatus(t, "overlap", w.setMounts(srv, all, inner), http.StatusUnprocessableEntity, "mount_invalid")
	wantStatus(t, "duplicate", w.setMounts(srv, all, all), http.StatusUnprocessableEntity, "validation_failed")
	wantStatus(t, "unknown", w.setMounts(srv, ids.New(ids.Mount)), http.StatusUnprocessableEntity, "validation_failed")
	wantStatus(t, "missing server", w.setMounts(ids.New(ids.Server), all), http.StatusNotFound, "not_found")
	w.running(srv)
	gen := w.gen(srv)
	wantStatus(t, "set", w.setMounts(srv, admin, all, here), http.StatusOK, "")
	if w.gen(srv) != gen+1 || w.server(srv)["config_pending_restart"] != true {
		t.Fatalf("set mounts: generation %d → %d, pending %v", gen, w.gen(srv), w.server(srv)["config_pending_restart"])
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerMounts, activitytest.Server(srv), activitytest.HasSubject("server", srv),
		activitytest.Props(map[string]any{"added": 3, "removed": 0}))
	wantStatus(t, "same set", w.setMounts(srv, here, all, admin), http.StatusOK, "")
	if n := len(activitytest.Events(t, w.p.Pool, genactivity.AdminServerMounts)); n != 1 || w.gen(srv) != gen+1 {
		t.Fatalf("an unchanged set recorded %d events or bumped the generation", n)
	}
	wantStatus(t, "drop here", w.setMounts(srv, admin, all), http.StatusOK, "")
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerMounts, activitytest.Props(map[string]any{"added": 0, "removed": 1}))

	// ServerSpec.mounts (D19): the effective mounts by name, with host paths
	// for the daemon to re-validate.
	if got, want := w.specMounts(srv), []string{admin + "|/srv/halvo/mounts/admin|/mnt/admin|false", all + "|/srv/halvo/mounts/all|/mnt/all|true"}; !slices.Equal(got, want) {
		t.Fatalf("spec mounts %v, want %v", got, want)
	}

	// The client view: the enabled mounts and the fitting user_mountable
	// ones; never a host path.
	cv := w.list(w.ownerSession, w.clientPath(srv, "/mounts"))
	if len(cv) != 4 || !cv[all].Enabled || !cv[admin].Enabled || cv[admin].UserMountable || cv[eggA].Enabled || cv[inner].Enabled {
		t.Fatalf("client view: %+v", cv)
	}

	// Toggling (P-UI-12).
	w.running(srv)
	gen = w.gen(srv)
	wantStatus(t, "enable egg a", w.toggle(w.ownerSession, srv, eggA, true), http.StatusOK, "")
	if w.gen(srv) != gen+1 || w.server(srv)["config_pending_restart"] != true {
		t.Fatal("a toggle did not mark the server for restart")
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerMountToggle, activitytest.Server(srv), activitytest.HasSubject("mount", eggA),
		activitytest.Props(map[string]any{"enabled": true}))
	wantStatus(t, "enable again", w.toggle(w.ownerSession, srv, eggA, true), http.StatusOK, "")
	if n := len(activitytest.Events(t, w.p.Pool, genactivity.ServerMountToggle)); n != 1 {
		t.Fatalf("an unchanged toggle recorded: %d", n)
	}
	wantStatus(t, "overlapping toggle", w.toggle(w.ownerSession, srv, inner, true), http.StatusUnprocessableEntity, "mount_invalid")
	wantStatus(t, "admin mount", w.toggle(w.ownerSession, srv, admin, false), http.StatusConflict, "mount_not_allowed")
	wantStatus(t, "unlisted mount", w.toggle(w.ownerSession, srv, here, true), http.StatusNotFound, "not_found")
	wantStatus(t, "other egg mount", w.toggle(w.ownerSession, srv, eggB, true), http.StatusNotFound, "not_found")
	wantStatus(t, "other node mount", w.toggle(w.ownerSession, srv, other, true), http.StatusNotFound, "not_found")
	wantStatus(t, "unknown mount", w.toggle(w.ownerSession, srv, ids.New(ids.Mount), true), http.StatusNotFound, "not_found")
	wantStatus(t, "no body member", w.do(w.ownerSession, http.MethodPut, w.clientPath(srv, "/mounts/"+eggA), map[string]any{}),
		http.StatusUnprocessableEntity, "validation_failed")

	// Subusers: without server.mounts.update 403, with it allowed; a
	// stranger 404.
	reader, readerSession := w.user("reader")
	w.member(srv, reader, "server.details.read")
	wantStatus(t, "reader toggle", w.toggle(readerSession, srv, eggA, false), http.StatusForbidden, "forbidden")
	if len(w.list(readerSession, w.clientPath(srv, "/mounts"))) != 4 {
		t.Fatal("the reader's view differs")
	}
	editor, editorSession := w.user("editor")
	w.member(srv, editor, "server.details.read", "server.mounts.update")
	wantStatus(t, "editor toggle", w.toggle(editorSession, srv, eggA, false), http.StatusOK, "")
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerMountToggle, activitytest.Actor(genactivity.UserActor, editor.ID),
		activitytest.Props(map[string]any{"enabled": false}))
	_, strangerSession := w.user("stranger")
	wantStatus(t, "stranger toggle", w.toggle(strangerSession, srv, eggA, true), http.StatusNotFound, "not_found")
	wantStatus(t, "stranger list", w.do(strangerSession, http.MethodGet, w.clientPath(srv, "/mounts"), nil), http.StatusNotFound, "not_found")

	// The owner may switch off a user_mountable mount the admin assigned.
	wantStatus(t, "disable all", w.toggle(w.ownerSession, srv, all, false), http.StatusOK, "")
	if got := w.enabled(srv); !slices.Equal(got, []string{admin}) {
		t.Fatalf("enabled after disable: %v", got)
	}
}

// SPEC-0011 D15, D19: at most 32 mounts per server, in both write paths.
func TestServerMountLimit(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv := w.newServer()
	var list []string
	for i := range 33 {
		list = append(list, w.mount(map[string]any{"name": fmt.Sprintf("m%02d", i), "target_path": fmt.Sprintf("/mnt/m%02d", i), "user_mountable": true}))
	}
	wantStatus(t, "33 mounts", w.setMounts(srv, list...), http.StatusUnprocessableEntity, "validation_failed")
	wantStatus(t, "32 mounts", w.setMounts(srv, list[:32]...), http.StatusOK, "")
	wantStatus(t, "33rd toggle", w.toggle(w.ownerSession, srv, list[32], true), http.StatusUnprocessableEntity, "mount_invalid")
	wantStatus(t, "disable one", w.toggle(w.ownerSession, srv, list[0], false), http.StatusOK, "")
	wantStatus(t, "32nd toggle", w.toggle(w.ownerSession, srv, list[32], true), http.StatusOK, "")
	if n := len(w.spec(srv).GetMounts()); n != 32 {
		t.Fatalf("spec mounts: %d", n)
	}
}

// SPEC-0011 D15, D17 (TASK-0106 AC-1): a mount change applies to the
// servers it is enabled on in its transaction: narrowing node_ids or
// egg_ids removes it where it no longer fits, clearing user_mountable
// removes the user-enabled rows only, a changed path bumps the generation,
// an overlapping target is refused, and a deletion removes it everywhere.
// AC: SPEC-0011 AC-04
func TestMountChangesApplyToServers(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv, srv2 := w.newServer(), w.newServer()
	shared := w.mount(map[string]any{"name": "shared", "target_path": "/mnt/shared", "user_mountable": true})
	maps := w.mount(map[string]any{"name": "maps", "target_path": "/mnt/maps", "user_mountable": true})
	wantStatus(t, "assign", w.setMounts(srv, shared), http.StatusOK, "")
	wantStatus(t, "user enables", w.toggle(w.ownerSession, srv, maps, true), http.StatusOK, "")
	wantStatus(t, "user enables 2", w.toggle(w.ownerSession, srv2, shared, true), http.StatusOK, "")

	update := func(id string, body map[string]any) paneltest.Response {
		return w.do(w.admin, http.MethodPatch, "/api/application/mounts/"+id, body)
	}
	// Clearing user_mountable: the admin assignment stays, the user's goes.
	wantStatus(t, "clear user_mountable", update(shared, map[string]any{"user_mountable": false}), http.StatusOK, "")
	if !slices.Contains(w.enabled(srv), shared) || slices.Contains(w.enabled(srv2), shared) {
		t.Fatalf("after clearing user_mountable: %v / %v", w.enabled(srv), w.enabled(srv2))
	}
	// A changed target that overlaps another mount of a server: 422.
	wantStatus(t, "overlapping target", update(maps, map[string]any{"target_path": "/mnt/shared/maps"}), http.StatusUnprocessableEntity, "mount_invalid")
	// A changed source path: generation + 1 on the server, applied at the
	// next start.
	w.running(srv)
	gen := w.gen(srv)
	wantStatus(t, "new source", update(maps, map[string]any{"source_path": "/srv/halvo/mounts/maps-v2"}), http.StatusOK, "")
	if w.gen(srv) != gen+1 || w.server(srv)["config_pending_restart"] != true {
		t.Fatal("a source change did not mark the server for restart")
	}
	if got := w.specMounts(srv); !slices.Contains(got, maps+"|/srv/halvo/mounts/maps-v2|/mnt/maps|true") {
		t.Fatalf("spec after the source change: %v", got)
	}
	// A renamed mount changes nothing on the server.
	gen = w.gen(srv)
	wantStatus(t, "rename", update(maps, map[string]any{"name": "world maps"}), http.StatusOK, "")
	if w.gen(srv) != gen {
		t.Fatal("a rename bumped the generation")
	}
	// Narrowing to another egg and to another node removes the mounts.
	wantStatus(t, "narrow egg", update(maps, map[string]any{"egg_ids": []string{w.eggB}}), http.StatusOK, "")
	wantStatus(t, "narrow node", update(shared, map[string]any{"node_ids": []string{w.otherNode}}), http.StatusOK, "")
	if got := w.enabled(srv); len(got) != 0 {
		t.Fatalf("narrowed mounts still enabled: %v", got)
	}
	if w.gen(srv) != gen+2 {
		t.Fatalf("narrowing bumped the generation to %d, want %d", w.gen(srv), gen+2)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminMountUpdate, activitytest.HasSubject("mount", shared),
		activitytest.Props(map[string]any{"changed": []string{"node_ids"}}))

	// Deletion removes the mount from every server, with a restart mark.
	wantStatus(t, "widen", update(shared, map[string]any{"node_ids": []string{}}), http.StatusOK, "")
	wantStatus(t, "assign again", w.setMounts(srv2, shared), http.StatusOK, "")
	w.running(srv2)
	wantStatus(t, "delete", w.do(w.admin, http.MethodDelete, "/api/application/mounts/"+shared, nil), http.StatusNoContent, "")
	if len(w.enabled(srv2)) != 0 || w.server(srv2)["config_pending_restart"] != true {
		t.Fatal("the deleted mount stays on the server")
	}
}

// TASK-0106 negative case 2: an egg change removes the mounts that no
// longer fit, names them in admin:server.startup and drops them from the
// spec; an enabled row that does not fit (a transferring server kept it)
// never reaches the daemon.
func TestMountsAfterEggChange(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv := w.newServer()
	eggA := w.mount(map[string]any{"name": "egg a", "target_path": "/mnt/egga", "egg_ids": []string{w.eggA}})
	all := w.mount(map[string]any{"name": "all", "target_path": "/mnt/all"})
	wantStatus(t, "assign", w.setMounts(srv, eggA, all), http.StatusOK, "")
	wantStatus(t, "egg change", w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/startup"),
		map[string]any{"expected_generation": w.config(srv), "egg_id": w.eggB}), http.StatusOK, "")
	if got := w.enabled(srv); !slices.Equal(got, []string{all}) {
		t.Fatalf("after the egg change: %v", got)
	}
	ev := activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerStartup, activitytest.Server(srv))
	if changed, _ := ev.Properties["changed"].([]any); !slices.Contains(changed, any("egg_id")) || !slices.Contains(changed, any("mounts")) {
		t.Fatalf("admin:server.startup after the egg change: %s", ev.Raw)
	}
	if got := w.specMounts(srv); len(got) != 1 || !strings.HasPrefix(got[0], all+"|") {
		t.Fatalf("spec after the egg change: %v", got)
	}
	// A row that does not fit (written around the API) is dropped from the
	// spec and hidden from both views.
	w.exec(`INSERT INTO servers.server_mounts (server_id, mount_id, enabled_by, created_at) VALUES ($1, $2, 'admin', now())`, srv, eggA)
	if got := w.specMounts(srv); len(got) != 1 || !strings.HasPrefix(got[0], all+"|") {
		t.Fatalf("a non-fitting mount reached the spec: %v", got)
	}
	if _, ok := w.list(w.admin, w.adminPath(srv, "/mounts"))[eggA]; ok {
		t.Fatal("a non-fitting mount in the admin view")
	}
}

// SPEC-0011 D29, D47(4), D49: while a server transfers, its mount set does
// not change: setServerMounts, setServerMount and deleting a mount enabled
// on it answer 409 server_transferring; a narrowing update keeps the row
// but bumps the generation (review F1: the daemon reuses its cached spec at
// the same generation), so the narrowed mount is gone from the next spec and
// config_pending_restart shows; widening again does not revive the stale
// row (review F3); reads still work.
func TestMountsWhileTransferring(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv := w.newServer()
	m := w.mount(map[string]any{"name": "maps", "target_path": "/mnt/maps", "user_mountable": true})
	spare := w.mount(map[string]any{"name": "spare", "target_path": "/mnt/spare", "user_mountable": true})
	inner := w.mount(map[string]any{"name": "inner", "target_path": "/mnt/maps/inner"})
	wantStatus(t, "assign", w.setMounts(srv, m), http.StatusOK, "")
	trf := w.transferring(srv)
	wantStatus(t, "set", w.setMounts(srv, m, spare), http.StatusConflict, "server_transferring")
	wantStatus(t, "toggle", w.toggle(w.ownerSession, srv, spare, true), http.StatusConflict, "server_transferring")
	wantStatus(t, "delete", w.do(w.admin, http.MethodDelete, "/api/application/mounts/"+m, nil), http.StatusConflict, "server_transferring")
	wantStatus(t, "delete unused", w.do(w.admin, http.MethodDelete, "/api/application/mounts/"+spare, nil), http.StatusNoContent, "")
	w.running(srv)
	gen := w.gen(srv)
	wantStatus(t, "narrow", w.do(w.admin, http.MethodPatch, "/api/application/mounts/"+m, map[string]any{"node_ids": []string{w.otherNode}}),
		http.StatusOK, "")
	if !slices.Equal(w.enabled(srv), []string{m}) {
		t.Fatal("a transferring server's mount rows changed")
	}
	if w.gen(srv) != gen+1 || w.server(srv)["config_pending_restart"] != true {
		t.Fatalf("narrowing during a transfer: generation %d → %d, pending %v", gen, w.gen(srv), w.server(srv)["config_pending_restart"])
	}
	if got := w.specMounts(srv); len(got) != 0 {
		t.Fatalf("the narrowed mount in the spec: %v", got)
	}
	w.list(w.admin, w.adminPath(srv, "/mounts"))
	w.list(w.ownerSession, w.clientPath(srv, "/mounts"))
	// After the conflict state (here ended around the engine, so nothing
	// pruned): an assigned mount overlapping the stale row's target, then a
	// widening of the stale mount deletes the row instead of reviving it.
	w.exec(`UPDATE servers.transfers SET state = 'canceled', finished_at = now() WHERE id = $1`, trf)
	wantStatus(t, "assign inner", w.setMounts(srv, inner), http.StatusOK, "")
	wantStatus(t, "toggle the narrowed mount", w.toggle(w.ownerSession, srv, m, false), http.StatusNotFound, "not_found")
	w.exec(`INSERT INTO servers.server_mounts (server_id, mount_id, enabled_by, created_at) VALUES ($1, $2, 'admin', now())`, srv, m)
	gen = w.gen(srv)
	wantStatus(t, "widen", w.do(w.admin, http.MethodPatch, "/api/application/mounts/"+m, map[string]any{"node_ids": []string{}}),
		http.StatusOK, "")
	if got := w.enabled(srv); !slices.Equal(got, []string{inner}) || w.gen(srv) != gen {
		t.Fatalf("widening revived a stale row: %v, generation %d → %d", got, gen, w.gen(srv))
	}
	if got := w.specMounts(srv); len(got) != 1 || !strings.HasPrefix(got[0], inner+"|") {
		t.Fatalf("spec after the widening: %v", got)
	}
	wantStatus(t, "delete after", w.do(w.admin, http.MethodDelete, "/api/application/mounts/"+m, nil), http.StatusNoContent, "")
}

// transferring gives srv a transfer in the conflict state (streaming).
func (w *mw) transferring(srv string) string {
	w.t.Helper()
	trf := ids.New(ids.Transfer)
	w.exec(`INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, state, take_node_local_repository, start_on_completion, created_at)
		VALUES ($1, $2, $3, $4, 'streaming', false, false, now())`, trf, srv, w.d.NodeID, w.otherNode)
	return trf
}

// During a transfer the row of a mount stays while the mount applies on the
// source or on the target after a change, and goes when it applies on neither.
// That holds before and after the server has moved, because a revert brings it
// back. Every change that a node must see raises the generation; a row that
// applied nowhere does not come back.
//
// Task: TASK-0681 AC-01
func TestMountRowsDuringATransfer(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	third, _ := w.p.CreateNode("third")
	source, target := []string{w.d.NodeID}, []string{w.otherNode}
	for _, state := range []string{"streaming", "commit_failed"} {
		for _, by := range []string{"admin", "user"} {
			name := state + " " + by
			m := w.mount(map[string]any{"name": name, "source_path": "/srv/halvo/mounts/a", "target_path": "/mnt/maps", "user_mountable": true})
			moving := func() string {
				t.Helper()
				srv := w.newServer()
				if by == "admin" {
					wantStatus(t, "assign", w.setMounts(srv, m), http.StatusOK, "")
				} else {
					wantStatus(t, "enable", w.toggle(w.ownerSession, srv, m, true), http.StatusOK, "")
				}
				trf := w.transferring(srv)
				if state != "streaming" {
					w.exec(`UPDATE servers.transfers SET state = $2 WHERE id = $1`, trf, state)
					w.exec(`UPDATE servers.servers SET node_id = $2 WHERE id = $1`, srv, w.otherNode)
				}
				return srv
			}
			srv := moving()
			change := func(what string, body map[string]any, stays, raises bool) {
				t.Helper()
				gen := w.gen(srv)
				wantStatus(t, name+": "+what, w.do(w.admin, http.MethodPatch, "/api/application/mounts/"+m, body), http.StatusOK, "")
				if got := slices.Contains(w.enabled(srv), m); got != stays {
					t.Errorf("%s: %s: the row stays: %v, want %v", name, what, got, stays)
				}
				if got := w.gen(srv) - gen; got != map[bool]int64{true: 1}[raises] {
					t.Errorf("%s: %s: the generation rose by %d", name, what, got)
				}
			}
			change("for the target only", map[string]any{"node_ids": target}, true, true)
			change("a description, for the target only", map[string]any{"description": "a"}, true, false)
			change("a new source path, for the target only", map[string]any{"source_path": "/srv/halvo/mounts/b"}, true, true)
			change("for the source only", map[string]any{"node_ids": source}, true, true)
			change("a description, for the source only", map[string]any{"description": "b"}, true, false)
			change("a new source path, for the source only", map[string]any{"source_path": "/srv/halvo/mounts/c"}, true, true)
			change("for another node only", map[string]any{"node_ids": []string{third}}, false, true)
			change("for every node again", map[string]any{"node_ids": []string{}}, false, false)
			// A user's row needs user_mountable on either node.
			srv = moving()
			change("no longer for users", map[string]any{"user_mountable": false}, by == "admin", true)
			change("for users again", map[string]any{"user_mountable": true}, by == "admin", by == "admin")
		}
	}
}

// Review F1, F2: a user-enabled mount whose user_mountable is cleared while
// the server transfers stops applying: its row goes, because it applies on
// neither node (TASK-0681), it leaves the spec, the client view shows it no
// more, the generation moves; a source or read_only change during the
// transfer reaches the next spec.
func TestMountRevokedDuringTransfer(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv := w.newServer()
	user := w.mount(map[string]any{"name": "maps", "target_path": "/mnt/maps", "user_mountable": true})
	admin := w.mount(map[string]any{"name": "configs", "target_path": "/mnt/configs"})
	wantStatus(t, "assign", w.setMounts(srv, admin), http.StatusOK, "")
	wantStatus(t, "user enables", w.toggle(w.ownerSession, srv, user, true), http.StatusOK, "")
	trf := w.transferring(srv)
	gen := w.gen(srv)
	wantStatus(t, "revoke", w.do(w.admin, http.MethodPatch, "/api/application/mounts/"+user,
		map[string]any{"user_mountable": false, "read_only": false}), http.StatusOK, "")
	wantStatus(t, "source", w.do(w.admin, http.MethodPatch, "/api/application/mounts/"+admin,
		map[string]any{"source_path": "/srv/halvo/mounts/configs-v2"}), http.StatusOK, "")
	if w.gen(srv) != gen+2 {
		t.Fatalf("generation %d → %d, want +2", gen, w.gen(srv))
	}
	w.exec(`UPDATE servers.transfers SET state = 'canceled', finished_at = now() WHERE id = $1`, trf)
	if got, want := w.specMounts(srv), []string{admin + "|/srv/halvo/mounts/configs-v2|/mnt/configs|true"}; !slices.Equal(got, want) {
		t.Fatalf("spec %v, want %v", got, want)
	}
	if _, ok := w.list(w.ownerSession, w.clientPath(srv, "/mounts"))[user]; ok {
		t.Fatal("the revoked mount in the client view")
	}
	if v := w.list(w.admin, w.adminPath(srv, "/mounts"))[user]; v.Enabled {
		t.Fatal("the revoked mount shows enabled to the admin")
	}
	// Making it user_mountable again does not revive the user's row.
	wantStatus(t, "re-allow", w.do(w.admin, http.MethodPatch, "/api/application/mounts/"+user, map[string]any{"user_mountable": true}),
		http.StatusOK, "")
	if slices.Contains(w.enabled(srv), user) {
		t.Fatal("the stale user row came back")
	}
}

// Review F5: concurrent enables decide the 32-mount bound and the overlap
// rule under the server row lock: exactly one of two wins.
func TestServerMountToggleRaces(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv := w.newServer()
	var list []string
	for i := range 33 {
		list = append(list, w.mount(map[string]any{"name": fmt.Sprintf("m%02d", i), "target_path": fmt.Sprintf("/mnt/m%02d", i), "user_mountable": true}))
	}
	a := w.mount(map[string]any{"name": "a", "target_path": "/mnt/x", "user_mountable": true})
	b := w.mount(map[string]any{"name": "b", "target_path": "/mnt/x/y", "user_mountable": true})
	wantStatus(t, "31 mounts", w.setMounts(srv, list[:31]...), http.StatusOK, "")
	race := func(what string, m1, m2 string) {
		t.Helper()
		var wg sync.WaitGroup
		res := make([]paneltest.Response, 2)
		for i, m := range []string{m1, m2} {
			wg.Go(func() { res[i] = w.toggle(w.ownerSession, srv, m, true) })
		}
		wg.Wait()
		ok, refused := 0, 0
		for _, r := range res {
			switch {
			case r.Status == http.StatusOK:
				ok++
			case r.Status == http.StatusUnprocessableEntity && r.Code() == "mount_invalid":
				refused++
			}
		}
		if ok != 1 || refused != 1 {
			t.Fatalf("%s: %d ok, %d refused: %s / %s", what, ok, refused, res[0].Body, res[1].Body)
		}
	}
	race("32nd", list[31], list[32])
	wantStatus(t, "back to 30", w.setMounts(srv, list[:30]...), http.StatusOK, "")
	race("overlap", a, b)
	if n := len(w.spec(srv).GetMounts()); n != 31 {
		t.Fatalf("spec mounts: %d", n)
	}
}
