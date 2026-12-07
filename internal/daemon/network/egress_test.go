package network

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
)

var (
	srvA = ids.New(ids.Server)
	srvB = ids.New(ids.Server)
)

func addr(s string) netip.Addr { return netip.MustParseAddr(s) }

// SPEC-0005 AC-26 (unit), D10, D48: the egress chain is a nat chain at
// srcnat - 10, one SNAT rule per server, family-specific, sorted by
// container address; it is always present (empty without rules).
// AC: SPEC-0005 AC-26
func TestEgressRulesetGolden(t *testing.T) {
	c := config()
	c.PanelAddrs = nil
	got, err := EgressRuleset(c, []Egress{
		{ServerID: srvB, Container: addr("fd48:616c:766f::5"), Egress: addr("2001:db8::5")},
		{ServerID: srvA, Container: addr("172.29.0.3"), Egress: addr("203.0.113.5")},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `	chain egress {
		type nat hook postrouting priority srcnat - 10; policy accept;
		ip saddr 172.29.0.3 oifname != "halvo0" snat ip to 203.0.113.5
		ip6 saddr fd48:616c:766f::5 oifname != "halvo0" snat ip6 to 2001:db8::5
	}
}
`
	if !strings.HasSuffix(got, want) {
		t.Fatalf("got\n%s", got)
	}
	empty, err := Ruleset(c)
	if err != nil || !strings.HasSuffix(empty, "\tchain egress {\n\t\ttype nat hook postrouting priority srcnat - 10; policy accept;\n\t}\n}\n") {
		t.Fatalf("empty egress chain missing: %v\n%s", err, empty)
	}
}

// S-12, T-P04: only validated addresses become rules.
func TestAttackEgressValidation(t *testing.T) {
	c := config()
	for _, bad := range []struct{ container, egress string }{
		{"172.29.0.3", "2001:db8::5"},              // family mismatch
		{"fd48:616c:766f::5", "203.0.113.5"},       // family mismatch
		{"10.0.0.3", "203.0.113.5"},                // container outside the bridge
		{"172.29.0.0", "203.0.113.5"},              // the subnet address
		{"172.29.0.3", "127.0.0.2"},                // loopback egress
		{"172.29.0.3", "0.0.0.0"},                  // wildcard egress
		{"172.29.0.3", "169.254.1.1"},              // link-local
		{"172.29.0.3", "224.0.0.1"},                // multicast
		{"172.29.0.3", "172.29.0.1"},               // inside the bridge
		{"fd48:616c:766f::5", "::1"},               // IPv6 loopback
		{"fd48:616c:766f::5", "fe80::1"},           // link-local
		{"fd48:616c:766f::5", "::ffff:1.2.3.4"},    // IPv4-mapped
		{"fd48:616c:766f::5", "fd48:616c:766f::9"}, // inside the bridge
	} {
		if err := ValidateEgress(c, addr(bad.container), addr(bad.egress)); err == nil {
			t.Errorf("accepted %s → %s", bad.container, bad.egress)
		}
		if _, err := EgressRuleset(c, []Egress{{ServerID: srvA, Container: addr(bad.container), Egress: addr(bad.egress)}}); err == nil {
			t.Errorf("ruleset accepted %s → %s", bad.container, bad.egress)
		}
	}
	if err := ValidateEgress(c, netip.Addr{}, addr("203.0.113.5")); err == nil {
		t.Error("accepted a zero container address")
	}
	if err := ValidateEgress(c, addr("fd48:616c:766f::5%eth0"), addr("2001:db8::5")); err == nil {
		t.Error("accepted a zone")
	}
	if _, err := EgressRuleset(c, []Egress{{ServerID: srvA, Container: addr("172.29.0.3"), Egress: addr("203.0.113.5")}, {ServerID: srvB, Container: addr("172.29.0.3"), Egress: addr("203.0.113.6")}}); err == nil {
		t.Error("two rules for one container address accepted")
	}
}

// AC-26 (unit): the rule set is derived from the recorded plan, applied
// after Start, rebuilt as a whole, verified, and removed with ClearEgress;
// a manually deleted rule is a deviation that quarantines (SPEC-0002 D42).
// AC: SPEC-0005 AC-26
func TestEgressLifecycle(t *testing.T) {
	ctx := context.Background()
	g, _, n, q := guard()
	// Before Start (halvod restart): recorded, applied by Start.
	if err := g.SetEgress(srvA, addr("172.29.0.3"), addr("203.0.113.5")); err != nil {
		t.Fatal(err)
	}
	if n.applies != 0 {
		t.Fatal("applied before Start")
	}
	if _, _, err := g.Start(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if !hasRule(n, `ip saddr 172.29.0.3 oifname != "halvo0" snat ip to 203.0.113.5`) {
		t.Fatalf("rule not applied at start: %q", n.rules)
	}
	// A new container address (Docker restart) replaces the server's rule.
	if err := g.SetEgress(srvA, addr("172.29.0.4"), addr("203.0.113.5")); err != nil {
		t.Fatal(err)
	}
	if hasRule(n, "172.29.0.3") || !hasRule(n, `ip saddr 172.29.0.4 oifname != "halvo0" snat ip to 203.0.113.5`) {
		t.Fatalf("rule not replaced: %q", n.rules)
	}
	applies := n.applies
	if err := g.SetEgress(srvA, addr("172.29.0.4"), addr("203.0.113.5")); err != nil || n.applies != applies {
		t.Fatalf("unchanged rule rewritten: %v %d", err, n.applies)
	}
	// Another server cannot claim the same container address.
	if err := g.SetEgress(srvB, addr("172.29.0.4"), addr("203.0.113.6")); err == nil {
		t.Fatal("duplicate container address accepted")
	}
	if err := g.SetEgress("srv_bad", addr("172.29.0.9"), addr("203.0.113.6")); err == nil {
		t.Fatal("invalid server ID accepted")
	}
	if err := g.SetEgress(srvB, addr("fd48:616c:766f::5"), addr("2001:db8::5")); err != nil {
		t.Fatal(err)
	}
	if err := g.check(ctx); err != nil {
		t.Fatal(err)
	}
	// IPv6 variant: only the IPv6 rule for srvB, no IPv4 rule (other family untouched).
	v4, v6 := 0, 0
	for _, r := range n.rules {
		if strings.Contains(r, "snat ip to") {
			v4++
		}
		if strings.Contains(r, "snat ip6 to") {
			v6++
		}
	}
	if v4 != 1 || v6 != 1 {
		t.Fatalf("rules %q", n.rules)
	}
	// A manually deleted rule: the verifier detects it, quarantines and
	// re-applies the derived set; an egress change meanwhile does not heal it.
	n.mu.Lock()
	n.rules = n.rules[:len(n.rules)-1]
	n.mu.Unlock()
	if err := g.ClearEgress(srvB); err == nil {
		t.Fatal("egress change healed a deviation")
	}
	if err := g.SetEgress(srvB, addr("fd48:616c:766f::5"), addr("2001:db8::5")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("egress start on a deviating table: %v", err)
	}
	g.Tick(ctx, false)
	if q.calls != 1 || !g.Verified() || hasRule(n, "snat ip6 to") || !hasRule(n, "snat ip to 203.0.113.5") {
		t.Fatalf("quarantine %d verified %v rules %q", q.calls, g.Verified(), n.rules)
	}
	if err := g.SetEgress(srvB, addr("fd48:616c:766f::5"), addr("2001:db8::5")); err != nil || !hasRule(n, "snat ip6 to 2001:db8::5") {
		t.Fatalf("egress after re-verification: %v %q", err, n.rules)
	}
	// ClearEgress removes the rule (container stopped); a missing one is a no-op.
	if err := g.ClearEgress(srvA); err != nil {
		t.Fatal(err)
	}
	if err := g.ClearEgress(srvA); err != nil {
		t.Fatal(err)
	}
	if hasRule(n, "snat ip to") {
		t.Fatalf("rule kept after ClearEgress: %q", n.rules)
	}
	if err := g.check(ctx); err != nil {
		t.Fatal(err)
	}
}

// While not verified (quarantined) a new egress rule is refused.
func TestEgressRefusedWhileUnverified(t *testing.T) {
	ctx := context.Background()
	g, _, n, _ := guard()
	if _, _, err := g.Start(ctx, ""); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	n.missing = true
	n.mu.Unlock()
	g.Tick(ctx, false)
	if g.Verified() {
		t.Fatal("verified without nft")
	}
	if err := g.SetEgress(srvA, addr("172.29.0.3"), addr("203.0.113.5")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("SetEgress while unverified: %v", err)
	}
	if err := g.ClearEgress(srvA); err != nil {
		t.Fatal(err)
	}
}

func hasRule(n *fakeNFT, sub string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, r := range n.rules {
		if strings.Contains(r, sub) {
			return true
		}
	}
	return false
}

// AC-17: HostHasAddress — wildcards and IPv4 loopback always, other
// addresses only when an interface has them; ::1 is not a loopback pass.
// AC: SPEC-0005 AC-17
func TestHostHasAddress(t *testing.T) {
	old := interfaceAddrs
	t.Cleanup(func() { interfaceAddrs = old })
	interfaceAddrs = func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("203.0.113.5"), Mask: net.CIDRMask(24, 32)}, &net.IPNet{IP: net.ParseIP("2001:db8::5"), Mask: net.CIDRMask(64, 128)}, &net.IPAddr{IP: net.ParseIP("198.51.100.7")}}, nil
	}
	for a, want := range map[string]bool{"0.0.0.0": true, "::": true, "127.0.0.1": true, "127.0.0.2": true, "203.0.113.5": true, "2001:db8::5": true, "198.51.100.7": true, "203.0.113.6": false, "2001:db8::6": false, "::1": false, "::ffff:203.0.113.5": true} {
		got, err := HostHasAddress(addr(a))
		if err != nil || got != want {
			t.Errorf("HostHasAddress(%s) = %v, %v; want %v", a, got, err, want)
		}
	}
	if _, err := HostHasAddress(netip.Addr{}); err == nil {
		t.Error("zero address accepted")
	}
	interfaceAddrs = func() ([]net.Addr, error) { return nil, errors.New("boom") }
	if _, err := HostHasAddress(addr("203.0.113.5")); err == nil {
		t.Error("interface error swallowed")
	}
	if got, err := HostHasAddress(addr("127.0.0.9")); err != nil || !got {
		t.Error("loopback needs no interface lookup")
	}
}

