package http_test

import (
	"net/http"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// TASK-0218 AC-04 (SPEC-0006 D114): a node that never enrolled has no
// daemon to fence; a root admin in sudo mode deletes it at once (a session
// without sudo is refused), its tokens go with it and admin:node.delete is
// recorded.
func TestDeletePendingNode(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	node, _ := p.CreateNode("never-enrolled")
	path := "/api/application/nodes/" + node

	if res := p.Do(paneltest.Request{Method: http.MethodDelete, Path: path, Cookie: p.Login(root)}); res.Status != http.StatusForbidden || res.Code() != "sudo_required" {
		t.Fatalf("without sudo: %d %s", res.Status, res.Body)
	}
	sudo := p.SudoLogin(root)
	if res := p.Do(paneltest.Request{Method: http.MethodDelete, Path: path, Cookie: sudo}); res.Status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", res.Status, res.Body)
	}
	var n int
	if err := p.Pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM infra.nodes WHERE id=$1) + (SELECT count(*) FROM infra.enrollment_tokens WHERE node_id=$1)`, node).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows left: %d %v", n, err)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminNodeDelete, activitytest.HasSubject("node", node),
		activitytest.Actor(genactivity.UserActor, root.ID), activitytest.Props(map[string]any{"name": "never-enrolled"}))
}
