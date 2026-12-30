package servers_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"google.golang.org/protobuf/proto"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

func eggConfigFile(path, parser string) format.ConfigFile {
	return format.ConfigFile{Path: path, Parser: parser, Create: true, Edits: []format.ConfigEdit{{Key: "port", Value: "{{server.primary_port}}", Type: "integer"}}}
}

// SPEC-0014 panel infra (TASK-0136): tags, runtime reports, node stats,
// crash policy, IO weight and previous-minor nodes.

func (w *rw) listNodes(query string) []string {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes" + query, Cookie: w.admin})
	if res.Status != http.StatusOK {
		w.t.Fatalf("list nodes %s: %d %s", query, res.Status, res.Body)
	}
	var page struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	res.JSON(w.t, &page)
	out := []string{}
	for _, n := range page.Data {
		out = append(out, n.ID)
	}
	return out
}

func strs(v any) []string {
	list, _ := v.([]any)
	out := []string{}
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// AC-09 (D20, D64): tags are set through updateNodeSettings (sorted,
// replaced, removed by an empty list, kept by null or absence), recorded
// as admin:node.update changed [tags], validated, and listNodes filters by
// them with AND.
// AC: SPEC-0014 AC-09
func TestNodeTagsAndFilter(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	tag := func(nodeID string, body map[string]any) paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + nodeID, Cookie: w.admin, Body: tagBody(body)})
	}
	wantStatus(t, "tags", tag(w.d.NodeID, map[string]any{"tags": []string{"ssd", "eu"}}), http.StatusOK, "")
	wantStatus(t, "tags other", tag(other.NodeID, map[string]any{"tags": []string{"eu"}}), http.StatusOK, "")
	if got := strs(w.node()["tags"]); !slices.Equal(got, []string{"eu", "ssd"}) {
		t.Fatalf("tags %v", got)
	}
	events := activitytest.Events(t, w.p.Pool, genactivity.AdminNodeUpdate)
	if len(events) != 2 || !slices.Equal(strs(events[0].Properties["changed"]), []string{"tags"}) {
		t.Fatalf("events %+v", events)
	}
	// The same set again changes nothing and records nothing.
	wantStatus(t, "same tags", tag(w.d.NodeID, map[string]any{"tags": []string{"eu", "ssd"}}), http.StatusOK, "")
	if n := len(activitytest.Events(t, w.p.Pool, genactivity.AdminNodeUpdate)); n != 2 {
		t.Fatalf("an unchanged tag set recorded an event (%d)", n)
	}
	if got := w.listNodes("?tags=eu"); !slices.Equal(got, sortedIDs(w.d.NodeID, other.NodeID)) {
		t.Fatalf("eu: %v", got)
	}
	if got := w.listNodes("?tags=eu,ssd"); !slices.Equal(got, []string{w.d.NodeID}) {
		t.Fatalf("eu,ssd: %v", got)
	}
	if got := w.listNodes("?tags=nvme"); len(got) != 0 {
		t.Fatalf("nvme: %v", got)
	}
	for _, q := range []string{"?tags=", "?tags=EU", "?tags=a,a", "?tags=a,b,c,d,e,f,g,h,i,j,k,l,m,n,o,p,q"} {
		if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes" + q, Cookie: w.admin}); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("filter %q: %d %s", q, res.Status, res.Body)
		}
	}
	for name, body := range map[string]map[string]any{
		"upper":     {"tags": []string{"EU"}},
		"too long":  {"tags": []string{"a123456789012345678901234567890123"}},
		"duplicate": {"tags": []string{"eu", "eu"}},
		"17 tags":   {"tags": []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "p", "q"}},
		"no list":   {"tags": "eu"},
	} {
		if res := tag(w.d.NodeID, body); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	wantStatus(t, "null keeps", tag(w.d.NodeID, map[string]any{"tags": nil, "sftp_read_only": false}), http.StatusOK, "")
	if got := strs(w.node()["tags"]); !slices.Equal(got, []string{"eu", "ssd"}) {
		t.Fatalf("null changed the tags: %v", got)
	}
	wantStatus(t, "clear", tag(w.d.NodeID, map[string]any{"tags": []string{}}), http.StatusOK, "")
	if got := strs(w.node()["tags"]); len(got) != 0 {
		t.Fatalf("cleared tags: %v", got)
	}
}

