package macvlan

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

const srvA = "srv_01m834d12we2e8b2v8d8353hcz"
const srvB = "srv_01m834d12we2e8b2v8d8353hd0"

type node struct {
	t     *testing.T
	d     *fakeDocker
	nft   *fakeNFT
	m     *Manager
	hostM sync.Mutex
	host  []netip.Addr
	qM    sync.Mutex
	q     []string
}

func newNode(t *testing.T) *node {
	t.Helper()
	n := &node{t: t, d: newFakeDocker(), host: addrs("192.168.50.10", "172.29.0.1")}
	n.nft = &fakeNFT{events: &n.d.events}
	n.m = &Manager{Parent: loopbackParent(), Docker: n.d, NS: fakeNS{d: n.d}, NFT: n.nft,
		HostAddrs: hostAddrs(&n.host, &n.hostM), Panel: func() ([]netip.Addr, uint16) { return addrs("10.0.0.5"), 443 },
		Holder: func() ([]byte, string, error) { return []byte("rootfs"), "digest1", nil }, HolderRef: "halvo/netns-holder:test",
		UID: 988, GID: 988, StateDir: t.TempDir(),
		Quarantine: func(id string) { n.qM.Lock(); n.q = append(n.q, id); n.qM.Unlock() }}
	n.m.SetPool(t.Context(), testPool())
	if err := n.m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return n
}

func (n *node) quarantined() []string {
	n.qM.Lock()
	defer n.qM.Unlock()
	return slices.Clone(n.q)
}

func mnet(addr string) *daemonv1.ServerNetwork {
	return &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_MACVLAN, AddressV4: addr, Gateway: "192.168.50.1"}
}

// start runs a full guarded start: Prepare, Created, Confirm.
func (n *node) start(id, addr string) (string, int) {
	n.t.Helper()
	ctx := n.t.Context()
	sandbox, err := n.m.Prepare(ctx, id, mnet(addr), nil)
	if err != nil {
		n.t.Fatalf("prepare: %v", err)
	}
	pid := n.d.startServer(id, sandbox)
	if err = n.m.Created(ctx, id, sandbox); err != nil {
		n.t.Fatalf("created: %v", err)
	}
	if err = n.m.Confirm(ctx, id, pid); err != nil {
		n.t.Fatalf("confirm: %v", err)
	}
	return sandbox, pid
}

// Negative 2 (T-P04), D1: no macvlan without --macvlan-parent, whatever
// the panel sends; no pool or an address outside it is also refused.
func TestMacvlanNeedsFlagAndPool(t *testing.T) {
	n := newNode(t)
	off := &Manager{Docker: n.d, NS: fakeNS{d: n.d}, NFT: n.nft, HostAddrs: n.m.HostAddrs}
	off.SetPool(t.Context(), testPool())
	if err := off.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	n.d.events = nil
	if _, err := off.Prepare(t.Context(), srvA, mnet("192.168.50.130"), nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("without the flag: %v", err)
	}
	if err := off.Reattach(t.Context(), srvA, mnet("192.168.50.130"), strings.Repeat("a", 64), 5); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("reattach without the flag: %v", err)
	}
	if len(n.d.events) != 0 {
		t.Fatalf("effects without the flag: %v", n.d.events)
	}
	for _, addr := range []string{"192.168.50.20", "192.168.50.1", "10.0.0.7"} {
		if _, err := n.m.Prepare(t.Context(), srvA, mnet(addr), nil); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", addr, err)
		}
	}
	other := mnet("192.168.50.130")
	other.Gateway = "192.168.50.2"
	if _, err := n.m.Prepare(t.Context(), srvA, other, nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("other gateway: %v", err)
	}
	n.m.SetPool(t.Context(), nil)
	if _, err := n.m.Prepare(t.Context(), srvA, mnet("192.168.50.130"), nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no pool: %v", err)
	}
	n.m.SetPool(t.Context(), &daemonv1.MacvlanPool{Subnet: "192.168.50.0/24", Gateway: "192.168.50.140", IpRange: "192.168.50.128/26"})
	if _, err := n.m.Prepare(t.Context(), srvA, mnet("192.168.50.130"), nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("invalid pool: %v", err)
	}
}

