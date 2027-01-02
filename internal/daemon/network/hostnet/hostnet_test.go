package hostnet

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The whole rule set for one server, in the order in which it is evaluated.
//
// Task: TASK-0559 AC-02
// Threat: T-N03
func TestHostRulesetGolden(t *testing.T) {
	got, err := Ruleset(Rules{ServerID: "srv_01mawk6jyvedpvng3mgbq2922z", Own: aps("0.0.0.0:25570", "203.0.113.7:25571"),
		Allocations: aps("203.0.113.7:25571", "203.0.113.7:25570", "[2001:db8::7]:25570", "203.0.113.7:25570", "127.0.0.1:25572", "[::1]:25570"), Access: aps("172.29.0.1:5432"),
		Panel: []netip.Addr{addr("10.0.0.5"), addr("1.1.1.1"), addr("fd00::5")}, PanelPort: 8443, Networks: []netip.Prefix{prefix("172.29.0.0/16"), prefix("fd48::/64"), prefix("172.17.0.1/16")}})
	if err != nil {
		t.Fatal(err)
	}
	slice := `socket cgroupv2 level 3 "halvo.slice/halvo-host.slice/halvo-host-srv_01mawk6jyvedpvng3mgbq2922z.slice"`
	mine := "ct label 32 ct label 34 ct label 49 ct label 54 ct label 64 ct label 83 ct label 116"
	rest := got
	next := func(want string) {
		t.Helper()
		var ok bool
		if rest, ok = strings.CutPrefix(rest, want); !ok {
			t.Fatalf("want\n%s\nbefore\n%s", want, rest)
		}
	}
	// drops are the rules for the metadata and platform services, link-local first
	// of all: nothing that follows can open them.
	drops := func(direction, end string) {
		t.Helper()
		services, after, _ := strings.Cut(rest, end)
		rest = end + after
		for _, want := range []string{"ip " + direction + " 169.254.0.0/16", "ip6 " + direction + " fe80::/10"} {
			if !strings.Contains(services, want) {
				t.Errorf("no rule for %s in\n%s", want, services)
			}
		}
		for line := range strings.Lines(services) {
			if !strings.HasSuffix(line, " drop\n") {
				t.Errorf("not a drop: %q", line)
			}
		}
	}
	next(`table inet halvo_host_srv_01mawk6jyvedpvng3mgbq2922z {}
delete table inet halvo_host_srv_01mawk6jyvedpvng3mgbq2922z
table inet halvo_host_srv_01mawk6jyvedpvng3mgbq2922z {
	chain open {
		meta l4proto { 4, 41, 47, 50, 51 } return
		ct direction reply return
		ct status confirmed ` + mine + ` return
		ct status confirmed drop
		ct label set 32
		ct label set 34
		ct label set 49
		ct label set 54
		ct label set 64
		ct label set 83
		ct label set 116
		` + mine + ` return
		ct state untracked return
		drop
	}
	chain guard {
		ct direction reply meta l4proto { tcp, udp } th sport { 25570-25571 } ct label 33 accept
		ct direction reply meta l4proto { tcp, udp } th sport != { 25570-25571 } drop
		fib saddr type != local drop
`)
	drops("daddr", "		ip daddr 10.0.0.5 ")
	next(`		ip daddr 10.0.0.5 meta l4proto { tcp, udp } th dport 8443 drop
		ip6 daddr fd00::5 meta l4proto { tcp, udp } th dport 8443 drop
		ct direction original ct original ip daddr { 203.0.113.7 } meta l4proto { tcp, udp } ct original proto-dst { 25570-25571 } accept
		ct direction original ct original ip6 daddr { 2001:db8::7 } meta l4proto { tcp, udp } ct original proto-dst { 25570 } accept
		ct direction original ct original ip daddr { 172.29.0.1 } meta l4proto tcp ct original proto-dst { 5432 } accept
		fib daddr type != unicast drop
		ip daddr 172.17.0.0/16 drop
		ip daddr 172.29.0.0/16 drop
		ip6 daddr fd48::/64 drop
	}
	chain own {
		ct direction reply ` + mine + ` accept
		ct direction reply meta l4proto { tcp, udp } drop
		ct state related meta l4proto { icmp, ipv6-icmp } accept
		iifname != "lo" fib saddr type { local, anycast, broadcast } drop
`)
	drops("saddr", "		ip saddr 10.0.0.5 ")
	next(`		ip saddr 10.0.0.5 meta l4proto { tcp, udp } th sport 8443 drop
		ip6 saddr fd00::5 meta l4proto { tcp, udp } th sport 8443 drop
		iifname != "lo" ip saddr 172.17.0.0/16 fib saddr . iif oif missing drop
		iifname != "lo" ip saddr 172.29.0.0/16 fib saddr . iif oif missing drop
		iifname != "lo" ip6 saddr fd48::/64 fib saddr . iif oif missing drop
		meta nfproto ipv4 meta l4proto { tcp, udp } th dport { 25570 } jump admit
		ip daddr { 203.0.113.7 } meta l4proto { tcp, udp } th dport { 25571 } jump admit
		drop
	}
	chain admit {
		ct direction original ct label set 33
		accept
	}
	chain first {
		type filter hook output priority raw; policy accept;
		meta cgroup != 4294967295 ` + slice + ` udp sport 4500 @th,64,32 != 0 notrack
	}
	chain early {
		type filter hook output priority mangle; policy accept;
		meta cgroup != 4294967295 ` + slice + ` jump open
		meta cgroup != 4294967295 ` + slice + ` jump guard
	}
	chain late {
		type filter hook output priority filter - 10; policy accept;
		meta cgroup != 4294967295 ` + slice + ` jump guard
	}
	chain input {
		type filter hook input priority 110; policy accept;
		` + slice + ` jump own
	}
}
`)
	if rest != "" {
		t.Fatalf("more rules:\n%s", rest)
	}
}

