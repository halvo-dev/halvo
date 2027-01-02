package network

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
)

// bridgeTest is a guard that started with Docker's default MTU.
type bridgeTest struct {
	*testing.T
	g       *Guard
	d       *fakeDocker
	n       *fakeNFT
	q       *fakeQuarantine
	reports []BridgeStatus
}

func newBridgeTest(t *testing.T) *bridgeTest {
	t.Helper()
	b := &bridgeTest{T: t}
	b.g, b.d, b.n, b.q = guard()
	b.g.OnBridge = func(s BridgeStatus) { b.reports = append(b.reports, s) }
	if _, _, err := b.g.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	b.d.events = nil
	return b
}

// run runs the periodic check for d, and a second more: a check that is cut off
// by the end refuses starts.
func (b *bridgeTest) run(d time.Duration) {
	b.Helper()
	ctx, cancel := context.WithTimeout(b.Context(), d+time.Second)
	defer cancel()
	b.g.Run(ctx)
}

// want checks the state, the MTUs of all created networks, and that no server was
// stopped and every start is allowed.
func (b *bridgeTest) want(what string, s BridgeStatus, created ...uint32) {
	b.Helper()
	if got, ok := b.g.Bridge(); got != s || !ok {
		b.Errorf("%s: state %+v (known: %t), want %+v", what, got, ok, s)
	}
	if !slices.Equal(b.d.created, created) {
		b.Errorf("%s: networks created with the MTUs %v, want %v", what, b.d.created, created)
	}
	end, err := b.g.BeginStart(b.Context())
	if err != nil || b.q.calls != 0 || b.d.disconnected != 0 {
		b.Errorf("%s: starts: %v; %d quarantines, %d disconnects", what, err, b.q.calls, b.d.disconnected)
		return
	}
	end()
}

// wantNone checks that there is no network for the servers, that the state says
// why, and that every start is refused.
func (b *bridgeTest) wantNone(what, reason string) {
	b.Helper()
	if got, ok := b.g.Bridge(); got.State != BridgeUnusable || !strings.Contains(got.Reason, reason) || got.MTU != 0 || !ok || got != b.reports[len(b.reports)-1] {
		b.Errorf("%s: state %+v, reported %+v; want unusable for %q", what, got, b.reports, reason)
	}
	if _, err := b.g.BeginStart(b.Context()); !errors.Is(err, ErrUnavailable) {
		b.Errorf("%s: starts: %v", what, err)
	}
}

func (b *bridgeTest) held() bool {
	b.g.starts.mu.Lock()
	defer b.g.starts.mu.Unlock()
	return b.g.starts.held != nil
}

// The network gets the MTU of the settings at the next check, and 0 takes it
// back to Docker's default. Starts wait in between, and the table is verified
// before the network goes and while it is gone.
//
// Task: TASK-0675 AC-01, AC-03
func TestTheBridgeFollowsTheMTU(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBridgeTest(t)
		b.want("start", BridgeStatus{}, 0)
		steps := 0
		guarded := func() {
			steps++
			if !b.held() || !b.g.Verified() || b.g.checkTable(t.Context()) != nil {
				t.Errorf("step %d: starts held: %t, table verified: %t", steps, b.held(), b.g.Verified())
			}
		}
		b.d.onRemove = func(context.Context) error { guarded(); return nil }
		b.d.onCreate = func(context.Context, Config) error { guarded(); return nil }
		former := *b.d.network
		b.g.SetBridgeMTU(1400)
		if err := b.g.Require(); err != nil {
			t.Error("a new MTU refuses starts:", err)
		}
		b.run(CheckInterval)
		b.want("1400", BridgeStatus{MTU: 1400, Want: 1400}, 0, 1400)
		if want := []string{"remove", "create"}; !slices.Equal(b.d.events, want) || steps != 2 {
			t.Errorf("events %v in %d steps, want %v", b.d.events, steps, want)
		}
		now := *b.d.network
		now.ID, now.MTU, now.MTUSetting = former.ID, former.MTU, former.MTUSetting
		if now != former {
			t.Errorf("the network changed more than its MTU: %+v, before %+v", now, former)
		}
		b.g.SetBridgeMTU(0)
		b.run(CheckInterval)
		b.want("Docker's default", BridgeStatus{}, 0, 1400, 0)
		b.run(time.Hour)
		b.want("an hour later", BridgeStatus{}, 0, 1400, 0)
		if want := []BridgeStatus{{}, {BridgeWaiting, 0, 1400, ""}, {"", 1400, 1400, ""}, {BridgeWaiting, 1400, 0, ""}, {}}; !slices.Equal(b.reports, want) {
			t.Errorf("reported %+v, want %+v", b.reports, want)
		}
	})
}

