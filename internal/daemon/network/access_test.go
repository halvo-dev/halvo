package network

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/proto"
)

type slowVerificationNFT struct {
	NFT
	once   sync.Once
	delay  time.Duration
	masked bool
}

func (n *slowVerificationNFT) List(ctx context.Context) ([]byte, error) {
	first := false
	n.once.Do(func() { first = true })
	if first {
		timer := time.NewTimer(n.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			if n.masked {
				// ExecNFT hides process cancellation behind a safe generic error.
				return nil, errors.New("network: nft failed")
			}
			return nil, ctx.Err()
		}
	}
	return n.NFT.List(ctx)
}

type interruptedNFT struct {
	NFT
	err error
}

func (n interruptedNFT) List(context.Context) ([]byte, error) { return nil, n.err }

func TestVerifySettingsOwnsBudgetAndInterruptedChecksNeverQuarantine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, _, nft, q := guard()
		if _, _, err := g.Start(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		g.NFT = &slowVerificationNFT{NFT: nft, delay: 3 * time.Second}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if err := g.VerifySettings(ctx); err != nil || ctx.Err() == nil || q.calls != 0 || g.Require() != nil {
			t.Fatal("verification inherited caller budget", err, ctx.Err(), q.calls)
		}
		for _, err := range []error{context.Canceled, context.DeadlineExceeded, &net.OpError{Op: "read", Net: "netlink", Err: os.ErrDeadlineExceeded}} {
			g.NFT = interruptedNFT{NFT: nft, err: err}
			g.Tick(t.Context(), false)
			if q.calls != 0 || g.Require() == nil || g.AccessStatus() == nil {
				t.Fatal("incomplete observation quarantined or admitted starts", q.calls)
			}
			g.NFT = nft
			g.Tick(t.Context(), false)
			if q.calls != 0 || g.Require() != nil {
				t.Fatal("periodic retry failed", q.calls)
			}
		}
	})
}

// A Docker that does not say of which kind it is has changed nothing: starts are
// refused, running servers stay, and the next check decides. Only the answer
// that it is another kind cuts them off.
//
// Task: TASK-0585 AC-02
func TestUnreadableDockerModeNeverQuarantines(t *testing.T) {
	g, d, _, q := guard()
	var mode error
	g.Mode = func(context.Context) error { return mode }
	if _, _, err := g.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	mode = errors.New("docker info: 500 Internal Server Error")
	g.Tick(t.Context(), false)
	if q.calls != 0 || d.disconnected != 0 || g.Require() == nil {
		t.Fatal("quarantined or admitted starts", q.calls, d.disconnected, g.Require())
	}
	mode = nil
	g.Tick(t.Context(), false)
	if q.calls != 0 || g.Require() != nil {
		t.Fatal("the next check did not recover", q.calls, g.Require())
	}
	mode = fmt.Errorf("%w: rootless", ErrOtherDocker)
	g.Tick(t.Context(), false)
	if q.calls != 1 || d.disconnected != 1 || g.Require() == nil {
		t.Fatal("another kind of Docker went on", q.calls, d.disconnected, g.Require())
	}
}

// A check that hangs ends after CheckTimeout, refuses starts and stops nothing.
//
// Task: TASK-0585 AC-02
func TestHangingCheckEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, d, nft, q := guard()
		if _, _, err := g.Start(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		g.NFT = &slowVerificationNFT{NFT: nft, delay: time.Hour, masked: true}
		began := time.Now()
		g.Tick(t.Context(), false)
		if took := time.Since(began); took != CheckTimeout || q.calls != 0 || d.disconnected != 0 || g.Require() == nil {
			t.Fatal(took, q.calls, d.disconnected, g.Require())
		}
		g.NFT = nft
		if g.Tick(t.Context(), false); q.calls != 0 || g.Require() != nil {
			t.Fatal("the next check did not recover", q.calls, g.Require())
		}
	})
}