// The table for all servers: whoever is in a slice but not in the list neither
// sends nor receives, and nobody else gets the replies to a server.
//
// Task: TASK-0559 AC-02
// Threat: T-N03
func TestHostNodeRulesetGolden(t *testing.T) {
	got, err := NodeRuleset([]string{"srv_01mawk6jyvedpvng3mgbq29230", "srv_01mawk6jyvedpvng3mgbq2922z", "srv_01mawk6jyvedpvng3mgbq29230"}, tunnelPort{51820, 300}, tunnelPort{40000, 7})
	if err != nil {
		t.Fatal(err)
	}
	if want := `table inet halvo_host {}
delete table inet halvo_host
table inet halvo_host {
	set wireguard {
		type inet_service; size 1024; flags dynamic,timeout; timeout 300s; elements = { 51820 expires 300s, 40000 expires 7s };
	}
	chain servers {
		socket cgroupv2 level 3 "halvo.slice/halvo-host.slice/halvo-host-srv_01mawk6jyvedpvng3mgbq2922z.slice" accept
		socket cgroupv2 level 3 "halvo.slice/halvo-host.slice/halvo-host-srv_01mawk6jyvedpvng3mgbq29230.slice" accept
		drop
	}
	chain first {
		type filter hook output priority raw; policy accept;
		meta cgroup != 4294967295 socket cgroupv2 level 2 "halvo.slice/halvo-host.slice" udp sport @wireguard notrack
		meta cgroup != 4294967295 accept
		meta l4proto udp @th,64,32 { 0x01000000, 0x02000000, 0x04000000 } update @wireguard { udp sport }
	}
	chain output {
		type filter hook output priority mangle - 1; policy accept;
		meta cgroup != 4294967295 socket cgroupv2 level 2 "halvo.slice/halvo-host.slice" meta l4proto != { tcp, udp, icmp, ipv6-icmp } meta l4proto != { 4, 41, 47, 50, 51 } drop
		meta cgroup != 4294967295 socket cgroupv2 level 2 "halvo.slice/halvo-host.slice" jump servers
	}
	chain input {
		type filter hook input priority 110; policy accept;
		socket cgroupv2 level 2 "halvo.slice/halvo-host.slice" jump servers
		udp dport != @wireguard ct direction reply ct label 32 drop
		tcp flags & (syn | ack) == syn ct direction reply ct label 32 drop
	}
}
`; got != want {
		t.Fatalf("rules:\n%s", got)
	}
	if got, err = NodeRuleset(nil); err != nil || strings.Contains(got, `slice" accept`) || strings.Contains(got, "elements") || !strings.Contains(got, "chain servers {\n\t\tdrop\n") {
		t.Fatalf("without a server: %v\n%s", err, got)
	}
	if _, err = NodeRuleset([]string{`srv_" accept #`}); err == nil {
		t.Fatal("accepted a server ID with a quote")
	}
}

