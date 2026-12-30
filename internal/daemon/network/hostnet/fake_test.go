package hostnet

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
)

// fakeHost is systemd, the cgroups and nftables of a node. It logs the order of
// what is done to it.
type fakeHost struct {
	events    []string
	cgroups   map[string]Cgroup // by path
	populated map[string]bool
	pids      map[int]string
	tables    map[string]string // scripts by table
	ino       uint64
	busy      map[netip.AddrPort]error
	failSlice error
	failStop  error
	failStat  map[string]error // by path
	failNFT   func(script string) error
	failList  func(table string) error
	// hang makes every call for a table wait until its time is over.
	hang     func(table string) bool
	afterNFT func()
	mangle   func(listing string) string
	dying    bool // a socket still belongs to a slice that is gone
}

func newFakeHost() *fakeHost {
	return &fakeHost{cgroups: map[string]Cgroup{}, populated: map[string]bool{}, pids: map[int]string{}, tables: map[string]string{}, busy: map[netip.AddrPort]error{}, ino: 100}
}

func sliceAt(name string) string {
	if name == ParentSlice {
		return ParentPath
	}
	return ParentPath + "/" + name
}

func (h *fakeHost) StartSlice(_ context.Context, name string) error {
	h.events = append(h.events, "start "+name)
	if h.failSlice != nil {
		return h.failSlice
	}
	for _, path := range []string{ParentPath, sliceAt(name)} {
		if h.cgroups[path] == (Cgroup{}) {
			h.ino++
			h.cgroups[path] = Cgroup{Dev: 1, Ino: h.ino}
		}
	}
	return nil
}

func (h *fakeHost) StopSlice(_ context.Context, name string) error {
	h.events = append(h.events, "stop "+name)
	if h.failStop != nil {
		return h.failStop
	}
	delete(h.cgroups, sliceAt(name))
	return nil
}

func (h *fakeHost) Idle(path string) (bool, error) {
	if _, ok := h.cgroups[path]; !ok {
		return false, os.ErrNotExist
	}
	for other := range h.cgroups {
		if strings.HasPrefix(other, path+"/") {
			return false, nil
		}
	}
	return !h.dying, nil
}

func (h *fakeHost) Cgroup(path string) (Cgroup, bool, error) {
	id, ok := h.cgroups[path]
	if !ok {
		return Cgroup{}, false, os.ErrNotExist
	}
	if err := h.failStat[path]; err != nil {
		return Cgroup{}, false, err
	}
	return id, h.populated[path], nil
}

func (h *fakeHost) CgroupOf(pid int) (string, error) {
	path, ok := h.pids[pid]
	if !ok {
		return "", os.ErrNotExist
	}
	return path, nil
}

func (h *fakeHost) Bindable(ap netip.AddrPort) error { return h.busy[ap] }

func (h *fakeHost) wait(ctx context.Context, table string) error {
	if _, bounded := ctx.Deadline(); !bounded {
		panic("a call without a deadline")
	}
	if h.hang != nil && h.hang(table) {
		<-ctx.Done()
	}
	return ctx.Err()
}

func (h *fakeHost) Apply(ctx context.Context, script string) error {
	table := strings.Fields(script)[2]
	event := "guard " + table
	switch {
	case !strings.Contains(script, "chain "):
		event = "remove " + table
	case table == nodeTable:
		event = strings.Join(append([]string{"node"}, inNode(script)...), " ")
	}
	if err := h.wait(ctx, table); err != nil {
		return err
	}
	h.events = append(h.events, event)
	if h.failNFT != nil {
		if err := h.failNFT(script); err != nil {
			return err
		}
	}
	h.tables[table] = script
	if !strings.Contains(script, "chain ") {
		delete(h.tables, table)
	}
	if h.afterNFT != nil {
		h.afterNFT()
	}
	return nil
}

// inNode are the servers that the table of the node lets through.
func inNode(script string) []string {
	_, script, _ = strings.Cut(script, "chain servers {")
	script, _, _ = strings.Cut(script, "}")
	var out []string
	for line := range strings.SplitSeq(script, "\n") {
		if parts := strings.Split(line, `"`); len(parts) == 3 {
			id, _ := SliceServer(filepath.Base(parts[1]))
			out = append(out, id)
		}
	}
	return out
}

