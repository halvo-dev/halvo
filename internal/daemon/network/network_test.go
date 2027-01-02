package network

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func config() Config {
	return Config{Bridge: BridgeName, SettingIPv4: settingIPv4, SettingIPv6: settingIPv6, IPv4: netip.MustParsePrefix(DefaultIPv4), IPv6: netip.MustParsePrefix(DefaultIPv6), PanelAddrs: []netip.Addr{netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("203.0.113.9"), netip.MustParseAddr("fd12::5"), netip.MustParseAddr("8.8.8.8")}, PanelPort: 443}
}

// AC-26: the generated ruleset (golden).
// AC: SPEC-0002 AC-26
func TestRulesetGolden(t *testing.T) {
	got, err := Ruleset(config())
	if err != nil {
		t.Fatal(err)
	}
	want := `table inet halvo {}
delete table inet halvo
table inet halvo {
	chain sources {
		type filter hook prerouting priority raw; policy accept;
		iifname "halvo0" fib saddr type { local, anycast, broadcast } drop
		iifname "halvo0" ip saddr != 172.29.0.0/16 drop
		iifname "halvo0" ip6 saddr fe80::/10 icmpv6 type { nd-neighbor-solicit, nd-neighbor-advert, mld2-listener-report } accept
		iifname "halvo0" ip6 saddr :: icmpv6 type { nd-neighbor-solicit, mld2-listener-report } accept
		iifname "halvo0" ip6 saddr != fd48:616c:766f::/64 drop
	}
	chain input {
		type filter hook input priority filter - 10; policy accept;
		iifname "halvo0" icmpv6 type { nd-neighbor-solicit, nd-neighbor-advert } accept
		iifname "halvo0" ct state established ct direction reply accept
		iifname "halvo0" drop
	}
	chain forward {
		type filter hook forward priority filter - 10; policy accept;
		oifname "halvo0" fib saddr type { local, anycast, broadcast } drop
		oifname "halvo0" ct direction original ip saddr 172.29.0.0/16 fib saddr . iif oif missing drop
		oifname "halvo0" ct direction original ip6 saddr fd48:616c:766f::/64 fib saddr . iif oif missing drop
		iifname "halvo0" ip daddr 169.254.0.0/16 ip daddr != { 169.254.169.254 } drop
		iifname "halvo0" ip6 daddr fe80::/10 drop
		iifname "halvo0" ip daddr 169.254.169.254/32 meta l4proto != { tcp, udp } drop
		iifname "halvo0" ip daddr 169.254.169.254/32 th dport != 53 drop
		iifname "halvo0" ip6 daddr fd00:ec2::254/128 drop
		iifname "halvo0" ip6 daddr fd20:ce::254/128 drop
		iifname "halvo0" ip6 daddr fd00:c1::a9fe:a9fe/128 drop
		iifname "halvo0" ip daddr 168.63.129.16/32 meta l4proto != { tcp, udp } drop
		iifname "halvo0" ip daddr 168.63.129.16/32 th dport != 53 drop
		iifname "halvo0" ip daddr 100.100.100.200/32 drop
		iifname "halvo0" ip daddr 100.100.100.100/32 meta l4proto != { tcp, udp } drop
		iifname "halvo0" ip daddr 100.100.100.100/32 th dport != 53 drop
		iifname "halvo0" ip6 daddr fd7a:115c:a1e0::53/128 meta l4proto != { tcp, udp } drop
		iifname "halvo0" ip6 daddr fd7a:115c:a1e0::53/128 th dport != 53 drop
		iifname "halvo0" ip6 daddr fd00:a9fe:a9fe::1/128 drop
		iifname "halvo0" ip6 daddr fd00:42::42/128 drop
		iifname "halvo0" ip daddr 10.0.0.5 tcp dport 443 drop
		iifname "halvo0" ip daddr 10.0.0.5 udp dport 443 drop
		iifname "halvo0" ip daddr 203.0.113.9 tcp dport 443 drop
		iifname "halvo0" ip daddr 203.0.113.9 udp dport 443 drop
		iifname "halvo0" ip6 daddr fd12::5 tcp dport 443 drop
		iifname "halvo0" ip6 daddr fd12::5 udp dport 443 drop
		iifname "halvo0" ct direction original ct original ip daddr 10.0.0.5 meta l4proto { tcp, udp } ct original proto-dst 443 drop
		iifname "halvo0" ct direction original ct original ip daddr 203.0.113.9 meta l4proto { tcp, udp } ct original proto-dst 443 drop
		iifname "halvo0" ct direction original ct original ip6 daddr fd12::5 meta l4proto { tcp, udp } ct original proto-dst 443 drop
	}
	chain egress {
		type nat hook postrouting priority srcnat - 10; policy accept;
	}
}
`
	if got != want {
		t.Fatalf("got\n%s", got)
	}
	for _, bad := range []Config{
		{Bridge: `halvo0"; flush ruleset; "`, IPv4: config().IPv4, IPv6: config().IPv6},
		{Bridge: "halvo0", IPv4: netip.MustParsePrefix("172.29.0.1/16"), IPv6: config().IPv6},
		{Bridge: "halvo0", IPv4: config().IPv6, IPv6: config().IPv6},
		{Bridge: "halvo0", IPv4: config().IPv4, IPv6: netip.MustParsePrefix("::ffff:1.2.3.0/120")},
		{Bridge: "averyveryverylongbridge", IPv4: config().IPv4, IPv6: config().IPv6},
		{Bridge: "halvo0", IPv4: config().IPv4, IPv6: config().IPv6, Bridges: []string{`br-1", "eth0`}},
		{Bridge: "halvo0", IPv4: config().IPv4, IPv6: config().IPv6, Bridges: []string{"br-*"}},
		{Bridge: "halvo0", IPv4: config().IPv4, IPv6: config().IPv6, Networks: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}},
		{Bridge: "halvo0", IPv4: config().IPv4, IPv6: config().IPv6, Networks: []netip.Prefix{netip.MustParsePrefix("172.18.0.1/16")}},
	} {
		if _, err := Ruleset(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	for addr, want := range map[string]bool{"10.1.2.3": true, "127.0.0.1": true, "169.254.169.254": true, "100.64.1.1": true, "fd00::1": true, "::1": true, "8.8.8.8": false, "2606:4700::1111": false, "::ffff:10.0.0.1": true} {
		if NonPublic(netip.MustParseAddr(addr)) != want {
			t.Errorf("NonPublic(%s) != %v", addr, want)
		}
	}
}

// fakeNFT keeps the applied rules and lists them like `nft -j`.
type fakeNFT struct {
	mu         sync.Mutex
	rules      []string
	ruleChains []string
	chains     []string
	present    bool
	missing    bool
	applies    int
	// failApplies makes that many applies fail while the installed table
	// stays as it is (a transient nft failure).
	failApplies int
	// refused, when set, is the error of every apply.
	refused error
	// beforeApply, when set, runs at the start of the next apply without
	// the lock held (it can pause the apply); it is cleared when taken.
	beforeApply func()
}

func (f *fakeNFT) Apply(_ context.Context, script string) error {
	f.mu.Lock()
	hook := f.beforeApply
	f.beforeApply = nil
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.missing {
		return ErrUnavailable
	}
	if f.refused != nil {
		return f.refused
	}
	if f.failApplies > 0 {
		f.failApplies--
		return errors.New("nft: transient failure")
	}
	f.applies++
	f.rules, f.chains, f.ruleChains = nil, nil, nil
	chain := ""
	for _, l := range strings.Split(script, "\n") {
		switch {
		case strings.HasPrefix(l, "\tchain "):
			chain = strings.Fields(l)[1]
			f.chains = append(f.chains, strings.TrimSpace(l))
		case strings.HasPrefix(l, "\t\ttype "):
			f.chains[len(f.chains)-1] += " " + strings.TrimSpace(l)
		case strings.HasPrefix(l, "\t\t"):
			f.rules = append(f.rules, strings.TrimSpace(l))
			f.ruleChains = append(f.ruleChains, chain)
		}
	}
	f.present = true
	return nil
}

func (f *fakeNFT) List(context.Context) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.missing {
		return nil, ErrUnavailable
	}
	if !f.present {
		return nil, errors.New("no such table")
	}
	items := []any{map[string]any{"metainfo": map[string]any{"version": "1.0.9"}}, map[string]any{"table": map[string]any{"family": "inet", "name": "halvo", "handle": 7}}}
	for i, c := range f.chains {
		name := strings.Fields(c)[1]
		items = append(items, map[string]any{"chain": map[string]any{"family": "inet", "table": "halvo", "name": name, "handle": 100 + i}})
	}
	for i, r := range f.rules {
		chain := ""
		if i < len(f.ruleChains) {
			chain = f.ruleChains[i]
		}
		var expr any = r
		fields := strings.Fields(r)
		if len(fields) == 4 && fields[2] == "jump" {
			expr = []any{nftMatch(map[string]any{"meta": map[string]any{"key": "iifname"}}, BridgeName), map[string]any{"jump": map[string]any{"target": fields[3]}}}
		} else if chain == "database_access" && len(fields) == 9 {
			port, err := strconv.Atoi(fields[7])
			if err != nil {
				return nil, err
			}
			expr = []any{nftMatch(map[string]any{"meta": map[string]any{"key": "iifname"}}, BridgeName), nftMatch(map[string]any{"payload": map[string]any{"protocol": fields[2], "field": "daddr"}}, fields[4]), nftMatch(map[string]any{"payload": map[string]any{"protocol": fields[5], "field": "dport"}}, port), map[string]any{"accept": nil}}
		}
		items = append(items, map[string]any{"rule": map[string]any{"family": "inet", "table": "halvo", "chain": chain, "expr": expr, "handle": i + 2}})
	}
	return json.Marshal(map[string]any{"nftables": items})
}

