package network

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
)

// subnetTest is a node without a setting for its subnets. What it keeps
// survives a restart, like its database.
type subnetTest struct {
	*testing.T
	g      *Guard
	d      *fakeDocker
	n      *fakeNFT
	q      *fakeQuarantine
	kept   SubnetChoice
	saves  int
	routes []netip.Prefix
	log    bytes.Buffer
	set    Config // the subnets of the operator, if any
}

func newSubnetTest(t *testing.T) *subnetTest {
	s := &subnetTest{T: t, d: &fakeDocker{}}
	s.restart()
	return s
}

// restart is a new halvod on the same node.
func (s *subnetTest) restart() {
	s.Helper()
	d := s.d
	s.g, s.d, s.n, s.q = guard()
	s.g.Docker, s.d = d, d
	s.g.PanelKnown = true
	s.g.Logger = slog.New(slog.NewTextHandler(&s.log, nil))
	s.g.ChooseIPv4, s.g.ChooseIPv6 = !s.set.IPv4.IsValid(), !s.set.IPv6.IsValid()
	if s.set.IPv4.IsValid() {
		s.g.Config.IPv4 = s.set.IPv4
	}
	if s.set.IPv6.IsValid() {
		s.g.Config.IPv6 = s.set.IPv6
	}
	s.g.Routes = func(string) ([]netip.Prefix, error) { return s.routes, nil }
	s.g.SaveSubnets = func(_ context.Context, c SubnetChoice) error { s.kept, s.saves = c, s.saves+1; return nil }
	if err := s.g.LoadSubnets(s.Context(), s.kept); err != nil {
		s.Fatal(err)
	}
}

func (s *subnetTest) start() error {
	_, _, err := s.g.Start(s.Context(), "")
	return err
}

// remove is `docker network rm halvo` by hand.
func (s *subnetTest) remove() { s.d.network = nil }

// want checks the network, what the guard uses and what the node keeps.
func (s *subnetTest) want(what, ipv4, ipv6 string) {
	s.Helper()
	v4, v6 := netip.MustParsePrefix(ipv4), netip.MustParsePrefix(ipv6)
	if s.d.network == nil || s.d.network.IPv4 != v4 || s.d.network.IPv6 != v6 {
		s.Fatalf("%s: network %+v, want %s and %s", what, s.d.network, v4, v6)
	}
	if g4, g6 := s.g.Subnets(); g4 != v4 || g6 != v6 {
		s.Errorf("%s: the guard uses %s and %s, want %s and %s", what, g4, g6, v4, v6)
	}
	if err := s.g.Require(); err != nil {
		s.Errorf("%s: starts: %v", what, err)
	}
	if gw, err := s.g.Gateway(); err != nil || gw != v4.Addr().Next() {
		s.Errorf("%s: gateway %s, %v", what, gw, err)
	}
	want := SubnetChoice{}
	var chosen []netip.Prefix
	if s.g.ChooseIPv4 {
		want.IPv4 = ChosenSubnet{v4, true}
		if v4 != rangesIPv4[0] {
			chosen = append(chosen, v4)
		}
	}
	if s.g.ChooseIPv6 {
		want.IPv6 = ChosenSubnet{v6, true}
		if v6 != rangesIPv6[0] {
			chosen = append(chosen, v6)
		}
	}
	if s.kept != want {
		s.Errorf("%s: the node keeps %+v, want %+v", what, s.kept, want)
	}
	if state := s.g.SubnetState(); !slices.Equal(state.Chosen, chosen) || state.Fix != "" {
		s.Errorf("%s: state %+v, want %v chosen", what, state, chosen)
	}
}

// wantRefused checks that no server starts, and that the reason and the fix name
// all of the texts.
func (s *subnetTest) wantRefused(what string, err error, texts ...string) {
	s.Helper()
	if s.g.Require() == nil {
		s.Errorf("%s: starts are allowed", what)
	}
	var refused *SubnetError
	if !errors.As(err, &refused) {
		s.Fatalf("%s: %v is no refusal because of the subnets", what, err)
	}
	b, _ := s.g.Bridge()
	fix := s.g.SubnetState().Fix
	if b.State != BridgeUnusable || b.Reason != "network: "+refused.Problem || fix != refused.Fix {
		s.Errorf("%s: %+v and %q, want %+v", what, b, fix, refused)
	}
	for _, text := range append(texts, "restart halvod") {
		if !strings.Contains(err.Error(), text) {
			s.Errorf("%s: %q does not name %q", what, err, text)
		}
	}
}

const (
	settingIPv4 = "HALVOD_BRIDGE_IPV4_SUBNET"
	settingIPv6 = "HALVOD_BRIDGE_IPV6_SUBNET"

	secondIPv4 = "172.16.208.0/20"
	thirdIPv4  = "10.71.208.0/20"
	secondIPv6 = "fd48:616c:766f:1::/64"
)

