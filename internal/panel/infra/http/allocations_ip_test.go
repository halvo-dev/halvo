package http_test

import (
	"net/http"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The bulk change of an allocation address records one event on the node with
// the number of moved allocations.
//
// Task: TASK-0537 AC-02
func TestBulkAllocationIPChangeEvent(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	nodeID, _ := p.CreateNode("node")
	path := "/api/application/nodes/" + nodeID + "/allocations"
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: admin,
		Body: map[string]any{"ip": "10.0.0.1", "ports": []string{"25565-25567"}, "alias": nil}}); res.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	before := activitytest.LastID(t, p.Pool)
	if res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: path + "/ip", Cookie: admin,
		Body: map[string]any{"old_ip": "10.0.0.1", "new_ip": "10.0.0.2"}}); res.Status != http.StatusOK {
		t.Fatalf("change: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminAllocationIpChange, activitytest.After(before),
		activitytest.HasSubject("node", nodeID), activitytest.Prop("count", 3))
}
