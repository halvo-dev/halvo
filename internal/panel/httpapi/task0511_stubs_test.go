package httpapi_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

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
