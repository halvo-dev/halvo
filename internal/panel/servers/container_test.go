package servers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func (w *rw) adminServer(id string) map[string]any {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + id, Cookie: w.admin})
	wantStatus(w.t, "admin server", res, http.StatusOK, "")
	var m map[string]any
	res.JSON(w.t, &m)
	return m
}

func (w *rw) spec(id string) *daemonv1.ServerSpec {
	w.t.Helper()
	r, err := w.d.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: id})
	if err != nil {
		w.t.Fatal(err)
	}
	return r.GetServer()
}

func with(base map[string]any, extra map[string]any) map[string]any {
	out := maps.Clone(base)
	maps.Copy(out, extra)
	return out
}

func label(k, v string) map[string]any { return map[string]any{"key": k, "value": v} }

// wantContainer asserts the limits and overrides of the admin read.
func (w *rw) wantContainer(what, id string, swap, pids any, settings string) {
	w.t.Helper()
	a := w.adminServer(id)
	srv, _ := a["server"].(map[string]any)
	l, _ := srv["limits"].(map[string]any)
	if l["swap_mib"] != swap || l["pids"] != pids {
		w.t.Fatalf("%s: limits %v, want swap %v pids %v", what, l, swap, pids)
	}
	var want any
	if err := json.Unmarshal([]byte(settings), &want); err != nil {
		w.t.Fatal(err)
	}
	if !reflect.DeepEqual(a["container_settings"], want) {
		w.t.Fatalf("%s: container settings %v, want %s", what, a["container_settings"], settings)
	}
}

// TASK-0534 AC-02: a server without overrides inherits every node default
// (nothing set in the spec); a create with overrides stores, shows and sends
// them.
func TestContainerSettingsAtCreate(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	plain := w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})
	w.wantContainer("defaults", plain, 0.0, nil, `{}`)
	s := w.spec(plain)
	if l := s.GetLimits(); l.GetSwapMib() != 0 || l.GetPids() != 0 || len(s.GetDockerLabels()) != 0 || s.TmpfsSizeMib != nil || s.TmpfsExec != nil {
		t.Fatalf("defaults in the spec: %v", s)
	}

	id := w.mustCreate(map[string]any{
		"limits": with(limits(512, 50, 256), map[string]any{"swap_mib": -1, "pids": 1024}),
		"container_settings": map[string]any{"docker_labels": []any{label("traefik.enable", "true"), label("A_b-c", "")},
			"tmpfs_size_mib": 256, "tmpfs_exec": true},
	})
	w.wantContainer("created", id, -1.0, 1024.0,
		`{"docker_labels":[{"key":"traefik.enable","value":"true"},{"key":"A_b-c","value":""}],"tmpfs_size_mib":256,"tmpfs_exec":true}`)
	s = w.spec(id)
	if l := s.GetLimits(); l.GetSwapMib() != -1 || l.GetPids() != 1024 ||
		!maps.Equal(s.GetDockerLabels(), map[string]string{"traefik.enable": "true", "A_b-c": ""}) ||
		s.GetTmpfsSizeMib() != 256 || !s.GetTmpfsExec() {
		t.Fatalf("overrides in the spec: %v", s)
	}
	if _, shown := w.server(id)["container_settings"]; shown {
		t.Fatal("the client server shows the admin-only container settings")
	}
}