func sortedIDs(ids ...string) []string {
	slices.Sort(ids)
	return ids
}

// AC-09 (D2, D37, D59, S-04): the NodeRuntimeReport is stored and served
// (null before); a locked field of a remote-settings-disabled node is 409
// remote_settings_disabled while other fields still change; an invalid
// report is dropped and the link stays up.
// AC: SPEC-0014 AC-09
func TestNodeRuntimeAndLockedFields(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	if n := w.node(); n["orphan_containers"] != nil || n["remote_settings_disabled"] != nil || n["io_weight_supported"] != nil {
		t.Fatalf("runtime fields before a report: %v", n)
	}
	report := &daemonv1.NodeRuntimeReport{RemoteSettingsDisabled: true, IoWeightSupported: true,
		LockedFields: []string{"memory_reserve_mib", "disk_overallocation_percent"},
		Orphans:      []*daemonv1.OrphanContainer{{ContainerId: "abc123", Name: "halvo-x", ServerId: "srv_unknown"}}}
	if err := w.process(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: report}}); err != nil {
		t.Fatal(err)
	}
	n := w.node()
	orphans, _ := n["orphan_containers"].([]any)
	if n["remote_settings_disabled"] != true || n["io_weight_supported"] != true || len(orphans) != 1 ||
		!slices.Equal(strs(n["remote_settings_locked_fields"]), []string{"disk_overallocation_percent", "memory_reserve_mib"}) {
		t.Fatalf("node runtime: %v", n)
	}
	wantStatus(t, "locked field", w.settings(map[string]any{"memory_reserve_mib": 2048}), http.StatusConflict, "remote_settings_disabled")
	wantStatus(t, "unchanged locked value", w.settings(map[string]any{"memory_reserve_mib": 1024}), http.StatusOK, "")
	wantStatus(t, "unlocked field", w.settings(map[string]any{"reserved_shared_cores": 2}), http.StatusOK, "")
	// An invalid report (unknown locked field) is dropped.
	bad := &daemonv1.NodeRuntimeReport{RemoteSettingsDisabled: false, LockedFields: []string{"sftp_read_only"}}
	if err := w.process(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: bad}}); err != nil {
		t.Fatalf("an invalid report closed the link: %v", err)
	}
	if w.node()["remote_settings_disabled"] != true {
		t.Fatal("an invalid report was stored")
	}
	// Enabled again: no locked field, the change goes through.
	if err := w.process(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: &daemonv1.NodeRuntimeReport{}}}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "unlocked again", w.settings(map[string]any{"memory_reserve_mib": 2048}), http.StatusOK, "")
}