// A new node takes the first range that is free, each family for itself, and says
// so. Without a conflict it takes the default and says nothing.
//
// Task: TASK-0710 AC-01
func TestANewNodeTakesAFreeRange(t *testing.T) {
	for name, tc := range map[string]struct {
		routes, networks, panel []string
		ipv4, ipv6, log         string
	}{
		"nothing in use":             {routes: []string{"10.0.0.0/16", "192.168.1.0/24"}, networks: []string{"172.18.0.0/16"}, ipv4: DefaultIPv4, ipv6: DefaultIPv6},
		"a host route":               {routes: []string{"172.29.8.0/24"}, ipv4: secondIPv4, ipv6: DefaultIPv6, log: "172.29.0.0/16 overlaps the host route 172.29.8.0/24"},
		"another Docker network":     {networks: []string{DefaultIPv4}, ipv4: secondIPv4, ipv6: DefaultIPv6, log: "172.29.0.0/16 overlaps 172.29.0.0/16 of another Docker network"},
		"a VPN over 172.16.0.0/12":   {routes: []string{"172.16.0.0/12"}, ipv4: thirdIPv4, ipv6: DefaultIPv6, log: "the host route 172.16.0.0/12"},
		"both families":              {routes: []string{DefaultIPv4, DefaultIPv6}, ipv4: secondIPv4, ipv6: secondIPv6, log: "fd48:616c:766f::/64 overlaps the host route"},
		"only IPv6":                  {networks: []string{DefaultIPv6}, ipv4: DefaultIPv4, ipv6: secondIPv6, log: "of another Docker network"},
		"10.0.0.0/8 and a network":   {routes: []string{"10.0.0.0/8"}, networks: []string{"172.29.0.0/24"}, ipv4: secondIPv4, ipv6: DefaultIPv6, log: "of another Docker network"},
		"the panel has no own route": {panel: []string{"172.29.3.4"}, ipv4: secondIPv4, ipv6: DefaultIPv6, log: "the address 172.29.3.4 of the panel"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSubnetTest(t)
			for _, r := range tc.routes {
				s.routes = append(s.routes, netip.MustParsePrefix(r))
			}
			for _, o := range tc.networks {
				s.d.others = append(s.d.others, netip.MustParsePrefix(o))
			}
			for _, a := range tc.panel {
				s.g.Config.PanelAddrs = append(s.g.Config.PanelAddrs, netip.MustParseAddr(a))
			}
			if err := s.start(); err != nil {
				t.Fatal(err)
			}
			s.want("first start", tc.ipv4, tc.ipv6)
			if s.q.calls != 0 || s.d.creates != 1 {
				t.Errorf("%d quarantines, %d networks", s.q.calls, s.d.creates)
			}
			s.g.Tick(t.Context(), false)
			if said := strings.Count(s.log.String(), "a default subnet of the halvo network is in use"); said != min(len(tc.log), 1) || !strings.Contains(s.log.String(), tc.log) {
				t.Errorf("said %d times:\n%s", said, s.log.String())
			}
		})
	}
}

// The rules are written and read back for the chosen range before any container can
// join the network, and nothing has the default any more.
//
// Task: TASK-0710 AC-05
// AC: SPEC-0002 AC-26
func TestTheRulesAreThereBeforeTheChosenRangeIsUsed(t *testing.T) {
	s := newSubnetTest(t)
	s.routes = prefixes(DefaultIPv4, DefaultIPv6)
	var steps []string
	step := func(name string) {
		steps = append(steps, name)
		if s.g.Require() == nil {
			t.Errorf("%s: a container could join the network already", name)
		}
		if _, err := s.g.BeginStart(t.Context()); err == nil {
			t.Errorf("%s: a start began", name)
		}
	}
	s.g.SaveSubnets = func(_ context.Context, c SubnetChoice) error {
		step("save")
		s.kept = c
		return nil
	}
	s.d.onCreate = func(_ context.Context, c Config) error {
		step("create")
		if c.IPv4 != rangesIPv4[1] || c.IPv6 != rangesIPv6[1] || s.kept != (SubnetChoice{ChosenSubnet{c.IPv4, false}, ChosenSubnet{c.IPv6, false}}) {
			t.Errorf("Docker gets %s and %s, the node keeps %+v", c.IPv4, c.IPv6, s.kept)
		}
		return nil
	}
	s.n.beforeApply = func() { step("rules") }
	s.g.OnApplied = func(string) error { step("read back"); return nil }
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"save", "create", "save", "rules", "read back"}; !slices.Equal(steps, want) {
		t.Errorf("steps %v, want %v", steps, want)
	}
	s.g.OnApplied = nil
	s.want("started", secondIPv4, secondIPv6)
	out := netip.MustParseAddr("192.0.2.1")
	if err := s.g.SetEgress(ids.New(ids.Server), netip.MustParseAddr("172.29.0.5"), out); err == nil {
		t.Error("a rule for an address in the default range")
	}
	if err := s.g.SetEgress(ids.New(ids.Server), netip.MustParseAddr("172.16.208.5"), out); err != nil {
		t.Error("a rule for an address in the chosen range:", err)
	}
	if rules := strings.Join(s.n.rules, "\n"); !strings.Contains(rules, "172.16.208.5") || strings.Contains(rules, "172.29.") {
		t.Errorf("rules:\n%s", rules)
	}
}

