package servers_test

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
)

// newLifecycleWorld is a lifecycle world whose node runs NodeLink v1.13.
func newLifecycleWorld(t *testing.T) *lw {
	t.Helper()
	w := newLW(t)
	w.d.Contract = "v1.13"
	w.d.MustHello(t)
	return w
}

// sources names the owner of each crash value, in the order of crash.
func sources(enabled, clean, lock, lines string) map[string]any {
	return map[string]any{"enabled": enabled, "clean_exit_is_crash": clean, "lock_seconds": lock, "excerpt_lines": lines}
}

// wantLifecycle asserts the settings in the admin read and in the spec.
func (w *lw) wantLifecycle(what, srv string, policy, from map[string]any, tz any, autostart bool) {
	w.t.Helper()
	a := w.adminServer(srv)
	number := func(m any) string { return fmt.Sprint(m) }
	if number(a["crash_policy"]) != number(policy) || !reflect.DeepEqual(a["crash_policy_sources"], from) || a["timezone"] != tz || a["autostart"] != autostart {
		w.t.Errorf("%s: the admin read has %v %v %v %v", what, a["crash_policy"], a["crash_policy_sources"], a["timezone"], a["autostart"])
	}
	spec := w.spec(srv)
	p := spec.GetCrashPolicy()
	got := crash(p.GetEnabled(), p.GetCleanExitIsCrash(), int(p.GetLockSeconds()), int(p.GetExcerptLines()))
	if p.LockSeconds == nil || p.ExcerptLines == nil || !maps.Equal(got, policy) {
		w.t.Errorf("%s: the spec has %v, want %v", what, p, policy)
	}
	want, _ := tz.(string)
	if (spec.Timezone != nil) != (tz != nil) || spec.GetTimezone() != want || spec.Autostart == nil || spec.GetAutostart() != autostart {
		w.t.Errorf("%s: the spec has the time zone %v and autostart %v", what, spec.Timezone, spec.Autostart)
	}
}

// Every lifecycle setting is stored at create and on change, read back with
// the origin of each crash value and sent complete in the spec. Without an own
// value the node's defaults apply, also when they change later, and null goes
// back to them (SPEC-0017 D2).
//
// Task: TASK-0535 AC-02
func TestLifecycleSettings(t *testing.T) {
	w := newLifecycleWorld(t)
	const node, server = "node", "server"
	plain := w.ownedServer(nil)
	w.wantLifecycle("defaults", plain, crash(true, true, 60, 2), sources(node, node, node, node), nil, true)
	oom := func(srv string) [2]any {
		admin, _ := w.adminServer(srv)["server"].(map[string]any)
		return [2]any{admin["oom_killer"], w.server(srv)["oom_killer"]}
	}
	if oom(plain) != [2]any{true, true} {
		t.Error("a new server does not restart after an out-of-memory kill")
	}
	srv := w.ownedServer(map[string]any{"oom_killer": false, "timezone": "Europe/Berlin", "autostart": false,
		"crash_overrides": map[string]any{"enabled": true, "lock_seconds": 0, "excerpt_lines": nil}})
	w.wantLifecycle("created", srv, crash(true, true, 0, 2), sources(server, node, server, node), "Europe/Berlin", false)
	if oom(srv) != [2]any{false, false} {
		t.Error("the OOM setting of the create is lost")
	}

	w.setCrashDefaults(crash(false, false, 120, 50))
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminNodeUpdate, activitytest.HasSubject("node", w.d.NodeID), activitytest.Props(map[string]any{"changed": []string{"crash_defaults"}}))
	settings, _ := w.node()["settings"].(map[string]any)
	if got := fmt.Sprint(settings["crash_defaults"]); got != fmt.Sprint(crash(false, false, 120, 50)) {
		t.Errorf("the node has %v", got)
	}
	w.wantLifecycle("new defaults", plain, crash(false, false, 120, 50), sources(node, node, node, node), nil, true)
	w.wantLifecycle("new defaults and own values", srv, crash(true, false, 0, 50), sources(server, node, server, node), "Europe/Berlin", false)

	changed := func(what string, body map[string]any, fields ...string) {
		t.Helper()
		since := activitytest.After(activitytest.LastID(t, w.p.Pool))
		res := w.details(srv, body)
		okStatus(t, what, res, http.StatusOK)
		var got map[string]any
		res.JSON(t, &got)
		a := w.adminServer(srv)
		a["oom_killer"] = oom(srv)[0]
		for _, k := range []string{"crash_policy", "crash_policy_sources", "oom_killer", "timezone", "autostart"} {
			if v, present := got[k]; !present || !reflect.DeepEqual(v, a[k]) {
				t.Errorf("%s: the result has %s %v, the admin read %v", what, k, v, a[k])
			}
		}
		if len(fields) == 0 {
			activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminServerDetails, since)
			return
		}
		activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerDetails, since, activitytest.Server(srv), activitytest.Props(map[string]any{"changed": fields}))
	}
	changed("overrides", map[string]any{"crash_overrides": map[string]any{"enabled": nil, "excerpt_lines": 7}}, "crash_overrides")
	w.wantLifecycle("overrides", srv, crash(false, false, 0, 7), sources(node, node, server, server), "Europe/Berlin", false)
	// The complete policy as it was read: the same values, now its own.
	changed("crash_policy", map[string]any{"crash_policy": crash(false, false, 0, 7)}, "crash_policy")
	w.wantLifecycle("crash_policy", srv, crash(false, false, 0, 7), sources(server, server, server, server), "Europe/Berlin", false)
	changed("the same again", map[string]any{"crash_policy": crash(false, false, 0, 7), "timezone": "Europe/Berlin", "autostart": false, "oom_killer": false})
	changed("the rest", map[string]any{"timezone": "Etc/GMT+5", "autostart": true, "oom_killer": true}, "oom_killer", "timezone", "autostart")
	w.wantLifecycle("the rest", srv, crash(false, false, 0, 7), sources(server, server, server, server), "Etc/GMT+5", true)
	changed("all back", map[string]any{"timezone": nil, "crash_overrides": map[string]any{"enabled": nil, "clean_exit_is_crash": nil, "lock_seconds": nil, "excerpt_lines": nil}},
		"crash_overrides", "timezone")
	w.wantLifecycle("all back", srv, crash(false, false, 120, 50), sources(node, node, node, node), nil, true)
	// The setting of one server is not that of another.
	w.wantLifecycle("another server", plain, crash(false, false, 120, 50), sources(node, node, node, node), nil, true)
}

