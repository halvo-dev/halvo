package servers_test

import (
	"context"
	"maps"
	"net/http"
	"reflect"
	"testing"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// shown is the generation that both reads of srv give an administrator.
func (w *lw) shown(srv string) int64 {
	w.t.Helper()
	admin, client := w.adminServer(srv)["generation"], w.server(srv)["generation"]
	n, ok := admin.(float64)
	if !ok || admin != client {
		w.t.Fatalf("the admin read shows generation %v, the client read %v", admin, client)
	}
	return int64(n)
}

// checked are the three updates that check expected_generation, sent by
// cookie with gen and a change that srv does not have yet.
func (w *lw) checked(cookie, srv string, gen int64) map[string]paneltest.Response {
	patch := func(suffix string, body map[string]any) paneltest.Response {
		return w.do(cookie, http.MethodPatch, w.adminPath(srv, suffix), with(body, map[string]any{"expected_generation": gen}))
	}
	return map[string]paneltest.Response{
		"resources": patch("/resources", map[string]any{"limits": limits(512, 50, 4096), "cpu": nil, "jvm": nil, "confirm_unlimited_cpu_contention": false}),
		"startup":   patch("/startup", map[string]any{"startup_label": "Verbose"}),
		"allocations": patch("/allocations", map[string]any{"add_ids": []string{}, "remove_ids": []string{}, "allocation_limit": 90,
			"force_outgoing_ip": true}),
	}
}

func egg2(name string, mut func(d *format.Definition)) format.Definition {
	d := startupEgg()
	d.Name = name
	if mut != nil {
		mut(&d)
	}
	return d
}

// The shown generation counts the changes made on the server, each once. It
// does not rise when the panel itself, a node setting, a mount or a start asks
// the node to load the spec again, and generation goes on doing that. The
// numbers differ from the start here, so that a mix-up shows.
//
// Task: TASK-0535 AC-02
func TestShownGenerationCountsTheChangesOfTheServer(t *testing.T) {
	w := &mw{lw: newLifecycleWorld(t)}
	egg := w.p.CreateEgg(w.root, startupEgg()).ID
	w.mustAllocs("10.0.0.1", "25565-25569")
	port := func(n int) string { return w.alloc("10.0.0.1", n) }
	srv := w.mustCreateWith(explicit(port(25565), port(25566)), map[string]any{"owner_id": w.owner.ID, "egg": "egg_id", "egg_id": egg, "skip_install": true})
	mount := w.mount(map[string]any{"name": "maps", "target_path": "/mnt/maps", "user_mountable": true})
	w.exec(`UPDATE servers.servers SET generation = generation + 10, observed_generation = generation + 10 WHERE id = $1`, srv)
	okStatus(t, "automatic ports", w.settings(map[string]any{"auto_allocation": map[string]any{"enabled": true, "port_start": 25568, "port_end": 25569}}), http.StatusOK)

	client := func(method, suffix string, body any) paneltest.Response {
		return w.do(w.ownerSession, method, w.clientPath(srv, suffix), body)
	}
	updateEgg := func(def format.Definition) {
		t.Helper()
		var version int64
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT version FROM eggs.eggs WHERE id = $1`, egg).Scan(&version); err != nil {
			t.Fatal(err)
		}
		if _, err := w.p.App.Eggs.Update(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, egg, version, def); err != nil {
			t.Fatal(err)
		}
	}
	resources := func(body map[string]any) func() paneltest.Response {
		return func() paneltest.Response {
			res := w.update(srv, body)
			wantStatus(t, "resources", res, http.StatusAccepted, "")
			w.succeed(res, nil)
			return paneltest.Response{}
		}
	}
	details := func(body map[string]any) func() paneltest.Response {
		return func() paneltest.Response { return w.details(srv, body) }
	}
	startup := func(body map[string]any) func() paneltest.Response {
		return func() paneltest.Response { return w.patchStartup(srv, body) }
	}
	suspend := func(on bool) func() paneltest.Response {
		return func() paneltest.Response {
			return w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]any{"suspended": on})
		}
	}
	defaults := func(c map[string]any) func() paneltest.Response {
		return func() paneltest.Response {
			w.setCrashDefaults(c)
			w.sweep()
			w.settle(w.lastSync("crash defaults", srv, 1), "")
			return paneltest.Response{}
		}
	}

	for _, c := range []struct {
		what   string
		raises bool // the shown generation, by 1
		node   bool // generation rises, so the node loads the spec again
		do     func() paneltest.Response
	}{
		{"limits", true, true, resources(map[string]any{"limits": limits(512, 50, 2048)})},
		// The node needs a second number for these, but it is one change.
		{"IO weight and container settings", true, true, resources(map[string]any{"io_weight": 800, "container_settings": map[string]any{"tmpfs_exec": true}})},
		{"admin startup variable", true, true, startup(map[string]any{"variables": map[string]string{"MOTD": "one"}})},
		{"image", true, true, startup(map[string]any{"image_label": "Alt"})},
		{"custom image", true, true, startup(map[string]any{"custom_image": "ghcr.io/x/y:1"})},
		{"client startup", true, true, func() paneltest.Response {
			return client(http.MethodPatch, "/startup", map[string]any{"variables": map[string]string{"MOTD": "two"}})
		}},
		{"admin allocations", true, true, func() paneltest.Response {
			return w.build(srv, map[string]any{"add_ids": []string{port(25567)}, "allocation_limit": 5})
		}},
		{"allocation limit alone", false, false, func() paneltest.Response { return w.build(srv, map[string]any{"allocation_limit": 6}) }},
		{"client allocation", true, true, func() paneltest.Response { return client(http.MethodPost, "/allocations", nil) }},
		{"client primary", true, true, func() paneltest.Response {
			return client(http.MethodPost, "/allocations/"+port(25566)+"/primary", nil)
		}},
		{"client allocation removed", true, true, func() paneltest.Response {
			return client(http.MethodDelete, "/allocations/"+port(25565), nil)
		}},
		// The sweep brings the policy to the node, see the test below.
		{"crash policy", true, false, details(map[string]any{"crash_overrides": crash(true, true, 90, 2)})},
		{"the same crash policy", false, false, details(map[string]any{"crash_overrides": crash(true, true, 90, 2)})},
		{"sweep of the crash policy", false, true, func() paneltest.Response {
			w.sweep()
			w.settle(w.lastSync("own crash policy", srv, 1), "")
			w.exec(`DELETE FROM servers.resource_updates WHERE server_id = $1`, srv)
			return paneltest.Response{}
		}},
		{"crash policy of the node", true, false, details(map[string]any{"crash_overrides": map[string]any{"enabled": nil, "clean_exit_is_crash": nil,
			"lock_seconds": nil, "excerpt_lines": nil}})},
		{"crash defaults of the node", false, true, defaults(crash(false, false, 30, 5))},
		{"time zone", true, true, details(map[string]any{"timezone": "Europe/Berlin"})},
		{"autostart and OOM killer", true, false, details(map[string]any{"autostart": false, "oom_killer": false})},
		{"name", false, false, details(map[string]any{"name": "renamed"})},
		{"PID limit of the node", false, true, func() paneltest.Response { return w.settings(map[string]any{"pids": 4096}) }},
		{"mount assigned", true, true, func() paneltest.Response { return w.setMounts(srv, mount) }},
		{"mount changed", false, true, func() paneltest.Response {
			return w.do(w.admin, http.MethodPatch, "/api/application/mounts/"+mount, map[string]any{"source_path": "/srv/halvo/mounts/other"})
		}},
		{"mount switched off by the owner", true, true, func() paneltest.Response { return w.toggle(w.ownerSession, srv, mount, false) }},
		{"mount switched on by the owner", true, true, func() paneltest.Response { return w.toggle(w.ownerSession, srv, mount, true) }},
		{"mount deleted", false, true, func() paneltest.Response {
			return w.do(w.admin, http.MethodDelete, "/api/application/mounts/"+mount, nil)
		}},
		{"egg update", true, true, func() paneltest.Response {
			updateEgg(egg2("Renamed egg", nil))
			return paneltest.Response{}
		}},
		{"egg update that changes the labels", true, true, func() paneltest.Response {
			updateEgg(egg2("Renamed egg", func(d *format.Definition) { d.Startup[0].Label = "Normal" }))
			return paneltest.Response{}
		}},
		{"suspended", true, true, suspend(true)},
		{"suspended again", false, false, suspend(true)},
		{"unsuspended", true, true, suspend(false)},
	} {
		before, node := w.shown(srv), w.gen(srv)
		if before == node {
			t.Fatalf("%s: both numbers are %d, a mix-up would not show", c.what, node)
		}
		w.exec("DELETE FROM platform.rate_counters")
		res := c.do()
		if res.Status >= http.StatusBadRequest {
			t.Fatalf("%s: %d %s", c.what, res.Status, res.Body)
		}
		after := w.shown(srv)
		if want := before + map[bool]int64{true: 1}[c.raises]; after != want {
			t.Errorf("%s: the shown generation is %d after %d, want %d", c.what, after, before, want)
		}
		if got := w.gen(srv); (got > node) != c.node {
			t.Errorf("%s: the generation of the node is %d after %d", c.what, got, node)
		}
		var answer map[string]any
		if len(res.Body) > 0 {
			res.JSON(t, &answer)
		}
		if g, ok := answer["generation"]; ok && g != float64(after) {
			t.Errorf("%s: the answer shows generation %v, the server %d", c.what, g, after)
		}
		if !c.raises {
			// The panel accepts the value of before; the limit is no change.
			wantStatus(t, c.what+": value of before", w.build(srv, map[string]any{"expected_generation": before, "allocation_limit": 7}), http.StatusOK, "")
			continue
		}
		for update, res := range w.checked(w.admin, srv, before) {
			wantStatus(t, c.what+": outdated "+update, res, http.StatusConflict, "conflict")
		}
		if got := w.shown(srv); got != after {
			t.Errorf("%s: a refused update raised the generation to %d", c.what, got)
		}
	}
}

// The answer to a create shows the generation that the next change is checked
// against.
//
// Task: TASK-0535 AC-02
func TestCreateAnswersWithTheShownGeneration(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	res := w.createWith(nil, nil)
	wantStatus(t, "create", res, http.StatusCreated, "")
	var created struct {
		ID         string `json:"id"`
		Generation int64  `json:"generation"`
	}
	res.JSON(t, &created)
	if shown := w.shown(created.ID); created.Generation != 1 || shown != 1 {
		t.Errorf("the create answers with generation %d, the server shows %d, want 1", created.Generation, shown)
	}
	wantStatus(t, "change with the value of the create", w.build(created.ID, map[string]any{"expected_generation": created.Generation, "allocation_limit": 3}), http.StatusOK, "")
}

// A form that was read after a change of the server's own crash policy stays
// valid when the sweep brings that policy to the node; one read before the
// change does not.
//
// Task: TASK-0535 AC-02
func TestSyncKeepsTheFormValid(t *testing.T) {
	w := newLifecycleWorld(t)
	srv := w.ownedServer(nil)
	w.runs(srv)
	outdated := w.shown(srv)
	okStatus(t, "crash policy", w.details(srv, map[string]any{"crash_overrides": crash(false, false, 90, 5)}), http.StatusOK)
	read := w.shown(srv)
	w.sweep()
	cmd := w.lastSync("own crash policy", srv, 1)
	form := map[string]any{"limits": limits(512, 50, 2048)}
	wantStatus(t, "during the sync", w.update(srv, with(form, map[string]any{"expected_generation": outdated})), http.StatusConflict, "conflict")
	w.settle(cmd, "")
	wantStatus(t, "read before the change", w.update(srv, with(form, map[string]any{"expected_generation": outdated})), http.StatusConflict, "conflict")
	res := w.update(srv, with(form, map[string]any{"expected_generation": read}))
	wantStatus(t, "read before the sweep", res, http.StatusAccepted, "")
	w.succeed(res, nil)
	if got := w.shown(srv); got != read+1 {
		t.Errorf("generation %d after the update, want %d", got, read+1)
	}
	if disk := w.count(`SELECT disk_mib FROM servers.servers WHERE id = $1`, srv); disk != 2048 {
		t.Errorf("disk %d MiB after the update", disk)
	}
	if p := w.spec(srv).GetCrashPolicy(); p.GetEnabled() || p.GetLockSeconds() != 90 {
		t.Errorf("the spec has the crash policy %v", p)
	}
}

// Two administrators opened the same server. Whatever the first one changes,
// the form of the second one is refused and changes nothing.
//
// Task: TASK-0535 AC-02
func TestSecondAdministratorGetsAConflict(t *testing.T) {
	w := newLifecycleWorld(t)
	other := w.p.CreateUser("second", true)
	second := w.p.Login(other)
	egg := w.p.CreateEgg(w.root, startupEgg()).ID
	first := map[string]func(srv string) paneltest.Response{
		"crash policy": func(srv string) paneltest.Response {
			return w.details(srv, map[string]any{"crash_overrides": crash(false, false, 90, 5)})
		},
		"resources": func(srv string) paneltest.Response {
			res := w.update(srv, map[string]any{"limits": limits(512, 50, 2048)})
			w.succeed(res, nil)
			return res
		},
		"startup": func(srv string) paneltest.Response {
			return w.patchStartup(srv, map[string]any{"variables": map[string]string{"MOTD": "first"}})
		},
		"allocations": func(srv string) paneltest.Response { return w.build(srv, map[string]any{"force_outgoing_ip": true}) },
	}
	w.mustAllocs("10.0.0.1", "25565-25568")
	n := 25565
	for what, change := range first {
		srv := w.mustCreateWith(explicit(w.alloc("10.0.0.1", n)), map[string]any{"name": what, "owner_id": w.owner.ID, "egg": "egg_id", "egg_id": egg, "skip_install": true})
		n++
		opened := w.shown(srv)
		if res := change(srv); res.Status >= http.StatusBadRequest {
			t.Fatalf("%s: %d %s", what, res.Status, res.Body)
		}
		current := func() map[string]any {
			s := maps.Clone(w.adminServer(srv))
			delete(s, "node_last_seen_at")
			return s
		}
		was := current()
		for update, res := range w.checked(second, srv, opened) {
			wantStatus(t, "after "+what+": "+update, res, http.StatusConflict, "conflict")
		}
		if !reflect.DeepEqual(was, current()) {
			t.Errorf("after %s: a refused form changed the server", what)
		}
		// With the current value the second one can go on.
		res := w.do(second, http.MethodPatch, w.adminPath(srv, "/startup"), map[string]any{"expected_generation": w.shown(srv), "startup_label": "Verbose"})
		okStatus(t, "after "+what+": the current value", res, http.StatusOK)
	}
}