// D23, D22, D6, AC-6: the pool is applied when it arrives (before any
// start): network and parent filter first, then the sandbox, the guard,
// and only then the server.
func TestPrepareOrder(t *testing.T) {
	n := newNode(t)
	if !slices.Equal(n.d.events, []string{"network", "parent-filter"}) {
		t.Fatalf("SetPool: %v", n.d.events)
	}
	sandbox, _ := n.start(srvA, "192.168.50.130")
	if !slices.Equal(n.d.events, []string{"network", "parent-filter", "sandbox-created", "guard"}) {
		t.Fatalf("start order: %v", n.d.events)
	}
	if len(sandbox) != 64 || n.d.image != "digest1" {
		t.Fatalf("sandbox %q image %q", sandbox, n.d.image)
	}
	if !strings.Contains(n.nft.script, "192.168.50.128/26") || !strings.Contains(n.nft.script, `device "`+n.m.Parent+`"`) {
		t.Fatalf("parent filter: %s", n.nft.script)
	}
	guard := n.d.guards[n.m.boxes[srvA].ns.ID()]
	if !strings.Contains(guard, "ip saddr != 192.168.50.130 drop") || !strings.Contains(guard, "ip daddr 192.168.50.10 drop") {
		t.Fatalf("guard: %s", guard)
	}
	n.m.Release(srvA)
	if n.d.sandboxes[sandboxName(srvA)] != nil || n.m.boxes[srvA] != nil {
		t.Fatal("release kept the sandbox")
	}
}

// D27(4): the PID is checked again after the netns is opened; a sandbox
// that died (and whose PID was reused) in between fails closed and is
// removed.
func TestPidfdRace(t *testing.T) {
	n := newNode(t)
	n.d.race = func() {
		n.d.mu.Lock()
		s := n.d.sandboxes[sandboxName(srvA)]
		n.d.pids[s.st.Pid] = false
		s.st.Pid = 999 // a new process
		n.d.mu.Unlock()
	}
	if _, err := n.m.Prepare(t.Context(), srvA, mnet("192.168.50.130"), nil); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("race: %v", err)
	}
	if n.d.sandboxes[sandboxName(srvA)] != nil || len(n.m.boxes) != 0 {
		t.Fatal("the sandbox of a failed prepare was kept")
	}
	if slices.Contains(n.d.events, "guard") {
		t.Fatal("guard applied through a raced netns")
	}
}

// D32(2): IPv6 must be off in the sandbox netns before the guard.
func TestIPv6MustBeDisabled(t *testing.T) {
	n := newNode(t)
	n.d.ipv6 = true
	if _, err := n.m.Prepare(t.Context(), srvA, mnet("192.168.50.130"), nil); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("IPv6: %v", err)
	}
	if slices.Contains(n.d.events, "guard") || n.d.sandboxes[sandboxName(srvA)] != nil {
		t.Fatalf("events %v", n.d.events)
	}
	n.d.ipv6 = false
	n.d.guardFail = errors.New("nft failed")
	if _, err := n.m.Prepare(t.Context(), srvA, mnet("192.168.50.130"), nil); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("guard apply failure: %v", err)
	}
}

// D22: a replaced sandbox netns, a restarted sandbox or another network
// container is detected before the server starts; a server process in
// another netns after the start is refused.
func TestCreatedAndConfirmDetectReplacement(t *testing.T) {
	ctx := t.Context()
	n := newNode(t)
	sandbox, err := n.m.Prepare(ctx, srvA, mnet("192.168.50.130"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = n.m.Created(ctx, srvA, strings.Repeat("f", 64)); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("other network container: %v", err)
	}
	// The netns behind the sandbox PID is replaced.
	n.d.mu.Lock()
	pid := n.d.sandboxes[sandboxName(srvA)].st.Pid
	saved := n.d.netns[pid]
	n.d.netns[pid] = NSID{Dev: 4, Ino: 1}
	n.d.mu.Unlock()
	if err = n.m.Created(ctx, srvA, sandbox); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("replaced netns: %v", err)
	}
	n.d.mu.Lock()
	n.d.netns[pid] = saved
	n.d.mu.Unlock()
	if err = n.m.Created(ctx, srvA, sandbox); err != nil {
		t.Fatal(err)
	}
	// A server process in another netns.
	n.d.mu.Lock()
	n.d.pids[4242], n.d.netns[4242] = true, NSID{Dev: 4, Ino: 2}
	n.d.mu.Unlock()
	if err = n.m.Confirm(ctx, srvA, 4242); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("server in another netns: %v", err)
	}
	// A restarted sandbox (new process, RestartPolicy no bypassed).
	n.d.kill(sandboxName(srvA))
	if err = n.m.StartSandboxForTest(sandbox); err != nil {
		t.Fatal(err)
	}
	if err = n.m.Created(ctx, srvA, sandbox); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("restarted sandbox: %v", err)
	}
}