// AC-09 (D1, D2, D23, D37, D63, S-04): the ServerRuntimeReport is served as
// crash_locked, last_crash (oom from last_oom), console_detached and
// io_weight_state; a report without a crash keeps the last crash; a report
// for another node's server changes nothing; a manual start clears the lock.
// AC: SPEC-0014 AC-09
func TestServerRuntimeReport(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})
	srv := w.server(id)
	if srv["crash_locked"] != false || srv["last_crash"] != nil || srv["io_weight_state"] != nil || srv["console_detached"] != false || srv["node_outdated"] != false {
		t.Fatalf("before a report: %v", srv)
	}
	at := w.p.Clock.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	send := func(r *daemonv1.ServerRuntimeReport) {
		t.Helper()
		if err := w.process(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ServerRuntime{ServerRuntime: r}}); err != nil {
			t.Fatal(err)
		}
	}
	send(&daemonv1.ServerRuntimeReport{ServerId: id, CrashLocked: true, LastCrashAt: timestamppb.New(at), LastExitCode: 137, LastOom: true,
		RestartDecision: daemonv1.RestartDecision_RESTART_DECISION_CRASH_LOCKED, ConsoleDetached: true,
		IoWeightState: daemonv1.IoWeightState_IO_WEIGHT_STATE_UNSUPPORTED})
	srv = w.server(id)
	crash, _ := srv["last_crash"].(map[string]any)
	if srv["crash_locked"] != true || srv["console_detached"] != true || srv["io_weight_state"] != "unsupported" ||
		crash["exit_code"] != float64(137) || crash["oom"] != true || crash["decision"] != "crash_locked" || crash["at"] != at.Format(time.RFC3339) {
		t.Fatalf("after a crash report: %v", srv)
	}
	// No crash fields: the last crash stays.
	send(&daemonv1.ServerRuntimeReport{ServerId: id, CrashLocked: true})
	if srv = w.server(id); srv["last_crash"] == nil || srv["console_detached"] != false || srv["io_weight_state"] != nil {
		t.Fatalf("a report without a crash: %v", srv)
	}
	// Another node's server: dropped.
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	if _, err := w.p.App.NodeLink.Process(context.Background(), other.NodeID, int64(other.Epoch), //nolint:gosec // epoch ≥ 1
		&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ServerRuntime{ServerRuntime: &daemonv1.ServerRuntimeReport{ServerId: id}}}); err != nil {
		t.Fatal(err)
	}
	if w.server(id)["crash_locked"] != true {
		t.Fatal("another node's report changed the server")
	}
	// Crash fields without a crash time are ignored; a crash time with a
	// decision that is not a crash's makes the report invalid (dropped).
	send(&daemonv1.ServerRuntimeReport{ServerId: id, CrashLocked: true, LastExitCode: 1, RestartDecision: daemonv1.RestartDecision_RESTART_DECISION_RESTARTED})
	if srv := w.server(id); srv["crash_locked"] != true || srv["last_crash"].(map[string]any)["exit_code"] != float64(137) {
		t.Fatalf("crash fields without a time: %v", srv)
	}
	send(&daemonv1.ServerRuntimeReport{ServerId: id, LastCrashAt: timestamppb.New(at), RestartDecision: daemonv1.RestartDecision_RESTART_DECISION_NOT_A_CRASH})
	if w.server(id)["crash_locked"] != true {
		t.Fatal("an invalid report was stored")
	}
	// A manual start clears the lock.
	w.exec("UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1", id)
	start := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + id + "/power", Cookie: w.admin, Body: map[string]string{"action": "start"}})
	wantStatus(t, "start", start, http.StatusAccepted, "")
	if w.server(id)["crash_locked"] != false {
		t.Fatal("a manual start kept the crash lock")
	}
}