// oom_killer is panel data: no value of it changes what a node receives, and
// no message of NodeLink has a field for it (SPEC-0017 D1).
//
// Task: TASK-0535 AC-02
func TestOOMSettingNeverReachesTheNode(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	before, gen, cmds := w.spec(srv), w.gen(srv), w.count(`SELECT count(*) FROM servers.commands`)
	for _, on := range []bool{false, true} {
		okStatus(t, "OOM setting", w.details(srv, map[string]any{"oom_killer": on}), http.StatusOK)
		if w.server(srv)["oom_killer"] != on {
			t.Errorf("oom_killer %v is not stored", on)
		}
		if after := w.spec(srv); !proto.Equal(before, after) || w.gen(srv) != gen || w.count(`SELECT count(*) FROM servers.commands`) != cmds || w.flagged(srv) {
			t.Errorf("oom_killer %v reached the node: %v", on, after)
		}
	}
	fields := before.ProtoReflect().Descriptor().Fields()
	for i := range fields.Len() {
		if strings.Contains(string(fields.Get(i).Name()), "oom") {
			t.Errorf("the spec has the field %s", fields.Get(i).Name())
		}
	}
}

// A value outside the contract is refused at its own field, and nothing of the
// request is stored.
//
// Task: TASK-0535 AC-02
func TestLifecycleSettingsAreValidated(t *testing.T) {
	w := newLifecycleWorld(t)
	srv := w.ownedServer(map[string]any{"crash_overrides": map[string]any{"lock_seconds": 90}})
	before, gen, shown := fmt.Sprint(w.adminServer(srv)), w.gen(srv), w.config(srv)
	over := func(k string, v any) map[string]any { return map[string]any{"crash_overrides": map[string]any{k: v}} }
	both := map[string]map[string]any{
		"/crash_overrides":                     {"crash_overrides": map[string]any{}},
		"/crash_overrides/enabled":             over("enabled", "yes"),
		"/crash_overrides/clean_exit_is_crash": over("clean_exit_is_crash", 1),
		"/crash_overrides/lock_seconds":        over("lock_seconds", 3601),
		"/crash_overrides/excerpt_lines":       over("excerpt_lines", 51),
		"/crash_overrides/other":               over("other", true),
		"/oom_killer":                          {"oom_killer": nil},
		"/autostart":                           {"autostart": "no"},
		"/timezone":                            {"timezone": "../../etc/passwd"},
	}
	type refusal struct {
		what, pointer string
		body          map[string]any
	}
	detailsOnly := []refusal{
		{"negative lock", "/crash_overrides/lock_seconds", over("lock_seconds", -1)},
		{"fraction", "/crash_overrides/excerpt_lines", over("excerpt_lines", 1.5)},
		{"both kinds", "/crash_overrides", map[string]any{"crash_policy": crash(true, true, 90, 2), "crash_overrides": map[string]any{"enabled": true}}},
		{"another lock than in force", "/crash_policy/lock_seconds", map[string]any{"crash_policy": crash(true, true, 60, 2)}},
		{"another excerpt than in force", "/crash_policy/excerpt_lines", map[string]any{"crash_policy": crash(true, true, 90, 3)}},
		{"unknown member", "/crash_policy/other", map[string]any{"crash_policy": map[string]any{"enabled": true, "clean_exit_is_crash": true, "other": 1}}},
	}
	for _, tz := range []any{"", "/Europe/Berlin", "Europe//Berlin", "Europe/Berlin/", "Europe/Ber lin", "a/b/c/d", "Europe/Berlin\nX=1", "Europe/..", "1/a", strings.Repeat("a", 65), 5} {
		detailsOnly = append(detailsOnly, refusal{fmt.Sprintf("time zone %v", tz), "/timezone", map[string]any{"timezone": tz}})
	}
	n := w.count(`SELECT count(*) FROM servers.servers`)
	for pointer, body := range both {
		res := w.createWith(nil, maps.Clone(body))
		wantStatus(t, "create with "+pointer, res, http.StatusUnprocessableEntity, "validation_failed")
		wantPointer(t, res, pointer)
		detailsOnly = append(detailsOnly, refusal{"details " + pointer, pointer, body})
	}
	if got := w.count(`SELECT count(*) FROM servers.servers`); got != n {
		t.Errorf("a refused create left %d servers", got-n)
	}
	for _, c := range detailsOnly {
		body := maps.Clone(c.body)
		body["name"] = "renamed"
		res := w.details(srv, body)
		wantStatus(t, c.what, res, http.StatusUnprocessableEntity, "validation_failed")
		wantPointer(t, res, c.pointer)
	}
	for _, tz := range []string{"UTC", "Etc/GMT-14", "America/Argentina/Buenos_Aires", "America/Port-au-Prince"} {
		okStatus(t, "time zone "+tz, w.details(srv, map[string]any{"timezone": tz}), http.StatusOK)
	}
	okStatus(t, "back", w.details(srv, map[string]any{"timezone": nil}), http.StatusOK)
	w.exec(`UPDATE servers.servers SET generation = $2, config_generation = $3 WHERE id = $1`, srv, gen, shown)
	if got := fmt.Sprint(w.adminServer(srv)); got != before {
		t.Errorf("a refused change is stored:\n%s\n%s", before, got)
	}
	for name, body := range map[string]map[string]any{
		"missing member": {"enabled": true, "clean_exit_is_crash": true, "lock_seconds": 60},
		"null member":    {"enabled": nil, "clean_exit_is_crash": true, "lock_seconds": 60, "excerpt_lines": 2},
		"lock":           crash(true, true, 3601, 2),
		"excerpt":        crash(true, true, 60, 51),
		"unknown member": {"enabled": true, "clean_exit_is_crash": true, "lock_seconds": 60, "excerpt_lines": 2, "x": 1},
	} {
		wantStatus(t, "crash defaults, "+name, w.settings(map[string]any{"crash_defaults": body}), http.StatusUnprocessableEntity, "validation_failed")
	}
	okStatus(t, "null keeps the defaults", w.settings(map[string]any{"crash_defaults": nil, "tags": []string{}}), http.StatusOK)
	if w.count(`SELECT count(*) FROM infra.nodes WHERE crash_default_lock_seconds IS DISTINCT FROM NULL AND crash_default_lock_seconds <> 60`) != 0 {
		t.Error("refused crash defaults are stored")
	}
}