// Every server has label bits of its own, also after a restart of the daemon, and
// never those with a fixed meaning.
//
// Task: TASK-0559 AC-02
func TestHostSignature(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := newID()
		got := signature(id)
		if len(got) != signatureBits || !slices.Equal(got, signature(id)) || !slices.Equal(got, sorted(got, cmp.Compare[int])) || got[0] < firstSignature || got[len(got)-1] >= labelBits {
			t.Fatalf("%s: %v", id, got)
		}
		seen[fmt.Sprint(got)] = true
	}
	if len(seen) != 1000 {
		t.Fatalf("%d different ones of 1000", len(seen))
	}
}

// Task: TASK-0559 AC-02
func TestAttackHostRulesetInputs(t *testing.T) {
	good := Rules{ServerID: newID(), Own: aps("203.0.113.7:25570")}
	if _, err := Ruleset(good); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Rules){
		"a server ID with a quote": func(r *Rules) { r.ServerID = `srv_" accept #` },
		"no server ID":             func(r *Rules) { r.ServerID = "" },
		"port 0":                   func(r *Rules) { r.Allocations = aps("203.0.113.7:0") },
		"no address":               func(r *Rules) { r.Access = []netip.AddrPort{{}} },
		"a zone":                   func(r *Rules) { r.Own = aps("[fe80::1%eth0]:25570") },
		"a mapped address":         func(r *Rules) { r.Own = aps("[::ffff:203.0.113.7]:25570") },
		"every network":            func(r *Rules) { r.Networks = []netip.Prefix{prefix("0.0.0.0/0")} },
	} {
		r := good
		change(&r)
		if _, err := Ruleset(r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Only its own server reaches an allocation on a loopback address.
	r := good
	r.Own, r.Allocations = aps("127.0.0.1:25571", "203.0.113.7:4500"), aps("127.0.0.1:25571", "127.0.0.1:25572", "127.0.0.2:25571", "[::1]:25571")
	got, err := Ruleset(r)
	if err != nil || !strings.Contains(got, "ct original ip daddr { 127.0.0.1 } meta l4proto { tcp, udp } ct original proto-dst { 25571 } accept") || strings.Count(got, "ct original proto-dst") != 1 {
		t.Fatalf("%v:\n%s", err, got)
	}
	// Whose allocation is on the port of IPsec has clients there.
	if strings.Contains(got, "notrack") {
		t.Fatalf("the answers of the server are not tracked:\n%s", got)
	}
	// A server without an allocation answers nobody and gets nothing.
	r = good
	r.Own = nil
	if got, err = Ruleset(r); err != nil || strings.Contains(got, "th sport") || strings.Contains(got, "th dport { ") {
		t.Fatalf("%v:\n%s", err, got)
	}
}

// A wildcard allocation opens the addresses of its family, but not loopback,
// where other services of the node listen; no allocation opens a port that the
// daemon or the panel protects.
//
// Task: TASK-0559 AC-02
func TestAttackExpandAllocations(t *testing.T) {
	host := []netip.Addr{addr("127.0.0.1"), addr("::1"), addr("203.0.113.7"), addr("169.254.7.7"), addr("fe80::1"), addr("2001:db8::7"), addr("::ffff:198.51.100.7")}
	got := Expand(aps("0.0.0.0:25565", "[::]:25566", "127.0.0.1:25567", "203.0.113.7:25565", "0.0.0.0:8080", "203.0.113.7:8080"), host, func(ap netip.AddrPort) bool { return ap.Port() == 8080 })
	if want := aps("127.0.0.1:25567", "198.51.100.7:25565", "203.0.113.7:25565", "[2001:db8::7]:25566"); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// Task: TASK-0559 Negative 1
// Threat: T-N03
func TestAttackHostModeUnavailable(t *testing.T) {
	for name, change := range map[string]func(*node){
		"without --allow-host-network":    func(n *node) { n.Allowed = false },
		"with Docker's own cgroup driver": func(n *node) { n.CgroupDriver = "cgroupfs" },
		"the panel on loopback":           func(n *node) { n.panel = []netip.Addr{addr("127.0.0.2")} },
		"the panel on an address of this node": func(n *node) {
			n.panel = []netip.Addr{addr("10.0.0.5"), addr("203.0.113.7")}
		},
		"the panel is not resolved":      func(n *node) { n.panel = nil },
		"unreadable addresses":           func(n *node) { n.failAddrs = errors.New("netlink") },
		"no DNS server outside the node": func(n *node) { n.resolvers = nil },
		"a DNS server behind the guard":  func(n *node) { n.resolvers = []netip.Addr{addr("172.17.0.9")} },
	} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t)
			change(n)
			if _, err := n.Prepare(t.Context(), newID(), nil); runtime.Code(err) != "network_mode_unavailable" {
				t.Fatalf("got %v", err)
			}
			if len(n.h.events) != 0 || len(n.left()) != 0 {
				t.Fatalf("something was done: %v", n.h.events)
			}
		})
	}
	var none *Manager
	if runtime.Code(none.Available()) != "network_mode_unavailable" {
		t.Fatal("available without a manager")
	}
}