func TestAccessRewriteTimeoutNeverQuarantines(t *testing.T) {
	fakeLocalAddresses(t)
	synctest.Test(t, func(t *testing.T) {
		g, _, nft, q := guard()
		if _, _, err := g.Start(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		g.NFT = &slowVerificationNFT{NFT: nft, delay: EgressTimeout + time.Second, masked: true}
		if err := g.SetContainerAccess(t.Context(), accessSettings("10.1.0.1", 3306), nil); err == nil || q.calls != 0 || g.Require() == nil {
			t.Fatal("rewrite timeout quarantined or admitted starts", err, q.calls)
		}
		g.Tick(t.Context(), false)
		if q.calls != 0 || g.Require() != nil {
			t.Fatal("rewrite did not recover on retry", q.calls)
		}
	})
}

func accessSettings(address string, port uint32) *daemonv1.NodeSettings {
	return &daemonv1.NodeSettings{ContainerAccess: []*daemonv1.ContainerAccess{{Address: address, Port: port}}, ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}, {Port: 8444}, {Address: "10.1.0.2", Port: 8445}}}
}

func fakeLocalAddresses(t *testing.T) {
	t.Helper()
	previous := interfaceAddrs
	interfaceAddrs = func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("10.1.0.1")}, &net.IPNet{IP: net.ParseIP("10.1.0.2")}, &net.IPNet{IP: net.ParseIP("fd12::1")}, &net.IPNet{IP: net.ParseIP("127.0.0.1")}, &net.IPNet{IP: net.ParseIP("::1")}}, nil
	}
	t.Cleanup(func() { interfaceAddrs = previous })
}

func TestAttackContainerAccessValidation(t *testing.T) {
	fakeLocalAddresses(t)
	for _, address := range []string{"10.1.0.1", "10.1.0.2", "fd12::1"} {
		for _, port := range []uint32{15432, 8444, 8443, 2022, 2375, 2376} {
			if _, err := ValidateContainerAccess(accessSettings(address, port), []uint16{8443, 2022}); !errors.Is(err, ErrAccessProtected) {
				t.Fatalf("accepted %s:%d", address, port)
			}
		}
		if got, err := ValidateContainerAccess(accessSettings(address, 3306), []uint16{8443, 2022}); err != nil || len(got) != 1 {
			t.Fatalf("refused %s: %v", address, err)
		}
	}
	for _, address := range []string{"127.0.0.1", "::1", "10.1.0.3", "example.com", "10.1.0.1;accept", "169.254.169.254", "fe80::1", "fd00:ec2::254", "fd20:ce::254", "fd00:c1::a9fe:a9fe", "0.0.0.0", "::", "::ffff:10.1.0.1", "ff02::1", "fd12::1%eth0", ""} {
		if _, err := ValidateContainerAccess(accessSettings(address, 3306), nil); err == nil {
			t.Fatalf("accepted %q", address)
		}
	}
	for _, port := range []uint32{0, 65536, ^uint32(0)} {
		if _, err := ValidateContainerAccess(accessSettings("10.1.0.1", port), nil); err == nil {
			t.Fatal(port)
		}
	}
	s := accessSettings("10.1.0.1", 3306)
	s.ProtectedTuples = nil
	if _, err := ValidateContainerAccess(s, nil); err == nil {
		t.Fatal("missing protected tuples")
	}
	s = accessSettings("10.1.0.2", 8445)
	if _, err := ValidateContainerAccess(s, nil); err == nil {
		t.Fatal("exact protected tuple")
	}
	s = accessSettings("10.1.0.1", 8445)
	if _, err := ValidateContainerAccess(s, nil); err != nil {
		t.Fatal("tuple was widened", err)
	}
	for _, tuple := range []*daemonv1.ProtectedTuple{nil, {Port: 0}, {Port: 65536}, {Address: "host", Port: 3306}, {Address: "::ffff:10.1.0.1", Port: 3306}, {Address: "0.0.0.0", Port: 3306}} {
		s = accessSettings("10.1.0.1", 3306)
		s.ProtectedTuples = append(s.ProtectedTuples, tuple)
		if _, err := ValidateContainerAccess(s, nil); err == nil {
			t.Fatal("malformed protection")
		}
	}
	s = accessSettings("10.1.0.1", 3306)
	for len(s.ContainerAccess) < 17 {
		s.ContainerAccess = append(s.ContainerAccess, s.ContainerAccess[0])
	}
	if _, err := ValidateContainerAccess(s, nil); err == nil {
		t.Fatal("access bound")
	}
	s = accessSettings("10.1.0.1", 3306)
	for len(s.ProtectedTuples) < 65 {
		s.ProtectedTuples = append(s.ProtectedTuples, s.ProtectedTuples[0])
	}
	if _, err := ValidateContainerAccess(s, nil); err == nil {
		t.Fatal("tuple bound")
	}
	interfaceAddrs = func() ([]net.Addr, error) { return nil, errors.New("failed") }
	if _, err := ValidateContainerAccess(accessSettings("10.1.0.1", 3306), nil); err == nil {
		t.Fatal("failed local verification")
	}
}