// Docker can add an MTU of its own to a network that has none. The setting it was
// created for counts, so halvod does not recreate it again and again.
//
// Task: TASK-0675 AC-01
func TestDockersOwnMTUIsTheDefault(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBridgeTest(t)
		b.d.network.MTU = 1450
		b.run(time.Minute)
		b.want("default-network-opts", BridgeStatus{MTU: 1450}, 0)
	})
}

// While anything uses the bridge, its MTU stays, and servers go on and start.
// The network follows as soon as it is free.
//
// Task: TASK-0675 AC-02
func TestABridgeInUseKeepsItsMTU(t *testing.T) {
	server := ids.New(ids.Server)
	for name, use := range map[string]func(b *bridgeTest) (free func()){
		"a connected container": func(b *bridgeTest) func() {
			b.d.network.Containers = 1
			return func() { b.d.network.Containers = 0 }
		},
		"an egress rule": func(b *bridgeTest) func() {
			if err := b.g.SetEgress(server, netip.MustParseAddr("172.29.0.5"), netip.MustParseAddr("192.0.2.1")); err != nil {
				b.Fatal(err)
			}
			return func() {
				if err := b.g.ClearEgress(server); err != nil {
					b.Fatal(err)
				}
			}
		},
		"a container that is starting": func(b *bridgeTest) func() {
			end, err := b.g.BeginStart(b.Context())
			if err != nil {
				b.Fatal(err)
			}
			return end
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBridgeTest(t)
				free := use(b)
				b.g.SetBridgeMTU(1400)
				b.run(time.Minute)
				b.want("in use", BridgeStatus{BridgeWaiting, 0, 1400, ""}, 0)
				if err := b.g.VerifySettings(t.Context()); err != nil {
					t.Error("the settings are refused:", err)
				}
				free()
				b.run(CheckInterval)
				b.want("free", BridgeStatus{MTU: 1400, Want: 1400}, 0, 1400)
			})
		})
	}
}

// halvod looks at the network once more when no container can start, and leaves
// it alone if something changed since the last check.
//
// Task: TASK-0675 AC-02, AC-03
func TestTheLastLookDecides(t *testing.T) {
	waiting := BridgeStatus{BridgeWaiting, 0, 1400, ""}
	for name, tc := range map[string]struct {
		change func(n *NetworkInfo)
		want   BridgeStatus
	}{
		"a container connected": {func(n *NetworkInfo) { n.Containers = 1 }, waiting},
		"a foreign network":     {func(n *NetworkInfo) { n.ID, n.Own = "other", false }, BridgeStatus{BridgeForeign, 0, 1400, ""}},
		"other settings":        {func(n *NetworkInfo) { n.Internal = true }, waiting},
		"the MTU is there":      {func(n *NetworkInfo) { n.MTU, n.MTUSetting = 1400, 1400 }, BridgeStatus{MTU: 1400, Want: 1400}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBridgeTest(t)
				b.g.SetBridgeMTU(1400)
				b.g.Tick(t.Context(), false)
				tc.change(b.d.network)
				b.d.onRemove = func(context.Context) error { t.Error("halvod removes the network"); return errDocker }
				b.g.followMTU(t.Context())
				b.want("changed", tc.want, 0)
			})
		})
	}
}