// The slice, then the rules, then the container: Prepare returns only when the
// rules were read back for the slice that is there.
//
// Task: TASK-0559 AC-01, AC-02
func TestHostPrepare(t *testing.T) {
	n := newNode(t)
	n.access = aps("172.17.0.1:5432")
	n.resolvers = []netip.Addr{addr("9.9.9.9"), addr("172.17.0.9"), addr("2620:fe::fe")}
	id := newID()
	launch := n.run(t, id, 77, binding("0.0.0.0", 25570))
	slice := "halvo-host-" + id + ".slice"
	if want := []string{"stop " + slice, "remove " + tableName(id), "start " + slice, "guard " + tableName(id), "node " + id}; !slices.Equal(n.h.events, want) {
		t.Fatalf("events %q, want %q", n.h.events, want)
	}
	if launch.Slice != slice || launch.UID != 100988 || launch.GID != 100988 {
		t.Fatalf("launch %+v", launch)
	}
	if got := readFile(t, launch.Resolver); got != "nameserver 9.9.9.9\nnameserver 2620:fe::fe\n" {
		t.Fatalf("resolv.conf %q", got)
	}
	if got := readFile(t, launch.Passwd); !strings.Contains(got, "container:x:100988:100988:") {
		t.Fatalf("passwd %q", got)
	}
	if got := readFile(t, launch.Group); !strings.Contains(got, "container:x:100988:") {
		t.Fatalf("group %q", got)
	}
	script := n.h.tables[tableName(id)]
	for _, want := range []string{
		"ct original ip daddr { 203.0.113.7 } meta l4proto { tcp, udp } ct original proto-dst { 25570, 25580 } accept",
		"ct original ip daddr { 172.17.0.1 } meta l4proto { tcp, udp } ct original proto-dst { 25580 } accept",
		"ct original ip daddr { 172.17.0.1 } meta l4proto tcp ct original proto-dst { 5432 } accept",
		"ip daddr 10.0.0.5 meta l4proto { tcp, udp } th dport 8443 drop",
		"meta nfproto ipv4 meta l4proto { tcp, udp } th dport { 25570 } jump admit",
	} {
		if !strings.Contains(script, want+"\n") {
			t.Errorf("no rule %q in\n%s", want, script)
		}
	}
	if got := n.recorded(t); len(got) != 1 || !got[id] {
		t.Fatalf("state %v", got)
	}
	n.gone(id)
	n.h.events = nil
	n.Release(id)
	// A socket can outlive the slice: the server is cut off before its rules go.
	if want := []string{"node", "stop " + slice, "remove " + tableName(id)}; !slices.Equal(n.h.events, want) {
		t.Fatalf("events %q, want %q", n.h.events, want)
	}
	if got := n.recorded(t); len(n.left()) != 0 || len(got) != 0 {
		t.Fatalf("left: %v, state %v", n.left(), got)
	}
}

