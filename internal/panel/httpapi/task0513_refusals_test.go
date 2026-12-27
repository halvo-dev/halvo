package httpapi_test

import (
	"bytes"
	"maps"
	"net/http"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The request fields TASK-0513 adds are refused, each with the field named and
// nothing stored, until their owner tasks read them (TASK-0535, TASK-0557 to
// TASK-0559). An admin must never believe that a server is locked, isolated or
// started in a way the panel does not apply. TASK-0513 adds no operation, so
// it has no 501 stub.
//
// Task: TASK-0513 AC-03
func TestTASK0513NewRequestFieldsAreRefused(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	cookie := p.Login(p.CreateUser("root", true))
	node := "/api/application/nodes/" + p.EnrollNode("node").NodeID
	nodeID := node[len("/api/application/nodes/"):]
	id, _ := p.CreateServer(cookie, nodeID, "")
	server := "/api/application/servers/" + id
	get := func(path string) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: cookie})
	}

	limits := map[string]int{"memory_mib": 128, "cpu_percent": 10, "disk_mib": 256}
	create := map[string]any{"name": "new", "node_id": nodeID, "egg": "halvo-test-server", "limits": limits}
	deploy := map[string]any{"name": "new", "deploy": map[string]any{"tags": []string{"eu"}}, "egg": "halvo-test-server", "limits": limits}
	startup := map[string]any{"expected_generation": 1}
	settings := map[string]any{"disk_overallocation_percent": 0, "memory_overallocation_percent": 0, "reserved_shared_cores": 1, "memory_reserve_mib": 1024}
	crash := map[string]any{"enabled": true, "clean_exit_is_crash": true, "lock_seconds": 60, "excerpt_lines": 2}

	type field struct {
		pointer string
		values  []any
	}
	for _, c := range []struct {
		name, method, path string
		body               map[string]any // valid without the field
		fields             []field
	}{
		{"create", http.MethodPost, "/api/application/servers", create, []field{
			{"/oom_killer", []any{true, false}},
			{"/crash_overrides", []any{map[string]any{"lock_seconds": 0}}},
			{"/network_mode", []any{"bridge", "macvlan", "host", "custom"}},
			{"/network_name", []any{"games"}},
			{"/startup_command", []any{"./start.sh", nil}},
			{"/timezone", []any{"Europe/Berlin", nil}},
			{"/autostart", []any{true, false}},
		}},
		{"deploy", http.MethodPost, "/api/application/servers", deploy, []field{
			{"/deploy/port_ranges", []any{[]any{map[string]int{"start": 25565, "end": 25570}}}},
		}},
		{"details", http.MethodPatch, server + "/details", map[string]any{"name": "renamed"}, []field{
			{"/oom_killer", []any{true, false}},
			{"/crash_overrides", []any{map[string]any{"enabled": nil}, map[string]any{"lock_seconds": 0}}},
			{"/timezone", []any{"Europe/Berlin", nil}},
			{"/autostart", []any{true, false}},
			{"/crash_policy/lock_seconds", []any{60}},
			{"/crash_policy/excerpt_lines", []any{2}},
		}},
		{"startup", http.MethodPatch, server + "/startup", startup, []field{
			{"/network_mode", []any{"host", "custom", "Host", "none", "container:x"}},
			{"/network_name", []any{"games"}},
			{"/startup_command", []any{"./start.sh", nil}},
			{"/skip_install", []any{true, false}},
		}},
		{"node settings", http.MethodPatch, node, settings, []field{
			{"/crash_defaults", []any{crash, nil}},
			{"/default_network", []any{map[string]any{"mode": "bridge"}, map[string]any{"mode": "host"}, nil}},
		}},
	} {
		before, nodeBefore, serverBefore := p.Snapshot(), get(node), get(server)
		for _, f := range c.fields {
			for _, value := range f.values {
				body := maps.Clone(c.body)
				switch f.pointer {
				case "/deploy/port_ranges":
					body["deploy"] = map[string]any{"tags": []string{"eu"}, "port_ranges": value}
				case "/crash_policy/lock_seconds", "/crash_policy/excerpt_lines":
					body["crash_policy"] = map[string]any{"enabled": false, "clean_exit_is_crash": true, f.pointer[len("/crash_policy/"):]: value}
				default:
					body[f.pointer[1:]] = value
				}
				got := p.Do(paneltest.Request{Method: c.method, Path: c.path, Cookie: cookie, Body: body})
				if !refusesField(got, f.pointer) {
					t.Errorf("%s %s = %v: %d %s, want 422 validation_failed for the field", c.name, f.pointer, value, got.Status, got.Body)
				}
			}
		}
		if p.Snapshot() != before || !bytes.Equal(get(node).Body, nodeBefore.Body) || !bytes.Equal(get(server).Body, serverBefore.Body) {
			t.Errorf("%s: a refused request changed something", c.name)
		}
	}

	// Without the new field the same requests pass; startup comes first, because
	// a change of the details raises the generation.
	startup["network_mode"] = "bridge"
	for _, r := range []paneltest.Request{
		{Method: http.MethodPatch, Path: server + "/startup", Body: startup},
		{Method: http.MethodPatch, Path: server + "/details", Body: map[string]any{"name": "renamed", "crash_policy": map[string]any{"enabled": false, "clean_exit_is_crash": true}}},
		{Method: http.MethodPost, Path: "/api/application/servers", Body: create},
		{Method: http.MethodPatch, Path: node, Body: settings},
	} {
		r.Cookie = cookie
		if got := p.Do(r); got.Status != http.StatusOK && got.Status != http.StatusCreated {
			t.Errorf("%s %s without a new field: %d %s", r.Method, r.Path, got.Status, got.Body)
		}
	}
}