// AC-09 (D1, D64; SPEC-0014 D67): a scheduled start of a crash-locked
// server is refused with crash_locked before anything is queued.
// AC: SPEC-0014 AC-09
func TestScheduledStartOfCrashLockedServer(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})
	w.exec("UPDATE servers.servers SET crash_locked = true, install_state = 'succeeded' WHERE id = $1", id)
	err := w.p.App.Servers.ScheduledPower(context.Background(), paneltest.Subject(w.root), id, "start", ids.New(ids.Command), func(pgx.Tx) error { return nil })
	if code := problem.CodeOf(err); code != "crash_locked" {
		t.Fatalf("scheduled start: %v", err)
	}
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM servers.commands WHERE server_id = $1 AND action = 'start'`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d start commands (%v)", n, err)
	}
}

// AC-09 (D57): the accepted node samples of the ResourceReports of the
// last hour are served oldest first with CPU usage and total memory;
// samples older than an hour fall out; an unknown node is 404.
// AC: SPEC-0014 AC-09
func TestNodeStats(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	stats := func() []map[string]any {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + w.d.NodeID + "/stats", Cookie: w.admin})
		wantStatus(t, "stats", res, http.StatusOK, "")
		var out struct {
			NodeID  string           `json:"node_id"`
			Samples []map[string]any `json:"samples"`
		}
		res.JSON(t, &out)
		if out.NodeID != w.d.NodeID {
			t.Fatalf("node_id %q", out.NodeID)
		}
		return out.Samples
	}
	if s := stats(); len(s) != 0 {
		t.Fatalf("samples before a report: %v", s)
	}
	for i := range 3 {
		now := w.p.Clock.Now()
		if err := w.process(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: &daemonv1.ResourceReport{
			SampledAt: timestamppb.New(now), Epoch: w.d.Epoch,
			Node: &daemonv1.NodeResources{CpuUsagePermille: uint32(100 * (i + 1)), MemoryTotalBytes: 8 << 30, MemoryAvailableBytes: 4 << 30,
				DataCapacityBytes: 100 << 30, DataFreeBytes: 50 << 30}}}}); err != nil {
			t.Fatal(err)
		}
		w.p.Clock.Advance(25 * time.Minute)
	}
	// Samples at t, t+25 min and t+50 min, read at t+75 min: the first is
	// older than the hour.
	s := stats()
	if len(s) != 2 || s[0]["cpu_usage_permille"] != float64(200) || s[1]["cpu_usage_permille"] != float64(300) || s[0]["memory_total_bytes"] != float64(8<<30) {
		t.Fatalf("samples: %v", s)
	}
	if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/node_00000000000000000000000000/stats", Cookie: w.admin}); res.Status != http.StatusNotFound {
		t.Fatalf("unknown node: %d %s", res.Status, res.Body)
	}
}

// AC-09 (D1, D23, D36, D49, D56, D58): crash policy and IO weight are
// stored, recorded and sent in the ServerSpec with the egg's file denylist
// and ini/xml/toml config files; an IO weight change of a running server
// sets restart_required io_weight. A v1.10 node keeps those capabilities
// and receives the legacy defaults for the TASK-0508 settings.
// AC: SPEC-0014 AC-09
func TestCrashPolicyIOWeightAndSpec(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	def := paneltest.EggDefinition()
	def.FileDenylist = []string{"*.jar", "!plugins/"}
	def.ConfigFiles = append(def.ConfigFiles, eggConfigFile("server.toml", "toml"), eggConfigFile("game.ini", "ini"))
	egg := w.p.CreateEgg(w.root, def)
	id := w.mustCreate(map[string]any{"egg": "egg_id", "egg_id": egg.ID, "limits": limits(512, 50, 256), "skip_install": true})
	admin := func() map[string]any {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + id, Cookie: w.admin})
		wantStatus(t, "admin server", res, http.StatusOK, "")
		var m map[string]any
		res.JSON(t, &m)
		return m
	}
	a := admin()
	if cp, _ := a["crash_policy"].(map[string]any); cp["enabled"] != true || cp["clean_exit_is_crash"] != true || a["io_weight"] != float64(500) {
		t.Fatalf("defaults: %v %v", a["crash_policy"], a["io_weight"])
	}
	gen := w.gen(id)
	res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + id + "/details", Cookie: w.admin,
		Body: map[string]any{"crash_policy": map[string]bool{"enabled": false, "clean_exit_is_crash": true}}})
	wantStatus(t, "details", res, http.StatusOK, "")
	var details map[string]any
	res.JSON(t, &details)
	if cp, _ := details["crash_policy"].(map[string]any); cp["enabled"] != false {
		t.Fatalf("details result %v", details)
	}
	// The change reaches the node in the background (SPEC-0017 D2) and leaves the
	// generation to the resources update that follows it here.
	var marked bool
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT spec_sync_pending FROM servers.servers WHERE id = $1`, id).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if !marked || w.gen(id) != gen {
		t.Fatalf("marked %v, generation %d after %d", marked, w.gen(id), gen)
	}
	if ev := activitytest.Events(t, w.p.Pool, genactivity.AdminServerDetails); len(ev) != 1 || !slices.Equal(strs(ev[0].Properties["changed"]), []string{"crash_policy"}) {
		t.Fatalf("details events %+v", ev)
	}
	for name, body := range map[string]map[string]any{
		"missing member": {"crash_policy": map[string]bool{"enabled": true}},
		"not bool":       {"crash_policy": map[string]any{"enabled": "yes", "clean_exit_is_crash": true}},
	} {
		if res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + id + "/details", Cookie: w.admin, Body: body}); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	// IO weight: bounds, then a change of a running server.
	for _, bad := range []int{9, 1001} {
		wantStatus(t, "io weight bounds", w.update(id, map[string]any{"io_weight": bad}), http.StatusUnprocessableEntity, "validation_failed")
	}
	up := w.update(id, map[string]any{"io_weight": 800})
	wantStatus(t, "io weight", up, http.StatusAccepted, "")
	w.succeed(up, &daemonv1.ResourceUpdateOutcome{Applied: running(id, 512, 50, daemonv1.CpuMode_CPU_MODE_SHARED)})
	srv := w.server(id)
	if !slices.Equal(strs(srv["restart_required_fields"]), []string{"io_weight"}) || srv["restart_required"] != true || srv["io_weight_state"] != "pending" {
		t.Fatalf("after the IO weight update: %v %v %v", srv["restart_required_fields"], srv["restart_required"], srv["io_weight_state"])
	}
	if admin()["io_weight"] != float64(800) {
		t.Fatal("io_weight not stored")
	}
	if ev := activitytest.Events(t, w.p.Pool, genactivity.AdminServerResources); len(ev) != 1 || !slices.Equal(strs(ev[0].Properties["changed"]), []string{"io_weight"}) {
		t.Fatalf("resources events %+v", ev)
	}
	// The current spec carries all of it.
	get := func() *daemonv1.ServerSpec {
		t.Helper()
		r, err := w.d.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: id})
		if err != nil {
			t.Fatal(err)
		}
		return r.GetServer()
	}
	spec := get()
	parsers := map[string]daemonv1.ConfigParser{}
	for _, f := range spec.GetConfigFiles() {
		parsers[f.GetPath()] = f.GetParser()
	}
	if spec.GetCrashPolicy().GetEnabled() || !spec.GetCrashPolicy().GetCleanExitIsCrash() || spec.GetIoWeight() != 800 ||
		!slices.Equal(spec.GetFileDenylist(), []string{"*.jar", "!plugins/"}) ||
		parsers["server.toml"] != daemonv1.ConfigParser_CONFIG_PARSER_TOML || parsers["game.ini"] != daemonv1.ConfigParser_CONFIG_PARSER_INI {
		t.Fatalf("current spec: %v", spec)
	}
	// The preceding minor keeps the v1.10 features and a usable PID limit.
	w.d.Contract = "v1.10"
	w.d.MustHello(t)
	legacy := get()
	// Without an override a current node inherits its own PID default
	// (TASK-0534); a v1.10 node does not know that and gets the number.
	if spec.GetLimits().GetPids() != 0 {
		t.Fatalf("PIDs %d in the current spec, want the node default", spec.GetLimits().GetPids())
	}
	spec.Limits.Pids = 512
	// Nor does it know the crash settings and the autostart of v1.13.
	spec.CrashPolicy.LockSeconds, spec.CrashPolicy.ExcerptLines, spec.Autostart = nil, nil, nil
	if !proto.Equal(legacy, spec) {
		t.Fatalf("v1.10 wire spec lost known fields or legacy PIDs: %v\nwant %v", legacy, spec)
	}
	if w.server(id)["node_outdated"] != false {
		t.Fatal("a v1.10 node must keep its file and install features enabled")
	}
}