// StartSandboxForTest restarts a stopped sandbox through the fake Docker.
func (m *Manager) StartSandboxForTest(id string) error {
	return m.Docker.StartSandbox(context.Background(), id)
}

// D6: tampering with the guard, the parent filter, a killed sandbox and a
// server that left the netns quarantine; the parent layer quarantines all.
func TestTickQuarantines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		n := newNode(t)
		n.start(srvA, "192.168.50.130")
		n.start(srvB, "192.168.50.131")
		n.m.Tick(ctx)
		if q := n.quarantined(); len(q) != 0 {
			t.Fatalf("clean tick quarantined %v", q)
		}
		// Guard of A flushed from the host side.
		n.d.mu.Lock()
		n.d.guards[n.m.boxes[srvA].ns.ID()] = "table inet halvo_guard {\n\tchain output {\n\t\ttype filter hook output priority filter - 10; policy accept;\n\t}\n}\n"
		n.d.mu.Unlock()
		n.m.Tick(ctx)
		if q := n.quarantined(); !slices.Equal(q, []string{srvA}) {
			t.Fatalf("guard tamper: %v", q)
		}
		// D33: the quarantined server's interface is down at once.
		if !n.d.isolated[n.m.boxes[srvA].ns.ID()] || n.d.isolated[n.m.boxes[srvB].ns.ID()] {
			t.Fatalf("isolation: %v", n.d.isolated)
		}
		// A failed box is not reported twice.
		n.m.Tick(ctx)
		if q := n.quarantined(); len(q) != 1 {
			t.Fatalf("repeated: %v", q)
		}
		n.m.Release(srvA)
		// The sandbox of B is killed: supervision quarantines.
		n.d.kill(sandboxName(srvB))
		waitFor(t, func() bool { return slices.Contains(n.quarantined(), srvB) })
		n.m.Release(srvB)

		// Parent filter tampered: every macvlan server.
		n.start(srvA, "192.168.50.130")
		n.start(srvB, "192.168.50.131")
		n.nft.mu.Lock()
		n.nft.script = strings.Replace(n.nft.script, "\t\tip saddr 192.168.50.128/26 ip daddr 192.168.50.128/26 drop\n", "", 1)
		n.nft.mu.Unlock()
		before := len(n.quarantined())
		n.m.Tick(ctx)
		waitFor(t, func() bool { return len(n.quarantined()) == before+2 })
		if !strings.Contains(n.nft.script, "ip daddr 192.168.50.128/26 drop") {
			t.Fatal("parent filter not written again")
		}
		n.m.Release(srvA)
		n.m.Release(srvB)

		// The server process left the guarded netns.
		_, pid := n.start(srvA, "192.168.50.130")
		n.d.mu.Lock()
		n.d.netns[pid] = NSID{Dev: 4, Ino: 77}
		n.d.mu.Unlock()
		before = len(n.quarantined())
		n.m.Tick(ctx)
		if q := n.quarantined(); len(q) != before+1 || q[len(q)-1] != srvA {
			t.Fatalf("server netns: %v", q)
		}
		n.m.Release(srvA) // ends its supervision before the bubble exits
	})
}