// TASK-0534 AC-02, negative case 1: values outside the contract bounds,
// reserved label prefixes and duplicate keys are 422 at their field, on
// create and update alike.
func TestContainerSettingsBounds(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})
	many := make([]any, 33)
	for i := range many {
		many[i] = label(fmt.Sprintf("k%d", i), "v")
	}
	labels := func(l ...any) map[string]any {
		return map[string]any{"container_settings": map[string]any{"docker_labels": l}}
	}
	limit := func(name string, v any) map[string]any {
		return map[string]any{"limits": with(limits(512, 50, 256), map[string]any{name: v})}
	}
	tmpfs := func(name string, v any) map[string]any {
		return map[string]any{"container_settings": map[string]any{name: v}}
	}
	for _, c := range []struct {
		name, pointer string
		body          map[string]any
	}{
		{"swap below", "/limits/swap_mib", limit("swap_mib", -2)},
		{"swap above", "/limits/swap_mib", limit("swap_mib", 1048577)},
		{"swap null", "/limits/swap_mib", limit("swap_mib", nil)},
		{"pids zero", "/limits/pids", limit("pids", 0)},
		{"pids above", "/limits/pids", limit("pids", 32769)},
		{"tmpfs zero", "/container_settings/tmpfs_size_mib", tmpfs("tmpfs_size_mib", 0)},
		{"tmpfs above", "/container_settings/tmpfs_size_mib", tmpfs("tmpfs_size_mib", 4097)},
		{"exec no bool", "/container_settings/tmpfs_exec", tmpfs("tmpfs_exec", "yes")},
		{"DNS is no server setting", "/container_settings/dns_servers", tmpfs("dns_servers", []string{"127.0.0.1"})},
		{"no object", "/container_settings", map[string]any{"container_settings": []any{}}},
		{"33 labels", "/container_settings/docker_labels", labels(many...)},
		{"label no object", "/container_settings/docker_labels/0", labels("a=b")},
		{"label member", "/container_settings/docker_labels/0/extra", labels(with(label("a", "b"), map[string]any{"extra": 1}))},
		{"halvo prefix", "/container_settings/docker_labels/0/key", labels(label("halvo.server_id", "x"))},
		{"docker prefix", "/container_settings/docker_labels/1/key", labels(label("ok", "x"), label("com.docker.compose.project", "x"))},
		{"containerd prefix", "/container_settings/docker_labels/0/key", labels(label("io.containerd.x", "x"))},
		{"OCI prefix", "/container_settings/docker_labels/0/key", labels(label("org.opencontainers.image.title", "x"))},
		{"empty key", "/container_settings/docker_labels/0/key", labels(label("", "x"))},
		{"long key", "/container_settings/docker_labels/0/key", labels(label(strings.Repeat("k", 129), "x"))},
		{"key charset", "/container_settings/docker_labels/0/key", labels(label("a b", "x"))},
		{"key start", "/container_settings/docker_labels/0/key", labels(label(".a", "x"))},
		{"duplicate key", "/container_settings/docker_labels/1/key", labels(label("a", "1"), label("a", "2"))},
		{"long value", "/container_settings/docker_labels/0/value", labels(label("a", strings.Repeat("v", 257)))},
		{"NUL value", "/container_settings/docker_labels/0/value", labels(label("a", "x\x00"))},
	} {
		create := with(map[string]any{"limits": limits(512, 50, 256)}, c.body)
		for op, res := range map[string]paneltest.Response{"create": w.create(create), "update": w.update(id, c.body)} {
			if res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"`+c.pointer+`"`) {
				t.Errorf("%s %s: %d %s, want 422 at %s", op, c.name, res.Status, res.Body, c.pointer)
			}
		}
	}
	// The case of a prefix matters (contract), and the bounds themselves fit.
	wantStatus(t, "bounds", w.create(map[string]any{
		"limits": with(limits(512, 50, 256), map[string]any{"swap_mib": 1048576, "pids": 32768}),
		"container_settings": map[string]any{"docker_labels": append(slices.Clone(many[:31]), label("Halvo."+strings.Repeat("k", 122), strings.Repeat("v", 256))),
			"tmpfs_size_mib": 4096}}), http.StatusCreated, "")
	wantStatus(t, "null container settings only", w.update(id, map[string]any{"container_settings": nil}), http.StatusUnprocessableEntity, "validation_failed")
}

// TASK-0534 AC-02, AC-03: a change on a running server requires a restart,
// is stored with the update's success and reaches the spec of the next
// start; absent swap and PID values keep theirs and a supplied
// container_settings replaces every override.
func TestContainerSettingsUpdate(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})
	apply := func(what string, body map[string]any) {
		t.Helper()
		up := w.update(id, body)
		wantStatus(t, what, up, http.StatusAccepted, "")
		w.succeed(up, &daemonv1.ResourceUpdateOutcome{Applied: running(id, 512, 50, daemonv1.CpuMode_CPU_MODE_SHARED)})
	}
	wantRestart := func(what string, required bool, fields ...string) {
		t.Helper()
		srv := w.server(id)
		if srv["restart_required"] != required || !slices.Equal(strs(srv["restart_required_fields"]), fields) {
			t.Fatalf("%s: restart %v %v, want %v %v", what, srv["restart_required"], srv["restart_required_fields"], required, fields)
		}
	}
	restarted := func() {
		t.Helper()
		w.exec(`UPDATE servers.servers SET restart_required = false, restart_required_fields = '{}', restart_required_generation = NULL WHERE id = $1`, id)
	}

	// The command carries swap and PIDs; the update is not stored before it
	// succeeded.
	up := w.update(id, map[string]any{"limits": with(limits(512, 50, 256), map[string]any{"swap_mib": 1024, "pids": 2048})})
	wantStatus(t, "swap and pids", up, http.StatusAccepted, "")
	w.wantContainer("pending", id, 0.0, nil, `{}`)
	w.succeed(up, &daemonv1.ResourceUpdateOutcome{Applied: running(id, 512, 50, daemonv1.CpuMode_CPU_MODE_SHARED)})
	w.wantContainer("swap and pids", id, 1024.0, 2048.0, `{}`)
	wantRestart("swap and pids", true, "memory")
	restarted()

	// The same values again, without naming them: kept, no restart.
	apply("absent swap and pids", map[string]any{"limits": limits(512, 50, 512)})
	w.wantContainer("absent swap and pids", id, 1024.0, 2048.0, `{}`)
	wantRestart("absent swap and pids", false)

	// Labels and /tmp have no field name in the contract.
	gen := w.gen(id)
	apply("labels", map[string]any{"container_settings": map[string]any{"docker_labels": []any{label("team", "a")}, "tmpfs_size_mib": 200}})
	w.wantContainer("labels", id, 1024.0, 2048.0, `{"docker_labels":[{"key":"team","value":"a"}],"tmpfs_size_mib":200}`)
	wantRestart("labels", true)
	// Above the update's own generation: the next start pulls the spec, as
	// the command does not carry these settings.
	if g := w.gen(id); g != gen+2 {
		t.Fatalf("generation %d after the labels, want %d", g, gen+2)
	}
	var restartGen int64
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT restart_required_generation FROM servers.servers WHERE id = $1`, id).Scan(&restartGen); err != nil || restartGen != gen+2 {
		t.Fatalf("restart generation %d, want %d (%v)", restartGen, gen+2, err)
	}
	s := w.spec(id)
	if s.GetLimits().GetSwapMib() != 1024 || s.GetLimits().GetPids() != 2048 || s.GetDockerLabels()["team"] != "a" || s.GetTmpfsSizeMib() != 200 || s.TmpfsExec != nil {
		t.Fatalf("spec: %v", s)
	}

	// A later live change keeps the open restart.
	apply("disk", map[string]any{"limits": limits(512, 50, 1024)})
	wantRestart("disk after labels", true)
	restarted()

	apply("replace", map[string]any{"container_settings": map[string]any{"tmpfs_exec": false, "docker_labels": []any{}}})
	w.wantContainer("replace", id, 1024.0, 2048.0, `{"docker_labels":[],"tmpfs_exec":false}`)
	apply("reset", map[string]any{"container_settings": map[string]any{}})
	w.wantContainer("reset", id, 1024.0, 2048.0, `{}`)

	var got [][]string
	for _, e := range activitytest.Events(t, w.p.Pool, genactivity.AdminServerResources) {
		got = append(got, strs(e.Properties["changed"]))
	}
	want := [][]string{{"swap_mib", "pids"}, {"disk_mib"}, {"container_settings"}, {"disk_mib"}, {"container_settings"}, {"container_settings"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activity %v, want %v", got, want)
	}
}

// TASK-0534 AC-03: a stopped server needs no restart; its next start
// creates the container with the new values.
func TestContainerSettingsOfStoppedServer(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})
	up := w.update(id, map[string]any{"limits": with(limits(512, 50, 256), map[string]any{"swap_mib": 64}),
		"container_settings": map[string]any{"tmpfs_exec": true}})
	wantStatus(t, "update", up, http.StatusAccepted, "")
	w.succeed(up, nil)
	if srv := w.server(id); srv["restart_required"] != false {
		t.Fatalf("restart required on a stopped server: %v", srv["restart_required_fields"])
	}
	if s := w.spec(id); s.GetLimits().GetSwapMib() != 64 || !s.GetTmpfsExec() {
		t.Fatalf("spec: %v", s)
	}
}

