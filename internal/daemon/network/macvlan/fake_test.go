package macvlan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
)

// listing turns an applied script into an `nft -j list table` answer: one
// chain object per chain (with its hook line) and one rule object per rule
// line carrying the line, so Canonical and verifyListing see the rules.
func listing(script string) []byte {
	items := []map[string]any{{"metainfo": map[string]any{"version": "1"}}}
	var chain map[string]any
	for line := range strings.SplitSeq(script, "\n") {
		switch {
		case strings.HasPrefix(line, "\tchain "):
			chain = map[string]any{"name": strings.Fields(line)[1], "handle": 1}
			items = append(items, map[string]any{"chain": chain})
		case strings.HasPrefix(line, "\t\ttype "):
			chain["hook"] = strings.TrimSpace(line)
			if strings.Contains(line, "policy drop") {
				chain["policy"] = "drop"
			}
		case strings.HasPrefix(line, "\t\t"):
			items = append(items, map[string]any{"rule": map[string]any{"expr": strings.TrimSpace(line), "handle": 7}})
		}
	}
	b, _ := json.Marshal(map[string]any{"nftables": items})
	return b
}

type fakeNFT struct {
	mu      sync.Mutex
	script  string
	applies int
	fail    error
	events  *[]string
}

func (f *fakeNFT) Apply(_ context.Context, script string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	if strings.Contains(script, "chain egress") {
		f.script = script
		f.applies++
		*f.events = append(*f.events, "parent-filter")
	} else {
		f.script = ""
	}
	return nil
}

func (f *fakeNFT) List(_ context.Context, family, table string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.script == "" || family != ParentFamily || table != ParentTable {
		return nil, errors.New("no such table")
	}
	return listing(f.script), nil
}

type fakeNetns struct {
	d      *fakeDocker
	id     NSID
	pid    int
	closed bool
}

func (n *fakeNetns) ID() NSID { return n.id }
func (n *fakeNetns) Alive() bool {
	n.d.mu.Lock()
	defer n.d.mu.Unlock()
	return !n.closed && n.d.pids[n.pid]
}

func (n *fakeNetns) NFT(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
	n.d.mu.Lock()
	defer n.d.mu.Unlock()
	if len(args) == 2 && args[0] == "-f" {
		if strings.Contains(string(stdin), FenceTable) {
			if strings.Contains(string(stdin), "policy drop") {
				n.d.fences[n.id] = string(stdin)
				n.d.events = append(n.d.events, "fence")
			} else {
				delete(n.d.fences, n.id)
				n.d.events = append(n.d.events, "unfence")
			}
			return nil, nil
		}
		if n.d.guardFail != nil {
			return nil, n.d.guardFail
		}
		if n.d.onGuard != nil {
			n.d.onGuard(n.id)
		}
		n.d.guards[n.id] = string(stdin)
		n.d.events = append(n.d.events, "guard")
		return nil, nil
	}
	if len(args) == 5 && args[4] == FenceTable {
		s, ok := n.d.fences[n.id]
		if !ok {
			return nil, errors.New("no such table")
		}
		return listing(s), nil
	}
	s, ok := n.d.guards[n.id]
	if !ok {
		return nil, errors.New("no such table")
	}
	return listing(s), nil
}

func (n *fakeNetns) IPv6Disabled() error {
	if n.d.ipv6 {
		return fmt.Errorf("%w: IPv6 enabled", ErrGuardFailed)
	}
	return nil
}

func (n *fakeNetns) Close() error { n.closed = true; return nil }

func (n *fakeNetns) Isolate() error {
	n.d.mu.Lock()
	defer n.d.mu.Unlock()
	n.d.isolated[n.id] = true
	return nil
}

type fakeNS struct{ d *fakeDocker }