type fakeDocker struct {
	mu           sync.Mutex
	network      *NetworkInfo
	others       []netip.Prefix
	locals       []LocalNetwork
	unlisted     error // of LocalNetworks
	disconnected int
	creates      int
	// For the recreation of the network (bridge_test.go).
	created  []uint32 // the MTU of every creation
	removed  []string
	events   []string
	onCreate func(ctx context.Context, c Config) error
	onRemove func(ctx context.Context) error
}

func (d *fakeDocker) Network(context.Context, string) (*NetworkInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.network == nil {
		return nil, nil
	}
	n := *d.network
	return &n, nil
}
func (d *fakeDocker) RemoveNetwork(ctx context.Context, id string) error {
	if d.onRemove != nil {
		if err := d.onRemove(ctx); err != nil {
			return err
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.network == nil || d.network.ID != id || d.network.Containers > 0 {
		return errors.New("network has active endpoints")
	}
	d.removed = append(d.removed, id)
	d.events = append(d.events, "remove")
	d.network = nil
	return nil
}
func (d *fakeDocker) CreateNetwork(ctx context.Context, _ string, c Config) error {
	if d.onCreate != nil {
		if err := d.onCreate(ctx, c); err != nil {
			return err
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.network != nil {
		return errors.New("network with name halvo already exists")
	}
	d.creates++
	d.created = append(d.created, c.MTU)
	d.events = append(d.events, "create")
	d.network = &NetworkInfo{ID: fmt.Sprintf("network-%d", d.creates), Own: true, MTU: c.MTU, MTUSetting: c.MTU, Driver: "bridge", BridgeName: c.Bridge, IPv4: c.IPv4, IPv6: c.IPv6, GatewayIPv4: c.IPv4.Addr().Next(), IPv6Enabled: true, ICC: true, IPMasquerade: true}
	return nil
}
func (d *fakeDocker) Subnets(context.Context, string) ([]netip.Prefix, error) { return d.others, nil }
func (d *fakeDocker) LocalNetworks(context.Context) ([]LocalNetwork, error) {
	return d.locals, d.unlisted
}
func (d *fakeDocker) Disconnect(context.Context, string) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.disconnected++
	return 2, nil
}

type fakeQuarantine struct{ calls int }

func (q *fakeQuarantine) Quarantine(context.Context) { q.calls++ }

func guard() (*Guard, *fakeDocker, *fakeNFT, *fakeQuarantine) {
	d, n, q := &fakeDocker{}, &fakeNFT{}, &fakeQuarantine{}
	return &Guard{Docker: d, NFT: n, Config: config(), Quarantine: q}, d, n, q
}

// AC-26: the network is created once, verified, and the gateway reported.
// AC: SPEC-0002 AC-26
func TestStartCreatesAndVerifies(t *testing.T) {
	g, d, _, q := guard()
	if g.Require() == nil {
		t.Fatal("verified before start")
	}
	state, _, err := g.Start(context.Background(), "")
	if err != nil || state == "" || !g.Verified() || d.creates != 1 || q.calls != 0 {
		t.Fatalf("%v verified=%v creates=%d", err, g.Verified(), d.creates)
	}
	if gw, err := g.Gateway(); err != nil || gw.String() != "172.29.0.1" {
		t.Fatal(gw, err)
	}
	// An unchanged restart does not quarantine.
	if _, _, err = g.Start(context.Background(), state); err != nil || q.calls != 0 || d.creates != 1 {
		t.Fatal(err, q.calls)
	}
}

// movedNFT is a table in a network namespace that Docker can replace.
type movedNFT struct {
	*fakeNFT
	err error
}

func (n *movedNFT) Located(context.Context) error { return n.err }

// S-15: a restart of a rootless Docker is noticed by the next start, not only
// by the next Tick, and a start is allowed again once the table is back.
//
// Task: TASK-0585 AC-02
func TestAttackRequireLocatesTheTable(t *testing.T) {
	g, _, n, _ := guard()
	moved := &movedNFT{fakeNFT: n}
	g.NFT = moved
	if _, _, err := g.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		err, want error
	}{{nil, nil}, {errors.New("Docker was restarted"), ErrUnavailable}, {nil, nil}} {
		if moved.err = step.err; !errors.Is(g.Require(), step.want) || !g.Verified() {
			t.Errorf("%v: Require() = %v, verified %v", step.err, g.Require(), g.Verified())
		}
	}
	g.setVerified(false, netip.Addr{})
	if err := g.Require(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("not verified: %v", err)
	}
}

// AC-26: an existing halvo network with other settings, or overlapping
// subnets, fails closed and is reported; it is never adopted or recreated.
// AC: SPEC-0002 AC-26
func TestNetworkFailClosed(t *testing.T) {
	g, d, _, _ := guard()
	d.network = &NetworkInfo{Driver: "bridge", BridgeName: "halvo0", IPv4: netip.MustParsePrefix("172.30.0.0/16"), IPv6: config().IPv6, GatewayIPv4: netip.MustParseAddr("172.30.0.1"), IPv6Enabled: true, ICC: true, IPMasquerade: true}
	if _, _, err := g.Start(context.Background(), ""); err == nil || g.Verified() || d.creates != 0 {
		t.Fatalf("adopted a deviating network: %v", err)
	}
	g2, d2, _, _ := guard()
	d2.others = []netip.Prefix{netip.MustParsePrefix("172.29.5.0/24")}
	if _, _, err := g2.Start(context.Background(), ""); err == nil || d2.creates != 0 {
		t.Fatalf("created an overlapping network: %v", err)
	}
	g3, d3, _, _ := guard()
	g3.Routes = func(string) ([]netip.Prefix, error) {
		return []netip.Prefix{netip.MustParsePrefix("fd48:616c:766f::/48")}, nil
	}
	if _, _, err := g3.Start(context.Background(), ""); err == nil || d3.creates != 0 {
		t.Fatal("created a network overlapping a host route")
	}
}

// Docker's answer about the bridge is not enough: without the interface in the
// network namespace of halvod the table protects nothing, so no server starts
// (S-15). The bridge can also go away later.
//
// Task: TASK-0584 AC-01
// AC: SPEC-0017 AC-09 (D14)
func TestAttackBridgeInAnotherNamespace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, d, n, q := guard()
		missing := errors.New("no such network interface")
		here := missing
		g.Interface = func(name string) error {
			if name != BridgeName {
				t.Errorf("asked for %q", name)
			}
			return here
		}
		begin := time.Now()
		waited := func(want time.Duration) {
			t.Helper()
			if got := time.Since(begin); got != want {
				t.Errorf("waited %s, want %s", got, want)
			}
			begin = time.Now()
		}
		if _, _, err := g.Start(t.Context(), ""); !errors.Is(err, missing) || !strings.Contains(err.Error(), "not in the network namespace of halvod") || g.Verified() || g.Require() == nil || q.calls != 1 {
			t.Fatalf("%v, verified %v, %d quarantines", err, g.Verified(), q.calls)
		}
		if d.creates != 1 || n.present {
			t.Fatalf("%d networks, table %v", d.creates, n.present)
		}
		waited(BridgeWait)
		g.Tick(t.Context(), false)
		if g.Require() == nil || q.calls != 1 {
			t.Fatalf("still without the bridge: %v, %d quarantines", g.Require(), q.calls)
		}
		waited(0) // it gave up before
		here = nil
		g.Tick(t.Context(), false)
		if !g.Verified() || g.Require() != nil || q.calls != 1 {
			t.Fatalf("the bridge is there: %v, %d quarantines", g.Require(), q.calls)
		}
		here = missing
		g.Tick(t.Context(), false)
		if g.Require() == nil || q.calls != 2 {
			t.Fatalf("the bridge is gone: %v, %d quarantines", g.Require(), q.calls)
		}
		waited(BridgeWait)
	})
}

