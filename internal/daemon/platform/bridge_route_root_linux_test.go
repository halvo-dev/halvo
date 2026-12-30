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
	"github.com/halvo/halvo/internal/daemon/store"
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

// A new node beside a VPN that has the default subnets takes others, with a real
// Docker and the real routes, and keeps them without the VPN and after somebody
// removed the network.
//
// Task: TASK-0710 AC-01, AC-02
func TestRootANewNodeBesideAVPN(t *testing.T) {
	nfttest.LockHostTable(t)
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), args[0], args[1:]...).CombinedOutput(); err != nil { //nolint:gosec // test: fixed commands
			t.Fatalf("%v: %v\n%s", args, err, out)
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
	db, err := store.Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_ = exec.CommandContext(ctx, "ip", "link", "del", "halvovpn0").Run()
		if n, err := rt.Network(ctx, network.NetworkName); err == nil && n != nil {
			_ = rt.RemoveNetwork(ctx, n.ID)
		}
		_ = exec.CommandContext(ctx, "nft", "delete", "table", "inet", "halvo").Run()
		_, _ = db.Close(), rt.Close()
	})
	// start is a new halvod on this node.
	start := func() error {
		t.Helper()
		guard := &network.Guard{Docker: rt, NFT: network.ExecNFT{}, Routes: HostRoutes, Interface: interfaceHere, PanelKnown: true,
			Config: guardConfig(netip.MustParsePrefix(network.DefaultIPv4), netip.MustParsePrefix(network.DefaultIPv6), 443)}
		if err := loadSubnets(t.Context(), subnetConfig(t, nil), db, guard); err != nil {
			t.Fatal(err)
		}
		if _, _, err := guard.Start(t.Context(), ""); err != nil {
			return err
		}
		return guard.Require()
	}
	want := func(what string) {
		t.Helper()
		if err := start(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		n, err := rt.Network(t.Context(), network.NetworkName)
		if err != nil || n == nil || n.IPv4.String() != "172.16.208.0/20" || n.IPv6.String() != "fd48:616c:766f:1::/64" || n.GatewayIPv4.String() != "172.16.208.1" {
			t.Fatalf("%s: network %+v, %v", what, n, err)
		}
	}
	run("ip", "link", "add", "halvovpn0", "type", "dummy")
	run("ip", "link", "set", "halvovpn0", "up")
	run("ip", "route", "add", "172.28.0.0/14", "dev", "halvovpn0")
	run("ip", "route", "add", network.DefaultIPv6, "dev", "halvovpn0")
	want("first start")
	want("restart")
	run("ip", "link", "del", "halvovpn0")
	run("docker", "network", "rm", network.NetworkName)
	want("without the VPN and the network")

	run("docker", "network", "rm", network.NetworkName)
	run("ip", "link", "add", "halvovpn0", "type", "dummy")
	run("ip", "link", "set", "halvovpn0", "up")
	run("ip", "route", "add", "172.16.192.0/18", "dev", "halvovpn0")
	if err := start(); err == nil || !strings.Contains(err.Error(), "172.16.208.0/20 of the halvo network overlaps the host route 172.16.192.0/18") || !strings.Contains(err.Error(), settingIPv4) {
		t.Errorf("a later VPN over the subnet: %v", err)
	}
}
