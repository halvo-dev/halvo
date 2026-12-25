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

var task0509StubbedOperations = map[string]bool{
	"bulkUpdateNodeAllocationIP":    true,
	"deleteAdminUserApiKey":         true,
	"deleteAdminUserSshKey":         true,
	"deleteAllServerBackups":        true,
	"exportSchedule":                true,
	"getAdminServerByExternalID":    false,
	"getAdminUserByExternalID":      false,
	"importSchedule":                true,
	"listAdminUserApiKeys":          true,
	"listAdminUserSshKeys":          true,
	"listDeployableNodes":           true,
	"sendAdminUserPasswordReset":    true,
	"sendNodePowerAction":           true,
	"setAdminUserServersSuspension": true,
	"unlinkAdminUserIdentity":       true,
	"updateAdminUserPreferences":    true,
}

func (w *world) task0509StubRequests() map[string]func(string, paneltest.User) paneltest.Request {
	substitute := strings.NewReplacer(
		"{external_id}", "billing-123",
		"{server_id}", w.serverID,
		"{node_id}", w.nodeID,
		"{user_id}", w.owner.ID,
		"{schedule_id}", ids.New(ids.Schedule),
		"{key_id}", ids.New(ids.Key),
		"{ssh_key_id}", ids.New(ids.SSHKey),
		"{idp_id}", ids.New(ids.IdentityProvider),
	)
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if _, covered := task0509StubbedOperations[rule.OperationID]; covered {
			requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
				return paneltest.Request{Method: rule.Method, Path: substitute.Replace(rule.Path), Cookie: cookie}
			}
		}
	}
	return requests
}

// Task: TASK-0509 AC-02 AC-03 AC-05
func TestTASK0509StubsReachTheRouter(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	owner := p.CreateUser("owner", false)
	cookie, sudo := p.Login(root), p.SudoLogin(root)
	w := &world{serverID: ids.New(ids.Server), nodeID: ids.New(ids.Node), owner: owner}
	requests := w.task0509StubRequests()
	if len(requests) != len(task0509StubbedOperations) {
		t.Fatalf("got %d stub routes, want %d", len(requests), len(task0509StubbedOperations))
	}
	for id, request := range requests {
		t.Run(id, func(t *testing.T) {
			got := p.Do(request(sudo, root))
			status, code := http.StatusNotImplemented, apierrors.NotImplemented
			if !task0509StubbedOperations[id] {
				status, code = http.StatusNotFound, apierrors.NotFound
			}
			if got.Status != status || got.Code() != string(code) || sessionCookie(got) != "" {
				t.Fatalf("operation returned %d %s, want %d %s without a cookie", got.Status, got.Body, status, code)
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