// AC-09 (D67(1)): NodeSettings.pull_disabled follows files.pull_enabled;
// a change bumps the node's settings revision; a v1.10 node still gets it.
// AC: SPEC-0014 AC-09
func TestPullDisabledSetting(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	ctx := context.Background()
	snap, err := w.p.App.NodeSettings.Snapshot(ctx, w.d.NodeID)
	if err != nil || snap.Settings.GetPullDisabled() {
		t.Fatalf("default: %v %v", snap.Settings, err)
	}
	sudo := w.p.SudoLogin(w.root)
	res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: sudo,
		Body: map[string]any{"values": map[string]any{"files.pull_enabled": false}}})
	if res.Status != http.StatusOK {
		t.Fatalf("settings: %d %s", res.Status, res.Body)
	}
	next, err := w.p.App.NodeSettings.Snapshot(ctx, w.d.NodeID)
	if err != nil || !next.Settings.GetPullDisabled() || next.Revision <= snap.Revision {
		t.Fatalf("after disabling: %v rev %d → %d (%v)", next.Settings, snap.Revision, next.Revision, err)
	}
	w.d.Contract = "v1.10"
	hello := w.d.MustHello(t)
	if !hello.GetNodeSettings().GetPullDisabled() {
		t.Fatal("a v1.10 Hello lost pull_disabled")
	}
}

