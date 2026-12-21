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

var task0508StubbedOperations = map[string]bool{
	"createConsoleLogToken":    true,
	"deleteAccountConsoleFont": true,
	"getAccountConsoleFont":    true,
	"getServerResources":       true,
	"getSubuser":               true,
	"listAdminWebhookEvents":   true,
	"listPermissions":          true,
	"listServerWebhookEvents":  true,
	"sendServerCommand":        true,
	"updateServerDescription":  true,
	"uploadAccountConsoleFont": true,
}

func (w *world) task0508StubRequests() map[string]func(string, paneltest.User) paneltest.Request {
	substitute := strings.NewReplacer(
		"{server_id}", w.serverID,
		"{subuser_id}", ids.New(ids.Subuser),
	)
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if task0508StubbedOperations[rule.OperationID] {
			requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
				return paneltest.Request{Method: rule.Method, Path: substitute.Replace(rule.Path), Cookie: cookie}
			}
		}
	}
	return requests
}

// Task: TASK-0508 AC-02 AC-03
func TestTASK0508StubsReachTheRouter(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	w := &world{serverID: ids.New(ids.Server)}
	requests := w.task0508StubRequests()
	if len(requests) != len(task0508StubbedOperations) {
		t.Fatalf("got %d stub routes, want %d", len(requests), len(task0508StubbedOperations))
	}
	for id, request := range requests {
		t.Run(id, func(t *testing.T) {
			res := p.Do(request(cookie, root))
			if res.Status != http.StatusNotImplemented || res.Code() != string(apierrors.NotImplemented) || sessionCookie(res) != "" {
				t.Fatalf("stub returned %d %s, want 501 without a cookie", res.Status, res.Body)
			}
			res = p.Do(request("", root))
			if res.Status != http.StatusUnauthorized {
				t.Fatalf("anonymous request returned %d %s, want 401", res.Status, res.Body)
			}
		})
	}
	t.Run("getDatabase", func(t *testing.T) {
		path := "/api/client/servers/" + w.serverID + "/databases/" + ids.New(ids.Database)
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: cookie})
		if res.Status != http.StatusNotFound || res.Code() != string(apierrors.NotFound) || sessionCookie(res) != "" {
			t.Fatalf("missing database returned %d %s, want 404 without a cookie", res.Status, res.Body)
		}
		res = p.Do(paneltest.Request{Method: http.MethodGet, Path: path})
		if res.Status != http.StatusUnauthorized {
			t.Fatalf("anonymous request returned %d %s, want 401", res.Status, res.Body)
		}
	})
}