// Docker can answer for the network before it has made the interface. The guard
// waits for it, and no server starts meanwhile.
//
// Task: TASK-0584 AC-01
// SPEC-0017 D14
func TestGuardWaitsForTheBridge(t *testing.T) {
	const late = 2 * time.Second
	synctest.Test(t, func(t *testing.T) {
		g, _, _, q := guard()
		var there time.Time
		g.Interface = func(string) error {
			if time.Now().Before(there) {
				return errors.New("no such network interface")
			}
			return nil
		}
		// refused asks as a start does, in the middle of the wait.
		refused := func(what string, step func()) {
			t.Helper()
			begin := time.Now()
			there = begin.Add(late)
			done := make(chan struct{})
			go func() { step(); close(done) }()
			synctest.Sleep(late / 2)
			if g.Require() == nil {
				t.Errorf("%s: a server may start during the wait", what)
			}
			<-done
			if waited := time.Since(begin); waited != late || !g.Verified() || g.Require() != nil || q.calls != 0 {
				t.Errorf("%s: after %s %v, %d quarantines", what, waited, g.Require(), q.calls)
			}
		}
		refused("the start", func() {
			if _, _, err := g.Start(t.Context(), ""); err != nil {
				t.Error(err)
			}
		})
		refused("a check", func() { g.Tick(t.Context(), false) })

		// halvod stops during the wait. That proves no deviation, so the
		// servers run on.
		there = time.Now().Add(time.Hour)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		g.Tick(ctx, false)
		if g.Require() == nil || q.calls != 0 {
			t.Errorf("interrupted: %v, %d quarantines", g.Require(), q.calls)
		}
		if _, err := g.ensureNetwork(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("interrupted: %v", err)
		}
	})
}