// halvod leaves a network alone that it did not create.
//
// Task: TASK-0675 AC-02
func TestAForeignNetworkIsLeftAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBridgeTest(t)
		b.d.network.Own = false
		b.g.SetBridgeMTU(1400)
		b.run(time.Hour)
		b.want("foreign", BridgeStatus{BridgeForeign, 0, 1400, ""}, 0)
	})
}

// Every difference but the MTU is refused as before, also together with another
// MTU: halvod neither uses nor recreates the network.
//
// Task: TASK-0675 AC-03
func TestOtherDifferencesAreStillRefused(t *testing.T) {
	for name, change := range map[string]func(n *NetworkInfo){
		"driver":        func(n *NetworkInfo) { n.Driver = "macvlan" },
		"bridge":        func(n *NetworkInfo) { n.BridgeName = "br0" },
		"IPv4 subnet":   func(n *NetworkInfo) { n.IPv4 = netip.MustParsePrefix("172.30.0.0/16") },
		"IPv6 subnet":   func(n *NetworkInfo) { n.IPv6 = netip.MustParsePrefix("fd00::/64") },
		"no IPv6":       func(n *NetworkInfo) { n.IPv6Enabled = false },
		"no ICC":        func(n *NetworkInfo) { n.ICC = false },
		"no masquerade": func(n *NetworkInfo) { n.IPMasquerade = false },
		"internal":      func(n *NetworkInfo) { n.Internal = true },
		"no gateway":    func(n *NetworkInfo) { n.GatewayIPv4 = netip.Addr{} },
		"gateway":       func(n *NetworkInfo) { n.GatewayIPv4 = netip.MustParseAddr("172.30.0.1") },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBridgeTest(t)
				change(b.d.network)
				b.g.SetBridgeMTU(1400)
				b.run(time.Minute)
				b.wantNone("other settings", "has other settings")
				if len(b.d.removed) != 0 || len(b.d.created) != 1 {
					t.Errorf("removed %v, created %v", b.d.removed, b.d.created)
				}
				if _, _, err := b.g.Start(t.Context(), ""); err == nil || len(b.d.removed) != 0 {
					t.Errorf("daemon start: %v, removed %v", err, b.d.removed)
				}
			})
		})
	}
}

// The network is not touched while the table is not the generated one.
//
// Task: TASK-0675 AC-03
func TestTheBridgeStaysBehindAnUnverifiedTable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBridgeTest(t)
		b.g.SetBridgeMTU(1400)
		b.g.Tick(t.Context(), false)
		b.n.rules[1] = `iifname "halvo0" accept` // after the last check
		b.g.followMTU(t.Context())
		if len(b.d.removed) != 0 {
			t.Error("removed the network behind a table that deviates")
		}
		b.g.setVerified(false, netip.Addr{})
		b.g.followMTU(t.Context())
		if len(b.d.removed) != 0 {
			t.Error("removed the network of an unverified guard")
		}
	})
}

var errDocker = errors.New("Docker says no")

