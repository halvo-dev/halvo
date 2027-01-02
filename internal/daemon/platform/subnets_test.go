package platform

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/store"
)

// The doctor names the range that halvod chose, and for a refusal the setting, the
// restart and where the setting goes. A long refusal stays whole.
//
// Task: TASK-0710 AC-01, AC-03, AC-04
func TestDoctorReportsTheSubnets(t *testing.T) {
	saved := openDoctorRuntime
	t.Cleanup(func() { openDoctorRuntime = saved })
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return &fakeDoctorRuntime{}, nil }
	dir := t.TempDir()
	report := func(s network.BridgeStatus, subnets network.SubnetState) map[string]doctor.Check {
		t.Helper()
		if err := persistBridgeStatus(dir, s, subnets); err != nil {
			t.Fatal(err)
		}
		return doctorChecks(t, "--state-dir", dir)
	}
	contains := func(text string, parts ...string) {
		t.Helper()
		for _, part := range parts {
			if !strings.Contains(text, part) {
				t.Errorf("%q does not say %q", text, part)
			}
		}
	}
	checks := report(network.BridgeStatus{}, network.SubnetState{})
	if check, ok := checks["bridge_subnet"]; ok {
		t.Errorf("the default: %+v", check)
	}
	v4, v6 := netip.MustParsePrefix("172.16.208.0/20"), netip.MustParsePrefix("fd48:616c:766f:1::/64")
	checks = report(network.BridgeStatus{State: network.BridgeWaiting, Want: 1400}, network.SubnetState{Chosen: []netip.Prefix{v4}})
	check := checks["bridge_subnet"]
	if check.Status != doctor.OK || checks["bridge_mtu"].Status != doctor.Warning || strings.Contains(check.Detail, settingIPv6) {
		t.Errorf("%+v, %+v", check, checks["bridge_mtu"])
	}
	contains(check.Detail, "172.16.208.0/20", "the default was in use", settingIPv4, config.DefaultEnvFile, "in the environment of the container")
	checks = report(network.BridgeStatus{}, network.SubnetState{Chosen: []netip.Prefix{v4, v6}})
	contains(checks["bridge_subnet"].Detail, "172.16.208.0/20 and fd48:616c:766f:1::/64", settingIPv4+" and "+settingIPv6)

	// The longest refusal that a guard makes.
	g := &network.Guard{Docker: takenDocker{}, Config: guardConfig(netip.MustParsePrefix(network.DefaultIPv4), netip.MustParsePrefix(network.DefaultIPv6), 443), PanelKnown: true,
		ChooseIPv4: true, ChooseIPv6: true}
	if _, _, err := g.Start(t.Context(), ""); err == nil {
		t.Fatal("started without a free range")
	}
	status, _ := g.Bridge()
	checks = report(status, g.SubnetState())
	if check = checks["bridge_network"]; check.Status != doctor.Failed {
		t.Errorf("%+v", check)
	}
	contains(check.Detail, "no server on this node starts", "no range for the halvo network is free: 172.29.0.0/16 overlaps", "fd48:616c:766f:2::/64 overlaps fd48:616c:766f::/46 of another Docker network")
	contains(check.Fix, "remove the cause", settingIPv4+" and "+settingIPv6, "restart halvod", config.DefaultEnvFile, "in the environment of the container")
	if _, ok := checks["bridge_subnet"]; ok {
		t.Error("a node without a network has a chosen range")
	}
}

// takenDocker has a network over every range.
type takenDocker struct{ settingsDocker }

func (takenDocker) Network(context.Context, string) (*network.NetworkInfo, error) { return nil, nil }
func (takenDocker) LocalNetworks(context.Context) ([]network.LocalNetwork, error) {
	return nil, nil
}
func (takenDocker) Disconnect(context.Context, string) (int, error) { return 0, nil }
func (takenDocker) Subnets(context.Context, string) ([]netip.Prefix, error) {
	return []netip.Prefix{netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("10.64.0.0/11"), netip.MustParsePrefix("fd48:616c:766f::/46")}, nil
}

// subnetConfig is the configuration of a node with an environment and flags.
func subnetConfig(t *testing.T, env map[string]string, args ...string) config.Config {
	t.Helper()
	args = append([]string{"run", "--env-file", "", "--tls-cert", "/tls/cert.pem", "--tls-key", "/tls/key.pem"}, args...)
	c, err := config.ParseEnv(args, config.Env{Lookup: func(key string) (string, bool) { v, ok := env[key]; return v, ok }})
	if err != nil {
		t.Fatal(args, env, err)
	}
	return c
}