// TASK-0534: an update row of an older panel (NULL in the new columns)
// changes none of the settings.
func TestContainerSettingsKeptByOlderUpdate(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": with(limits(512, 50, 256), map[string]any{"swap_mib": 64, "pids": 700}),
		"container_settings": map[string]any{"tmpfs_exec": true}})
	up := w.update(id, map[string]any{"limits": limits(512, 60, 256)})
	wantStatus(t, "update", up, http.StatusAccepted, "")
	w.exec(`UPDATE servers.resource_updates SET swap_mib = NULL, pids = NULL, container_settings = NULL WHERE command_id = $1`, commandID(t, up))
	w.succeed(up, nil)
	w.wantContainer("older update", id, 64.0, 700.0, `{"tmpfs_exec":true}`)
}

// TASK-0534: a v1.10 node cannot run other values than its built-in ones;
// the panel refuses them instead of queueing a command it never sends.
func TestContainerSettingsNeedACurrentNode(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})
	w.d.Contract = "v1.10"
	w.d.MustHello(t)
	for name, body := range map[string]map[string]any{
		"swap":   {"limits": with(limits(512, 50, 256), map[string]any{"swap_mib": 1})},
		"pids":   {"limits": with(limits(512, 50, 256), map[string]any{"pids": 513})},
		"labels": {"container_settings": map[string]any{"docker_labels": []any{label("a", "b")}}},
		"size":   {"container_settings": map[string]any{"tmpfs_size_mib": 101}},
		"exec":   {"container_settings": map[string]any{"tmpfs_exec": true}},
	} {
		create := with(map[string]any{"limits": limits(512, 50, 256)}, body)
		for op, res := range map[string]paneltest.Response{"create": w.create(create), "update": w.update(id, body)} {
			wantStatus(t, op+" "+name, res, http.StatusServiceUnavailable, "feature_unavailable")
			if !strings.Contains(string(res.Body), `"node_outdated"`) {
				t.Errorf("%s %s: no reason: %s", op, name, res.Body)
			}
		}
	}
	wantStatus(t, "built-in values", w.update(id, map[string]any{
		"limits":             with(limits(512, 50, 256), map[string]any{"swap_mib": 0, "pids": 512}),
		"container_settings": map[string]any{"docker_labels": []any{}, "tmpfs_size_mib": 100, "tmpfs_exec": false}}), http.StatusAccepted, "")
}