// files.editor_max_bytes reaches a connected node as a push and every other
// v1.13 node with its next Hello; a node below v1.13 gets the rest of the
// snapshot without it. The default is not sent, so a reset takes it back.
//
// Task: TASK-0691 AC-01 AC-02
func TestEditorMaxBytesReachesTheNodes(t *testing.T) {
	w := newRW(t, nil, paneltest.Options{})
	ctx := context.Background()
	away, old := w.p.EnrollNode("away"), w.p.EnrollNode("old")
	old.Contract = "v1.12"
	for _, d := range []*paneltest.Daemon{w.d, away} {
		d.Contract = "v1.13"
	}
	hello := func(d *paneltest.Daemon) *daemonv1.NodeSettings { return d.MustHello(t).GetNodeSettings() }
	before := map[*paneltest.Daemon]uint64{}
	for _, d := range []*paneltest.Daemon{w.d, away, old} {
		s := hello(d)
		if s.EditorMaxBytes != nil {
			t.Fatalf("the default is sent: %v", s)
		}
		before[d] = s.GetSettingsRevision()
	}
	registry, ok := w.p.App.Registry.(*nodelink.MemRegistry)
	if !ok {
		t.Fatal("unexpected registry")
	}
	conn := registry.Attach(w.d.NodeID, 1)
	defer registry.Detach(conn)
	sudo := w.p.SudoLogin(w.root)
	set := func(value any) paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: sudo,
			Body: map[string]any{"values": map[string]any{"files.editor_max_bytes": value}}})
	}
	pushed := func() *daemonv1.NodeSettings {
		t.Helper()
		if err := w.p.App.NodeSettings.Sync(ctx); err != nil {
			t.Logf("other nodes are not connected: %v", err)
		}
		select {
		case cmd := <-conn.Out():
			return cmd.GetApplyNodeSettings().GetNodeSettings()
		default:
			t.Fatal("no push to the connected node")
			return nil
		}
	}
	for _, value := range []any{0, 16<<20 + 1, 1.5, "8 MiB"} {
		wantStatus(t, "out of bounds", set(value), http.StatusUnprocessableEntity, "setting_invalid")
	}

	wantStatus(t, "8 MiB", set(8<<20), http.StatusOK, "")
	if s := pushed(); s.GetEditorMaxBytes() != 8<<20 || s.GetSettingsRevision() <= before[w.d] {
		t.Errorf("push: %v", s)
	}
	if s := hello(away); s.GetEditorMaxBytes() != 8<<20 || s.GetSettingsRevision() <= before[away] {
		t.Errorf("next Hello: %v", s)
	}
	if s := hello(old); s.EditorMaxBytes != nil || s.GetSettingsRevision() <= before[old] {
		t.Errorf("a v1.12 node: %v", s)
	}

	wantStatus(t, "reset", set(nil), http.StatusOK, "")
	if s := pushed(); s == nil || s.EditorMaxBytes != nil {
		t.Errorf("push after the reset: %v", s)
	}
	if s := hello(away); s.EditorMaxBytes != nil {
		t.Errorf("Hello after the reset: %v", s)
	}
}