// List prints a table as nft does: with a slice as a number once the cgroup is
// gone that the rules were loaded for.
func (h *fakeHost) List(ctx context.Context, family, table string) ([]byte, error) {
	if err := h.wait(ctx, table); err != nil {
		return nil, err
	}
	if h.failList != nil {
		if err := h.failList(table); err != nil {
			return nil, err
		}
	}
	script, ok := h.tables[table]
	if !ok || family != "inet" {
		return nil, errors.New("no such table")
	}
	items := []map[string]any{{"metainfo": map[string]any{"version": "1"}}}
	chain := ""
	for line := range strings.SplitSeq(script, "\n") {
		text := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "\tchain "):
			chain = strings.Fields(line)[1]
			items = append(items, map[string]any{"chain": map[string]any{"name": chain}})
		case strings.HasPrefix(line, "\tset "):
			items = append(items, map[string]any{"set": map[string]any{"name": strings.Fields(line)[1]}})
		case strings.HasPrefix(line, "\t\ttype "):
			last := items[len(items)-1]
			if set, ok := last["set"].(map[string]any); ok {
				kind, elements, _ := strings.Cut(text, " elements = {")
				set["type"] = kind
				if found := element.FindAllStringSubmatch(elements, -1); found != nil {
					var list []any
					for _, e := range found {
						list = append(list, map[string]any{"elem": map[string]any{"val": json.Number(e[1]), "expires": json.Number(e[2])}})
					}
					set["elem"] = list
				}
				continue
			}
			last["chain"] = map[string]any{"name": chain, "hook": text}
		case strings.Contains(line, "socket cgroupv2 "):
			before, _, _ := strings.Cut(text, "socket cgroupv2 ")
			parts := strings.SplitN(text, `"`, 3)
			var right any = parts[1]
			if _, ok := h.cgroups[parts[1]]; !ok {
				right = 4711
			}
			expr := []any{map[string]any{"match": map[string]any{"op": "==", "left": map[string]any{"socket": map[string]any{"key": "cgroupv2"}}, "right": right}}, map[string]any{strings.TrimSpace(parts[2]): nil}}
			if before != "" {
				expr = append([]any{before}, expr...)
			}
			items = append(items, map[string]any{"rule": map[string]any{"chain": chain, "expr": expr, "handle": 7}})
		case strings.HasPrefix(line, "\t\t"):
			items = append(items, map[string]any{"rule": map[string]any{"chain": chain, "expr": text, "handle": 7}})
		}
	}
	b, err := json.Marshal(map[string]any{"nftables": items})
	if h.mangle != nil {
		b = []byte(h.mangle(string(b)))
	}
	return b, err
}

// element is one of a set in a script.
var element = regexp.MustCompile(`(\d+) expires (\d+)s`)

// learned are the ports of WireGuard in the table of the node, and learn is the
// kernel that sees one.
func (h *fakeHost) learned() string {
	_, set, _ := strings.Cut(h.tables[nodeTable], "set "+wireguardSet+" {")
	set, _, _ = strings.Cut(set, "\n\t}")
	return strings.Join(element.FindAllString(set, -1), ", ")
}

func (h *fakeHost) learn(elements string) {
	h.tables[nodeTable] = strings.Replace(h.tables[nodeTable], "timeout 300s;", "timeout 300s; elements = { "+elements+" };", 1)
}

func addr(s string) netip.Addr     { return netip.MustParseAddr(s) }
func ap(s string) netip.AddrPort   { return netip.MustParseAddrPort(s) }
func prefix(s string) netip.Prefix { return netip.MustParsePrefix(s) }

func aps(list ...string) []netip.AddrPort {
	var out []netip.AddrPort
	for _, s := range list {
		out = append(out, ap(s))
	}
	return out
}

// node is a manager on a fake host, with everything a test can change.
type node struct {
	*Manager
	h                   *fakeHost
	hostAddrs           []netip.Addr
	panel               []netip.Addr
	allocations, access []netip.AddrPort
	networks            []netip.Prefix
	resolvers           []netip.Addr
	failAddrs, failNets error
	failAlloc           error
	stopped             []string
	killed              []string // those of them that were not cut off
}