// A setting counts as one of the operator from the command line and from the
// environment, also with the value of the default.
//
// Task: TASK-0710 AC-03
func TestTheSubnetSettingsOfTheOperator(t *testing.T) {
	for name, tc := range map[string]struct {
		args     []string
		env      map[string]string
		ip4, ip6 bool
	}{
		"nothing":     {},
		"flag":        {args: []string{"--" + flagIPv4, network.DefaultIPv4}, ip4: true},
		"environment": {env: map[string]string{settingIPv6: network.DefaultIPv6}, ip6: true},
	} {
		c := subnetConfig(t, tc.env, tc.args...)
		if got4, got6 := operatorSet(c, flagIPv4), operatorSet(c, flagIPv6); got4 != tc.ip4 || got6 != tc.ip6 {
			t.Errorf("%s: IPv4 %t, IPv6 %t", name, got4, got6)
		}
	}
}

// The diagnostics show the subnets that the network has, not the ones of the
// settings, and the node keeps the choice in its database.
//
// Task: TASK-0710 AC-02
func TestTheSubnetsInForce(t *testing.T) {
	db, err := store.Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	chosen := store.BridgeSubnets{IPv4: store.BridgeSubnet{Subnet: netip.MustParsePrefix("172.16.208.0/20"), Confirmed: true}, IPv6: store.BridgeSubnet{Subnet: netip.MustParsePrefix(network.DefaultIPv6)}}
	if err = db.SetBridgeSubnets(t.Context(), chosen); err != nil {
		t.Fatal(err)
	}
	d := ordinary(t)
	g := &network.Guard{Docker: takenDocker{}, Config: guardConfig(d.config.BridgeIPv4, d.config.BridgeIPv6, 443)}
	if err = loadSubnets(t.Context(), subnetConfig(t, nil), db, g); err != nil {
		t.Fatal(err)
	}
	c := d.config
	d.live = withSubnets(func() liveSettings { return liveSettings{Config: c} }, g.Subnets)
	text, _ := d.collect(t.Context(), &daemonv1.CollectDiagnostics{IncludeEndpoints: true})
	lines := strings.Split(text, "\n")
	if !slices.Contains(lines, "bridge: 172.16.208.0/20") || !slices.Contains(lines, "bridge: "+network.DefaultIPv6) || strings.Contains(text, "172.29.") {
		t.Error(text)
	}
}

// A new halvod on the same node chooses only what the operator did not set, starts
// from the choice in its database and keeps a new one there.
//
// Task: TASK-0710 AC-02, AC-03
func TestTheGuardGetsTheSubnetsOfTheNode(t *testing.T) {
	v4, v6 := netip.MustParsePrefix("10.71.208.0/20"), netip.MustParsePrefix("fd48:616c:766f:2::/64")
	own4, own6 := netip.MustParsePrefix("10.50.0.0/16"), netip.MustParsePrefix("fd12:3456:789a:1::/64")
	for name, tc := range map[string]struct {
		env                map[string]string
		choose4, choose6   bool
		wantIPv4, wantIPv6 netip.Prefix
	}{
		"nothing set": {nil, true, true, v4, v6},
		"IPv4":        {map[string]string{settingIPv4: own4.String()}, false, true, own4, v6},
		"IPv6":        {map[string]string{settingIPv6: own6.String()}, true, false, v4, own6},
	} {
		t.Run(name, func(t *testing.T) {
			db, err := store.Open(t.Context(), t.TempDir(), 1)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			kept := store.BridgeSubnets{IPv4: store.BridgeSubnet{Subnet: v4, Confirmed: true}, IPv6: store.BridgeSubnet{Subnet: v6, Confirmed: true}}
			if err = db.SetBridgeSubnets(t.Context(), kept); err != nil {
				t.Fatal(err)
			}
			c := subnetConfig(t, tc.env)
			g := &network.Guard{Docker: takenDocker{}, Config: guardConfig(c.BridgeIPv4, c.BridgeIPv6, 443)}
			if err = loadSubnets(t.Context(), c, db, g); err != nil {
				t.Fatal(err)
			}
			if g.ChooseIPv4 != tc.choose4 || g.ChooseIPv6 != tc.choose6 {
				t.Errorf("chooses IPv4 %t, IPv6 %t", g.ChooseIPv4, g.ChooseIPv6)
			}
			if got4, got6 := g.Subnets(); got4 != tc.wantIPv4 || got6 != tc.wantIPv6 {
				t.Errorf("subnets %s and %s, want %s and %s", got4, got6, tc.wantIPv4, tc.wantIPv6)
			}
			next := network.SubnetChoice{IPv4: network.ChosenSubnet{Subnet: netip.MustParsePrefix("10.77.208.0/20")}, IPv6: network.ChosenSubnet{Subnet: v6, Confirmed: true}}
			if err = g.SaveSubnets(t.Context(), next); err != nil {
				t.Fatal(err)
			}
			got, err := db.BridgeSubnets(t.Context())
			if want := (store.BridgeSubnets{IPv4: store.BridgeSubnet(next.IPv4), IPv6: store.BridgeSubnet(next.IPv6)}); err != nil || got != want {
				t.Errorf("the node keeps %+v, %v", got, err)
			}
		})
	}
}