// Task: TASK-0559 AC-02
func TestAttackHostPrepareFailsClosed(t *testing.T) {
	for name, tt := range map[string]struct {
		change func(n *node, id string)
		code   string
	}{
		"a busy port":         {func(n *node, _ string) { n.h.busy[ap("203.0.113.7:25570")] = Code("allocation_in_use") }, "allocation_in_use"},
		"no slice":            {func(n *node, _ string) { n.h.failSlice = errors.New("systemd") }, "network_guard_failed"},
		"a process is inside": {func(n *node, id string) { n.h.populated[slicePath(id)] = true }, "network_guard_failed"},
		"nft fails": {func(n *node, _ string) {
			n.h.failNFT = func(s string) error {
				if strings.Contains(s, "chain guard") {
					return errors.New("nft")
				}
				return nil
			}
		}, "network_guard_failed"},
		"a rule is missing in the kernel": {func(n *node, _ string) {
			n.h.mangle = func(s string) string {
				return strings.Replace(s, `{"rule":{"chain":"guard","expr":"fib daddr type != unicast drop","handle":7}},`, "", 1)
			}
		}, "network_guard_failed"},
		"the rules are for another cgroup": {func(n *node, _ string) {
			n.h.mangle = func(s string) string { return strings.ReplaceAll(s, "halvo-host-", "4711") }
		}, "network_guard_failed"},
		"the slice is replaced meanwhile": {func(n *node, id string) {
			n.h.afterNFT = func() {
				if strings.Contains(n.h.tables[tableName(id)], "chain guard") {
					n.h.cgroups[slicePath(id)] = Cgroup{1, 9999}
				}
			}
		}, "network_guard_failed"},
		"the table of the node cannot be written": {func(n *node, _ string) {
			n.h.failNFT = func(s string) error {
				if len(inNode(s)) != 0 {
					return errors.New("nft")
				}
				return nil
			}
		}, "network_guard_failed"},
		"the table of the node is gone": {func(n *node, _ string) { delete(n.h.tables, nodeTable) }, "network_guard_failed"},
		"the slice of the node is new":  {func(n *node, _ string) { n.h.cgroups[ParentPath] = Cgroup{1, 9999} }, "network_guard_failed"},
		"unknown allocations":           {func(n *node, _ string) { n.failAlloc = errors.New("store") }, "network_guard_failed"},
		"unknown networks":              {func(n *node, _ string) { n.failNets = errors.New("docker") }, "network_guard_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			n, id := newNode(t), newID()
			tt.change(n, id)
			if launch, err := n.Prepare(t.Context(), id, []runtime.PortBinding{binding("203.0.113.7", 25570)}); runtime.Code(err) != tt.code || launch != nil {
				t.Fatalf("got %+v %v, want %s", launch, err, tt.code)
			}
			if err := n.Created(t.Context(), id, runtime.HostSlice(id)); runtime.Code(err) != "network_guard_failed" {
				t.Fatalf("a container may start: %v", err)
			}
			if len(n.open()) != 0 || len(n.left()) != 0 && name != "a process is inside" {
				t.Fatalf("open %v, left %v", n.open(), n.left())
			}
		})
	}
	n := newNode(t)
	if _, err := n.Prepare(t.Context(), "../x", nil); runtime.Code(err) != "network_guard_failed" {
		t.Fatalf("an invalid server ID: %v", err)
	}
	if _, err := n.manager(t.TempDir()).Prepare(t.Context(), newID(), nil); runtime.Code(err) != "network_guard_failed" {
		t.Fatalf("before the start: %v", err)
	}
}

