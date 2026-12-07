package upgrade_test

import (
	"fmt"
	"net/http"
	"testing"

	"connectrpc.com/connect/v2"

	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// AC: SPEC-0015 AC-07
func TestOldDaemonRefusedUntilUpgraded(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("upgrade-admin", true))
	d := p.EnrollNode("upgrade-node")
	var minor int
	if _, err := fmt.Sscanf(nodelink.PreviousContractVersion, "v1.%d", &minor); err != nil || minor < 1 {
		t.Fatalf("previous minor: %q: %v", nodelink.PreviousContractVersion, err)
	}
	d.Contract = fmt.Sprintf("v1.%d", minor-1)
	_, err := d.Hello(nil, nil)
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || paneltest.ErrorCode(err) != "conflict" {
		t.Fatalf("old daemon was not refused: %v", err)
	}
	// The panel is already upgraded. Reinstalling the daemon with node.sh
	// brings the SAME node identity onto a supported contract, without a
	// second enrollment or deleting its servers.
	d.Contract = nodelink.ContractVersion
	d.MustHello(t)
	stream := d.Connect(t)
	if err := stream.Send(paneltest.Heartbeat()); err != nil {
		t.Fatal(err)
	}
	var node struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + d.NodeID, Cookie: admin}).JSON(t, &node)
	if node.Status != "online" {
		t.Fatalf("upgraded node: %s", node.Status)
	}
	if node.ID != d.NodeID {
		t.Fatalf("node identity changed: got %s, want %s", node.ID, d.NodeID)
	}
}
