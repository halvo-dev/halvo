package hostnet

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/runtime"
)

// The table of the node is there before a server needs it, so it also holds for
// a container that somebody starts without the daemon. A node without the mode
// has none.
//
// Task: TASK-0559 AC-02
// Threat: T-N03
func TestHostNodeTable(t *testing.T) {
	for name, change := range map[string]func(*Manager){
		"without --allow-host-network":    func(m *Manager) { m.Allowed = false },
		"with Docker's own cgroup driver": func(m *Manager) { m.CgroupDriver = "cgroupfs" },
	} {
		n := newNode(t)
		n.h = newFakeHost()
		m := n.manager(t.TempDir())
		change(m)
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		m.Tick(t.Context())
		if len(n.h.events) != 0 {
			t.Errorf("%s: %v", name, n.h.events)
		}
	}
	n := newNode(t)
	n.Tick(t.Context())
	if len(n.h.events) != 0 {
		t.Fatalf("written without a reason: %v", n.h.events)
	}
	// Without a server, a change is only repaired.
	delete(n.h.tables, nodeTable)
	n.Tick(t.Context())
	if len(n.open()) != 0 || !strings.Contains(n.h.tables[nodeTable], "chain servers {") {
		t.Fatalf("not written again: %v", n.h.events)
	}

	// While it cannot be written, there is no server; then it is.
	n = newNode(t)
	n.h = newFakeHost()
	n.Manager = n.manager(t.TempDir())
	n.h.failNFT = func(string) error { return errors.New("nft") }
	if err := n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := n.Prepare(t.Context(), newID(), nil); runtime.Code(err) != "network_guard_failed" {
		t.Fatalf("got %v", err)
	}
	n.h.failNFT = nil
	n.run(t, newID(), 77)
}

// After a boot the tables and slices are gone. That is no deviation.
//
// Task: TASK-0559 AC-02
func TestHostNodeTableAfterABoot(t *testing.T) {
	n, id := newNode(t), newID()
	n.run(t, id, 77)
	n.h = newFakeHost()
	n.next(t)
	if _, ok := n.h.tables[nodeTable]; !ok || len(n.left()) != 0 || len(n.recorded(t)) != 0 {
		t.Fatalf("tables %v, left %v", n.h.tables, n.left())
	}
	n.run(t, id, 78)
}

// All servers depend on the table of the node: when it is not as it was written,
// all of them are cut off and stopped, once.
//
// Task: TASK-0559 AC-02
// Threat: T-N03
func TestAttackHostNodeTableDeviates(t *testing.T) {
	foreign := newID()
	replace := func(old, with string) func(*node) {
		return func(n *node) { n.h.tables[nodeTable] = strings.Replace(n.h.tables[nodeTable], old, with, 1) }
	}
	accept := inSlice(sliceLevel, slicePath(foreign), "accept")
	for name, change := range map[string]func(*node){
		"it is gone":        func(n *node) { delete(n.h.tables, nodeTable) },
		"a rule is gone":    replace("\t\tdrop\n", ""),
		"a rule is changed": replace("\t\tdrop\n", "\t\taccept\n"),
		"another slice is let through": func(n *node) {
			n.h.cgroups[slicePath(foreign)] = Cgroup{1, 9999}
			replace("chain servers {\n", "chain servers {\n\t\t"+accept+"\n")(n)
		},
		"a slice that is gone is let through": replace("chain servers {\n", "chain servers {\n\t\t"+accept+"\n"),
		"a server is not let through": func(n *node) {
			replace("\t\t"+inSlice(sliceLevel, slicePath(n.open()[0]), "accept")+"\n", "")(n)
		},
		"its slice is new": func(n *node) { n.h.cgroups[ParentPath] = Cgroup{1, 9999} },
	} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t)
			servers := []string{newID(), newID(), newID()}
			for i, id := range servers {
				n.run(t, id, 77+i)
			}
			n.Tick(t.Context())
			if len(n.stopped) != 0 || len(n.open()) != 3 {
				t.Fatalf("stopped %v, open %v", n.stopped, n.open())
			}
			change(n)
			n.Tick(t.Context())
			n.Tick(t.Context())
			slices.Sort(servers)
			if !slices.Equal(n.stopped, servers) || len(n.killed) != 0 || len(n.open()) != 0 || !strings.Contains(n.h.tables[nodeTable], "chain servers {\n\t\tdrop\n") {
				t.Fatalf("stopped %v, killed %v, table\n%s", n.stopped, n.killed, n.h.tables[nodeTable])
			}
		})
	}
	// The slice of one server is its own matter.
	n, id, other := newNode(t), newID(), newID()
	n.run(t, id, 77)
	n.run(t, other, 78)
	delete(n.h.cgroups, slicePath(id))
	n.Tick(t.Context())
	if !slices.Equal(n.stopped, []string{id}) || !slices.Equal(n.open(), []string{other}) {
		t.Fatalf("stopped %v, open %v", n.stopped, n.open())
	}
}

