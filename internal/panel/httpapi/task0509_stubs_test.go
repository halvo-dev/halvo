package httpapi_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// task0509Lookups are the TASK-0509 operations whose matrix request needs only
// an external ID. Every other one has its own fixtures (TASK-0545:
// task0545Requests).
var task0509Lookups = []string{"getAdminServerByExternalID", "getAdminUserByExternalID"}

func (w *world) task0509LookupRequests() map[string]func(string, paneltest.User) paneltest.Request {
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if slices.Contains(task0509Lookups, rule.OperationID) {
			requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
				return paneltest.Request{Method: rule.Method, Path: strings.ReplaceAll(rule.Path, "{external_id}", "billing-123"), Cookie: cookie}
			}
		}
	}
	return requests
}

// Task: TASK-0509 AC-02 AC-03 AC-05
func TestTASK0509StubsReachTheRouter(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	sudo := p.SudoLogin(root)
	requests := (&world{}).task0509LookupRequests()
	if len(requests) != len(task0509Lookups) {
		t.Fatalf("got %d lookup routes, want %d", len(requests), len(task0509Lookups))
	}
	for id, request := range requests {
		t.Run(id, func(t *testing.T) {
			got := p.Do(request(sudo, root))
			if got.Status != http.StatusNotFound || got.Code() != string(apierrors.NotFound) || sessionCookie(got) != "" {
				t.Fatalf("operation returned %d %s, want 404 not_found without a cookie", got.Status, got.Body)
			}
			got = p.Do(request("", root))
			if got.Status != http.StatusUnauthorized {
				t.Fatalf("anonymous request returned %d %s, want 401", got.Status, got.Body)
			}
		})
	}
	t.Run("listDatabaseHostDatabases", func(t *testing.T) {
		path := "/api/application/database-hosts/" + ids.New(ids.DatabaseHost) + "/databases"
		got := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: sudo})
		if got.Status != http.StatusNotFound || got.Code() != string(apierrors.NotFound) || sessionCookie(got) != "" {
			t.Fatalf("missing host returned %d %s, want 404 without a cookie", got.Status, got.Body)
		}
		got = p.Do(paneltest.Request{Method: http.MethodGet, Path: path})
		if got.Status != http.StatusUnauthorized {
			t.Fatalf("anonymous request returned %d %s, want 401", got.Status, got.Body)
		}
	})
}