// A failure leaves the former network, or none and refused starts. A Docker that
// hangs holds the starts for a bounded time only.
//
// Task: TASK-0675 AC-03
func TestAFailedRecreation(t *testing.T) {
	hang := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	failed := BridgeStatus{BridgeFailed, 0, 1400, errDocker.Error()}
	for name, tc := range map[string]struct {
		remove  func(b *bridgeTest) func(context.Context) error
		create  func(ctx context.Context, c Config) error
		created []uint32
		hangs   bool // until networkStep, which holds the starts back
	}{
		"the new MTU is refused": {
			create: func(_ context.Context, c Config) error {
				if c.MTU != 0 {
					return errDocker
				}
				return nil
			},
			created: []uint32{0, 0},
		},
		"the creation hangs": {
			create: func(ctx context.Context, c Config) error {
				if c.MTU != 0 {
					return hang(ctx)
				}
				return nil
			},
			created: []uint32{0, 0}, hangs: true,
		},
		"the removal is refused": {
			remove:  func(*bridgeTest) func(context.Context) error { return func(context.Context) error { return errDocker } },
			created: []uint32{0},
		},
		"the removal hangs": {
			remove:  func(*bridgeTest) func(context.Context) error { return hang },
			created: []uint32{0}, hangs: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBridgeTest(t)
				failed, longest := failed, time.Duration(0)
				if tc.hangs {
					failed.Reason, longest = context.DeadlineExceeded.Error(), networkStep
				}
				if tc.remove != nil {
					b.d.onRemove = tc.remove(b)
				}
				b.d.onCreate = tc.create
				b.g.SetBridgeMTU(1400)
				b.g.Tick(t.Context(), false)
				start := time.Now()
				b.g.followMTU(t.Context())
				if held := time.Since(start); held != longest {
					t.Errorf("starts were held for %v, want %v", held, longest)
				}
				b.want("failed", failed, tc.created...)
				events := len(b.d.events)
				b.run(BridgeRetry - time.Minute)
				b.want("before the next attempt", failed, tc.created...)
				if len(b.d.events) != events {
					t.Errorf("tried again after less than %v: %v", BridgeRetry, b.d.events[events:])
				}
				b.d.onRemove, b.d.onCreate = nil, nil
				b.run(2 * time.Minute)
				b.want("the next attempt", BridgeStatus{MTU: 1400, Want: 1400}, append(tc.created, 1400)...)
			})
		})
	}
	t.Run("another MTU does not wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBridgeTest(t)
			b.d.onCreate = func(_ context.Context, c Config) error {
				if c.MTU == 1400 {
					return errDocker
				}
				return nil
			}
			b.g.SetBridgeMTU(1400)
			b.run(CheckInterval)
			b.want("1400", failed, 0, 0)
			b.g.SetBridgeMTU(1300)
			b.run(CheckInterval)
			b.want("1300", BridgeStatus{MTU: 1300, Want: 1300}, 0, 0, 1300)
		})
	})
	t.Run("the answer to the removal is lost", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBridgeTest(t)
			b.d.onRemove = func(context.Context) error {
				b.d.network = nil
				return context.DeadlineExceeded
			}
			b.g.SetBridgeMTU(1400)
			b.run(CheckInterval)
			b.want("removed", BridgeStatus{MTU: 1400, Want: 1400}, 0, 1400)
		})
	})
	t.Run("the answer to the creation is lost", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBridgeTest(t)
			b.d.onCreate = func(ctx context.Context, c Config) error {
				b.d.onCreate = nil
				return errors.Join(b.d.CreateNetwork(ctx, NetworkName, c), context.DeadlineExceeded)
			}
			b.g.SetBridgeMTU(1400)
			b.run(CheckInterval)
			b.want("created", BridgeStatus{MTU: 1400, Want: 1400}, 0, 1400)
		})
	})
	t.Run("no network can be created", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBridgeTest(t)
			b.d.onCreate = func(context.Context, Config) error { return errDocker }
			b.g.SetBridgeMTU(1400)
			b.run(time.Minute)
			// Starts fail with a clear error, and the servers in other networks go on.
			b.wantNone("no network", errDocker.Error())
			if b.d.network != nil || b.q.calls != 0 {
				t.Fatalf("network %+v, %d quarantines", b.d.network, b.q.calls)
			}
			b.d.onCreate = nil
			b.run(CheckInterval)
			b.want("Docker works again", failed, 0, 0) // a working network first
			b.run(BridgeRetry)
			b.want("the next attempt", BridgeStatus{MTU: 1400, Want: 1400}, 0, 0, 1400)
		})
	})
	t.Run("another network appears", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBridgeTest(t)
			b.d.onCreate = func(context.Context, Config) error {
				b.d.network = &NetworkInfo{ID: "other", Driver: "bridge", BridgeName: "br0"}
				return errDocker
			}
			b.g.SetBridgeMTU(1400)
			b.g.Tick(t.Context(), false)
			b.g.followMTU(t.Context())
			b.wantNone("another network", "has other settings")
			if b.q.calls != 0 {
				t.Fatalf("%d quarantines", b.q.calls)
			}
		})
	})
	t.Run("the table changes meanwhile", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBridgeTest(t)
			b.d.onCreate = func(context.Context, Config) error { b.n.present = false; return nil }
			b.g.SetBridgeMTU(1400)
			b.g.Tick(t.Context(), false)
			b.g.followMTU(t.Context())
			b.wantNone("without the table", "table")
			b.run(CheckInterval)
			b.want("applied again", BridgeStatus{MTU: 1400, Want: 1400}, 0, 1400)
		})
	})
}