func TestContainerAccessNarrowRulesAndRevocation(t *testing.T) {
	fakeLocalAddresses(t)
	ctx := context.Background()
	g, _, nft, q := guard()
	s := accessSettings("10.1.0.1", 3306)
	s.ContainerAccess = append(s.ContainerAccess, &daemonv1.ContainerAccess{Address: "fd12::1", Port: 3306})
	if err := g.SetContainerAccess(ctx, s, []uint16{8443, 2022}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.Start(ctx, ""); err != nil {
		t.Fatal(err)
	}
	rendered, _ := accessRuleset(g.Config, nil, g.access)
	for _, want := range []string{`iifname "halvo0" ip daddr 10.1.0.1 tcp dport 3306 accept`, `iifname "halvo0" ip6 daddr fd12::1 tcp dport 3306 accept`, `jump database_access`} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("missing %s", want)
		}
	}
	base, _ := Ruleset(g.Config)
	with, _ := accessRuleset(g.Config, nil, []netip.AddrPort{netip.MustParseAddrPort("10.1.0.1:3306")})
	forward := func(v string) string { _, tail, _ := strings.Cut(v, "\tchain forward"); return tail }
	if forward(base) != forward(with) {
		t.Fatal("FORWARD changed")
	}
	// An altered exception is quarantined, then re-applied from validated state.
	nft.mu.Lock()
	nft.rules[len(nft.rules)-1] = "wrong halvo0 rule"
	nft.mu.Unlock()
	g.Tick(ctx, false)
	if q.calls != 1 || !g.Verified() {
		t.Fatal("missing quarantine")
	}
	bad := proto.Clone(s).(*daemonv1.NodeSettings)
	bad.ProtectedTuples = nil
	if err := g.SetContainerAccess(ctx, bad, nil); !errors.Is(err, ErrAccessProtected) {
		t.Fatal(err)
	}
	if strings.Contains(g.State(), "database_access") || !g.Verified() {
		t.Fatal("old exception survived invalid settings")
	}
	if err := g.SetContainerAccess(ctx, s, nil); err != nil {
		t.Fatal(err)
	}
	nft.mu.Lock()
	nft.failApplies = 1
	nft.mu.Unlock()
	if err := g.SetContainerAccess(ctx, nil, nil); err == nil || g.Verified() {
		t.Fatal("failed removal stayed verified")
	}
	g.Tick(ctx, false)
	if !g.Verified() || strings.Contains(g.State(), "database_access") {
		t.Fatal("removal did not converge")
	}
}