// A restart, another MTU and a network that somebody removed keep the range, also
// after the default is free again. What takes the range later is reported.
//
// Task: TASK-0710 AC-02
func TestTheChosenRangeStays(t *testing.T) {
	s := newSubnetTest(t)
	s.routes = prefixes(DefaultIPv4)
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	s.routes = nil
	s.restart()
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	s.want("restart", secondIPv4, DefaultIPv6)
	s.g.SetBridgeMTU(1400)
	s.g.Tick(t.Context(), false)
	s.g.followMTU(t.Context())
	if !slices.Equal(s.d.created, []uint32{0, 1400}) {
		t.Errorf("created with the MTUs %v", s.d.created)
	}
	s.want("another MTU", secondIPv4, DefaultIPv6)
	s.remove()
	s.g.Tick(t.Context(), false)
	s.want("removed while halvod ran", secondIPv4, DefaultIPv6)
	s.remove()
	s.restart()
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	s.want("removed while halvod was stopped", secondIPv4, DefaultIPv6)

	kept := s.kept
	s.routes = prefixes("172.16.0.0/16")
	s.remove()
	s.restart()
	s.wantRefused("a later conflict", s.start(), "172.16.208.0/20 of the halvo network overlaps the host route 172.16.0.0/16", settingIPv4)
	if s.d.network != nil || s.kept != kept {
		t.Errorf("network %+v, kept %+v", s.d.network, s.kept)
	}
	s.routes = nil
	s.g.Tick(t.Context(), false)
	s.want("the conflict is gone", secondIPv4, DefaultIPv6)
}

// A node of an earlier version keeps its default, also when it is in use at a time
// at which there is no network.
//
// Task: TASK-0710 AC-02
func TestAnExistingDefaultNetworkStays(t *testing.T) {
	s := newSubnetTest(t)
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	s.kept = SubnetChoice{}
	s.routes = prefixes("172.16.0.0/12")
	s.restart()
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	s.want("the first start of this version", DefaultIPv4, DefaultIPv6)
	s.remove()
	s.restart()
	s.wantRefused("removed", s.start(), "the host route 172.16.0.0/12", settingIPv4)
}

// A network in another range of the lists is not a deviation where the operator set
// nothing: its servers go on, and the choice follows it.
//
// Task: TASK-0710 AC-02
func TestTheChoiceFollowsTheNetwork(t *testing.T) {
	chosen := func() *subnetTest {
		s := newSubnetTest(t)
		s.routes = prefixes(DefaultIPv4)
		if err := s.start(); err != nil {
			t.Fatal(err)
		}
		s.want("a chosen range", secondIPv4, DefaultIPv6)
		s.routes = nil
		return s
	}
	goesOn := func(s *subnetTest, what string) {
		t.Helper()
		s.d.network.Containers = 3
		s.restart()
		if err := s.start(); err != nil || s.q.calls != 0 || s.d.disconnected != 0 {
			t.Fatalf("%s: %v, %d quarantines, %d disconnects", what, err, s.q.calls, s.d.disconnected)
		}
		s.want(what, DefaultIPv4, DefaultIPv6)
		s.remove()
		s.restart()
		if err := s.start(); err != nil {
			t.Fatal(err)
		}
		s.want(what+", removed", DefaultIPv4, DefaultIPv6)
	}

	// The operator sets the default, moves the node to it and later removes the line.
	s := chosen()
	s.set.IPv4 = netip.MustParsePrefix(DefaultIPv4)
	s.remove()
	s.restart()
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	if s.g.Require() != nil || s.d.network.IPv4 != s.set.IPv4 || s.kept.IPv4.Subnet != rangesIPv4[1] {
		t.Fatalf("the default as a setting: network %+v, kept %+v", s.d.network, s.kept)
	}
	s.set = Config{}
	goesOn(s, "without the setting")

	// An older halvod, which knows only the default, made the network meanwhile.
	s = chosen()
	s.remove()
	old, _, _, _ := guard()
	old.Docker = s.d
	if _, _, err := old.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	goesOn(s, "after an older version")

	// A network that is refused for another reason leaves no trace.
	s = chosen()
	kept := s.kept
	s.d.network.IPv4, s.d.network.GatewayIPv4, s.d.network.Internal = rangesIPv4[2], rangesIPv4[2].Addr().Next(), true
	s.restart()
	if err := s.start(); err == nil || s.kept != kept {
		t.Fatalf("an internal network: %v, kept %+v", err, s.kept)
	}
	s.remove()
	s.g.Tick(t.Context(), false)
	s.want("the internal network is gone", secondIPv4, DefaultIPv6)
}

