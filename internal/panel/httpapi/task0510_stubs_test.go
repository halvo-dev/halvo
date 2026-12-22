package httpapi_test

import (
	"net/http"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// task0510StubbedOperations are the TASK-0510 contract operations that
// answer 501 until their owner tasks implement them.
var task0510StubbedOperations = map[string]bool{
	"applyEggUpdates":    true,
	"deleteEggIcon":      true,
	"deleteServerIcon":   true,
	"duplicateEgg":       true,
	"exportEgg":          true,
	"fetchEggIcon":       true,
	"fetchServerIcon":    true,
	"getEggExportReport": true,
	"getEggIcon":         true,
	"getServerIcon":      true,
	"uploadEggIcon":      true,
	"uploadServerIcon":   true,
}

func (w *world) task0510StubRequests() map[string]func(string, paneltest.User) paneltest.Request {
	eggID := w.eggID
	if eggID == "" {
		eggID = ids.New(ids.Egg)
	}
	substitute := strings.NewReplacer("{server_id}", w.serverID, "{egg_id}", eggID)
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if task0510StubbedOperations[rule.OperationID] {
			requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
				return paneltest.Request{Method: rule.Method, Path: substitute.Replace(rule.Path), Cookie: cookie}
			}
		}
	}
	return requests
}

// Task: TASK-0510 AC-02 AC-03
func TestTASK0510StubsReachTheRouter(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	owner := p.CreateUser("owner", false)
	cookie, sudo := p.Login(root), p.SudoLogin(root)
	w := &world{serverID: ids.New(ids.Server), nodeID: ids.New(ids.Node), owner: owner}
	requests := w.task0510StubRequests()
	if len(requests) != len(task0510StubbedOperations) {
		t.Fatalf("got %d stub routes, want %d", len(requests), len(task0510StubbedOperations))
	}
	for id, request := range requests {
		t.Run(id, func(t *testing.T) {
			got := p.Do(request(sudo, root))
			if got.Status != http.StatusNotImplemented || got.Code() != string(apierrors.NotImplemented) || sessionCookie(got) != "" {
				t.Fatalf("stub returned %d %s, want 501 without a cookie", got.Status, got.Body)
			}
			got = p.Do(request("", root))
			if got.Status != http.StatusUnauthorized {
				t.Fatalf("anonymous request returned %d %s, want 401", got.Status, got.Body)
			}
			if class, _ := permissions.OperationClass(id); class == permissions.ClassAccountMutation {
				got = p.Do(request(cookie, root))
				if got.Status != http.StatusForbidden || got.Code() != string(apierrors.SudoRequired) {
					t.Fatalf("request without sudo returned %d %s, want sudo_required", got.Status, got.Body)
				}
			}
		})
	}
}
