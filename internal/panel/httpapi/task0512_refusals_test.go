package httpapi_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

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

// The bounds of bridge_mtu: 0 is Docker's default and always accepted, a value
// outside the bounds is refused for the field, and any other value needs a node
// that can apply it.
//
// Task: TASK-0512 AC-03, TASK-0675 AC-01
func TestTASK0512BridgeMTUBounds(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	cookie := p.Login(p.CreateUser("root", true))
	path := "/api/application/nodes/" + p.EnrollNode("node").NodeID
	if got := patchNodeSettings(p, path, cookie, "", nil); got.Status != http.StatusOK {
		t.Fatalf("without bridge_mtu: %d %s, want 200", got.Status, got.Body)
	}
	if got := patchNodeSettings(p, path, cookie, "bridge_mtu", 0); got.Status != http.StatusOK {
		t.Errorf("bridge_mtu 0: %d %s, want 200", got.Status, got.Body)
	}
	for _, mtu := range []int{-1, 1, 1279, 65536} {
		if got := patchNodeSettings(p, path, cookie, "bridge_mtu", mtu); !refusesField(got, "/bridge_mtu") {
			t.Errorf("bridge_mtu %d: %d %s, want 422 validation_failed for the field", mtu, got.Status, got.Body)
		}
	}
	for _, mtu := range []int{1280, 65535} {
		if got := patchNodeSettings(p, path, cookie, "bridge_mtu", mtu); got.Status != http.StatusServiceUnavailable || got.Code() != string(apierrors.FeatureUnavailable) {
			t.Errorf("bridge_mtu %d: %d %s, want 503 feature_unavailable", mtu, got.Status, got.Body)
		}
	}
}
