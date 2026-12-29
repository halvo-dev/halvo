//go:build linux && halvo_root

package platform

import (
	"context"
	"net/netip"
	"os/exec"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/nfttest"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
)

// A VPN that came after halvod has a route over the subnets of its network. An MTU
// that would need a new network leaves the present one alone and names the route;
// servers go on. The routes of the bridge itself do not count, so without the VPN
// the MTU is applied.
//
// Task: TASK-0675 AC-02, AC-03
func TestRootAVPNRouteKeepsTheBridge(t *testing.T) {
	nfttest.LockHostTable(t)
	ip := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), "ip", args...).CombinedOutput(); err != nil { //nolint:gosec // test: fixed commands
			t.Fatalf("ip %v: %v\n%s", args, err, out)
		}
	}
	policy, err := doctorPolicy()
	if err != nil {
		t.Fatal(err)
	}
	rt, err := docker.New(t.Context(), docker.Config{UID: 988, GID: 988, Policy: policy, LogMaxSize: "10m", LogMaxFile: 3})
	if err != nil {
		t.Fatal("Docker is required:", err)
	}
	guard := &network.Guard{Docker: rt, NFT: network.ExecNFT{}, Routes: HostRoutes, PanelKnown: true,
		Config: network.Config{Bridge: network.BridgeName, IPv4: netip.MustParsePrefix(network.DefaultIPv4), IPv6: netip.MustParsePrefix(network.DefaultIPv6), PanelAddrs: []netip.Addr{netip.MustParseAddr("192.0.2.1")}, PanelPort: 443}}
	look := func() *network.NetworkInfo {
		t.Helper()
		n, err := rt.Network(t.Context(), network.NetworkName)
		if err != nil || n == nil {
			t.Fatalf("network: %+v, %v", n, err)
		}
		return n
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_ = exec.CommandContext(ctx, "ip", "link", "del", "halvovpn0").Run()
		if n, err := rt.Network(ctx, network.NetworkName); err == nil && n != nil {
			_ = rt.RemoveNetwork(ctx, n.ID)
		}
		_ = exec.CommandContext(ctx, "nft", "delete", "table", "inet", "halvo").Run()
		_ = rt.Close()
	})
	apply := func(mtu uint32) network.BridgeStatus {
		t.Helper()
		guard.SetBridgeMTU(mtu)
		if _, _, err := guard.Start(t.Context(), guard.State()); err != nil {
			t.Fatalf("MTU %d: %v", mtu, err)
		}
		if err := guard.Require(); err != nil {
			t.Fatalf("MTU %d: starts: %v", mtu, err)
		}
		s, _ := guard.Bridge()
		return s
	}
	if s := apply(0); s != (network.BridgeStatus{}) {
		t.Fatalf("new network: %+v", s)
	}
	first := look()

	ip("link", "add", "halvovpn0", "type", "dummy")
	ip("link", "set", "halvovpn0", "up")
	// Little more than the subnets: other tests use the network of the host.
	for _, route := range []string{"172.28.0.0/14", "fd48:616c:766e::/47"} {
		ip("route", "add", route, "dev", "halvovpn0")
		if s := apply(1400); s.State != network.BridgeFailed || s.MTU != 0 || !strings.HasSuffix(s.Reason, "the host route "+route) {
			t.Errorf("%s: %+v", route, s)
		}
		if s := apply(0); s != (network.BridgeStatus{}) {
			t.Errorf("%s: back to 0: %+v", route, s)
		}
		if n := look(); n.ID != first.ID {
			t.Fatalf("%s: the network was recreated", route)
		}
		ip("route", "del", route, "dev", "halvovpn0")
	}
	if s := apply(1400); s != (network.BridgeStatus{MTU: 1400, Want: 1400}) {
		t.Errorf("without the VPN: %+v", s)
	}
	if n := look(); n.ID == first.ID || n.MTU != 1400 {
		t.Errorf("without the VPN: %+v", n)
	}
}
