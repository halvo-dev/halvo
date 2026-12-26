package httpapi_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// task0512StubbedOperations are the TASK-0512 contract operations that
// answer 501 until their owner tasks implement them.
var task0512StubbedOperations = map[string]bool{
	"createNodeDiagnostics":           true, // TASK-0581
	"disableTelemetry":                true, // TASK-0543
	"downloadNodeDiagnostics":         true, // TASK-0581
	"enableTelemetry":                 true, // TASK-0543
	"getNodeDaemonSettings":           true, // TASK-0539
	"getNodeDiagnostics":              true, // TASK-0581
	"getNodeDiagnosticsUploadPreview": true, // TASK-0543
	"getNodeDockerDiskUsage":          true, // TASK-0581
	"getNodeImagePrune":               true, // TASK-0581
	"getPanelLogUploadPreview":        true, // TASK-0543
	"getTelemetryPreview":             true, // TASK-0543
	"startNodeDockerDiskUsage":        true, // TASK-0581
	"startNodeImagePrune":             true, // TASK-0581
	"updateNodeDaemonSettings":        true, // TASK-0539
	"uploadNodeDiagnostics":           true, // TASK-0543
	"uploadPanelLog":                  true, // TASK-0543
}

func (w *world) task0512StubRequests() map[string]func(string, paneltest.User) paneltest.Request {
	substitute := strings.NewReplacer("{node_id}", w.nodeID, "{date}", "2026-12-26")
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if task0512StubbedOperations[rule.OperationID] {
			requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
				return paneltest.Request{Method: rule.Method, Path: substitute.Replace(rule.Path), Cookie: cookie}
			}
		}
	}
	return requests
}

// Each stub answers 501 after the access decision of its class: no session,
// no sudo ticket and no root session are refused before it.
//
// Task: TASK-0512 AC-02 AC-03
func TestTASK0512StubsReachTheRouter(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	owner := p.CreateUser("owner", false)
	cookie, sudo, ownerSudo := p.Login(root), p.SudoLogin(root), p.SudoLogin(owner)
	w := &world{serverID: ids.New(ids.Server), nodeID: ids.New(ids.Node), owner: owner}
	requests := w.task0512StubRequests()
	if len(requests) != len(task0512StubbedOperations) {
		t.Fatalf("got %d stub routes, want %d", len(requests), len(task0512StubbedOperations))
	}
	want := func(t *testing.T, who string, got paneltest.Response, status int, code apierrors.Code) {
		t.Helper()
		if got.Status != status || got.Code() != string(code) || sessionCookie(got) != "" {
			t.Errorf("%s: %d %s, want %d %s without a cookie", who, got.Status, got.Body, status, code)
		}
	}
	for id, request := range requests {
		t.Run(id, func(t *testing.T) {
			want(t, "root with sudo", p.Do(request(sudo, root)), http.StatusNotImplemented, apierrors.NotImplemented)
			want(t, "anonymous", p.Do(request("", root)), http.StatusUnauthorized, apierrors.Unauthorized)
			switch class, _ := permissions.OperationClass(id); class {
			case permissions.ClassAuthTrust:
				want(t, "root without sudo", p.Do(request(cookie, root)), http.StatusForbidden, apierrors.SudoRequired)
				want(t, "user with sudo", p.Do(request(ownerSudo, owner)), http.StatusForbidden, apierrors.RootSessionRequired)
			case permissions.ClassAccountMutation:
				want(t, "root without sudo", p.Do(request(cookie, root)), http.StatusForbidden, apierrors.SudoRequired)
			case permissions.ClassApplication, permissions.ClassAccountRead:
				want(t, "root without sudo", p.Do(request(cookie, root)), http.StatusNotImplemented, apierrors.NotImplemented)
			default:
				t.Errorf("unexpected access class %s", class)
			}
		})
	}
}

// refusesField reports whether got is a 422 validation_failed that names the
// fields in this order, with the same code, and nothing else.
func refusesField(got paneltest.Response, pointers ...string) bool {
	var p struct {
		Errors []problem.FieldError `json:"errors"`
	}
	var want []problem.FieldError
	for _, pointer := range pointers {
		want = append(want, problem.Field(pointer, apierrors.ValidationFailed))
	}
	return got.Status == http.StatusUnprocessableEntity && got.Code() == string(apierrors.ValidationFailed) &&
		json.Unmarshal(got.Body, &p) == nil && slices.Equal(p.Errors, want)
}

// patchNodeSettings sends a settings update that is valid without field; an
// empty field leaves it out.
func patchNodeSettings(p *paneltest.Panel, path, cookie, field string, value any) paneltest.Response {
	body := map[string]any{"disk_overallocation_percent": 0, "memory_overallocation_percent": 0, "reserved_shared_cores": 1, "memory_reserve_mib": 1024}
	if field != "" {
		body[field] = value
	}
	return p.Do(paneltest.Request{Method: http.MethodPatch, Path: path, Cookie: cookie, Body: body})
}