// Review R1 (D48): a removal whose rewrite fails leaves no stale SNAT
// behind. The installed table still holds the old rule, so the guard fails
// closed (starts refused) instead of trusting the old snapshot; Tick
// re-applies the desired set until it is installed, and a default-egress
// server that reuses the address never leaves from the old egress address.
func TestEgressRemovalFailureReconciles(t *testing.T) {
	ctx := context.Background()
	g, _, n, q := guard()
	if _, _, err := g.Start(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := g.SetEgress(srvA, addr("172.29.0.3"), addr("203.0.113.5")); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	n.failApplies = 1
	n.mu.Unlock()
	if err := g.ClearEgress(srvA); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("failed removal: %v", err)
	}
	if !hasRule(n, "172.29.0.3") {
		t.Fatal("fixture: the installed table should still hold the rule")
	}
	// Fail closed: no start (and so no reuse of the address) until reconciled.
	if g.Verified() || g.Require() == nil {
		t.Fatal("guard still verified with a stale SNAT rule installed")
	}
	if err := g.SetEgress(srvB, addr("172.29.0.3"), addr("203.0.113.6")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("egress start while a removal is pending: %v", err)
	}
	// A repeated ClearEgress while unverified only keeps the removal
	// pending; it neither heals nor forgets it.
	if err := g.ClearEgress(srvA); err != nil || !g.egressPending() {
		t.Fatalf("repeated ClearEgress: %v pending %v", err, g.egressPending())
	}
	// Tick retries; a retry that fails again goes the fail-closed path
	// (quarantine, then another apply in the same tick).
	n.mu.Lock()
	n.failApplies = 1
	n.mu.Unlock()
	g.Tick(ctx, false)
	if q.calls != 1 {
		t.Fatalf("a failing reconciliation did not quarantine: %d", q.calls)
	}
	if hasRule(n, "172.29.0.3") || !g.Verified() || g.egressPending() {
		t.Fatalf("not reconciled: verified %v pending %v rules %q", g.Verified(), g.egressPending(), n.rules)
	}
	// The reused address with default egress has no rule; another server's
	// forced egress on it works again.
	if err := g.check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := g.SetEgress(srvB, addr("172.29.0.3"), addr("203.0.113.6")); err != nil || !hasRule(n, "snat ip to 203.0.113.6") || hasRule(n, "203.0.113.5") {
		t.Fatalf("reuse: %v %q", err, n.rules)
	}

	// A failed SetEgress leaves the rule out of the desired set and
	// reconciles the same way (the start fails).
	n.mu.Lock()
	n.failApplies = 1
	n.mu.Unlock()
	if err := g.SetEgress(srvA, addr("172.29.0.4"), addr("203.0.113.5")); !errors.Is(err, ErrUnavailable) || g.Verified() {
		t.Fatalf("failed SetEgress: %v verified %v", err, g.Verified())
	}
	g.Tick(ctx, false)
	if !g.Verified() || hasRule(n, "172.29.0.4") || !hasRule(n, "203.0.113.6") {
		t.Fatalf("after reconciling a failed SetEgress: verified %v rules %q", g.Verified(), n.rules)
	}
	// A repeated ClearEgress with nothing pending is a no-op.
	applies := n.applies
	if err := g.ClearEgress(srvA); err != nil || n.applies != applies {
		t.Fatalf("no-op ClearEgress: %v applies %d→%d", err, applies, n.applies)
	}
}