// Docker can refuse a range for a network that halvod does not see. The next check
// takes another one, whichever of the two families it was.
//
// Task: TASK-0710 AC-01, AC-04
func TestDockerRefusesARange(t *testing.T) {
	overlaps := errors.New("invalid pool request: Pool overlaps with other one on this address space")
	for name, tc := range map[string]struct {
		refuses    []netip.Prefix
		ipv4, ipv6 string
		checks     int
	}{
		"IPv4":                  {rangesIPv4[:1], secondIPv4, DefaultIPv6, 1},
		"IPv6":                  {rangesIPv6[:1], DefaultIPv4, secondIPv6, 1},
		"both":                  {[]netip.Prefix{rangesIPv4[0], rangesIPv6[0]}, secondIPv4, secondIPv6, 2},
		"all but the last ones": {slices.Concat(rangesIPv4[:4], rangesIPv6[:2]), rangesIPv4[4].String(), rangesIPv6[2].String(), 7},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSubnetTest(t)
			s.g.SetBridgeMTU(1400)
			s.d.onCreate = func(_ context.Context, c Config) error {
				if slices.Contains(tc.refuses, c.IPv4) || slices.Contains(tc.refuses, c.IPv6) {
					return overlaps
				}
				return nil
			}
			err := s.start()
			s.wantRefused("the first range", err, "Docker does not create the halvo network with 172.29.0.0/16", overlaps.Error(), "tries the next range", settingIPv4+" and "+settingIPv6)
			if !errors.Is(err, overlaps) {
				t.Errorf("%v hides the error of Docker", err)
			}
			for i := range tc.checks {
				if s.d.network != nil {
					t.Fatalf("a network after %d checks, want %d", i, tc.checks)
				}
				s.g.Tick(t.Context(), false)
			}
			s.want("the next checks", tc.ipv4, tc.ipv6)
			// The overlap says nothing about the MTU.
			if b, _ := s.g.Bridge(); b != (BridgeStatus{MTU: 1400, Want: 1400}) {
				t.Errorf("bridge %+v", b)
			}
			if !strings.Contains(s.log.String(), "Docker refuses ") {
				t.Errorf("the log does not say why:\n%s", s.log.String())
			}
		})
	}

	// After the last range comes the first one again.
	s := newSubnetTest(t)
	var asked [][2]netip.Prefix
	refuse := true
	s.d.onCreate = func(_ context.Context, c Config) error {
		if asked = append(asked, [2]netip.Prefix{c.IPv4, c.IPv6}); refuse {
			return overlaps
		}
		return nil
	}
	_ = s.start()
	all := len(rangesIPv4) * len(rangesIPv6)
	for range all / 2 { // a check tries it twice, before and after the quarantine
		s.g.Tick(t.Context(), false)
	}
	s.g.Tick(t.Context(), false)
	if len(asked) != all+2 || asked[all] != asked[0] || asked[all+1] != asked[1] {
		t.Errorf("%d attempts: %v", len(asked), asked)
	}
	for i, a := range asked[:min(all, len(asked))] {
		if slices.Contains(asked[:i], a) {
			t.Errorf("%v twice before the others", a)
		}
	}
	refuse = false
	s.g.Tick(t.Context(), false)
	s.want("Docker takes a range", DefaultIPv4, secondIPv6)
}

// Any other refusal says nothing about the range, so halvod stays on it.
//
// Task: TASK-0710 AC-04
func TestDockerRefusesTheNetwork(t *testing.T) {
	s := newSubnetTest(t)
	s.d.onCreate = func(context.Context, Config) error { return errors.New("no space left on device") }
	s.wantRefused("a full disk", s.start(), "172.29.0.0/16", "no space left on device", "goes on with the same subnets", settingIPv4+" and "+settingIPv6)
	for range 3 {
		s.g.Tick(t.Context(), false)
	}
	if s.kept != (SubnetChoice{ChosenSubnet{rangesIPv4[0], false}, ChosenSubnet{rangesIPv6[0], false}}) {
		t.Errorf("kept %+v", s.kept)
	}
	s.d.onCreate = nil
	s.g.Tick(t.Context(), false)
	s.want("there is space again", DefaultIPv4, DefaultIPv6)

	// An answer that did not come is no refusal.
	s = newSubnetTest(t)
	s.d.onCreate = func(context.Context, Config) error { return context.DeadlineExceeded }
	var refused *SubnetError
	if err := s.start(); err == nil || errors.As(err, &refused) {
		t.Errorf("a slow Docker: %v", err)
	}

	// The range of the operator and one that the node had are not given up.
	s = newSubnetTest(t)
	s.set = Config{IPv4: netip.MustParsePrefix("10.50.0.0/16"), IPv6: rangesIPv6[0]}
	s.restart()
	s.g.SetBridgeMTU(1400)
	s.d.onCreate = func(context.Context, Config) error { return errors.New("networks have overlapping IPv4") }
	s.wantRefused("a setting", s.start(), "10.50.0.0/16", "goes on with the same subnets", settingIPv4)
	s.d.onCreate = nil
	s.g.Tick(t.Context(), false)
	if s.g.Require() != nil || s.d.network.IPv4 != s.set.IPv4 || s.d.network.MTU != 1400 {
		t.Errorf("network %+v", s.d.network)
	}
}