// The container and its process are checked against the guard.
//
// Task: TASK-0559 AC-02
func TestAttackHostContainerOutsideItsGuard(t *testing.T) {
	n, id, other := newNode(t), newID(), newID()
	launch, err := n.Prepare(t.Context(), id, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, slice := range []string{"", "system.slice", runtime.HostSlice(other)} {
		if err = n.Created(t.Context(), id, slice); runtime.Code(err) != "network_guard_failed" {
			t.Errorf("slice %q: %v", slice, err)
		}
	}
	saved := n.h.tables[tableName(id)]
	n.h.tables[tableName(id)] = strings.Replace(saved, "\t\tfib daddr type != unicast drop\n", "\t\taccept\n", 1)
	if err = n.Created(t.Context(), id, launch.Slice); runtime.Code(err) != "network_guard_failed" {
		t.Errorf("changed rules: %v", err)
	}
	n.h.tables[tableName(id)] = saved
	saved = n.h.tables[nodeTable]
	delete(n.h.tables, nodeTable)
	if err = n.Created(t.Context(), id, launch.Slice); runtime.Code(err) != "network_guard_failed" {
		t.Errorf("without the table of the node: %v", err)
	}
	n.h.tables[nodeTable] = saved
	if err = n.Created(t.Context(), id, launch.Slice); err != nil {
		t.Fatal(err)
	}
	for pid, path := range map[int]string{5: "system.slice/docker-1.scope", 6: slicePath(other) + "/docker-1.scope", 7: slicePath(id) + "x/docker-1.scope"} {
		n.h.pids[pid] = path
		if err = n.Confirm(t.Context(), id, pid); runtime.Code(err) != "network_guard_failed" {
			t.Errorf("process in %s: %v", path, err)
		}
	}
	if err = n.Confirm(t.Context(), id, 8); runtime.Code(err) != "network_guard_failed" {
		t.Errorf("no process: %v", err)
	}
	n.h.pids[9] = slicePath(id) + "/docker-1.scope"
	n.h.cgroups[slicePath(id)] = Cgroup{1, 9999}
	if err = n.Confirm(t.Context(), id, 9); runtime.Code(err) != "network_guard_failed" {
		t.Errorf("a new slice of the same name: %v", err)
	}
	// A guard that fails between the two checks stays failed.
	id = newID()
	if _, err = n.Prepare(t.Context(), id, nil); err != nil {
		t.Fatal(err)
	}
	n.h.pids[9] = slicePath(id) + "/docker-1.scope"
	delete(n.h.tables, tableName(id))
	n.Tick(t.Context())
	if err = n.Confirm(t.Context(), id, 9); runtime.Code(err) != "network_guard_failed" {
		t.Errorf("after a failed check: %v", err)
	}
}

// A deviation cuts the server off and stops it; changed facts are written
// without a stop.
//
// Task: TASK-0559 AC-02
func TestHostTick(t *testing.T) {
	setup := func(t *testing.T) (*node, string) {
		n, id := newNode(t), newID()
		n.run(t, id, 77, binding("203.0.113.7", 25570))
		n.Tick(t.Context())
		if len(n.stopped) != 0 {
			t.Fatal("stopped without a reason")
		}
		n.h.events = nil
		return n, id
	}
	for name, change := range map[string]func(*node, string){
		"the table is gone": func(n *node, id string) { delete(n.h.tables, tableName(id)) },
		"a rule is gone": func(n *node, id string) {
			n.h.tables[tableName(id)] = strings.Replace(n.h.tables[tableName(id)], "\t\tfib daddr type != unicast drop\n", "", 1)
		},
		"the slice is new": func(n *node, id string) { n.h.cgroups[slicePath(id)] = Cgroup{1, 9999} },
		"changed rules cannot be written": func(n *node, _ string) {
			n.allocations = nil
			n.h.failNFT = func(s string) error {
				if strings.Contains(s, "chain guard") {
					return errors.New("nft")
				}
				return nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			n, id := setup(t)
			change(n, id)
			n.Tick(t.Context())
			if !slices.Equal(n.stopped, []string{id}) || len(n.killed) != 0 || len(n.open()) != 0 {
				t.Fatalf("stopped %v, killed %v, open %v", n.stopped, n.killed, n.open())
			}
			n.h.events = nil
			n.Tick(t.Context())
			if len(n.stopped) != 1 || len(n.h.events) != 0 {
				t.Fatalf("stopped %v, events %v", n.stopped, n.h.events)
			}
			// A restart of the daemon does not take it over.
			if got, known := n.recorded(t)[id]; got || !known {
				t.Fatalf("state %v %v", got, known)
			}
		})
	}
	t.Run("changed facts", func(t *testing.T) {
		n, id := setup(t)
		n.allocations = append(n.allocations, ap("203.0.113.7:25599"))
		n.networks = append(n.networks, prefix("172.18.0.0/16"))
		n.panel = []netip.Addr{addr("10.0.0.6")}
		n.Tick(t.Context())
		if s := n.h.tables[tableName(id)]; len(n.stopped) != 0 || !strings.Contains(s, "25599") || !strings.Contains(s, "172.18.0.0/16 drop") || !strings.Contains(s, "10.0.0.6") {
			t.Fatalf("stopped %v, rules\n%s", n.stopped, s)
		}
		n.Tick(t.Context())
		if want := []string{"guard " + tableName(id)}; !slices.Equal(n.h.events, want) {
			t.Fatalf("events %v", n.h.events)
		}
	})
	t.Run("Docker does not answer", func(t *testing.T) {
		n, id := setup(t)
		n.failNets, n.networks = errors.New("docker"), nil
		for range 2 * maxInputFailures {
			n.Tick(t.Context())
		}
		if s := n.h.tables[tableName(id)]; len(n.stopped) != 0 || !strings.Contains(s, "172.17.0.0/16 drop") {
			t.Fatalf("stopped %v, rules\n%s", n.stopped, s)
		}
	})
	t.Run("the node cannot be read", func(t *testing.T) {
		n, id := setup(t)
		n.failAddrs = errors.New("netlink")
		for range maxInputFailures - 1 {
			n.Tick(t.Context())
		}
		if len(n.stopped) != 0 {
			t.Fatal("stopped at once")
		}
		n.Tick(t.Context())
		if !slices.Equal(n.stopped, []string{id}) || len(n.open()) != 0 {
			t.Fatalf("stopped %v, open %v", n.stopped, n.open())
		}
	})
	t.Run("the daemon ends", func(t *testing.T) {
		n, id := setup(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		delete(n.h.tables, tableName(id))
		n.Tick(ctx)
		if len(n.stopped) != 0 || len(n.h.events) != 0 {
			t.Fatalf("stopped %v, events %v", n.stopped, n.h.events)
		}
	})
	t.Run("by the clock", func(t *testing.T) {
		n, id := setup(t)
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); n.Run(ctx) }()
			synctest.Wait()
			n.mu.Lock()
			delete(n.h.tables, tableName(id))
			n.mu.Unlock()
			synctest.Sleep(CheckInterval)
			if !slices.Equal(n.stopped, []string{id}) {
				t.Errorf("stopped %v after %v", n.stopped, CheckInterval)
			}
			cancel()
			<-done
		})
	})
}