// D8: on a host address change every macvlan server is fenced (all but
// loopback dropped) before the parent filter and its guard are rewritten;
// the fence is lifted only after the guard verified. A rewrite that fails
// keeps the fence and quarantines.
func TestHostAddressChange(t *testing.T) {
	ctx := t.Context()
	n := newNode(t)
	n.start(srvA, "192.168.50.130")
	id := n.m.boxes[srvA].ns.ID()
	fencedAtRewrite := false
	n.d.onGuard = func(ns NSID) { fencedAtRewrite = n.d.fences[ns] != "" }
	n.d.events = nil
	n.hostM.Lock()
	n.host = append(n.host, netip.MustParseAddr("192.168.50.11"))
	n.hostM.Unlock()
	n.m.Tick(ctx)
	if q := n.quarantined(); len(q) != 0 {
		t.Fatalf("verified update quarantined: %v", q)
	}
	if !fencedAtRewrite || n.d.fences[id] != "" {
		t.Fatalf("fence during the rewrite %v, after %q", fencedAtRewrite, n.d.fences[id])
	}
	if want := []string{"fence", "parent-filter", "guard", "unfence"}; !slices.Equal(n.d.events, want) {
		t.Fatalf("order %v, want %v", n.d.events, want)
	}
	// An unchanged tick fences nothing.
	n.d.events = nil
	n.m.Tick(ctx)
	if len(n.d.events) != 0 {
		t.Fatalf("unchanged tick: %v", n.d.events)
	}
	if !strings.Contains(n.nft.script, "ip daddr 192.168.50.11 drop") || !strings.Contains(n.d.guards[n.m.boxes[srvA].ns.ID()], "ip daddr 192.168.50.11 drop") {
		t.Fatal("the new host address is not blocked by both layers")
	}
	n.hostM.Lock()
	n.host = append(n.host, netip.MustParseAddr("192.168.50.12"))
	n.hostM.Unlock()
	n.d.guardFail = errors.New("nft failed")
	n.m.Tick(ctx)
	if q := n.quarantined(); !slices.Equal(q, []string{srvA}) {
		t.Fatalf("failed update: %v", q)
	}
	if n.d.fences[id] == "" || !n.d.isolated[id] {
		t.Fatal("a server whose guard did not verify is not kept fenced and isolated")
	}
	n.d.guardFail = nil
	n.m.Release(srvA)
	// The parent layer failing to update quarantines all.
	n.start(srvA, "192.168.50.130")
	n.hostM.Lock()
	n.host = append(n.host, netip.MustParseAddr("192.168.50.13"))
	n.hostM.Unlock()
	n.nft.fail = errors.New("nft failed")
	n.m.Tick(ctx)
	if q := n.quarantined(); len(q) != 2 {
		t.Fatalf("parent update failure: %v", q)
	}
}

// D2: a deviating network fails closed and is never adopted; a network
// this daemon created for an earlier pool is recreated while unused.
func TestNetworkFailsClosed(t *testing.T) {
	n := newNode(t)
	n.d.mu.Lock()
	n.d.network.Mode = "bridge"
	n.d.mu.Unlock()
	if _, err := n.m.Prepare(t.Context(), srvA, mnet("192.168.50.130"), nil); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("deviating network: %v", err)
	}
	n.d.mu.Lock()
	n.d.network = &NetworkInfo{Driver: "macvlan", Parent: n.m.Parent, Mode: "private", Subnet: netip.MustParsePrefix("192.168.50.0/24"), Gateway: netip.MustParseAddr("192.168.50.1")}
	n.d.mu.Unlock()
	if _, err := n.m.Prepare(t.Context(), srvA, mnet("192.168.50.130"), nil); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("foreign network adopted: %v", err)
	}
	n.d.mu.Lock()
	n.d.network = nil
	n.d.mu.Unlock()
	n.m.SetPool(t.Context(), &daemonv1.MacvlanPool{Subnet: "192.168.60.0/24", Gateway: "192.168.60.1", IpRange: "192.168.60.128/26"})
	n.m.SetPool(t.Context(), testPool())
	if n.d.network == nil || n.d.network.Subnet.String() != "192.168.50.0/24" {
		t.Fatalf("pool change: %+v", n.d.network)
	}
	if !slices.Contains(n.d.events, "network-removed") {
		t.Fatalf("own network not recreated: %v", n.d.events)
	}
	// An ip_range-only change keeps the network and rewrites the filter.
	removed := strings.Count(strings.Join(n.d.events, ","), "network-removed")
	n.m.SetPool(t.Context(), &daemonv1.MacvlanPool{Subnet: "192.168.50.0/24", Gateway: "192.168.50.1", IpRange: "192.168.50.192/27"})
	if strings.Count(strings.Join(n.d.events, ","), "network-removed") != removed || !strings.Contains(n.nft.script, "192.168.50.192/27") {
		t.Fatalf("ip_range change: %v %s", n.d.events, n.nft.script)
	}
}

