package upgrade_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// AC: SPEC-0015 AC-07
func TestOldDaemonRefusedUntilUpgraded(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("upgrade-admin", true))
	d := p.EnrollNode("upgrade-node")
	type nodeView struct {
		ID         string     `json:"id"`
		Status     string     `json:"status"`
		LastSeenAt *time.Time `json:"last_seen_at"`
	}
	readNode := func() nodeView {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + d.NodeID, Cookie: admin})
		if res.Status != http.StatusOK {
			t.Fatalf("read node: HTTP %d (%s)", res.Status, res.Code())
		}
		var node nodeView
		res.JSON(t, &node)
		return node
	}
	var minor int
	if _, err := fmt.Sscanf(infra.OldestContractVersion, "v1.%d", &minor); err != nil || minor < 1 {
		t.Fatalf("previous minor: %q: %v", infra.OldestContractVersion, err)
	}
	d.Contract = fmt.Sprintf("v1.%d", minor-1)
	_, err := d.Hello(nil, nil)
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || paneltest.ErrorCode(err) != "conflict" {
		t.Fatalf("old daemon was not refused: %v", err)
	}
	if node := readNode(); node.Status == "online" {
		t.Fatal("refused daemon became online")
	}
	// The panel is already upgraded. Reinstalling the daemon with node.sh
	// brings the SAME node identity onto a supported contract, without a
	// second enrollment or deleting its servers.
	d.Contract = nodelink.ContractVersion
	d.MustHello(t)
	p.Clock.Advance(time.Second)
	stream := d.Connect(t)
	waitForContact := func(what string) nodeView {
		t.Helper()
		var node nodeView
		paneltest.Eventually(t, 10*time.Second, what, func() bool {
			node = readNode()
			return node.LastSeenAt != nil && node.LastSeenAt.Equal(p.Clock.Now())
		})
		return node
	}
	waitForContact("upgraded daemon stream registered")
	// Give the heartbeat a distinct timestamp. The preceding Hello and stream
	// registration cannot satisfy the wait for the heartbeat to be stored.
	p.Clock.Advance(time.Second)
	if err := stream.Send(paneltest.Heartbeat()); err != nil {
		t.Fatal(err)
	}
	node := waitForContact("upgraded daemon heartbeat stored")
	if node.Status != "online" {
		t.Fatalf("upgraded node: %s", node.Status)
	}
	if node.ID != d.NodeID {
		t.Fatalf("node identity changed: got %s, want %s", node.ID, d.NodeID)
	}
}