// A node on v1.12 knows neither a time zone nor autostart, and its lock window
// and excerpt are fixed. Such a value is refused and not stored; what the node
// does anyway, and what it has known since v1.9, stays possible.
//
// Task: TASK-0535 AC-02
func TestLifecycleSettingsNeedACurrentNode(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.d.Contract = "v1.12"
	w.d.MustHello(t)
	srv := w.ownedServer(nil)
	before, n := fmt.Sprint(w.adminServer(srv)), w.count(`SELECT count(*) FROM servers.servers`)
	for _, body := range []map[string]any{
		{"timezone": "Europe/Berlin"},
		{"autostart": false},
		{"crash_overrides": map[string]any{"lock_seconds": 0}},
		{"crash_overrides": map[string]any{"excerpt_lines": 3}},
	} {
		outdatedReason(t, fmt.Sprintf("create with %v", body), w.createWith(nil, maps.Clone(body)))
		outdatedReason(t, fmt.Sprintf("change of %v", body), w.details(srv, with(body, map[string]any{"name": "renamed"})))
	}
	for _, c := range []map[string]any{crash(true, true, 61, 2), crash(false, true, 60, 0)} {
		outdatedReason(t, "crash defaults", w.settings(map[string]any{"crash_defaults": c, "tags": []string{"eu"}}))
	}
	if got := fmt.Sprint(w.adminServer(srv)); got != before || w.count(`SELECT count(*) FROM servers.servers`) != n ||
		w.count(`SELECT count(*) FROM infra.node_tags`)+w.count(`SELECT count(*) FROM infra.nodes WHERE NOT crash_default_enabled`) != 0 {
		t.Errorf("a refused value is stored:\n%s\n%s", before, got)
	}

	other := w.ownedServer(map[string]any{"oom_killer": false, "timezone": nil, "autostart": true,
		"crash_overrides": map[string]any{"enabled": false, "clean_exit_is_crash": false, "lock_seconds": 60, "excerpt_lines": 2}})
	if p := w.spec(other).GetCrashPolicy(); p.GetEnabled() || p.GetCleanExitIsCrash() {
		t.Errorf("the node gets %v", p)
	}
	w.setCrashDefaults(crash(false, false, 60, 2))
	if p := w.spec(srv).GetCrashPolicy(); p.GetEnabled() || p.GetCleanExitIsCrash() {
		t.Errorf("the node gets %v, not its defaults", p)
	}
	// A setting that the node could carry out once never blocks another change.
	w.exec(`UPDATE servers.servers SET timezone = 'Europe/Berlin', autostart = false, crash_lock_seconds = 5 WHERE id = $1`, srv)
	okStatus(t, "another change", w.details(srv, map[string]any{"oom_killer": false, "timezone": "Europe/Berlin", "crash_overrides": map[string]any{"enabled": true}}), http.StatusOK)
	okStatus(t, "back to what the node does", w.details(srv, map[string]any{"timezone": nil, "autostart": true, "crash_overrides": map[string]any{"lock_seconds": nil}}), http.StatusOK)
}

