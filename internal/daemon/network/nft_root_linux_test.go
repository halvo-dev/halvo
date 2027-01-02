//go:build linux && halvo_root

package network

import (
	"context"
	"net/netip"
	"os"
	"os/exec"
	"testing"

	"github.com/halvo/halvo/internal/daemon/network/nfttest"
)

// AC-26, AC-51 (halvo_root): the generated ruleset applies with the host's
// nft, reads back as the expected canonical state, and a deleted table or an
// altered rule is detected.
// AC: SPEC-0002 AC-26
// AC: SPEC-0002 AC-51
func TestRealNFT(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	if _, err := exec.LookPath("nft"); err != nil {
		t.Fatal("nft is required for halvo_root tests")
	}
	nfttest.LockHostTable(t)
	g, _, _, q := guard()
	g.NFT = ExecNFT{}
	t.Cleanup(func() { _ = exec.CommandContext(context.Background(), "nft", "delete", "table", "inet", "halvo").Run() })
	if _, _, err := g.Start(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if err := g.check(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Alter one rule: delete the input drop rule by handle.
	out, err := exec.CommandContext(context.Background(), "sh", "-c", `nft -a list chain inet halvo input | grep 'iifname "halvo0" drop' | sed 's/.*handle //'`).Output()
	if err != nil || len(out) == 0 {
		t.Fatalf("handle lookup: %v %q", err, out)
	}
	if err = exec.CommandContext(context.Background(), "nft", "delete", "rule", "inet", "halvo", "input", "handle", string(out[:len(out)-1])).Run(); err != nil { //nolint:gosec // test: handle read from nft
		t.Fatal(err)
	}
	if g.check(context.Background()) == nil {
		t.Fatal("altered rule not detected")
	}
	g.Tick(context.Background(), false)
	if q.calls != 1 || !g.Verified() {
		t.Fatalf("quarantine %d verified %v", q.calls, g.Verified())
	}
	// Delete a rule for a panel on this node (TASK-0772 AC-03).
	g.mu.Lock()
	g.Config.PanelAddrs = append(g.Config.PanelAddrs, netip.MustParseAddr("127.0.1.1"))
	g.mu.Unlock()
	g.Tick(context.Background(), false)
	if q.calls != 1 || !g.Verified() {
		t.Fatalf("panel on this node: quarantine %d verified %v", q.calls, g.Verified())
	}
	out, err = exec.CommandContext(context.Background(), "sh", "-c", `nft -a list chain inet halvo forward | grep 'ct status dnat' | sed 's/.*handle //'`).Output()
	if err != nil || len(out) == 0 {
		t.Fatalf("handle lookup: %v %q", err, out)
	}
	if err = exec.CommandContext(context.Background(), "nft", "delete", "rule", "inet", "halvo", "forward", "handle", string(out[:len(out)-1])).Run(); err != nil { //nolint:gosec // test: handle read from nft
		t.Fatal(err)
	}
	g.Tick(context.Background(), false)
	if q.calls != 2 || !g.Verified() {
		t.Fatalf("rule for the panel: quarantine %d verified %v", q.calls, g.Verified())
	}
	// Delete the table.
	if err = exec.CommandContext(context.Background(), "nft", "delete", "table", "inet", "halvo").Run(); err != nil {
		t.Fatal(err)
	}
	g.Tick(context.Background(), false)
	if q.calls != 3 || !g.Verified() {
		t.Fatalf("quarantine %d verified %v", q.calls, g.Verified())
	}
}