// vpn is a route over the subnets of the halvo network, next to the one of the
// bridge itself, as HostRoutes lists them.
func (b *bridgeTest) vpn(route string) {
	b.g.Routes = func(except string) (routes []netip.Prefix, err error) {
		if b.d.network != nil && except != BridgeName {
			routes = append(routes, b.g.Config.IPv4, b.g.Config.IPv6)
		}
		if route != "" {
			routes = append(routes, netip.MustParsePrefix(route))
		}
		return routes, nil
	}
}

// A VPN that starts after halvod can have a route over the subnets. The network
// that is there goes on, so halvod does not remove it for one that it would refuse
// to create. The state says which route it is.
//
// Task: TASK-0675 AC-02, AC-03
func TestTheNetworkStaysWhenANewOneWouldBeRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(b *bridgeTest)
		reason string
	}{
		"WireGuard":              {func(b *bridgeTest) { b.vpn("172.16.0.0/12") }, "the host route 172.16.0.0/12"},
		"OpenVPN def1":           {func(b *bridgeTest) { b.vpn("128.0.0.0/1") }, "the host route 128.0.0.0/1"},
		"IPv6":                   {func(b *bridgeTest) { b.vpn("fd00::/8") }, "the host route fd00::/8"},
		"another Docker network": {func(b *bridgeTest) { b.d.others = []netip.Prefix{netip.MustParsePrefix("172.29.5.0/24")} }, "172.29.5.0/24 of another Docker network"},
		"unknown routes": {func(b *bridgeTest) {
			b.g.Routes = func(string) ([]netip.Prefix, error) { return nil, errors.New("no route table") }
		}, "no route table"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBridgeTest(t)
				tc.change(b)
				b.run(time.Hour)
				b.want("the same MTU", BridgeStatus{}, 0)
				b.g.SetBridgeMTU(1400)
				b.run(2*BridgeRetry + time.Minute)
				s, _ := b.g.Bridge()
				if !strings.Contains(s.Reason, tc.reason) {
					t.Errorf("the reason is %q, want %q", s.Reason, tc.reason)
				}
				b.want("1400", BridgeStatus{BridgeFailed, 0, 1400, s.Reason}, 0)
				b.g.SetBridgeMTU(0)
				b.run(CheckInterval)
				b.want("back to 0", BridgeStatus{}, 0)
				b.vpn("") // only the route of the bridge
				b.d.others = nil
				b.g.SetBridgeMTU(1400) // a new decision does not wait for BridgeRetry
				b.run(CheckInterval)
				b.want("after the VPN", BridgeStatus{MTU: 1400, Want: 1400}, 0, 1400)
				if len(b.d.removed) != 1 {
					t.Errorf("removed %v", b.d.removed)
				}
			})
		})
	}
}

