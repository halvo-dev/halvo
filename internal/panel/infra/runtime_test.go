package infra

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestPanelRejectsNonPrintableVersions(t *testing.T) {
	for _, suffix := range []string{"\u009b31m", "\u202e", "\u2066", "\u00a0", "é", "\ufffd", "\xff", "\x1b", " ", "\t", "\n"} {
		bad := "1.2.5" + suffix
		if versionText(bad) {
			t.Errorf("accepted non-printable version %q", bad)
		}
		for _, field := range []string{"docker", "containerd", "runc", "kernel", "installed", "fixed"} {
			t.Run(field+"/"+suffix, func(t *testing.T) {
				r := &daemonv1.NodeRuntimeReport{
					AdvisoryList:       daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_VERIFIED,
					AdvisoriesIssuedAt: timestamppb.New(time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)),
					RuntimeVersions:    &daemonv1.RuntimeVersions{Runc: "1.2.5"},
					RuntimeAdvisories: []*daemonv1.RuntimeAdvisoryMatch{{Id: "CVE-2025-31133",
						Severity: daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_HIGH,
						Matches:  []*daemonv1.RuntimeComponentMatch{{Component: daemonv1.RuntimeComponent_RUNTIME_COMPONENT_RUNC, Installed: "1.2.5", Fixed: "1.2.8"}}}},
				}
				if err := ValidateNodeRuntime(r); err != nil {
					t.Fatalf("valid control rejected: %v", err)
				}
				switch field {
				case "docker":
					r.RuntimeVersions.Docker = bad
				case "containerd":
					r.RuntimeVersions.Containerd = bad
				case "runc":
					r.RuntimeVersions.Runc = bad
				case "kernel":
					r.RuntimeVersions.Kernel = bad
				case "installed":
					r.RuntimeAdvisories[0].Matches[0].Installed = bad
				case "fixed":
					r.RuntimeAdvisories[0].Matches[0].Fixed = bad
				}
				if err := ValidateNodeRuntime(r); !errors.Is(err, ErrInvalidRuntimeReport) {
					t.Fatalf("accepted %q in %s: %v", bad, field, err)
				}
			})
		}
	}
	for _, good := range []string{"", "v1.2.5", "1.3.3-rc.10+dev-0ubuntu1", strings.Repeat("1", 64)} {
		if !versionText(good) {
			t.Errorf("rejected printable version %q", good)
		}
	}
	if versionText(strings.Repeat("1", 65)) {
		t.Error("accepted oversized version")
	}
}

// Only a network that a server can use is taken from a report: with a valid
// name, a known driver and, for its own address, a range inside its subnet. The
// rest of the report still counts.
//
// Task: TASK-0535 AC-02
func TestCustomNetworksOfAReport(t *testing.T) {
	const (
		bridge  = daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_BRIDGE
		macvlan = daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_MACVLAN
		ipvlan  = daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_IPVLAN
	)
	network := func(name string, driver daemonv1.CustomNetworkDriver, addresses ...string) *daemonv1.CustomNetwork {
		n := &daemonv1.CustomNetwork{Name: name, Driver: driver}
		if len(addresses) == 3 {
			n.Subnet, n.Gateway, n.IpRange = addresses[0], addresses[1], addresses[2]
		}
		return n
	}
	report := []*daemonv1.CustomNetwork{
		network("games", bridge),
		network("lan", macvlan, "10.9.0.0/24", "10.9.0.1", "10.9.0.128/25"),
		network("whole", ipvlan, "10.8.0.0/24", "10.8.0.1", "10.8.0.0/24"),
		network("games", ipvlan, "10.7.0.0/24", "10.7.0.1", "10.7.0.0/24"), // a second one with the name
		network("host", bridge), network("none", bridge), network("halvo", bridge), network("halvo-macvlan", bridge),
		network("container:x", bridge), network("", bridge), network("-x", bridge), network("a b", bridge), network("../x", bridge), network(strings.Repeat("a", 65), bridge),
		network("unknown", 0), network("overlay", 9),
		network("bridge-with-subnet", bridge, "10.9.0.0/24", "10.9.0.1", "10.9.0.0/24"),
		network("no-addresses", macvlan),
		network("gateway-outside", macvlan, "10.9.0.0/24", "10.10.0.1", "10.9.0.0/24"),
		network("range-outside", macvlan, "10.9.0.0/24", "10.9.0.1", "10.10.0.0/24"),
		network("range-wider", macvlan, "10.9.0.0/24", "10.9.0.1", "10.9.0.0/16"),
		network("not-canonical", macvlan, "10.9.0.7/24", "10.9.0.1", "10.9.0.0/24"),
		network("ipv6", macvlan, "2001:db8::/64", "2001:db8::1", "2001:db8::/64"),
		network("loopback", macvlan, "127.0.0.0/8", "127.0.0.1", "127.0.0.0/24"),
		network("link-local", macvlan, "169.254.0.0/16", "169.254.0.1", "169.254.169.0/24"),
	}
	want := []CustomNetwork{{Name: "games", Driver: "bridge"},
		{Name: "lan", Driver: "macvlan", Subnet: "10.9.0.0/24", Gateway: "10.9.0.1", IPRange: "10.9.0.128/25"},
		{Name: "whole", Driver: "ipvlan", Subnet: "10.8.0.0/24", Gateway: "10.8.0.1", IPRange: "10.8.0.0/24"}}
	got, left := customNetworksOf(&daemonv1.NodeRuntimeReport{CustomNetworks: report})
	if !slices.Equal(got, want) || left != len(report)-len(want) {
		t.Errorf("%v with %d left out, want %v", got, left, want)
	}
	var many []*daemonv1.CustomNetwork
	for i := range maxCustomNetworks + 5 {
		many = append(many, network("n"+itoa(i), bridge))
	}
	if got, left := customNetworksOf(&daemonv1.NodeRuntimeReport{CustomNetworks: many}); len(got) != maxCustomNetworks || left != 5 {
		t.Errorf("%d networks with %d left out", len(got), left)
	}
}