// The kernel adds the ports of WireGuard to the table by itself. That is no
// deviation, and they stay known when the daemon writes the table again: a server
// would otherwise cut the tunnel off until the next handshake.
//
// Task: TASK-0559 AC-02
func TestHostNodeTableKeepsWireGuard(t *testing.T) {
	n, id := newNode(t), newID()
	expect := func(when, want string) {
		t.Helper()
		if got := n.h.learned(); got != want || len(n.stopped) != 0 {
			t.Fatalf("%s: %q, want %q; stopped %v", when, got, want, n.stopped)
		}
	}
	n.h.learn("51820 expires 250s, 51821 expires 9s")
	n.run(t, id, 77)
	expect("a server starts", "51820 expires 250s, 51821 expires 9s")
	n.Tick(t.Context())
	if len(n.h.events) == 0 || n.h.events[len(n.h.events)-1] != "node "+id {
		t.Fatalf("written again without a reason: %v", n.h.events)
	}
	n.next(t)
	expect("the daemon starts again", "51820 expires 250s, 51821 expires 9s")
	n.gone(id)
	n.Release(id)
	expect("the server is gone", "51820 expires 250s, 51821 expires 9s")
	n.next(t)
	expect("the daemon starts again without a server", "51820 expires 250s, 51821 expires 9s")

	// The set itself belongs to the rules.
	n.h.tables[nodeTable] = strings.Replace(n.h.tables[nodeTable], "timeout 300s;", "timeout 900s;", 1)
	n.Tick(t.Context())
	if !strings.Contains(n.h.tables[nodeTable], "timeout 300s;") {
		t.Fatalf("a changed set stays:\n%s", n.h.tables[nodeTable])
	}
	expect("the table was changed", "51820 expires 250s, 51821 expires 9s")

	// Nothing else gets from a listing into the rules.
	_, _, ports := splitNode(`set {"name":"wireguard","elem":[{"elem":{"val":51820,"expires":901}},{"elem":{"val":0,"expires":9}},{"elem":{"val":7,"expires":-1}}]}`)
	if !slices.Equal(ports, []tunnelPort{{51820, 300}}) {
		t.Fatalf("got %v", ports)
	}
	if _, _, ports = splitNode(`set {"name":"wireguard","elem":[{"elem":{"val":"1 } #","expires":9}}]}`); ports != nil {
		t.Fatalf("got %v", ports)
	}
}