// AC-51: a deleted table, an altered rule, a missing nft and a deviation made
// while the daemon was down each quarantine (disconnect, then stop/kill) and
// refuse starts until a check succeeds.
// AC: SPEC-0002 AC-51
func TestQuarantine(t *testing.T) {
	cases := map[string]func(*fakeNFT){
		"deleted table": func(n *fakeNFT) { n.present = false },
		"altered rule":  func(n *fakeNFT) { n.rules[1] = `iifname "halvo0" accept` },
		"missing nft":   func(n *fakeNFT) { n.missing = true },
	}
	for name, deviate := range cases {
		t.Run(name, func(t *testing.T) {
			g, d, n, q := guard()
			if _, _, err := g.Start(context.Background(), ""); err != nil {
				t.Fatal(err)
			}
			n.mu.Lock()
			deviate(n)
			n.mu.Unlock()
			g.Tick(context.Background(), false)
			if d.disconnected != 1 || q.calls != 1 {
				t.Fatalf("disconnected %d quarantined %d", d.disconnected, q.calls)
			}
			if name == "missing nft" {
				if g.Require() == nil {
					t.Fatal("starts allowed without nft")
				}
				n.mu.Lock()
				n.missing = false
				n.mu.Unlock()
				g.Tick(context.Background(), false)
			}
			// Re-applied and verified again: starts are allowed.
			if g.Require() != nil {
				t.Fatal("still refused after a successful check")
			}
			g.Tick(context.Background(), false)
			if q.calls != 1 {
				t.Fatal("quarantined a verified state")
			}
		})
	}
	// Deviation while the daemon was down: handled at the next start.
	g, d, n, q := guard()
	state, _, err := g.Start(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	n.rules = n.rules[:2]
	g2 := &Guard{Docker: d, NFT: n, Config: config(), Quarantine: q}
	if _, quarantined, err := g2.Start(context.Background(), state); err != nil || !quarantined || q.calls != 1 || d.disconnected != 1 || !g2.Verified() {
		t.Fatalf("%v quarantined %d", err, q.calls)
	}
}

// The hourly re-resolution applies a changed panel address without a
// quarantine.
func TestPanelReResolved(t *testing.T) {
	g, _, n, q := guard()
	addrs := []netip.Addr{netip.MustParseAddr("10.0.0.5")}
	g.Resolve = func(context.Context) ([]netip.Addr, error) { return addrs, nil }
	if _, _, err := g.Start(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	addrs = []netip.Addr{netip.MustParseAddr("10.0.0.6")}
	g.Tick(context.Background(), true)
	if q.calls != 0 || !strings.Contains(strings.Join(n.rules, "\n"), "10.0.0.6") || strings.Contains(strings.Join(n.rules, "\n"), "10.0.0.5") {
		t.Fatalf("rules %q quarantines %d", n.rules, q.calls)
	}
}

// Review B2: a network that deviates after a daemon pause (the table still
// matches) quarantines at start, before any reattach.
func TestStartupNetworkDriftQuarantines(t *testing.T) {
	g, d, _, q := guard()
	state, _, err := g.Start(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	d.network.BridgeName = "unguarded0"
	restarted := &Guard{Docker: d, NFT: g.NFT, Config: g.Config, Quarantine: q}
	_, quarantined, err := restarted.Start(context.Background(), state)
	if err == nil {
		t.Fatal("expected network deviation")
	}
	restarted.Tick(context.Background(), false)
	if !quarantined || d.disconnected == 0 || q.calls == 0 || restarted.Verified() {
		t.Fatalf("network drift never quarantined: startup=%v disconnects=%d actor_quarantines=%d", quarantined, d.disconnected, q.calls)
	}
	// Repeated failures do not quarantine again until a check succeeds.
	calls := q.calls
	restarted.Tick(context.Background(), false)
	if q.calls != calls {
		t.Fatal("quarantined again while still fenced")
	}
	// A first start without any earlier state also fails closed.
	fresh := &Guard{Docker: d, NFT: g.NFT, Config: g.Config, Quarantine: q}
	if _, quarantined, err = fresh.Start(context.Background(), ""); err == nil || !quarantined {
		t.Fatalf("first start with a deviating network: %v %v", quarantined, err)
	}
}

// Review S1: a failed or empty first panel resolution fails closed; later
// failures keep the last known-good addresses.
func TestPanelResolutionFailsClosed(t *testing.T) {
	g, _, n, _ := guard()
	g.Config.PanelAddrs = nil
	g.Resolve = func(context.Context) ([]netip.Addr, error) { return nil, errors.New("DNS unavailable") }
	if _, _, err := g.Start(context.Background(), ""); err == nil || g.Verified() {
		t.Fatalf("initial panel resolution failed but bridge verified=%v err=%v panel_addrs=%v", g.Verified(), err, g.Config.PanelAddrs)
	}
	g2, _, _, _ := guard()
	g2.Config.PanelAddrs = nil
	g2.Resolve = func(context.Context) ([]netip.Addr, error) { return nil, nil }
	if _, _, err := g2.Start(context.Background(), ""); err == nil {
		t.Fatal("an empty first answer was accepted")
	}
	// Known-good addresses from durable state survive a failing resolver.
	g3, _, n3, _ := guard()
	g3.Config.PanelAddrs = []netip.Addr{netip.MustParseAddr("10.0.0.5")}
	g3.PanelKnown = true
	g3.Resolve = func(context.Context) ([]netip.Addr, error) { return nil, errors.New("DNS unavailable") }
	if _, _, err := g3.Start(context.Background(), ""); err != nil || !strings.Contains(strings.Join(n3.rules, "\n"), "10.0.0.5") {
		t.Fatalf("%v %q", err, n3.rules)
	}
	// A later resolution failure keeps the rules; success persists.
	var persisted []netip.Addr
	g4, _, n4, _ := guard()
	g4.Config.PanelAddrs = nil
	addrs := []netip.Addr{netip.MustParseAddr("10.0.0.7")}
	var fail bool
	g4.Resolve = func(context.Context) ([]netip.Addr, error) {
		if fail {
			return nil, errors.New("DNS unavailable")
		}
		return addrs, nil
	}
	g4.OnResolved = func(a []netip.Addr) { persisted = a }
	if _, _, err := g4.Start(context.Background(), ""); err != nil || len(persisted) != 1 {
		t.Fatal(err, persisted)
	}
	fail = true
	g4.Tick(context.Background(), true)
	if !g4.Verified() || !strings.Contains(strings.Join(n4.rules, "\n"), "10.0.0.7") {
		t.Fatalf("panel protection dropped: %q", n4.rules)
	}
	_ = n
}