// A server from before the crash defaults follows the node, except where its
// policy was switched off: only an admin can have done that.
//
// Task: TASK-0535 AC-02
func TestCrashPolicyOfAnOlderPanel(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.exec(`UPDATE servers.servers SET crash_policy_enabled = false, crash_clean_exit_is_crash = true WHERE id = $1`, srv)
	w.setCrashDefaults(crash(true, false, 60, 2))
	a := w.adminServer(srv)
	if fmt.Sprint(a["crash_policy"]) != fmt.Sprint(crash(false, false, 60, 2)) || !reflect.DeepEqual(a["crash_policy_sources"], sources("server", "node", "node", "node")) {
		t.Errorf("policy %v from %v", a["crash_policy"], a["crash_policy_sources"])
	}
}

// The settings are the admin's: neither the owner nor a subuser with every
// permission of the server reaches one of them, whichever way (S-01).
//
// Task: TASK-0535 AC-02
func TestLifecycleSettingsAreForAdmins(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	before := fmt.Sprint(w.adminServer(srv))
	for name, value := range map[string]any{"crash_policy": crash(false, true, 60, 2), "crash_overrides": map[string]any{"enabled": false},
		"oom_killer": false, "timezone": "UTC", "autostart": false, "startup_command": "./x", "skip_install": true,
		"network_mode": "host", "network_name": "games"} {
		body := map[string]any{name: value}
		wantStatus(t, "admin details, "+name, w.do(w.ownerSession, http.MethodPatch, w.adminPath(srv, "/details"), body), http.StatusForbidden, "forbidden")
		wantStatus(t, "admin startup, "+name, w.do(w.ownerSession, http.MethodPatch, w.adminPath(srv, "/startup"), body), http.StatusForbidden, "forbidden")
		for _, path := range []string{"/settings", "/startup"} {
			wantStatus(t, path+", "+name, w.do(w.ownerSession, http.MethodPatch, w.clientPath(srv, path), body), http.StatusUnprocessableEntity, "validation_failed")
		}
	}
	wantStatus(t, "crash defaults", w.do(w.ownerSession, http.MethodPatch, "/api/application/nodes/"+w.d.NodeID, map[string]any{"crash_defaults": crash(false, false, 60, 2)}), http.StatusForbidden, "forbidden")
	wantStatus(t, "default network", defaultNetwork(w.p, w.ownerSession, w.d.NodeID, "bridge", nil), http.StatusForbidden, "forbidden")
	if got := fmt.Sprint(w.adminServer(srv)); got != before {
		t.Errorf("changed:\n%s\n%s", before, got)
	}
}