// Docker does not say which of the two ranges it refuses, so the message names both
// settings, also when only one of the ranges is still free to change.
//
// Task: TASK-0710 AC-04
func TestARefusalNamesBothSettings(t *testing.T) {
	for _, problem := range []string{"Pool overlaps with other one on this address space", "invalid pool request"} {
		s := newSubnetTest(t)
		s.kept.IPv4 = ChosenSubnet{rangesIPv4[1], true}
		s.restart()
		s.d.onCreate = func(context.Context, Config) error { return errors.New(problem) }
		s.wantRefused(problem, s.start(), secondIPv4, settingIPv4+" and "+settingIPv6)
	}
}

// replacement is a network that somebody made in other ranges of the lists.
func replacement(ipv4, ipv6 netip.Prefix) *NetworkInfo {
	return &NetworkInfo{ID: "replacement", Driver: "bridge", BridgeName: BridgeName, IPv4: ipv4, IPv6: ipv6, GatewayIPv4: ipv4.Addr().Next(), IPv6Enabled: true, ICC: true, IPMasquerade: true}
}

// Somebody recreates the network in another range while halvod runs: servers get
// its gateway, never the one of the former network.
//
// Task: TASK-0710 AC-02; SPEC-0005 D48
func TestAttackTheNetworkMovesWhileHalvodRuns(t *testing.T) {
	started := func(t *testing.T) *subnetTest {
		t.Helper()
		s := newSubnetTest(t)
		s.routes = prefixes(DefaultIPv4)
		if err := s.start(); err != nil {
			t.Fatal(err)
		}
		return s
	}
	t.Run("no server runs", func(t *testing.T) {
		s := started(t)
		s.d.network = replacement(rangesIPv4[0], rangesIPv6[1])
		if err := s.g.check(t.Context()); err != nil {
			t.Fatal(err)
		}
		if gw, err := s.g.Gateway(); err == nil || s.g.Require() == nil {
			t.Errorf("before the guard is verified again: gateway %s, starts %v", gw, s.g.Require())
		}
		s.g.Tick(t.Context(), false)
		s.want("after the check", DefaultIPv4, secondIPv6)
		if s.q.calls != 0 {
			t.Errorf("%d quarantines", s.q.calls)
		}
	})
	t.Run("while the rules are written", func(t *testing.T) {
		s := started(t)
		s.g.setVerified(false, netip.Addr{})
		s.n.beforeApply = func() { s.d.network = replacement(rangesIPv4[0], rangesIPv6[0]) }
		s.g.Tick(t.Context(), false)
		s.want("after the check", DefaultIPv4, DefaultIPv6)
	})
	t.Run("with the rule of a server", func(t *testing.T) {
		s := started(t)
		out, server := netip.MustParseAddr("192.0.2.1"), ids.New(ids.Server)
		if err := s.g.SetEgress(server, netip.MustParseAddr("172.16.208.5"), out); err != nil {
			t.Fatal(err)
		}
		s.d.network = replacement(rangesIPv4[0], rangesIPv6[0])
		s.g.Tick(t.Context(), false)
		if s.q.calls != 1 || s.g.Require() == nil {
			t.Fatalf("%d quarantines, starts %v: its container has no network any more", s.q.calls, s.g.Require())
		}
		if err := s.g.ClearEgress(server); err != nil { // the quarantine stopped it
			t.Fatal(err)
		}
		s.g.Tick(t.Context(), false)
		s.want("after the quarantine", DefaultIPv4, DefaultIPv6)
		if err := s.g.SetEgress(server, netip.MustParseAddr("172.29.0.5"), out); err != nil {
			t.Error(err)
		}
	})
}

// The range of a network that halvod refuses is not taken over, also while it
// replaces its own network for another MTU or loads what the node kept.
//
// Task: TASK-0710 AC-02
func TestARefusedNetworkLeavesNoTrace(t *testing.T) {
	bad := replacement(rangesIPv4[3], rangesIPv6[1])
	bad.Internal = true
	s := newSubnetTest(t)
	s.routes = prefixes(DefaultIPv4)
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	s.g.SetBridgeMTU(1400)
	s.g.Tick(t.Context(), false)
	s.d.onCreate = func(context.Context, Config) error { return errors.New("no") }
	s.g.followMTU(t.Context())
	s.d.network, s.d.onCreate = bad, nil
	s.g.Tick(t.Context(), false)
	s.remove()
	s.g.Tick(t.Context(), false)
	s.want("while it replaces its network", secondIPv4, DefaultIPv6)

	s.d.network = bad
	s.restart()
	if v4, v6 := s.g.Subnets(); v4 != rangesIPv4[1] || v6 != rangesIPv6[0] {
		t.Errorf("loaded %s and %s", v4, v6)
	}
}

