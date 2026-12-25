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

// task0511StubbedOperations are the TASK-0511 contract operations that
// answer 501 until their owner tasks implement them.
var task0511StubbedOperations = map[string]bool{
	"cancelBackupDownload": true, // TASK-0551
}

func (w *world) task0511StubRequests() map[string]func(string, paneltest.User) paneltest.Request {
	substitute := strings.NewReplacer("{server_id}", w.serverID, "{backup_id}", ids.New(ids.Backup), "{download_id}", ids.New(ids.BackupDownload))
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if task0511StubbedOperations[rule.OperationID] {
			requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
				return paneltest.Request{Method: rule.Method, Path: substitute.Replace(rule.Path), Cookie: cookie}
			}
		}
	}
	return requests
}

// Task: TASK-0511 AC-02 AC-03
func TestTASK0511StubsReachTheRouter(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	owner := p.CreateUser("owner", false)
	cookie := p.Login(root)
	w := &world{serverID: ids.New(ids.Server), nodeID: ids.New(ids.Node), owner: owner}
	requests := w.task0511StubRequests()
	if len(requests) != len(task0511StubbedOperations) {
		t.Fatalf("got %d stub routes, want %d", len(requests), len(task0511StubbedOperations))
	}
	for id, request := range requests {
		t.Run(id, func(t *testing.T) {
			got := p.Do(request(cookie, root))
			if got.Status != http.StatusNotImplemented || got.Code() != string(apierrors.NotImplemented) || sessionCookie(got) != "" {
				t.Fatalf("stub returned %d %s, want 501 without a cookie", got.Status, got.Body)
			}
			got = p.Do(request("", root))
			if got.Status != http.StatusUnauthorized {
				t.Fatalf("anonymous request returned %d %s, want 401", got.Status, got.Body)
			}
		})
	}
}

// The request fields TASK-0511 adds are refused, never dropped silently, until
// their owner tasks read them: a shared transfer must not run as a stream.
//
// Task: TASK-0511 AC-03
func TestTASK0511NewRequestFieldsAreRefused(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	cookie := p.Login(p.CreateUser("root", true))
	node := p.EnrollNode("node").NodeID
	for _, c := range []struct {
		method, path, field string
		value               any
	}{
		{http.MethodPatch, "/api/application/nodes/" + node, "pull_private_allowlist", []any{}},
		{http.MethodPatch, "/api/application/nodes/" + node, "pull_plain_http", "all"},
		{http.MethodPatch, "/api/application/nodes/" + node, "pull_max_redirects", 5},
		{http.MethodPatch, "/api/application/nodes/" + node, "backup_export_max_bytes", 0},
		{http.MethodPatch, "/api/application/nodes/" + node, "backup_archive_digest", "after_backup"},
		{http.MethodPost, "/api/application/servers/" + ids.New(ids.Server) + "/transfer", "mode", "shared"},
		{http.MethodPost, "/api/application/servers/" + ids.New(ids.Server) + "/transfer", "take_backup_ids", []string{ids.New(ids.Backup)}},
	} {
		got := p.Do(paneltest.Request{Method: c.method, Path: c.path, Cookie: cookie, Body: map[string]any{c.field: c.value}})
		if got.Status != http.StatusUnprocessableEntity || !strings.Contains(string(got.Body), `"/`+c.field+`"`) {
			t.Errorf("%s: %d %s, want 422 for the field", c.field, got.Status, got.Body)
		}
	}
}
