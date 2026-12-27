package http_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

var profileFields = []string{"description", "public", "sftp_alias", "cpu_capacity_percent", "cpu_overallocation_percent"}

func wantProfile(t *testing.T, res paneltest.Response, status int, want ...any) {
	t.Helper()
	if res.Status != status {
		t.Fatalf("status %d, want %d: %s", res.Status, status, res.Body)
	}
	var node map[string]any
	res.JSON(t, &node)
	if inner, ok := node["node"].(map[string]any); ok {
		node = inner
	}
	got := make([]any, 0, len(want))
	for _, name := range profileFields {
		got = append(got, node[name])
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v = %v, want %v", profileFields, got, want)
	}
}

// The operator's fields of a node are stored at create and by PATCH,
// returned, cleared by null and never pushed to the node.
//
// Task: TASK-0536 AC-01
func TestNodeProfile(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	create := func(name string, fields map[string]any) paneltest.Response {
		body := map[string]any{"name": name, "public_url": "http://127.0.0.1:8443"}
		for k, v := range fields {
			body[k] = v
		}
		return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: admin, Body: body})
	}
	wantProfile(t, create("plain", nil), http.StatusCreated, nil, true, nil, 0.0, 0.0)
	wantProfile(t, create("nulls", map[string]any{"description": nil, "sftp_alias": nil}), http.StatusCreated, nil, true, nil, 0.0, 0.0)
	full := create("full", map[string]any{"description": "Rack 7 – Süd", "public": false, "sftp_alias": "2001:DB8::7", "cpu_capacity_percent": 25600, "cpu_overallocation_percent": 1000})
	wantProfile(t, full, http.StatusCreated, "Rack 7 – Süd", false, "2001:db8::7", 25600.0, 1000.0)
	var created nodeCreated
	full.JSON(t, &created)
	path := "/api/application/nodes/" + created.Node.ID
	get := func() paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: admin})
	}
	wantProfile(t, get(), http.StatusOK, "Rack 7 – Süd", false, "2001:db8::7", 25600.0, 1000.0)
	var list struct {
		Data []json.RawMessage `json:"data"`
	}
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes", Cookie: admin})
	if res.JSON(t, &list); len(list.Data) != 3 {
		t.Fatalf("node list: %s", res.Body)
	}
	wantProfile(t, paneltest.Response{Status: res.Status, Body: list.Data[len(list.Data)-1]}, http.StatusOK, "Rack 7 – Süd", false, "2001:db8::7", 25600.0, 1000.0)

	patch := func(fields map[string]any) paneltest.Response {
		body := map[string]any{"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": nil}
		for k, v := range fields {
			body[k] = v
		}
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: path, Cookie: admin, Body: body})
	}
	revision := func() (rev int64) {
		t.Helper()
		if err := p.Pool.QueryRow(t.Context(), `SELECT settings_revision FROM infra.nodes WHERE id = $1`, created.Node.ID).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	before := revision()
	wantProfile(t, patch(map[string]any{"public": true}), http.StatusOK, "Rack 7 – Süd", true, "2001:db8::7", 25600.0, 1000.0)
	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.Prop("changed", []string{"public"}))
	wantProfile(t, patch(map[string]any{"description": nil, "sftp_alias": nil, "cpu_capacity_percent": 0, "cpu_overallocation_percent": 0}), http.StatusOK, nil, true, nil, 0.0, 0.0)
	wantProfile(t, patch(map[string]any{"description": ""}), http.StatusOK, nil, true, nil, 0.0, 0.0)
	if n := len(activitytest.Events(t, p.Pool, genactivity.AdminNodeUpdate)); n != 2 {
		t.Fatalf("%d update events, want 2: an unchanged value records nothing", n)
	}
	if got := revision(); got != before {
		t.Fatalf("settings revision %d → %d; these fields are not sent to the node", before, got)
	}

	for name, values := range map[string][]any{
		"description":                {strings.Repeat("x", 501), "a\nb", "a\u0085b", 1},
		"public":                     {nil, "true", 1},
		"sftp_alias":                 {"", "a b", "sftp.example.test:22", strings.Repeat("a", 254), 1},
		"cpu_capacity_percent":       {nil, -1, 25601, 1.5, "1"},
		"cpu_overallocation_percent": {nil, -1, 1001},
	} {
		for _, v := range values {
			for what, res := range map[string]paneltest.Response{"create": create("bad", map[string]any{name: v}), "update": patch(map[string]any{name: v, "disk_overallocation_percent": 7})} {
				if res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), "/"+name) {
					t.Errorf("%s with %s %v: %d %s", what, name, v, res.Status, res.Body)
				}
			}
		}
	}
	wantProfile(t, get(), http.StatusOK, nil, true, nil, 0.0, 0.0)
	if res := patch(nil); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("empty update: %d %s", res.Status, res.Body)
	}
}