// Whatever Docker refuses, and in whatever order: a network that is there keeps its
// ranges, the node keeps those of the network, and servers start again once Docker
// takes a range.
//
// Task: TASK-0710 AC-01, AC-02, AC-04
func TestRandomRefusalsOfDocker(t *testing.T) {
	for seed := range uint64(25) {
		r := rand.New(rand.NewPCG(seed, 710)) //nolint:gosec // the same order in every run
		s := newSubnetTest(t)
		bad := map[netip.Prefix]bool{}
		s.d.onCreate = func(_ context.Context, c Config) error {
			if bad[c.IPv4] || bad[c.IPv6] {
				return errors.New("Pool overlaps with other one on this address space")
			}
			return nil
		}
		for range 15 {
			before := s.d.network
			switch r.IntN(6) {
			case 0:
				bad[rangesIPv4[r.IntN(len(rangesIPv4))]] = true
			case 1:
				bad[rangesIPv6[r.IntN(len(rangesIPv6))]] = true
			case 2:
				clear(bad)
			case 3:
				s.remove()
				before = nil
			case 4:
				s.restart()
				_ = s.start()
			case 5:
				s.g.SetBridgeMTU([]uint32{1300, 1350, 1400}[r.IntN(3)])
			}
			s.g.Tick(t.Context(), false)
			s.g.followMTU(t.Context())
			now := s.d.network
			if len(s.g.refused) > len(rangesIPv4)*len(rangesIPv6) {
				t.Fatalf("seed %d: %d refused pairs", seed, len(s.g.refused))
			}
			if before != nil && now != nil && (before.IPv4 != now.IPv4 || before.IPv6 != now.IPv6) {
				t.Fatalf("seed %d: the network moved from %s to %s", seed, before.IPv4, now.IPv4)
			}
			if s.g.Require() == nil && (s.kept.IPv4.Subnet != now.IPv4 || s.kept.IPv6.Subnet != now.IPv6) {
				t.Fatalf("seed %d: kept %+v, network %+v", seed, s.kept, now)
			}
		}
		clear(bad)
		s.g.Tick(t.Context(), false)
		if err := s.g.Require(); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
}

// What failed with one range is no reason to leave out the MTU with the next.
//
// Task: TASK-0710 AC-01; TASK-0675 AC-02
func TestAnotherRangeGetsTheMTU(t *testing.T) {
	s := newSubnetTest(t)
	s.g.SetBridgeMTU(1400)
	s.d.onCreate = func(_ context.Context, c Config) error {
		if c.IPv4 == rangesIPv4[0] {
			s.routes = prefixes(DefaultIPv4) // of a VPN that starts just now
			return errors.New("numerical result out of range")
		}
		return nil
	}
	if err := s.start(); err == nil {
		t.Fatal("started")
	}
	s.g.Tick(t.Context(), false)
	s.want("the next range", secondIPv4, DefaultIPv6)
	if b, _ := s.g.Bridge(); b != (BridgeStatus{MTU: 1400, Want: 1400}) {
		t.Errorf("bridge %+v", b)
	}
}

// An address of the panel that no rule can have refuses the servers, as before. It
// does not end halvod, or nobody could repair the node from the panel.
//
// Task: TASK-0710
func TestAnInvalidPanelAddressDoesNotEndTheDaemon(t *testing.T) {
	g, _, _, _ := guard()
	g.Config.PanelAddrs, g.PanelKnown = []netip.Addr{netip.MustParseAddr("fe80::1%eth0")}, true
	if err := g.LoadSubnets(t.Context(), SubnetChoice{}); err != nil {
		t.Errorf("the subnets: %v", err)
	}
	if _, _, err := g.Start(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "invalid panel address") || g.Require() == nil {
		t.Errorf("start: %v", err)
	}
	g.Resolve = func(context.Context) ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("10.9.9.9")}, nil }
	g.Tick(t.Context(), false)
	if err := g.Require(); err != nil {
		t.Errorf("with a good address: %v", err)
	}
	g.ChooseIPv4 = true
	if err := g.LoadSubnets(t.Context(), SubnetChoice{IPv4: ChosenSubnet{rangesIPv6[0], true}}); err == nil {
		t.Error("a stored subnet of the other family")
	}
}