// pauseNextApply makes the next nft apply wait: entered is closed when it
// starts, and it continues once release is closed.
func pauseNextApply(n *fakeNFT) (entered, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	n.mu.Lock()
	n.beforeApply = func() { close(entered); <-release }
	n.mu.Unlock()
	return entered, release
}

// Review X1 (D48): while an unverified guard re-applies its desired set, a
// concurrent ClearEgress only records the removal. The refresh that wrote
// the older snapshot must not mark the guard verified: it writes again,
// and no start is admitted while the stale rule is installed.
func TestEgressRefreshRacesClearEgress(t *testing.T) {
	ctx := context.Background()
	g, _, n, _ := guard()
	if _, _, err := g.Start(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := g.SetEgress(srvA, addr("172.29.0.3"), addr("203.0.113.5")); err != nil {
		t.Fatal(err)
	}
	if err := g.SetEgress(srvB, addr("172.29.0.4"), addr("203.0.113.6")); err != nil {
		t.Fatal(err)
	}
	// A failed removal of A leaves the guard unverified.
	n.mu.Lock()
	n.failApplies = 1
	n.mu.Unlock()
	if err := g.ClearEgress(srvA); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	// Tick re-applies; its apply (snapshot without A, with B) is paused.
	entered, release := pauseNextApply(n)
	ticked := make(chan struct{})
	go func() { g.Tick(ctx, false); close(ticked) }()
	<-entered
	// B stops meanwhile: recorded only, the guard is not verified.
	if err := g.ClearEgress(srvB); err != nil {
		t.Fatal(err)
	}
	if g.Require() == nil {
		t.Fatal("a start was admitted while the removal of B is pending")
	}
	close(release)
	<-ticked
	if hasRule(n, "172.29.0.4") || hasRule(n, "172.29.0.3") {
		t.Fatalf("stale SNAT installed after the refresh: %q", n.rules)
	}
	if !g.Verified() || g.Require() != nil || g.egressPending() {
		t.Fatalf("not reconciled: verified %v pending %v", g.Verified(), g.egressPending())
	}
	// The address of B can be reused with default egress: no rule for it.
	if err := g.check(ctx); err != nil {
		t.Fatal(err)
	}
}

// The refresh's own commit is atomic with the generation: a refresh whose
// snapshot is outdated by the time it is installed never reports verified.
func TestCommitVerifiedNeedsTheDesiredGeneration(t *testing.T) {
	g, _, _, _ := guard()
	g.mu.Lock()
	g.egressGen, g.appliedGen = 2, 1
	g.mu.Unlock()
	if g.commitVerified(netip.Addr{}) || g.Verified() || g.Require() == nil {
		t.Fatal("verified with an outdated egress generation installed")
	}
	g.mu.Lock()
	g.appliedGen = 2
	g.mu.Unlock()
	if !g.commitVerified(netip.Addr{}) || !g.Verified() {
		t.Fatal("not verified with the desired generation installed")
	}
}

// A verified guard's concurrent rewrite is waited for: Require during an
// in-flight ClearEgress returns once the removal is installed, and refuses
// if that rewrite fails.
func TestRequireWaitsForAnInFlightRewrite(t *testing.T) {
	ctx := context.Background()
	g, _, n, _ := guard()
	if _, _, err := g.Start(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := g.SetEgress(srvA, addr("172.29.0.3"), addr("203.0.113.5")); err != nil {
		t.Fatal(err)
	}
	entered, release := pauseNextApply(n)
	cleared := make(chan error, 1)
	go func() { cleared <- g.ClearEgress(srvA) }()
	<-entered
	required := make(chan error, 1)
	go func() { required <- g.Require() }()
	select {
	case err := <-required:
		t.Fatalf("Require returned %v before the removal was installed", err)
	default:
	}
	close(release)
	if err := <-cleared; err != nil {
		t.Fatal(err)
	}
	if err := <-required; err != nil || hasRule(n, "172.29.0.3") {
		t.Fatalf("Require after the removal: %v rules %q", err, n.rules)
	}
	// The same with a failing rewrite: Require refuses.
	if err := g.SetEgress(srvB, addr("172.29.0.4"), addr("203.0.113.6")); err != nil {
		t.Fatal(err)
	}
	entered, release = pauseNextApply(n)
	n.mu.Lock()
	n.failApplies = 1
	n.mu.Unlock()
	go func() { cleared <- g.ClearEgress(srvB) }()
	<-entered
	go func() { required <- g.Require() }()
	close(release)
	if err := <-cleared; !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if err := <-required; !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Require after a failed removal: %v", err)
	}
}