func newNode(t *testing.T) *node {
	t.Helper()
	n := &node{h: newFakeHost(), hostAddrs: []netip.Addr{addr("127.0.0.1"), addr("::1"), addr("203.0.113.7"), addr("2001:db8::7"), addr("172.17.0.1"), addr("fe80::1")},
		panel: []netip.Addr{addr("10.0.0.5")}, allocations: aps("203.0.113.7:25570", "0.0.0.0:25580"), networks: []netip.Prefix{prefix("172.17.0.0/16")}, resolvers: []netip.Addr{addr("9.9.9.9")}}
	n.Manager = n.manager(t.TempDir())
	if err := n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"start " + ParentSlice, "node"}; !slices.Equal(n.h.events, want) {
		t.Fatalf("events %q, want %q", n.h.events, want)
	}
	n.h.events = nil
	return n
}

// next is the daemon after a restart.
func (n *node) next(t *testing.T) {
	t.Helper()
	next := n.manager(n.StateDir)
	next.Allowed, next.CgroupDriver, next.Quarantine = n.Allowed, n.CgroupDriver, nil
	n.Manager, n.h.events = next, nil
	if err := n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// quarantine is the callback of the server manager.
func (n *node) quarantine(id string, cutOff bool) {
	n.stopped = append(n.stopped, id)
	if !cutOff {
		n.killed = append(n.killed, id)
	}
}

func (n *node) manager(state string) *Manager {
	return &Manager{Allowed: true, CgroupDriver: "systemd", Host: n.h, NFT: n.h, StateDir: state, UID: 100988, GID: 100988,
		HostAddrs:   func() ([]netip.Addr, error) { return n.hostAddrs, n.failAddrs },
		Panel:       func() ([]netip.Addr, uint16) { return n.panel, 8443 },
		Access:      func() []netip.AddrPort { return n.access },
		Allocations: func(context.Context) ([]netip.AddrPort, error) { return n.allocations, n.failAlloc },
		Protected: func(context.Context) (func(netip.AddrPort) bool, error) {
			return func(ap netip.AddrPort) bool { return ap.Port() == 8080 }, nil
		},
		Networks:   func(context.Context) ([]netip.Prefix, error) { return n.networks, n.failNets },
		Resolvers:  func(context.Context) ([]netip.Addr, error) { return n.resolvers, nil },
		Quarantine: n.quarantine}
}

func binding(host string, port uint16) runtime.PortBinding {
	return runtime.PortBinding{HostIP: addr(host), HostPort: port, ContainerPort: 25565, Primary: true}
}

// run starts a server: guard, container, process.
func (n *node) run(t *testing.T, id string, pid int, ports ...runtime.PortBinding) *runtime.HostNetwork {
	t.Helper()
	launch, err := n.Prepare(t.Context(), id, ports)
	if err != nil {
		t.Fatal(err)
	}
	if err = n.Created(t.Context(), id, launch.Slice); err != nil {
		t.Fatal(err)
	}
	n.h.pids[pid] = slicePath(id) + "/docker-1.scope"
	n.h.populated[slicePath(id)] = true
	if err = n.Confirm(t.Context(), id, pid); err != nil {
		t.Fatal(err)
	}
	return launch
}

func (n *node) gone(id string) { n.h.populated[slicePath(id)] = false }

// open are the servers whose sockets may send and receive.
func (n *node) open() []string { return inNode(n.h.tables[nodeTable]) }

// left is what there is of servers: tables and slices.
func (n *node) left() []string {
	var out []string
	for table := range n.h.tables {
		if table != nodeTable {
			out = append(out, table)
		}
	}
	for path := range n.h.cgroups {
		if path != ParentPath {
			out = append(out, path)
		}
	}
	slices.Sort(out)
	return out
}

// recorded is the state file: the servers, and whether the next daemon trusts
// their guards.
func (n *node) recorded(t *testing.T) map[string]bool {
	t.Helper()
	var s state
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(n.StateDir, StateFile))), &s); err != nil || s.Node == nil {
		t.Fatalf("state %+v: %v", s, err)
	}
	out := map[string]bool{}
	for id, r := range s.Servers {
		out[id] = r.Guard != ""
	}
	return out
}

func newID() string { return ids.New(ids.Server) }

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // below the test's directory
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || filepath.Ext(path) != ".json" && info.Mode().Perm() != 0o644 {
		t.Fatalf("mode of %s: %v %v", path, info.Mode(), err)
	}
	return string(b)
}