// Until Docker had the network once, nothing is decided: a race with another
// network ends in the next range. A crash after the creation keeps the range.
//
// Task: TASK-0710 AC-01, AC-02
func TestAChoiceCountsOnceDockerHadIt(t *testing.T) {
	s := newSubnetTest(t)
	s.d.onCreate = func(_ context.Context, c Config) error {
		if c.IPv4 == rangesIPv4[0] {
			s.d.others = append(s.d.others, c.IPv4) // somebody was faster
			return errors.New("invalid pool request: Pool overlaps with other one on this address space")
		}
		return nil
	}
	if err := s.start(); err == nil || s.kept.IPv4 != (ChosenSubnet{rangesIPv4[0], false}) || s.g.Require() == nil {
		t.Fatalf("%v, kept %+v", err, s.kept)
	}
	s.g.Tick(t.Context(), false)
	s.want("the next check", secondIPv4, DefaultIPv6)

	// The answer of Docker or the second write is lost with halvod.
	s.kept.IPv4.Confirmed, s.kept.IPv6.Confirmed, s.d.others = false, false, nil
	s.restart()
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	s.want("after a crash", secondIPv4, DefaultIPv6)

	// Halvod wrote the choice and crashed before Docker did anything.
	s.kept.IPv4.Confirmed, s.kept.IPv6.Confirmed = false, false
	s.remove()
	s.d.onCreate = nil
	s.restart()
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	s.want("a new choice", DefaultIPv4, DefaultIPv6)
}

// A node that lost its database knows its network again by the ranges of the
// lists, before the rules of its running servers are made. Any other range and any
// other difference is refused, and nothing is kept of it.
//
// Task: TASK-0710 AC-02
func TestANetworkInARangeOfTheListIsOurs(t *testing.T) {
	network := func(ipv4, ipv6 string) *NetworkInfo {
		c := config()
		v4 := netip.MustParsePrefix(ipv4)
		return &NetworkInfo{ID: "former", Own: true, Driver: "bridge", BridgeName: c.Bridge, IPv4: v4, IPv6: netip.MustParsePrefix(ipv6), GatewayIPv4: v4.Addr().Next(), IPv6Enabled: true, ICC: true, IPMasquerade: true}
	}
	for i, v4 := range rangesIPv4 {
		v6 := rangesIPv6[i%len(rangesIPv6)]
		s := newSubnetTest(t)
		s.d.network = network(v4.String(), v6.String())
		s.restart()
		if err := s.g.SetEgress(ids.New(ids.Server), v4.Addr().Next().Next(), netip.MustParseAddr("192.0.2.1")); err != nil {
			t.Errorf("%s: the rule of a running server: %v", v4, err)
		}
		if err := s.start(); err != nil {
			t.Fatal(v4, err)
		}
		s.want("without a database", v4.String(), v6.String())
	}
	s := newSubnetTest(t)
	s.d.network = network("172.30.0.0/16", DefaultIPv6)
	s.restart()
	s.wantRefused("another range", s.start(), "has 172.30.0.0/16, but halvod is to use 172.29.0.0/16", "docker network rm halvo", settingIPv4)
	s.d.network = network(secondIPv4, DefaultIPv6)
	s.d.network.Internal = true
	s.restart()
	if err := s.start(); err == nil || !strings.Contains(err.Error(), "has other settings; fix or remove it") || s.g.Require() == nil {
		t.Errorf("an internal network: %v", err)
	}
	if s.saves != 0 || s.d.network.ID != "former" {
		t.Errorf("kept %+v, network %+v", s.kept, s.d.network)
	}
}

// A subnet of the operator is used or refused, also when it is the default, and
// the other family is still chosen.
//
// Task: TASK-0710 AC-03
func TestASubnetOfTheOperatorIsNeverReplaced(t *testing.T) {
	s := newSubnetTest(t)
	s.set.IPv4 = netip.MustParsePrefix(DefaultIPv4)
	s.routes = prefixes(DefaultIPv4, DefaultIPv6)
	s.restart()
	s.wantRefused("the default as a setting", s.start(), "the host route 172.29.0.0/16", settingIPv4)
	if s.d.creates != 0 || s.saves != 0 || strings.Contains(s.g.SubnetState().Fix, settingIPv6) {
		t.Errorf("%d networks, kept %+v, fix %q", s.d.creates, s.kept, s.g.SubnetState().Fix)
	}
	s.set.IPv4 = netip.MustParsePrefix("10.50.0.0/16")
	s.restart()
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	s.want("a range of the operator", "10.50.0.0/16", secondIPv6)

	// From the range of halvod to one of the operator, and back.
	s = newSubnetTest(t)
	s.routes = prefixes(DefaultIPv4)
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	kept := s.kept
	s.set = Config{IPv4: netip.MustParsePrefix("10.50.0.0/16"), IPv6: rangesIPv6[0]}
	s.restart()
	s.wantRefused("the former network", s.start(), "has 172.16.208.0/20, but halvod is to use 10.50.0.0/16", "docker network rm halvo", settingIPv4)
	if s.d.network == nil || s.d.creates != 1 {
		t.Error("halvod moved the network")
	}
	s.remove()
	s.g.Tick(t.Context(), false)
	if s.d.network == nil || s.d.network.IPv4 != s.set.IPv4 || s.kept != kept || s.g.Require() != nil {
		t.Errorf("network %+v, kept %+v", s.d.network, s.kept)
	}
	s.set = Config{}
	s.remove()
	s.restart()
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	s.want("without the setting", secondIPv4, DefaultIPv6)
}

