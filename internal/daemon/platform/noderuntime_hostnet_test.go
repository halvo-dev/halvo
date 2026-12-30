package platform

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/resources"
	"google.golang.org/protobuf/proto"
)

// The panel learns which network modes the node offers now, and a change sends a
// new report. A bridge has no addresses to choose from.
// Task: TASK-0559 AC-01, Negative 1
func TestNodeRuntimeReportsNetworkModes(t *testing.T) {
	var refused error
	networks := []macvlan.CustomNetwork{
		{Name: "games", ID: "1", Driver: "bridge", Subnet: netip.MustParsePrefix("172.30.0.0/16"), Gateway: netip.MustParseAddr("172.30.0.1"), Range: netip.MustParsePrefix("172.30.0.0/16")},
		{Name: "lan", ID: "2", Driver: "ipvlan", Subnet: netip.MustParsePrefix("192.0.2.0/24"), Gateway: netip.MustParseAddr("192.0.2.1"), Range: netip.MustParsePrefix("192.0.2.128/25")},
	}
	n := newNodeRuntime(config.Config{StateDir: t.TempDir()}, resources.IOWeightProbe{}, func(context.Context) ([]*daemonv1.OrphanContainer, error) { return nil, nil }, quietLog())
	if r := n.report(t.Context()); r.GetHostNetworkAllowed() || len(r.GetCustomNetworks()) != 0 {
		t.Fatalf("modes without their flags: %v", r)
	}
	signaled := func() bool {
		select {
		case <-n.changed:
			return true
		default:
			return false
		}
	}
	n.hostNetwork, n.customNetworks = func() error { return refused }, func(context.Context) []macvlan.CustomNetwork { return networks }
	n.refresh(t.Context())
	want := &daemonv1.NodeRuntimeReport{HostNetworkAllowed: true, CustomNetworks: []*daemonv1.CustomNetwork{
		{Name: "games", Driver: daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_BRIDGE},
		{Name: "lan", Driver: daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_IPVLAN, Subnet: "192.0.2.0/24", Gateway: "192.0.2.1", IpRange: "192.0.2.128/25"},
	}}
	got := n.report(t.Context())
	if !signaled() || !proto.Equal(&daemonv1.NodeRuntimeReport{HostNetworkAllowed: got.GetHostNetworkAllowed(), CustomNetworks: got.GetCustomNetworks()}, want) {
		t.Fatalf("report %v", got)
	}
	n.refresh(t.Context())
	if signaled() {
		t.Fatal("an unchanged node was signaled")
	}
	refused = errors.New("the panel is on this node")
	n.refresh(t.Context())
	if !signaled() || n.report(t.Context()).GetHostNetworkAllowed() {
		t.Fatal("the mode is still offered")
	}
	networks = networks[:1]
	n.refresh(t.Context())
	if !signaled() || len(n.report(t.Context()).GetCustomNetworks()) != 1 {
		t.Fatal("a network that is gone is still offered")
	}
}

// The doctor lists what a server in host mode could reach (SPEC-0017 D3).
// Task: TASK-0559 AC-02
func TestDoctorHostNetwork(t *testing.T) {
	saved := socketTables
	t.Cleanup(func() { socketTables = saved })
	socketTables = filepath.Join(t.TempDir(), "net")
	if c := hostNetworkCheck(config.Config{}); c.Status != doctor.OK || !strings.HasPrefix(c.Detail, "off") {
		t.Fatalf("without the flag %+v", c)
	}
	allowed := config.Config{AllowHostNetwork: true}
	if c := hostNetworkCheck(allowed); c.Status != doctor.Warning || c.Fix == "" {
		t.Fatalf("unreadable %+v", c)
	}
	if err := os.Mkdir(socketTables, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"unix": "Num       RefCount Protocol Flags    Type St Inode Path\n" +
			"0000000000000000: 00000002 00000000 00010000 0001 01 1 /run/dbus/system_bus_socket\n" +
			"0000000000000000: 00000002 00000000 00010000 0001 01 2 @ISCSIADM_ABSTRACT_NAMESPACE\n" +
			"0000000000000000: 00000002 00000000 00010000 0001 01 3 @0001f\n" +
			"0000000000000000: 00000002 00000000 00010000 0001 01 4 @bad\x1b[2J\n" +
			"0000000000000000: 00000003 00000000 00000000 0001 03 5\n",
		"tcp": "  sl  local_address rem_address   st\n" +
			"   0: 00000000:0016 00000000:0000 0A\n" + // 22 on every address
			"   1: 0100007F:1538 00000000:0000 0A\n" + // loopback only
			"   2: 00000000:20FB 0200000A:C350 01\n", // a connection
		"tcp6": "  sl  local_address                         remote_address                        st\n" +
			"   0: 00000000000000000000000000000000:0016 00000000000000000000000000000000:0000 0A\n" +
			"   1: 00000000000000000000000000000000:20FB 00000000000000000000000000000000:0000 0A\n", // 8443
		"udp": "  sl  local_address rem_address   st\n   0: 00000000:0044 00000000:0000 07\n",
	} {
		if err := os.WriteFile(filepath.Join(socketTables, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// There is no udp6, as on a node without IPv6.
	c := hostNetworkCheck(allowed)
	for _, want := range []string{"can reach: @ISCSIADM_ABSTRACT_NAMESPACE, @bad?[2J;", "daemon only: tcp 22, tcp 8443, udp 68"} {
		if c.Status != doctor.OK || !strings.Contains(c.Detail, want) {
			t.Errorf("no %q in %+v", want, c)
		}
	}
}