// When nft fails in the middle of a change, nobody knows which servers the table
// lets through. It is written again; the others go on.
//
// Task: TASK-0559 AC-02
func TestHostNodeTableInterrupted(t *testing.T) {
	n, id, other := newNode(t), newID(), newID()
	launch := n.run(t, id, 77)
	fail := true
	n.h.failList = func(table string) error {
		if table == nodeTable && len(n.open()) == 2 && fail {
			fail = false
			return errors.New("nft")
		}
		return nil
	}
	if _, err := n.Prepare(t.Context(), other, nil); runtime.Code(err) != "network_guard_failed" || fail {
		t.Fatalf("got %v", err)
	}
	if n.Tick(t.Context()); len(n.stopped) != 0 || !slices.Equal(n.open(), []string{id}) {
		t.Fatalf("stopped %v, open %v", n.stopped, n.open())
	}
	// The same when nothing of it can be undone at once.
	n.h.failList = func(table string) error {
		if table == nodeTable {
			return errors.New("nft")
		}
		return nil
	}
	if _, err := n.Prepare(t.Context(), other, nil); err == nil {
		t.Fatal("prepared")
	}
	n.h.failList = nil
	if n.node.unsure = true; n.ensureNode(t) != nil || !slices.Equal(n.open(), []string{id}) || n.node.unsure {
		t.Fatalf("open %v", n.open())
	}
	// A daemon that ends between the kernel and its record does not lose a server
	// and does not keep another one.
	n.h.cgroups[slicePath(other)] = Cgroup{1, 9999}
	script, err := NodeRuleset([]string{id, other})
	if err != nil {
		t.Fatal(err)
	}
	n.h.tables[nodeTable] = script
	n.next(t)
	if err := n.Reattach(t.Context(), id, nil, launch.Slice, 77); err != nil || !slices.Equal(n.open(), []string{id}) {
		t.Fatalf("got %v, open %v", err, n.open())
	}
}

func (n *node) ensureNode(t *testing.T) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ensureNodeLocked(t.Context())
}

// A server that cannot be cut off is killed at once, and every check tries it
// again: until its process is gone, no rule may hold it.
//
// Task: TASK-0559 AC-02
// Threat: T-N03
func TestAttackHostCutOffFails(t *testing.T) {
	n, id, other := newNode(t), newID(), newID()
	n.run(t, id, 77)
	n.run(t, other, 78)
	delete(n.h.tables, tableName(id))
	n.h.failNFT = func(string) error { return errors.New("nft") }
	n.Tick(t.Context())
	// The other one goes as well: the table of the node cannot be verified.
	want := []string{id, other}
	n.Tick(t.Context())
	slices.Sort(want)
	slices.Sort(n.killed)
	if !slices.Equal(n.killed, want) || len(n.stopped) != 2 || len(n.open()) != 2 {
		t.Fatalf("stopped %v, killed %v, open %v", n.stopped, n.killed, n.open())
	}
	n.h.failNFT = nil
	n.Tick(t.Context())
	if len(n.open()) != 0 || len(n.stopped) != 2 {
		t.Fatalf("open %v, stopped %v", n.open(), n.stopped)
	}
	n.h.events = nil
	if n.Tick(t.Context()); len(n.h.events) != 0 {
		t.Fatalf("cut off again: %v", n.h.events)
	}

	// The same on a node that no longer allows the mode.
	n = newNode(t)
	launch := n.run(t, id, 77)
	n.Allowed = false
	n.next(t)
	n.h.failNFT = func(string) error { return errors.New("nft") }
	if err := n.Reattach(t.Context(), id, nil, launch.Slice, 77); runtime.Code(err) != "network_mode_unavailable" || len(n.open()) != 1 {
		t.Fatalf("got %v, open %v", err, n.open())
	}
	n.h.failNFT = nil
	if n.Tick(t.Context()); len(n.open()) != 0 {
		t.Fatalf("open %v", n.open())
	}
}

// A slice that cannot be read for a moment is no slice that is gone: nothing of
// the server is removed while it may run. A running server that the table of the
// node has lost by this is stopped, not left without a network.
//
// Task: TASK-0559 AC-02
func TestHostSliceUnreadable(t *testing.T) {
	n, id, other := newNode(t), newID(), newID()
	n.run(t, id, 77)
	n.h.failStat = map[string]error{slicePath(id): errors.New("too many open files")}
	if n.Release(id); len(n.left()) != 2 || !n.h.populated[slicePath(id)] {
		t.Fatalf("left %v", n.left())
	}

	n = newNode(t)
	n.run(t, id, 77)
	n.h.failStat = map[string]error{slicePath(id): errors.New("too many open files")}
	n.run(t, other, 78)
	n.h.failStat = nil
	n.Tick(t.Context())
	if !slices.Equal(n.stopped, []string{id}) || !slices.Equal(n.open(), []string{other}) {
		t.Fatalf("stopped %v, open %v", n.stopped, n.open())
	}
}