// TASK-0534 negative case 2: only an admin sets the settings. An owner and
// a subuser with every permission are refused on create and update.
func TestContainerSettingsAreAdminOnly(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	id := w.ownedServer(nil)
	member, session := w.user("member")
	w.member(id, member, "control.console", "startup.update", "settings.rename")
	body := map[string]any{"expected_generation": w.config(id), "limits": nil, "cpu": nil, "jvm": nil, "confirm_unlimited_cpu_contention": false,
		"container_settings": map[string]any{"tmpfs_exec": true}}
	create := map[string]any{"name": "s", "node_id": w.d.NodeID, "egg": "halvo-test-server",
		"limits": with(limits(512, 50, 1024), map[string]any{"swap_mib": -1})}
	for who, cookie := range map[string]string{"owner": w.ownerSession, "member": session} {
		wantStatus(t, who+" update", w.do(cookie, http.MethodPatch, w.adminPath(id, "/resources"), body), http.StatusForbidden, "forbidden")
		wantStatus(t, who+" create", w.do(cookie, http.MethodPost, "/api/application/servers", create), http.StatusForbidden, "forbidden")
	}
	if n := w.count(`SELECT count(*) FROM servers.servers WHERE container_settings <> '{}' OR swap_mib <> 0`); n != 0 {
		t.Fatalf("%d servers changed", n)
	}
}