func (f fakeNS) Open(pid int, owned func() error) (Netns, error) {
	if err := owned(); err != nil {
		return nil, err
	}
	f.d.mu.Lock()
	id, ok := f.d.netns[pid]
	race := f.d.race
	f.d.race = nil
	f.d.mu.Unlock()
	if race != nil {
		race()
	}
	if !ok {
		return nil, ErrGuardFailed
	}
	// D27(4): checked again after the open.
	if err := owned(); err != nil {
		return nil, err
	}
	return &fakeNetns{d: f.d, id: id, pid: pid}, nil
}

func (f fakeNS) PathIdentity(path string) (NSID, error) {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	id, ok := f.d.keys[path]
	if !ok {
		return NSID{}, ErrGuardFailed
	}
	return id, nil
}

func (f fakeNS) Identity(pid int) (NSID, error) {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	id, ok := f.d.netns[pid]
	if !ok {
		return NSID{}, ErrGuardFailed
	}
	if !f.d.pids[pid] {
		return NSID{}, ErrProcessGone
	}
	return id, nil
}

type fakeSandbox struct {
	st     SandboxState
	waitCh chan struct{}
}

// fakeDocker is the Docker side with processes and namespaces.
type fakeDocker struct {
	mu        sync.Mutex
	network   *NetworkInfo
	networks  map[string]*NetworkInfo // of the operator
	down      error                   // Docker does not answer for networks
	specs     []SandboxSpec
	startFail error
	image     string
	sandboxes map[string]*fakeSandbox // by name
	servers   map[string]*ServerState
	pids      map[int]bool
	netns     map[int]NSID
	guards    map[NSID]string
	keys      map[string]NSID
	fences    map[NSID]string
	onGuard   func(NSID) // runs (locked) as a guard is applied
	isolated  map[NSID]bool
	imageID   string
	lastImage string
	imports   int
	nextPid   int
	ipv6      bool
	guardFail error
	race      func()
	events    []string
	created   int
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{sandboxes: map[string]*fakeSandbox{}, servers: map[string]*ServerState{}, pids: map[int]bool{}, netns: map[int]NSID{}, guards: map[NSID]string{}, keys: map[string]NSID{}, fences: map[NSID]string{}, isolated: map[NSID]bool{}, nextPid: 100}
}

func (d *fakeDocker) MacvlanNetwork(context.Context) (*NetworkInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.network == nil {
		return nil, nil
	}
	n := *d.network
	return &n, nil
}

func (d *fakeDocker) CustomNetwork(_ context.Context, name string) (*NetworkInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.networks[name]; n != nil {
		c := *n
		return &c, d.down
	}
	return nil, d.down
}

func (d *fakeDocker) CreateMacvlanNetwork(_ context.Context, s NetworkSpec) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.network = &NetworkInfo{Driver: "macvlan", Parent: s.Parent, Mode: "private", Subnet: s.Subnet, Gateway: s.Gateway, Labels: s.Labels}
	d.events = append(d.events, "network")
	return nil
}

func (d *fakeDocker) RemoveMacvlanNetwork(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.network = nil
	d.events = append(d.events, "network-removed")
	return nil
}

func (d *fakeDocker) HolderImage(_ context.Context, ref string) (*HolderImage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.image == "" || (ref != d.imageID && ref != "halvo/netns-holder:test") {
		return nil, nil
	}
	return &HolderImage{ID: d.imageID, Digest: d.image}, nil
}

func (d *fakeDocker) ImportHolderImage(_ context.Context, _, digest string, _ []byte) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.image = digest
	d.imports++
	d.imageID = "sha256:" + fmt.Sprintf("%064x", d.imports)
	return d.imageID, nil
}

func (d *fakeDocker) CreateSandbox(_ context.Context, s SandboxSpec) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.created++
	id := fmt.Sprintf("%064x", d.created)
	d.lastImage = s.Image
	d.specs = append(d.specs, s)
	st := SandboxState{ID: id, Name: s.Name, ServerID: s.ServerID, Address: s.Address, Network: s.Network, NetworkID: "macvlan-id", Networks: 1}
	if n := d.networks[s.Network]; n != nil {
		st.NetworkID = n.ID
		if !st.Address.IsValid() { // the first free one
			st.Address = n.Gateway.Next()
			for _, o := range d.sandboxes {
				if o.st.Address == st.Address {
					st.Address = st.Address.Next()
				}
			}
		}
	}
	d.sandboxes[s.Name] = &fakeSandbox{st: st, waitCh: make(chan struct{})}
	d.events = append(d.events, "sandbox-created")
	return id, nil
}