// nft can hang. No server waits for the checks of the others then: with ten
// servers the first is stopped within 30 s and the last within a minute.
//
// Task: TASK-0559 AC-02
func TestAttackHostHangingNFT(t *testing.T) {
	for name, tt := range map[string]struct {
		hang func(table string) bool
		kill bool
	}{
		"for every table":               {func(string) bool { return true }, true},
		"for the tables of the servers": {func(table string) bool { return table != nodeTable }, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newNode(t)
				for i := range 10 {
					n.run(t, newID(), 77+i)
				}
				n.h.hang = tt.hang
				began := time.Now()
				var at []time.Duration
				n.Quarantine = func(_ string, cutOff bool) {
					// The manager is not locked: the server manager calls it back.
					if !n.mu.TryLock() {
						t.Error("the manager is locked")
					} else {
						n.mu.Unlock()
					}
					if cutOff == tt.kill {
						t.Errorf("cut off: %v", cutOff)
					}
					at = append(at, time.Since(began))
				}
				n.Tick(t.Context())
				if len(at) != 10 || at[0] > 30*time.Second || at[9] > time.Minute {
					t.Fatalf("stopped after %v", at)
				}
			})
		})
	}
}

// What is left of a server that has ended stays on record until it is removed,
// also over a restart of the daemon.
//
// Task: TASK-0559 AC-02
func TestHostReleaseIsRetried(t *testing.T) {
	for name, tt := range map[string]struct {
		fail func(n *node, id string)
		left func(id string) []string
	}{
		"the table of the node": {func(n *node, _ string) {
			n.h.failNFT = func(s string) error {
				if strings.Contains(s, "chain servers") {
					return errors.New("nft")
				}
				return nil
			}
		}, func(id string) []string { return []string{slicePath(id), tableName(id)} }},
		"the slice": {func(n *node, _ string) { n.h.failStop = errors.New("systemd") },
			func(id string) []string { return []string{slicePath(id), tableName(id)} }},
		"the table": {func(n *node, id string) {
			n.h.failNFT = func(s string) error {
				if s == RemoveRuleset(tableName(id)) {
					return errors.New("nft")
				}
				return nil
			}
		}, func(id string) []string { return []string{tableName(id)} }},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				n, id := newNode(t), newID()
				n.run(t, id, 77)
				n.gone(id)
				tt.fail(n, id)
				n.Release(id)
				check := func(when string) {
					t.Helper()
					trusted, known := n.recorded(t)[id]
					if !slices.Equal(n.left(), tt.left(id)) || !known || trusted {
						t.Fatalf("%s: left %v, on record %v, trusted %v", when, n.left(), known, trusted)
					}
				}
				check("after the end")
				if _, err := n.Prepare(t.Context(), id, nil); runtime.Code(err) != "network_guard_failed" {
					t.Fatalf("started again: %v", err)
				}
				if n.Tick(t.Context()); restart {
					n.next(t)
				}
				check("after another try")
				n.h.failNFT, n.h.failStop = nil, nil
				if n.Tick(t.Context()); len(n.left()) != 0 || len(n.recorded(t)) != 0 || len(n.open()) != 0 || len(n.stopped) != 0 {
					t.Fatalf("left %v, open %v, stopped %v", n.left(), n.open(), n.stopped)
				}
				n.run(t, id, 78)
			})
		}
	}
	// systemd does not know the slice any more: it is gone.
	n, id := newNode(t), newID()
	n.run(t, id, 77)
	delete(n.h.cgroups, slicePath(id))
	n.h.failStop = errors.New("not loaded")
	if n.Release(id); len(n.left()) != 0 {
		t.Fatalf("left %v", n.left())
	}
}