// The panel still refuses every bridge_mtu, the new 0 (Docker's default)
// included, with the refusal of TASK-0534, until a later task implements the
// setting.
//
// Task: TASK-0512 AC-03
func TestTASK0512BridgeMTUIsStillRefused(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	cookie := p.Login(p.CreateUser("root", true))
	path := "/api/application/nodes/" + p.EnrollNode("node").NodeID
	if got := patchNodeSettings(p, path, cookie, "", nil); got.Status != http.StatusOK {
		t.Fatalf("without bridge_mtu: %d %s, want 200", got.Status, got.Body)
	}
	for _, mtu := range []int{0, 1, 1279, 1280, 65535} {
		got := patchNodeSettings(p, path, cookie, "bridge_mtu", mtu)
		if !refusesField(got, "/bridge_mtu") {
			t.Errorf("bridge_mtu %d: %d %s, want 422 validation_failed for the field", mtu, got.Status, got.Body)
		}
	}
}

// So does advertised_ips, whatever its value (TASK-0580).
//
// Task: TASK-0512 AC-03
func TestTASK0512AdvertisedIPsAreStillRefused(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	cookie := p.Login(p.CreateUser("root", true))
	path := "/api/application/nodes/" + p.EnrollNode("node").NodeID
	if got := patchNodeSettings(p, path, cookie, "", nil); got.Status != http.StatusOK {
		t.Fatalf("without advertised_ips: %d %s, want 200", got.Status, got.Body)
	}
	for _, ips := range [][]string{{}, {"203.0.113.7"}} {
		got := patchNodeSettings(p, path, cookie, "advertised_ips", ips)
		if !refusesField(got, "/advertised_ips") {
			t.Errorf("advertised_ips %v: %d %s, want 422 validation_failed for the field", ips, got.Status, got.Body)
		}
	}
}

// Every change of an integrations.* setting is refused with 422, one field
// error per key, and nothing of the update is saved: nothing checks the target
// URLs before the integrations exist. The root-only rule still comes first.
//
// Task: TASK-0512 AC-02 AC-03
func TestTASK0512IntegrationSettings(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie, sudo := p.Login(root), p.SudoLogin(root)
	patch := func(cookie string, values map[string]any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: cookie, Body: map[string]any{"values": values}})
	}
	list := func() paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/settings", Cookie: cookie})
	}
	before := list()

	// One valid value per key, in the order of the field errors.
	set := []struct {
		key   string
		value any
	}{
		{"integrations.paste.allow_private_network", true},
		{"integrations.paste.enabled", true},
		{"integrations.paste.preset", "custom"},
		{"integrations.paste.token", "secret-value"},
		{"integrations.paste.url", "https://paste.example.com"},
		{"integrations.telemetry.allow_private_network", true},
		{"integrations.telemetry.enabled", true},
		{"integrations.telemetry.preset", "custom"},
		{"integrations.telemetry.url", "https://telemetry.example.com"},
	}
	all, cleared, pointers := map[string]any{}, map[string]any{}, []string(nil)
	for _, s := range set {
		all[s.key], cleared[s.key], pointers = s.value, nil, append(pointers, "/values/"+s.key)
	}
	for _, s := range set {
		pointer := "/values/" + s.key
		if got := patch(cookie, map[string]any{s.key: s.value}); got.Status != http.StatusForbidden || got.Code() != string(apierrors.SudoRequired) {
			t.Errorf("%s without sudo: %d %s, want sudo_required", s.key, got.Status, got.Body)
		}
		for name, values := range map[string]map[string]any{
			"set":   {s.key: s.value},
			"clear": {s.key: nil},
			"mixed": {s.key: s.value, "app.name": "Renamed"},
		} {
			if got := patch(sudo, values); !refusesField(got, pointer) {
				t.Errorf("%s %s: %d %s, want 422 validation_failed for the key", name, s.key, got.Status, got.Body)
			}
		}
	}
	for name, values := range map[string]map[string]any{"set": all, "clear": cleared} {
		if got := patch(sudo, values); !refusesField(got, pointers...) {
			t.Errorf("%s all: %d %s, want one field error per key", name, got.Status, got.Body)
		}
	}
	for _, url := range []string{"http://169.254.169.254/latest", "file:///etc/passwd", ""} {
		for _, key := range []string{"integrations.paste.url", "integrations.telemetry.url"} {
			if got := patch(sudo, map[string]any{key: url}); !refusesField(got, "/values/"+key) {
				t.Errorf("%s = %q: %d %s, want 422 validation_failed", key, url, got.Status, got.Body)
			}
		}
	}

	after := list()
	if after.Status != http.StatusOK || !bytes.Equal(before.Body, after.Body) {
		t.Errorf("a refused update changed the settings:\nbefore %s\nafter  %s", before.Body, after.Body)
	}
	var body struct {
		Data []struct {
			Key      string `json:"key"`
			Source   string `json:"source"`
			RootOnly bool   `json:"root_only"`
		} `json:"data"`
	}
	after.JSON(t, &body)
	var keys []string
	for _, s := range body.Data {
		if strings.HasPrefix(s.Key, "integrations.") {
			keys = append(keys, "/values/"+s.Key)
			if !s.RootOnly || s.Source != "default" {
				t.Errorf("%s: root_only %t, source %s; want a root-only key at its default", s.Key, s.RootOnly, s.Source)
			}
		}
	}
	slices.Sort(keys)
	if !slices.Equal(keys, pointers) {
		t.Errorf("integration settings = %v, the test covers %v", keys, pointers)
	}
	// The refusal is about these keys only.
	if got := patch(sudo, map[string]any{"app.name": "Renamed"}); got.Status != http.StatusOK {
		t.Errorf("another setting: %d %s", got.Status, got.Body)
	}
}