// TASK-0534: a server with container settings does not move to a v1.10
// node, which could never load its spec; without them it does.
func TestContainerSettingsKeepOffAnOlderTransferTarget(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	w.dst.Contract = "v1.10"
	w.dst.MustHello(t)
	w.exec(`UPDATE servers.servers SET swap_mib = 64 WHERE id = $1`, w.srv)
	wantStatus(t, "older target", w.start(w.srv, nil), http.StatusServiceUnavailable, "transfer_target_unavailable")
	if n := w.n(`SELECT count(*) FROM servers.transfers`); n != 0 {
		t.Fatalf("a refused start stored %d transfers", n)
	}
	w.exec(`UPDATE servers.servers SET swap_mib = 0 WHERE id = $1`, w.srv)
	w.mustStart()
}

// TASK-0534 AC-02: the update command itself carries swap and PIDs. The
// daemon takes its generation from the command and never asks for the spec
// of that generation again.
func TestContainerSettingsInTheUpdateCommand(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})
	up := w.update(id, map[string]any{"limits": with(limits(512, 50, 256), map[string]any{"swap_mib": 64, "pids": 700})})
	wantStatus(t, "update", up, http.StatusAccepted, "")
	stream := w.d.Connect(t)
	defer stream.Close()
	if err := stream.Send(paneltest.Heartbeat()); err != nil {
		t.Fatal(err)
	}
	paneltest.Eventually(t, 10*time.Second, "stream registration", func() bool {
		return w.p.App.Registry.(*nodelink.MemRegistry).Connected(w.d.NodeID) //nolint:forcetypeassert // the default registry
	})
	if _, err := w.p.App.Servers.Deliver(context.Background(), commandID(t, up)); err != nil {
		t.Fatal(err)
	}
	msg, err := stream.Next(t)
	if err != nil {
		t.Fatal(err)
	}
	if l := msg.GetCommand().GetUpdateResources().GetLimits(); l.GetSwapMib() != 64 || l.GetPids() != 700 {
		t.Fatalf("UpdateResources: %v", msg)
	}
}

// TASK-0534: naming the same labels in another order, or no labels instead
// of absent ones, changes nothing.
func TestContainerSettingsSameLabels(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	for _, c := range []struct{ before, after map[string]any }{
		{map[string]any{"docker_labels": []any{label("a", "1"), label("b", "2")}}, map[string]any{"docker_labels": []any{label("b", "2"), label("a", "1")}}},
		{map[string]any{"tmpfs_exec": true}, map[string]any{"tmpfs_exec": true, "docker_labels": []any{}}},
	} {
		id := w.mustCreate(map[string]any{"limits": limits(512, 50, 256), "container_settings": c.before})
		w.exec(`UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1`, id)
		gen := w.gen(id)
		up := w.update(id, map[string]any{"limits": limits(512, 50, 512), "container_settings": c.after})
		wantStatus(t, "update", up, http.StatusAccepted, "")
		w.succeed(up, nil)
		if srv := w.server(id); srv["restart_required"] != false || w.gen(id) != gen+1 {
			t.Errorf("%v: restart required %v, generation %d, want %d", c.after, srv["restart_required"], w.gen(id), gen+1)
		}
	}
}

// TASK-0534: a changed PID default of the node gives every server that
// inherits it a new generation, so the next start asks for the spec instead
// of keeping the limit an older panel sent.
func TestNodePidsReachInheritingServers(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	inherits := w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})
	own := w.mustCreate(map[string]any{"limits": with(limits(512, 50, 256), map[string]any{"pids": 700})})
	busy := w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})
	up := w.update(busy, map[string]any{"limits": limits(512, 50, 512)})
	wantStatus(t, "open update", up, http.StatusAccepted, "")
	patch := func(fields map[string]any) {
		t.Helper()
		wantStatus(t, "node settings", w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + w.d.NodeID, Cookie: w.admin, Body: tagBody(fields)}), http.StatusOK, "")
	}
	want := func(what string, gens ...int64) {
		t.Helper()
		for i, id := range []string{inherits, own, busy} {
			if g := w.gen(id); g != gens[i] {
				t.Errorf("%s: generation %d of server %d, want %d", what, g, i, gens[i])
			}
		}
	}
	want("before", 1, 1, 1)
	patch(map[string]any{"pids": 4096})
	want("changed", 2, 1, 1)
	patch(map[string]any{"pids": 4096, "chown_on_start": true})
	want("unchanged", 2, 1, 1)
	w.succeed(up, nil)
	want("update done", 2, 1, 2)
	if s := w.spec(inherits); s.GetLimits().GetPids() != 0 {
		t.Errorf("spec PIDs %d, want 0 (node default)", s.GetLimits().GetPids())
	}
}