// A node that no longer allows the mode keeps the table as long as a socket of a
// server can exist, and then loses it.
//
// Task: TASK-0559 AC-02
// Threat: T-N03
func TestAttackHostModeWithdrawn(t *testing.T) {
	n, id := newNode(t), newID()
	launch := n.run(t, id, 77)
	n.Allowed = false
	n.next(t)
	n.Tick(t.Context())
	if err := n.Reattach(t.Context(), id, nil, launch.Slice, 77); runtime.Code(err) != "network_mode_unavailable" || len(n.open()) != 0 {
		t.Fatalf("got %v, open %v", err, n.open())
	}
	n.h.dying = true // another process holds a socket of it
	n.gone(id)
	n.Release(id)
	n.Tick(t.Context())
	if n.h.tables[nodeTable] == "" || len(n.left()) != 0 {
		t.Fatalf("tables %v, left %v", n.h.tables, n.left())
	}
	n.next(t)
	if n.h.tables[nodeTable] == "" {
		t.Fatal("removed by a restart")
	}
	n.h.dying = false
	n.h.events = nil
	n.Tick(t.Context())
	if len(n.h.tables)+len(n.h.cgroups) != 0 || readFile(t, n.StateDir+"/"+StateFile) != "{}" {
		t.Fatalf("left %v %v", n.h.tables, n.h.cgroups)
	}
	n.h.events = nil
	if n.Tick(t.Context()); len(n.h.events) != 0 {
		t.Fatalf("events %v", n.h.events)
	}
	// Without its state the table is replaced and goes the same way.
	n = newNode(t)
	n.run(t, id, 77)
	n.damage()
	n.Allowed = false
	if n.next(t); len(n.open()) != 0 {
		t.Fatalf("open %v", n.open())
	}
}

// The rules have a limit. Above it the servers do not reach each other by an
// address of the node, but they go on.
//
// Task: TASK-0559 AC-02
func TestAttackHostRulesAreBounded(t *testing.T) {
	n, id := newNode(t), newID()
	n.run(t, id, 77, binding("203.0.113.7", 25570))
	rules := func() string { n.Tick(t.Context()); return n.h.tables[tableName(id)] }
	few := n.allocations
	// Every second port of an address is an element of its own.
	many := slices.Clone(few)
	for port := range uint16(maxElements) {
		many = append(many, netip.AddrPortFrom(addr("198.51.100.7"), 1024+2*port))
	}
	for name, list := range map[string][]netip.AddrPort{"as elements": many, "as addresses": slices.Repeat(few, maxTuples)} {
		n.allocations = list
		if got := rules(); len(got) > 1<<16 || strings.Contains(got, "ct original proto-dst") || !strings.Contains(got, "th dport { 25570 } jump admit") {
			t.Errorf("%s: %d bytes of rules", name, len(got))
		}
		if n.allocations = few; !strings.Contains(rules(), "ct original proto-dst { 25570, 25580 } accept") {
			t.Errorf("%s: the allocations do not come back", name)
		}
	}
	// A range of ports is one element.
	n.allocations = nil
	for port := range uint16(maxElements) {
		n.allocations = append(n.allocations, netip.AddrPortFrom(addr("198.51.100.7"), 1024+port))
	}
	if !strings.Contains(rules(), "ct original proto-dst { 1024-5119 } accept") || len(n.stopped) != 0 {
		t.Errorf("stopped %v, rules\n%s", n.stopped, rules())
	}
}

// The daemon ends while a check runs: nobody is stopped for that.
//
// Task: TASK-0559 AC-02
func TestHostNodeTableWhileTheDaemonEnds(t *testing.T) {
	n, id := newNode(t), newID()
	n.run(t, id, 77)
	ctx, cancel := context.WithCancel(t.Context())
	n.h.hang = func(string) bool { cancel(); return true }
	if n.Tick(ctx); len(n.stopped) != 0 {
		t.Fatalf("stopped %v", n.stopped)
	}
}