// D7: a daemon restart re-verifies a running server from the persisted
// identities; a deviation made while the daemon was down fails.
func TestReattach(t *testing.T) {
	ctx := t.Context()
	n := newNode(t)
	sandbox, pid := n.start(srvA, "192.168.50.130")
	restart := func() *Manager {
		m := &Manager{Parent: n.m.Parent, Docker: n.d, NS: fakeNS{d: n.d}, NFT: n.nft, HostAddrs: n.m.HostAddrs, Panel: n.m.Panel, Holder: n.m.Holder, HolderRef: n.m.HolderRef, UID: 988, GID: 988, StateDir: n.m.StateDir}
		m.SetPool(ctx, testPool())
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := restart()
	// Review F10: the panel's current address must be the sandbox's.
	moved := restart()
	if err := moved.Reattach(ctx, srvA, mnet("192.168.50.131"), sandbox, pid); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("moved address reattached: %v", err)
	}
	bridge := &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_BRIDGE}
	if err := moved.Reattach(ctx, srvA, bridge, sandbox, pid); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("bridge spec reattached: %v", err)
	}
	if err := m.Reattach(ctx, srvA, mnet("192.168.50.130"), sandbox, pid); err != nil {
		t.Fatalf("reattach: %v", err)
	}
	m.Tick(ctx)
	// Guard changed while down.
	m2 := restart()
	n.d.mu.Lock()
	n.d.guards[m.boxes[srvA].ns.ID()] += "\n"
	id := m.boxes[srvA].ns.ID()
	n.d.guards[id] = strings.Replace(n.d.guards[id], "\t\tip daddr 100.100.100.200/32 drop\n", "", 1)
	n.d.mu.Unlock()
	if err := m2.Reattach(ctx, srvA, mnet("192.168.50.130"), sandbox, pid); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("tampered guard: %v", err)
	}
	// Parent filter changed while down: every reattach fails.
	n.nft.mu.Lock()
	n.nft.script = strings.Replace(n.nft.script, "\t\tip saddr 192.168.50.128/26 ip daddr 192.168.50.128/26 drop\n", "", 1)
	n.nft.mu.Unlock()
	m3 := restart()
	if err := m3.Reattach(ctx, srvA, mnet("192.168.50.130"), sandbox, pid); !errors.Is(err, ErrGuardFailed) {
		t.Fatalf("tampered parent: %v", err)
	}
	// Without the flag after the restart.
	off := &Manager{Docker: n.d, NS: fakeNS{d: n.d}, NFT: n.nft, StateDir: n.m.StateDir}
	if err := off.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := off.Reattach(ctx, srvA, mnet("192.168.50.130"), sandbox, pid); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("flag removed: %v", err)
	}
}

// D7: sandboxes whose server container does not run in them are removed
// at start.
func TestStartRemovesOrphans(t *testing.T) {
	ctx := t.Context()
	n := newNode(t)
	sandbox, _ := n.m.Prepare(ctx, srvA, mnet("192.168.50.130"), nil)
	n.start(srvB, "192.168.50.131")
	m := &Manager{Parent: n.m.Parent, Docker: n.d, NS: fakeNS{d: n.d}, NFT: n.nft, HostAddrs: n.m.HostAddrs, StateDir: n.m.StateDir}
	m.SetPool(ctx, testPool())
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if s, _ := n.d.InspectSandbox(ctx, sandbox); s != nil {
		t.Fatal("orphan sandbox kept")
	}
	if s, _ := n.d.InspectSandbox(ctx, sandboxName(srvB)); s == nil {
		t.Fatal("running server's sandbox removed")
	}
}

// waitFor lets the bubble's supervision goroutines settle, then checks ok.
func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	synctest.Wait()
	if !ok() {
		t.Fatal("condition not reached")
	}
}

// D6: a sandbox that dies before the server manager exists (after a
// reattach at resume) is quarantined once the callback is installed.
func TestQuarantineBeforeCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNode(t)
		n.m.Quarantine = nil
		n.start(srvA, "192.168.50.130")
		n.d.kill(sandboxName(srvA))
		waitFor(t, func() bool { n.m.mu.Lock(); defer n.m.mu.Unlock(); return len(n.m.pending) == 1 })
		n.m.SetQuarantine(func(id string) { n.qM.Lock(); n.q = append(n.q, id); n.qM.Unlock() })
		if q := n.quarantined(); !slices.Equal(q, []string{srvA}) {
			t.Fatalf("pending quarantine: %v", q)
		}
	})
}