// A route that appears during the recreation does not stop the way back to the
// former network, neither right away nor at a later check. A network that somebody
// else removed is refused as before.
//
// Task: TASK-0675 AC-03
func TestTheWayBackStaysOpen(t *testing.T) {
	for name, fails := range map[string]func(c Config) bool{
		"right away":       func(c Config) bool { return c.MTU != 0 },
		"at a later check": func(Config) bool { return true },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBridgeTest(t)
				b.d.onCreate = func(_ context.Context, c Config) error {
					b.vpn("172.16.0.0/12")
					if fails(c) {
						return errDocker
					}
					return nil
				}
				b.g.SetBridgeMTU(1400)
				b.g.Tick(t.Context(), false)
				b.g.followMTU(t.Context())
				b.d.onCreate = nil
				b.run(CheckInterval)
				b.want("back", BridgeStatus{BridgeFailed, 0, 1400, errDocker.Error()}, 0, 0)

				b.d.network = nil // not by halvod
				b.run(CheckInterval)
				b.wantNone("removed by somebody else", "the host route 172.16.0.0/12")
				b.vpn("")
				b.run(CheckInterval)
				if s, _ := b.g.Bridge(); s.State != BridgeFailed || b.d.network == nil || b.g.Require() != nil {
					t.Errorf("without the route: %+v, network %+v", s, b.d.network)
				}
			})
		})
	}
}

// A node without a network gets one with Docker's default when Docker refuses the
// MTU of the settings: a new node, or one whose halvod was killed in between.
//
// Task: TASK-0675 AC-02, AC-03
func TestAMissingNetworkWithARefusedMTU(t *testing.T) {
	for name, tc := range map[string]struct {
		fail   func(ctx context.Context) error
		reason string
	}{
		"refused": {func(context.Context) error { return errDocker }, errDocker.Error()},
		"hangs":   {func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, context.DeadlineExceeded.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBridgeTest(t)
				b.d.network = nil
				b.d.onCreate = func(ctx context.Context, c Config) error {
					if c.MTU == 1400 {
						return tc.fail(ctx)
					}
					return nil
				}
				g := &Guard{Docker: b.d, NFT: b.n, Config: b.g.Config, Quarantine: b.q}
				g.SetBridgeMTU(1400)
				if _, quarantined, err := g.Start(t.Context(), b.g.State()); err != nil || quarantined {
					t.Fatalf("start: %v, quarantined: %t", err, quarantined)
				}
				b.g = g
				b.want("daemon start", BridgeStatus{BridgeFailed, 0, 1400, tc.reason}, 0, 0)
				b.d.onCreate = nil
				b.run(BridgeRetry)
				b.want("the next attempt", BridgeStatus{MTU: 1400, Want: 1400}, 0, 0, 1400)
			})
		})
	}
}

// A check of another goroutine, for example for new settings, waits for the
// recreation instead of creating the missing network itself. A daemon that stops
// does not leave the node without its network.
//
// Task: TASK-0675 AC-03
func TestNothingInterruptsARecreation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBridgeTest(t)
		ctx, cancel := context.WithCancel(t.Context())
		done, recreated := make(chan error, 1), make(chan struct{})
		b.d.onCreate = func(ctx context.Context, _ Config) error {
			b.d.onCreate = func(context.Context, Config) error {
				t.Error("the other goroutine creates the network too")
				<-recreated
				return nil
			}
			go func() { done <- b.g.VerifySettings(t.Context()) }()
			cancel()
			synctest.Wait()
			return ctx.Err()
		}
		b.g.SetBridgeMTU(1400)
		b.g.Tick(ctx, false)
		b.g.followMTU(ctx)
		close(recreated)
		if err := <-done; err != nil {
			t.Error("the settings:", err)
		}
		b.want("recreated", BridgeStatus{MTU: 1400, Want: 1400}, 0, 1400)
	})
}

// A daemon that stops while it creates a missing network has learned nothing about
// the MTU and the network.
//
// Task: TASK-0675 AC-03
func TestAStoppingDaemonRecordsNoFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBridgeTest(t)
		b.d.network = nil
		ctx, cancel := context.WithCancel(t.Context())
		b.d.onCreate = func(ctx context.Context, _ Config) error { cancel(); return ctx.Err() }
		b.g.SetBridgeMTU(1400)
		if err := b.g.check(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("check: %v", err)
		}
		if s, _ := b.g.Bridge(); s != (BridgeStatus{}) || b.g.creationMTU(1400) != 1400 {
			t.Errorf("state %+v, the next network has the MTU %d", s, b.g.creationMTU(1400))
		}
	})
}