// A slice that still holds a process keeps its guard until the process is gone.
//
// Task: TASK-0559 AC-02
func TestAttackHostReleaseKeepsTheGuard(t *testing.T) {
	n, id := newNode(t), newID()
	n.run(t, id, 77)
	n.Release(id)
	if !strings.Contains(n.h.tables[tableName(id)], "chain guard ") {
		t.Fatal("the guard is gone while the server runs")
	}
	if _, err := n.Prepare(t.Context(), id, nil); runtime.Code(err) != "network_guard_failed" {
		t.Fatalf("started next to the old process: %v", err)
	}
	n.Tick(t.Context())
	if !strings.Contains(n.h.tables[tableName(id)], "chain guard ") || !slices.Equal(n.open(), []string{id}) {
		t.Fatal("the check removed the guard")
	}
	n.gone(id)
	n.Tick(t.Context())
	if len(n.left()) != 0 || len(n.stopped) != 0 {
		t.Fatalf("left: %v, stopped %v", n.left(), n.stopped)
	}
	n.Release("../x")
	(*Manager)(nil).Release(id)
}

// Task: TASK-0559 AC-02
func TestHostReattach(t *testing.T) {
	for name, tt := range map[string]struct {
		change func(n *node, id string)
		code   string
	}{
		"unchanged":         {func(*node, string) {}, ""},
		"new facts":         {func(n *node, _ string) { n.allocations = aps("203.0.113.7:25599") }, ""},
		"the table is gone": {func(n *node, id string) { delete(n.h.tables, tableName(id)) }, "network_guard_failed"},
		"a rule was added": {func(n *node, id string) {
			n.h.tables[tableName(id)] = strings.Replace(n.h.tables[tableName(id)], "\tchain guard {\n", "\tchain guard {\n\t\taccept\n", 1)
		}, "network_guard_failed"},
		"the table of the node is gone": {func(n *node, _ string) { delete(n.h.tables, nodeTable) }, "network_guard_failed"},
		"the table of the node has another rule": {func(n *node, _ string) {
			n.h.tables[nodeTable] = strings.Replace(n.h.tables[nodeTable], "\t\tdrop\n", "\t\taccept\n", 1)
		}, "network_guard_failed"},
		"the slice of the node is new": {func(n *node, _ string) { n.h.cgroups[ParentPath] = Cgroup{1, 9999} }, "network_guard_failed"},
		"another slice":                {func(n *node, id string) { n.h.cgroups[slicePath(id)] = Cgroup{1, 9999} }, "network_guard_failed"},
		"a container of another slice": {func(*node, string) {}, "network_guard_failed"},
		"the process is elsewhere":     {func(n *node, _ string) { n.h.pids[77] = "system.slice/docker-1.scope" }, "network_guard_failed"},
		"the operator withdrew it":     {func(n *node, _ string) { n.Allowed = false }, "network_mode_unavailable"},
		"the node cannot be read":      {func(n *node, _ string) { n.failAddrs = errors.New("netlink") }, "network_guard_failed"},
		"the state file is damaged":    {func(n *node, _ string) { n.damage() }, "network_guard_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			n, id := newNode(t), newID()
			ports := []runtime.PortBinding{binding("203.0.113.7", 25570)}
			launch := n.run(t, id, 77, ports...)
			tt.change(n, id)
			n.next(t)
			slice := launch.Slice
			if name == "a container of another slice" {
				slice = "system.slice"
			}
			err := n.Reattach(t.Context(), id, ports, slice, 77)
			if tt.code != "" {
				if runtime.Code(err) != tt.code || len(n.open()) != 0 {
					t.Fatalf("got %v, want %s; open %v", err, tt.code, n.open())
				}
				n.gone(id)
				n.Release(id)
				if len(n.left()) != 0 {
					t.Fatalf("left: %v", n.left())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if name == "new facts" && !strings.Contains(n.h.tables[tableName(id)], "25599") {
				t.Fatal("the new facts are not in the rules")
			}
			// What fails before the server manager is there reaches it later.
			delete(n.h.tables, tableName(id))
			n.Tick(t.Context())
			n.SetQuarantine(n.quarantine)
			if !slices.Equal(n.stopped, []string{id}) {
				t.Fatalf("stopped %v", n.stopped)
			}
		})
	}
	t.Run("the table of the node changes after the start of the daemon", func(t *testing.T) {
		n, id := newNode(t), newID()
		launch := n.run(t, id, 77)
		n.next(t)
		delete(n.h.tables, nodeTable)
		if err := n.Reattach(t.Context(), id, nil, launch.Slice, 77); runtime.Code(err) != "network_guard_failed" || n.h.tables[nodeTable] == "" || len(n.open()) != 0 {
			t.Fatalf("got %v, open %v", err, n.open())
		}
	})
	t.Run("the server ended meanwhile", func(t *testing.T) {
		n, id, other := newNode(t), newID(), newID()
		launch := n.run(t, id, 77)
		n.run(t, other, 78)
		n.gone(id)
		n.next(t)
		if want := []string{slicePath(other), tableName(other)}; !slices.Equal(n.left(), want) || !slices.Equal(n.open(), []string{other}) {
			t.Fatalf("left: %v, open %v", n.left(), n.open())
		}
		if err := n.Reattach(t.Context(), id, nil, launch.Slice, 77); runtime.Code(err) != "network_guard_failed" {
			t.Fatalf("got %v", err)
		}
		if err := n.Start(t.Context()); err == nil {
			t.Fatal("started twice")
		}
	})
}

func (n *node) damage() {
	_ = os.WriteFile(filepath.Join(n.StateDir, StateFile), []byte(`{"srv`), 0o600)
}

// The resolver of the node itself is never used: it listens on a local address.
//
// Task: TASK-0559 AC-02
// Threat: T-C07
func TestAttackUpstreamResolvers(t *testing.T) {
	local := func(a netip.Addr) (bool, error) { return a == addr("192.0.2.7"), nil }
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	stub := write("stub", "nameserver 127.0.0.53\nnameserver ::1\nnameserver 192.0.2.7\nnameserver fe80::1%eth0\nnameserver 2001:db8::1%eth0\nnameserver 0.0.0.0\noptions edns0\n")
	real := write("real", "# a comment\nsearch example.org\nnameserver 192.0.2.1\nnameserver\nnameserver x\nnameserver 192.0.2.2\nnameserver 2001:db8::53\nnameserver 192.0.2.4\n")
	for name, tt := range map[string]struct {
		files []string
		want  []netip.Addr
	}{
		"the first with one":   {[]string{filepath.Join(dir, "missing"), stub, real}, []netip.Addr{addr("192.0.2.1"), addr("192.0.2.2"), addr("2001:db8::53")}},
		"only local ones":      {[]string{stub}, nil},
		"no file":              {nil, nil},
		"the order is the one": {[]string{real, stub}, []netip.Addr{addr("192.0.2.1"), addr("192.0.2.2"), addr("2001:db8::53")}},
	} {
		if got, err := Upstream(tt.files, local); err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	if _, err := Upstream([]string{real}, func(netip.Addr) (bool, error) { return false, errors.New("netlink") }); err == nil {
		t.Error("used without a check")
	}
	if !ids.Valid(ids.Server, newID()) {
		t.Error("the tests use invalid IDs")
	}
}