// A deployment passes over a node that cannot carry out a setting, and says so
// when no other node is left.
//
// Task: TASK-0535 AC-02
func TestDeployPassesOverAnOutdatedNodeForLifecycleSettings(t *testing.T) {
	w := newDW(t)
	bigger := w.node("bigger, but outdated", 16384, []string{"eu"}, "192.0.2.1", "25565", "25566")
	current := w.node("current", 4096, []string{"eu"}, "192.0.2.2", "25565")
	bigger.Contract, current.Contract = "v1.12", "v1.12"
	bigger.MustHello(t)
	current.MustHello(t)
	body := with(deployBody("s", 512, map[string]any{"tags": []string{"eu"}}), map[string]any{"timezone": "UTC"})
	outdatedReason(t, "without a current node", w.create(w.admin, body))
	current.Contract = "v1.13"
	current.MustHello(t)
	res := w.create(w.admin, body)
	okStatus(t, "deploy", res, http.StatusCreated)
	var c created
	if res.JSON(t, &c); c.NodeID != current.NodeID {
		t.Fatalf("deployed to %s", c.NodeID)
	}
}

// A transfer takes the settings along: the target gets the policy with its own
// defaults, and a target that cannot carry out a setting is refused. The first
// start after the move loads the spec again, because the defaults of the target
// may have changed since it was prepared.
//
// Task: TASK-0535 AC-02
func TestTransferOfLifecycleSettings(t *testing.T) {
	w := newTW(t)
	w.dst.Contract = "v1.12"
	w.dst.MustHello(t)
	w.exec(`UPDATE servers.servers SET timezone = 'UTC', autostart = false, crash_lock_seconds = 5 WHERE id = $1`, w.srv)
	w.exec(`UPDATE infra.nodes SET crash_default_enabled = false, crash_default_excerpt_lines = 9 WHERE id = $1`, w.dst.NodeID)
	wantStatus(t, "outdated target", w.start(w.srv, nil), http.StatusServiceUnavailable, "transfer_target_unavailable")
	w.dst.Contract = "v1.13"
	w.dst.MustHello(t)
	stream := w.dst.Connect(t)
	id := w.mustStart()
	spec := w.deliver(stream, w.cmd(id, "prepare_command_id")).GetPrepareTransferIn().GetServerSpec()
	p := spec.GetCrashPolicy()
	if p.GetEnabled() || !p.GetCleanExitIsCrash() || p.GetLockSeconds() != 5 || p.GetExcerptLines() != 9 || spec.GetTimezone() != "UTC" || spec.GetAutostart() {
		t.Errorf("the target gets %v, time zone %q, autostart %v", p, spec.GetTimezone(), spec.GetAutostart())
	}
	gen := w.n(`SELECT generation FROM servers.servers WHERE id = $1`, w.srv)
	w.toVerified(id)
	w.advance(id)
	if w.nodeOf(w.srv) != w.dst.NodeID || w.n(`SELECT generation FROM servers.servers WHERE id = $1`, w.srv) <= gen {
		t.Errorf("on %s with generation %d after %d", w.nodeOf(w.srv), w.n(`SELECT generation FROM servers.servers WHERE id = $1`, w.srv), gen)
	}
}