// The daemon recreates a free network when it starts, before the servers of a
// node that just booted take it. Running servers keep theirs and are not stopped.
//
// Task: TASK-0675 AC-01, AC-02
func TestTheDaemonStartFollowsTheMTU(t *testing.T) {
	for containers, want := range map[int]BridgeStatus{0: {MTU: 1400, Want: 1400}, 1: {BridgeWaiting, 0, 1400, ""}} {
		synctest.Test(t, func(t *testing.T) {
			b := newBridgeTest(t)
			b.d.network.Containers = containers
			b.d.network.GatewayIPv4 = netip.MustParseAddr("172.29.0.2") // a new network has another one
			g := &Guard{Docker: b.d, NFT: b.n, Config: b.g.Config, Quarantine: b.q}
			g.SetBridgeMTU(1400)
			if _, quarantined, err := g.Start(t.Context(), b.g.State()); err != nil || quarantined {
				t.Fatalf("%d containers: %v, quarantined: %t", containers, err, quarantined)
			}
			b.g = g
			created := []uint32{0, 1400}
			b.want("daemon start", want, created[:2-containers]...)
			if gateway, err := g.Gateway(); err != nil || gateway != b.d.network.GatewayIPv4 {
				t.Error("gateway", gateway, err)
			}
		})
	}
	// A failed recreation is an error of the start, not a deviation.
	synctest.Test(t, func(t *testing.T) {
		b := newBridgeTest(t)
		b.d.onCreate = func(context.Context, Config) error { return errDocker }
		g := &Guard{Docker: b.d, NFT: b.n, Config: b.g.Config, Quarantine: b.q}
		g.SetBridgeMTU(1400)
		if _, quarantined, err := g.Start(t.Context(), b.g.State()); !errors.Is(err, ErrUnavailable) || quarantined || b.q.calls != 0 {
			t.Fatalf("%v, quarantined: %t", err, quarantined)
		}
	})
}

// Also after a recreation, Docker's answer is not enough: no server starts until
// the interface of the new bridge is in the network namespace of halvod, the one
// that has the table (S-15). No container was on the bridge, so none is stopped.
//
// Task: TASK-0675 AC-03, TASK-0584 AC-01
func TestAttackRecreatedBridgeInAnotherNamespace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBridgeTest(t)
		var missing error
		b.g.Interface = func(string) error { return missing }
		b.d.onCreate = func(context.Context, Config) error {
			missing = errors.New("no such network interface")
			return nil
		}
		b.g.SetBridgeMTU(1400)
		b.run(CheckInterval)
		b.wantNone("the interface is elsewhere", "no such network interface")
		b.run(CheckInterval)
		b.wantNone("still elsewhere", "not in the network namespace of halvod")
		missing = nil
		b.run(CheckInterval)
		b.want("the interface is here", BridgeStatus{MTU: 1400, Want: 1400}, 0, 1400)
	})
}

// A table that cannot be written is a state of its own, with the reason, for as
// long as it lasts: the checks of the network in between do not hide it.
func TestTheBridgeWithoutItsTable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &bridgeTest{T: t}
		b.g, b.d, b.n, b.q = guard()
		b.g.OnBridge = func(s BridgeStatus) { b.reports = append(b.reports, s) }
		b.n.refused = errors.New("network: no module")
		if _, _, err := b.g.Start(t.Context(), ""); !errors.Is(err, b.n.refused) {
			t.Fatal(err)
		}
		b.wantNone("at the start", "no module")
		b.run(time.Minute)
		b.wantNone("a minute later", "no module")
		if len(b.reports) != 2 {
			t.Errorf("reported %+v", b.reports)
		}
		b.n.refused = nil
		b.run(CheckInterval)
		if got, _ := b.g.Bridge(); got != (BridgeStatus{}) || b.g.Require() != nil || len(b.reports) != 3 {
			t.Errorf("with the table: %+v, %v, reported %+v", got, b.g.Require(), b.reports)
		}
	})
}