// With every range in use the node refuses, names what is in the way and the
// setting, keeps nothing and goes on by itself when a range is free.
//
// Task: TASK-0710 AC-04
func TestNoRangeIsFree(t *testing.T) {
	s := newSubnetTest(t)
	s.routes = prefixes("0.0.0.0/1", "128.0.0.0/1")
	s.wantRefused("OpenVPN def1", s.start(), "no range for the halvo network is free", "172.29.0.0/16 overlaps the host route 128.0.0.0/1", "10.83.208.0/20 overlaps the host route 0.0.0.0/1", settingIPv4)
	if s.d.creates != 0 || s.saves != 0 || strings.Contains(s.g.SubnetState().Fix, settingIPv6) {
		t.Errorf("%d networks, %d saves, fix %q", s.d.creates, s.saves, s.g.SubnetState().Fix)
	}
	s.routes = prefixes("0.0.0.0/1", "128.0.0.0/1", "fc00::/7")
	s.restart()
	s.wantRefused("both families", s.start(), settingIPv4+" and "+settingIPv6, "the host route fc00::/7")
	s.routes = prefixes("172.16.0.0/12")
	s.g.Tick(t.Context(), false)
	s.want("the VPN is gone", thirdIPv4, DefaultIPv6)
}

// Without a place for the choice there is no new network. Servers of an existing
// one go on, and the next check saves it.
//
// Task: TASK-0710 AC-02
func TestAChoiceThatCannotBeSaved(t *testing.T) {
	s := newSubnetTest(t)
	save, full := s.g.SaveSubnets, errors.New("database is full")
	s.g.SaveSubnets = func(context.Context, SubnetChoice) error { return full }
	if err := s.start(); !errors.Is(err, full) || s.d.creates != 0 || s.g.Require() == nil {
		t.Fatalf("%v, %d networks", err, s.d.creates)
	}
	first := true
	s.g.SaveSubnets = func(ctx context.Context, c SubnetChoice) error {
		if c.IPv4.Confirmed && first {
			first = false
			return full
		}
		return save(ctx, c)
	}
	s.d.onCreate = func(context.Context, Config) error {
		if s.kept.IPv4.Confirmed {
			t.Error("confirmed before the creation")
		}
		return nil
	}
	s.g.Tick(t.Context(), false)
	if err := s.g.Require(); err != nil {
		t.Error("starts:", err)
	}
	s.g.Tick(t.Context(), false)
	s.want("the next check", DefaultIPv4, DefaultIPv6)
	saves := s.saves
	s.g.Tick(t.Context(), false)
	if s.saves != saves {
		t.Error("every check writes to the database")
	}
}

// The range must not hide the panel, so a new node asks for its address first.
//
// Task: TASK-0710 AC-01
func TestAChoiceNeedsTheAddressOfThePanel(t *testing.T) {
	s := newSubnetTest(t)
	s.g.PanelKnown, s.g.Config.PanelAddrs = false, nil
	var addrs []netip.Addr
	s.g.Resolve = func(context.Context) ([]netip.Addr, error) {
		if addrs == nil {
			return nil, errors.New("no DNS yet")
		}
		return addrs, nil
	}
	if err := s.start(); err == nil {
		t.Fatal("started without an address")
	}
	s.g.Tick(t.Context(), false)
	if s.d.creates != 0 || s.saves != 0 {
		t.Fatalf("%d networks, %d saves", s.d.creates, s.saves)
	}
	addrs = []netip.Addr{netip.MustParseAddr("::ffff:172.29.0.9")}
	s.g.Tick(t.Context(), false)
	s.want("with an address", secondIPv4, DefaultIPv6)
}

// Docker never gives a range of the lists to another network, except the default,
// which the nodes of earlier versions have.
//
// Task: TASK-0710 AC-01
func TestTheRangesAreOutsideOfDockersPools(t *testing.T) {
	pools := prefixes("172.17.0.0/16", "172.18.0.0/16", "172.19.0.0/16", "172.20.0.0/14", "172.24.0.0/14", "172.28.0.0/14", "192.168.0.0/16")
	for _, list := range [][]netip.Prefix{rangesIPv4, rangesIPv6} {
		for i, r := range list {
			c := config()
			if r.Addr().Is4() {
				c.IPv4 = r
			} else {
				c.IPv6 = r
			}
			if err := c.Validate(); err != nil || !r.Addr().IsPrivate() {
				t.Errorf("%s: %v", r, err)
			}
			if i > 0 && slices.ContainsFunc(append(pools, list[:i]...), r.Overlaps) {
				t.Errorf("%s is in a pool of Docker or twice in the list", r)
			}
		}
	}
	if rangesIPv4[0].String() != DefaultIPv4 || rangesIPv6[0].String() != DefaultIPv6 {
		t.Error("the default is not the first range")
	}
}
