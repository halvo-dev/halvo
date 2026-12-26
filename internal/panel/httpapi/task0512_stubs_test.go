package httpapi_test

import (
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
// field, with the same code, and nothing else.
func refusesField(got paneltest.Response, pointer string) bool {
	var p struct {
		Errors []problem.FieldError `json:"errors"`
	}
	return got.Status == http.StatusUnprocessableEntity && got.Code() == string(apierrors.ValidationFailed) &&
		json.Unmarshal(got.Body, &p) == nil && slices.Equal(p.Errors, []problem.FieldError{problem.Field(pointer, apierrors.ValidationFailed)})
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

// integrations.* are root-only and off by default, and PATCH refuses the
// telemetry switch with any value, alone or with other keys, so nothing but
// its own operations can turn telemetry on or off (SPEC-0010 D59).
//
// Task: TASK-0512 AC-02 AC-03
func TestTASK0512IntegrationSettings(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie, sudo := p.Login(root), p.SudoLogin(root)
	const telemetry = "integrations.telemetry.enabled"
	patch := func(cookie string, values map[string]any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: cookie, Body: map[string]any{"values": values}})
	}
	if got := patch(cookie, map[string]any{"integrations.paste.url": "https://paste.example.com"}); got.Status != http.StatusForbidden || got.Code() != string(apierrors.SudoRequired) {
		t.Errorf("without sudo: %d %s, want sudo_required", got.Status, got.Body)
	}
	if got := patch(cookie, map[string]any{telemetry: true}); got.Status != http.StatusForbidden || got.Code() != string(apierrors.SudoRequired) {
		t.Errorf("the telemetry switch without sudo: %d %s, want sudo_required", got.Status, got.Body)
	}
	for _, values := range []map[string]any{{telemetry: true}, {telemetry: false}, {telemetry: nil}, {telemetry: "yes"},
		{telemetry: true, "integrations.telemetry.url": "https://telemetry.example.com"}} {
		if got := patch(sudo, values); !refusesField(got, "/values/"+telemetry) {
			t.Errorf("%v: %d %s, want 422 validation_failed for the telemetry switch", values, got.Status, got.Body)
		}
	}
	got := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/settings", Cookie: cookie})
	var list struct {
		Data []struct {
			Key      string `json:"key"`
			Value    any    `json:"value"`
			RootOnly bool   `json:"root_only"`
		} `json:"data"`
	}
	got.JSON(t, &list)
	var keys []string
	for _, s := range list.Data {
		if !strings.HasPrefix(s.Key, "integrations.") {
			continue
		}
		keys = append(keys, s.Key)
		if !s.RootOnly {
			t.Errorf("%s is not root-only", s.Key)
		}
		// The refused updates saved nothing, the URL sent with one included.
		if s.Value != nil && s.Value != false && s.Value != "" && s.Value != "custom" {
			t.Errorf("%s = %v by default", s.Key, s.Value)
		}
	}
	if len(keys) != 9 || !slices.Contains(keys, telemetry) {
		t.Errorf("integration settings = %v", keys)
	}
}