func TestCheckpointFailureGatesStartsWithoutStoppingRunningServers(t *testing.T) {
	fakeLocalAddresses(t)
	g, _, nft, q := guard()
	if _, _, err := g.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	g.OnApplied = func(string) error { return errors.New("state directory full") }
	if err := g.SetContainerAccess(t.Context(), accessSettings("10.1.0.1", 3306), nil); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	g.Tick(t.Context(), false)
	if g.Require() == nil || q.calls != 0 {
		t.Fatal("checkpoint failure admitted starts or stopped running servers", q.calls)
	}
	g.OnApplied = nil
	g.Tick(t.Context(), false)
	if err := g.Require(); err != nil || q.calls != 0 {
		t.Fatal("checkpoint recovery failed", err, q.calls)
	}
	// Disk errors must not mask an independently tampered kernel table.
	nft.mu.Lock()
	nft.missing = true
	nft.mu.Unlock()
	g.Tick(t.Context(), false)
	if q.calls != 1 {
		t.Fatal("firewall deviation escaped quarantine", q.calls)
	}
}

func TestContainerAccessProtectsConfiguredPanelIndependently(t *testing.T) {
	fakeLocalAddresses(t)
	g, _, _, _ := guard()
	g.Config.PanelAddrs = []netip.Addr{netip.MustParseAddr("10.1.0.1")}
	g.Config.PanelPort = 3306
	if err := g.SetContainerAccess(t.Context(), accessSettings("10.1.0.1", 3306), nil); !errors.Is(err, ErrAccessProtected) {
		t.Fatal("configured panel reachable", err)
	}
}

func TestContainerAccessReadBackRejectsSameCountBroadening(t *testing.T) {
	fakeLocalAddresses(t)
	g, _, nft, _ := guard()
	if err := g.SetContainerAccess(t.Context(), accessSettings("10.1.0.1", 3306), nil); err != nil {
		t.Fatal(err)
	}
	script, err := accessRuleset(g.Config, nil, g.access)
	if err != nil {
		t.Fatal(err)
	}
	if err = nft.Apply(t.Context(), script); err != nil {
		t.Fatal(err)
	}
	data, err := nft.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := Canonical(data)
	if err != nil {
		t.Fatal(err)
	}
	if err = verifyAccessListing(canonical, g.Config, g.access); err != nil {
		t.Fatal(err)
	}
	for _, replacement := range []string{`"right":15432`, `"right":{"range":[1,65535]}`} {
		altered := strings.ReplaceAll(canonical, `"right":3306`, replacement)
		if verifyAccessListing(altered, g.Config, g.access) == nil {
			t.Fatal("broadened read-back accepted", replacement)
		}
	}
}

func TestPanelResolutionDropsOnlyCollidingAccess(t *testing.T) {
	fakeLocalAddresses(t)
	g, _, _, q := guard()
	panel := []netip.Addr{netip.MustParseAddr("10.0.0.5")}
	g.Config.PanelPort = 3306
	g.Resolve = func(context.Context) ([]netip.Addr, error) { return panel, nil }
	s := accessSettings("10.1.0.1", 3306)
	s.ContainerAccess = append(s.ContainerAccess, &daemonv1.ContainerAccess{Address: "10.1.0.2", Port: 3306})
	if err := g.SetContainerAccess(t.Context(), s, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	panel = []netip.Addr{netip.MustParseAddr("10.1.0.1")}
	g.Tick(t.Context(), true)
	if !g.Verified() || q.calls != 0 || len(g.access) != 1 || g.access[0].Addr().String() != "10.1.0.2" || !errors.Is(g.AccessStatus(), ErrAccessProtected) {
		t.Fatal("resolution failed instead of dropping collision", g.Verified(), q.calls, g.access, g.AccessStatus())
	}
}

func TestMixedAccessRetainsOnlySafeEntries(t *testing.T) {
	fakeLocalAddresses(t)
	g, _, _, _ := guard()
	s := accessSettings("10.1.0.1", 3306)
	s.ContainerAccess = append(s.ContainerAccess, &daemonv1.ContainerAccess{Address: "10.1.0.1", Port: 15432}, &daemonv1.ContainerAccess{Address: "127.0.0.1", Port: 3306})
	validated, err := g.ValidatedSettings(s, nil)
	if !errors.Is(err, ErrAccessProtected) || len(validated.GetContainerAccess()) != 1 || len(s.GetContainerAccess()) != 3 {
		t.Fatal("unsafe or over-broad filtering", validated, err)
	}
}