// TASK-0534: a changed PID default locks the servers in ID order like an egg
// update, which does not take the node lock, so the two cannot deadlock.
func TestNodePidsLockServersInIDOrder(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	ids := []string{w.mustCreate(map[string]any{"limits": limits(512, 50, 256)}), w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})}
	slices.Sort(ids)
	// A changed indexed column moves the first server's row behind the second.
	w.exec(`UPDATE servers.servers SET owner_id = $2 WHERE id = $1`, ids[0], w.p.CreateUser("next", false).ID)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tx, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var pid int32
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM servers.servers WHERE id = $1 FOR UPDATE`, ids[0]).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan paneltest.Response, 1)
	go func() {
		done <- w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + w.d.NodeID, Cookie: w.admin, Body: tagBody(map[string]any{"pids": 4096})})
	}()
	for blocked := false; !blocked; {
		if err := w.p.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND $1 = ANY (pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			t.Fatalf("the settings change never waited for the first server: %v", err)
		}
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM servers.servers WHERE id = $1 FOR UPDATE NOWAIT`, ids[1]); err != nil {
		t.Errorf("the second server is locked before the first: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "node settings", <-done, http.StatusOK, "")
	for _, id := range ids {
		if g := w.gen(id); g != 2 {
			t.Errorf("generation %d of %s, want 2", g, id)
		}
	}
}

// TASK-0534: automatic placement passes over a node that cannot run the
// container settings, and names the reason when there is no other node.
func TestDeploySkipsOutdatedNodesForContainerSettings(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	old := w.node("old", 65536, []string{"eu"}, "192.0.2.1", "25565-25569")
	old.Contract = "v1.10"
	old.MustHello(t)
	current := w.node("current", 16384, []string{"eu"}, "192.0.2.2", "25565-25569")
	eu := map[string]any{"tags": []string{"eu"}}
	body := deployBody("swap", 512, eu)
	body["limits"] = with(limits(512, 50, 256), map[string]any{"swap_mib": 64})
	res := w.create(w.admin, body)
	wantStatus(t, "deploy with swap", res, http.StatusCreated, "")
	var c created
	if res.JSON(t, &c); c.NodeID != current.NodeID {
		t.Fatalf("deployed to %s, want %s", c.NodeID, current.NodeID)
	}
	if c := w.mustDeploy(w.admin, "plain", 512, eu); c.NodeID != old.NodeID {
		t.Fatalf("without settings deployed to %s, want %s", c.NodeID, old.NodeID)
	}
	if _, err := w.p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET maintenance_mode = true WHERE id = $1`, current.NodeID); err != nil {
		t.Fatal(err)
	}
	body["name"] = "swap-2"
	wantStatus(t, "only an outdated node", w.create(w.admin, body), http.StatusServiceUnavailable, "feature_unavailable")
}

// TASK-0534: the values of an open resource update count for the target of
// a transfer as well.
func TestTransferTargetMustSupportTheOpenUpdate(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	w.dst.Contract = "v1.10"
	w.dst.MustHello(t)
	up := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + w.srv + "/resources", Cookie: w.admin,
		Body: map[string]any{"cpu": nil, "jvm": nil, "confirm_unlimited_cpu_contention": false,
			"expected_generation": w.n(`SELECT config_generation FROM servers.servers WHERE id = $1`, w.srv), "limits": with(limits(1024, 100, 1024), map[string]any{"swap_mib": 64})}})
	wantStatus(t, "update", up, http.StatusAccepted, "")
	wantStatus(t, "older target", w.start(w.srv, nil), http.StatusServiceUnavailable, "transfer_target_unavailable")
	w.dst.Contract = "v1.11"
	w.dst.MustHello(t)
	w.mustStart()
}