// AC-09 (D35): an egg whose import may have dropped ini, xml or toml config
// files (marked by 00101 for eggs imported before SPEC-0014) shows the
// parser_reimport warning; other eggs show none.
// AC: SPEC-0014 AC-09
func TestEggReimportWarning(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	egg := w.p.CreateEgg(w.root, paneltest.EggDefinition())
	warnings := func() []string {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/eggs/" + egg.ID, Cookie: w.admin})
		wantStatus(t, "egg", res, http.StatusOK, "")
		var e map[string]any
		res.JSON(t, &e)
		if _, ok := e["import_warnings"]; !ok {
			t.Fatalf("no import_warnings: %v", e)
		}
		return strs(e["import_warnings"])
	}
	if got := warnings(); len(got) != 0 {
		t.Fatalf("a new egg: %v", got)
	}
	w.exec(`UPDATE eggs.eggs SET parser_reimport = true WHERE id = $1`, egg.ID)
	if got := warnings(); !slices.Equal(got, []string{"parser_reimport"}) {
		t.Fatalf("a marked egg: %v", got)
	}
}

// Review F1 (D49): an IO weight change reaches the daemon at the next plain
// start: the update's success bumps the generation above the daemon's
// merged spec (UpdateResources carries no IO weight), so the start command's
// generation makes the daemon pull the spec with the new weight; the state
// is pending until the node reports, also for an offline server.
func TestIOWeightReachesTheNextStart(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})
	w.exec("UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1", id)
	up := w.update(id, map[string]any{"io_weight": 200})
	wantStatus(t, "io weight", up, http.StatusAccepted, "")
	var newGen int64
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT new_generation FROM servers.resource_updates WHERE command_id = $1`, commandID(t, up)).Scan(&newGen); err != nil {
		t.Fatal(err)
	}
	w.succeed(up, nil)
	srv := w.server(id)
	if srv["io_weight_state"] != "pending" || srv["restart_required"] != false {
		t.Fatalf("offline server after the update: state %v restart %v", srv["io_weight_state"], srv["restart_required"])
	}
	if g := w.gen(id); g <= newGen {
		t.Fatalf("generation %d not above the update's new_generation %d", g, newGen)
	}
	start := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + id + "/power", Cookie: w.admin, Body: map[string]string{"action": "start"}})
	wantStatus(t, "start", start, http.StatusAccepted, "")
	var startGen int64
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT generation FROM servers.commands WHERE id = $1`, commandID(t, start)).Scan(&startGen); err != nil {
		t.Fatal(err)
	}
	if startGen <= newGen {
		t.Fatalf("start generation %d not above %d: the daemon would keep its merged spec with the old weight", startGen, newGen)
	}
	r, err := w.d.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: id})
	if err != nil || r.GetServer().GetIoWeight() != 200 || int64(r.GetServer().GetGeneration()) != startGen { //nolint:gosec // small
		t.Fatalf("spec at the start: %v %v", r.GetServer(), err)
	}
}

// Review F2 (D67): the scheduled crash-lock check is decided on the locked
// server row: a crash lock committed after the fast-path read (here inside
// the step's link, after the row lock) still refuses the start.
func TestScheduledStartCrashLockUnderTheRowLock(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(512, 50, 256)})
	w.exec("UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1", id)
	link := func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE servers.servers SET crash_locked = true WHERE id = $1`, id)
		return err
	}
	err := w.p.App.Servers.ScheduledPower(context.Background(), paneltest.Subject(w.root), id, "start", ids.New(ids.Command), link)
	if code := problem.CodeOf(err); code != "crash_locked" {
		t.Fatalf("scheduled start: %v", err)
	}
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM servers.commands WHERE server_id = $1 AND action = 'start'`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d start commands (%v)", n, err)
	}
}