func (d *fakeDocker) find(nameOrID string) *fakeSandbox {
	if s := d.sandboxes[nameOrID]; s != nil {
		return s
	}
	for _, s := range d.sandboxes {
		if s.st.ID == nameOrID {
			return s
		}
	}
	return nil
}

func (d *fakeDocker) StartSandbox(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.startFail != nil {
		return d.startFail
	}
	s := d.find(id)
	d.nextPid++
	s.st.Running, s.st.Pid = true, d.nextPid
	d.pids[s.st.Pid] = true
	d.netns[s.st.Pid] = NSID{Dev: 4, Ino: uint64(4000 + d.nextPid)} //nolint:gosec // test
	s.st.SandboxKey = fmt.Sprintf("/var/run/docker/netns/%d", d.nextPid)
	d.keys[s.st.SandboxKey] = d.netns[s.st.Pid]
	return nil
}

func (d *fakeDocker) InspectSandbox(_ context.Context, nameOrID string) (*SandboxState, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.find(nameOrID)
	if s == nil {
		return nil, nil
	}
	st := s.st
	return &st, nil
}

func (d *fakeDocker) RemoveSandbox(_ context.Context, nameOrID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if s := d.find(nameOrID); s != nil {
		delete(d.sandboxes, s.st.Name)
		d.pids[s.st.Pid] = false
		select {
		case <-s.waitCh:
		default:
			close(s.waitCh)
		}
		d.events = append(d.events, "sandbox-removed")
	}
	return nil
}

// kill ends the sandbox process (it exits; RestartPolicy no).
func (d *fakeDocker) kill(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.sandboxes[name]
	s.st.Running = false
	d.pids[s.st.Pid] = false
	s.st.Pid = 0
	close(s.waitCh)
}

func (d *fakeDocker) WaitSandbox(ctx context.Context, id string) error {
	d.mu.Lock()
	s := d.find(id)
	d.mu.Unlock()
	if s == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.waitCh:
		return nil
	}
}

func (d *fakeDocker) ListSandboxes(context.Context) ([]SandboxState, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []SandboxState
	for _, s := range d.sandboxes {
		out = append(out, s.st)
	}
	return out, nil
}

func (d *fakeDocker) ServerContainer(_ context.Context, serverID string) (*ServerState, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.servers[serverID]
	if s == nil {
		return nil, nil
	}
	c := *s
	return &c, nil
}

// startServer runs a server process in the sandbox's netns.
func (d *fakeDocker) startServer(serverID, sandboxID string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	var ns NSID
	for _, s := range d.sandboxes {
		if s.st.ID == sandboxID {
			ns = d.netns[s.st.Pid]
		}
	}
	d.nextPid++
	pid := d.nextPid
	d.pids[pid] = true
	d.netns[pid] = ns
	d.servers[serverID] = &ServerState{ID: fmt.Sprintf("%064x", 1000+pid), NetworkContainer: sandboxID, Running: true, Pid: pid}
	return pid
}

// loopbackParent returns an interface that exists on every host (the
// manager checks that --macvlan-parent exists).
func loopbackParent() string {
	ifaces, _ := net.Interfaces()
	for _, i := range ifaces {
		if i.Flags&net.FlagLoopback != 0 && ValidParent(i.Name) {
			return i.Name
		}
	}
	return "lo"
}

func hostAddrs(list *[]netip.Addr, mu *sync.Mutex) func() ([]netip.Addr, error) {
	return func() ([]netip.Addr, error) {
		mu.Lock()
		defer mu.Unlock()
		return append([]netip.Addr(nil), *list...), nil
	}
}