// Review F6: unreadable host addresses still run every check against the
// last verified inputs and quarantine after three ticks.
func TestUnreadableHostAddresses(t *testing.T) {
	n := newNode(t)
	n.start(srvA, "192.168.50.130")
	n.m.HostAddrs = func() ([]netip.Addr, error) { return nil, errors.New("netlink down") }
	n.m.Tick(t.Context())
	n.m.Tick(t.Context())
	if q := n.quarantined(); len(q) != 0 {
		t.Fatalf("quarantined early: %v", q)
	}
	// A deviation is still detected while the addresses are unreadable.
	n.d.mu.Lock()
	n.d.guards[n.m.boxes[srvA].ns.ID()] += "x"
	n.d.mu.Unlock()
	n.m.Tick(t.Context())
	if q := n.quarantined(); !slices.Equal(q, []string{srvA}) {
		t.Fatalf("deviation while unreadable: %v", q)
	}
	n.m.Release(srvA)
	n.m.HostAddrs = hostAddrs(&n.host, &n.hostM)
	n.start(srvB, "192.168.50.131")
	n.m.HostAddrs = func() ([]netip.Addr, error) { return nil, errors.New("netlink down") }
	for range 3 {
		n.m.Tick(t.Context())
	}
	if q := n.quarantined(); !slices.Contains(q, srvB) {
		t.Fatalf("persistent failure: %v", q)
	}
}

// Review F11: a pool whose ip_range holds a host address is refused.
func TestPoolWithHostAddressRefused(t *testing.T) {
	n := newNode(t)
	n.hostM.Lock()
	n.host = append(n.host, netip.MustParseAddr("192.168.50.150"))
	n.hostM.Unlock()
	if _, err := n.m.Prepare(t.Context(), srvA, mnet("192.168.50.130"), nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("host address in ip_range: %v", err)
	}
}

// Review F9: sandboxes run the image this run imported, by ID; an image
// that replaced it (another ID or label) is replaced by a fresh import.
func TestHolderImageByID(t *testing.T) {
	n := newNode(t)
	n.start(srvA, "192.168.50.130")
	if !strings.HasPrefix(n.d.lastImage, "sha256:") || n.d.lastImage != n.d.imageID || n.d.imports != 1 {
		t.Fatalf("image %q id %q imports %d", n.d.lastImage, n.d.imageID, n.d.imports)
	}
	n.m.Release(srvA)
	n.start(srvA, "192.168.50.130")
	if n.d.imports != 1 {
		t.Fatalf("re-imported an unchanged image: %d", n.d.imports)
	}
	n.m.Release(srvA)
	n.d.mu.Lock()
	n.d.imageID = "sha256:" + strings.Repeat("e", 64) // another image took the name
	n.d.mu.Unlock()
	n.start(srvA, "192.168.50.130")
	if n.d.imports != 2 || n.d.lastImage != n.d.imageID || n.d.lastImage == "sha256:"+strings.Repeat("e", 64) {
		t.Fatalf("foreign image used: imports %d image %s", n.d.imports, n.d.lastImage)
	}
}

// D8 for an ip_range-only pool change: SetPool rewrites the parent filter,
// and the next tick fences, rewrites and unfences every guard for it.
func TestPoolRangeChangeRewritesGuards(t *testing.T) {
	n := newNode(t)
	n.start(srvA, "192.168.50.130")
	id := n.m.boxes[srvA].ns.ID()
	n.m.SetPool(t.Context(), &daemonv1.MacvlanPool{Subnet: "192.168.50.0/24", Gateway: "192.168.50.1", IpRange: "192.168.50.128/25"})
	n.d.events = nil
	n.m.Tick(t.Context())
	if want := []string{"fence", "guard", "unfence"}; !slices.Equal(n.d.events, want) {
		t.Fatalf("order %v, want %v", n.d.events, want)
	}
	if !strings.Contains(n.d.guards[id], "192.168.50.128/25") || len(n.quarantined()) != 0 {
		t.Fatalf("guard %s quarantined %v", n.d.guards[id], n.quarantined())
	}
}

// D8: a fence left by a daemon that stopped during a rewrite is lifted
// once the reattached guard verified.
func TestReattachLiftsLeftoverFence(t *testing.T) {
	ctx := t.Context()
	n := newNode(t)
	sandbox, pid := n.start(srvA, "192.168.50.130")
	id := n.m.boxes[srvA].ns.ID()
	n.d.mu.Lock()
	n.d.fences[id] = FenceRuleset()
	n.d.mu.Unlock()
	m := &Manager{Parent: n.m.Parent, Docker: n.d, NS: fakeNS{d: n.d}, NFT: n.nft, HostAddrs: n.m.HostAddrs, Panel: n.m.Panel, Holder: n.m.Holder, HolderRef: n.m.HolderRef, UID: 988, GID: 988, StateDir: n.m.StateDir}
	m.SetPool(ctx, testPool())
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Reattach(ctx, srvA, mnet("192.168.50.130"), sandbox, pid); err != nil {
		t.Fatal(err)
	}
	if n.d.fences[id] != "" {
		t.Fatal("leftover fence kept")
	}
}
