//go:build !halvo_e2e

package platform

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/network/hostnet"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

func (*fakeContainers) ListSandboxes(context.Context) ([]macvlan.SandboxState, error) {
	return nil, nil
}
func (*fakeContainers) RemoveSandbox(context.Context, string) error { return nil }

// sandboxed is a Docker host whose server c1 has a container for its network.
type sandboxed struct {
	fakeContainers
	sandboxListErr, sandboxErr error
}

func (s *sandboxed) ListSandboxes(context.Context) ([]macvlan.SandboxState, error) {
	return []macvlan.SandboxState{{ID: "n1", ServerID: "srv_a"}}, s.sandboxListErr
}

func (s *sandboxed) RemoveSandbox(_ context.Context, id string) error {
	if s.sandboxErr == nil {
		*s.log = append(*s.log, "remove "+id)
	}
	return s.sandboxErr
}

const (
	hostServer      = "srv_01mawk6jyvedpvng3mgbq2922z"
	otherServer     = "srv_01mawk6jyvedpvng3mgbq29230"
	hostServerTable = "inet halvo_host_" + hostServer
	hostSlice       = "halvo-host-" + hostServer + ".slice"
)

// foreignTables and foreignSlices have names close to those of the daemon.
var (
	foreignTables = []string{"ip nat", "inet halvo_hostile", "inet halvo_host_other", "inet halvo_host_" + hostServer + "_x", "ip halvo_host_" + hostServer, "inet halvo_other", "netdev halvo", "inet halvo_macvlan", "ip halvo_host"}
	foreignSlices = []string{"halvo.slice/halvo-hostile.slice", "halvo.slice/halvo-host.slice/halvo-host-foo.slice", "halvo.slice/halvo-host.slice/" + hostServer + ".slice", "system.slice"}
)

// netSystem is a node with nftables tables and a cgroup tree: nft and systemctl
// change them, and log gets the calls that remove something.
type netSystem struct {
	scriptSystem
	root   string
	tables []string
	log    *[]string
}

func (n *netSystem) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := n.scriptSystem.Run(ctx, name, args...)
	call := n.calls[len(n.calls)-1]
	switch {
	case call == "nft list tables":
		var b strings.Builder
		for _, t := range n.tables {
			b.WriteString("table " + t + "\n")
		}
		return []byte(b.String()), nil
	case strings.HasPrefix(call, "nft delete table "):
		*n.log = append(*n.log, call)
		n.tables = slices.DeleteFunc(n.tables, func(t string) bool { return "nft delete table "+t == call })
	case strings.HasPrefix(call, "systemctl stop -- "):
		*n.log = append(*n.log, call)
		for _, dir := range []string{"halvo.slice/halvo-host.slice", "halvo.slice", ""} {
			_ = os.RemoveAll(filepath.Join(n.root, dir, args[2]))
		}
	case strings.HasPrefix(call, "docker network rm"), strings.HasPrefix(call, "dpkg "):
		*n.log = append(*n.log, call)
	}
	return out, err
}

func (n *netSystem) slice(t *testing.T, path, populated string) {
	t.Helper()
	dir := filepath.Join(n.root, path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for ; dir != n.root; dir = filepath.Dir(dir) {
		if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated "+populated+"\nfrozen 0\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func (n *netSystem) exists(path string) bool {
	_, err := os.Lstat(filepath.Join(n.root, path))
	return err == nil
}

func noMounts() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil }

// networkHost is a node with a server in the host network, a macvlan server and
// objects of others.
func networkHost(t *testing.T) (UninstallOptions, *netSystem, *bytes.Buffer) {
	t.Helper()
	c, base := purgeHost(t)
	for _, f := range []string{macvlan.StateFile, hostnet.StateFile} {
		if err := os.WriteFile(filepath.Join(c.StateDir, f), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sys := &netSystem{root: t.TempDir(), log: new([]string), tables: append(slices.Clone(foreignTables), "inet halvo", "netdev halvo_macvlan", "inet halvo_host", hostServerTable)}
	sys.out = map[string]string{"docker network ls": "halvo\nhalvo-macvlan\n"}
	sys.slice(t, "halvo.slice/halvo-host.slice/"+hostSlice, "0")
	out := new(bytes.Buffer)
	o := UninstallOptions{Config: c, In: strings.NewReader("purge\n"), Out: out, System: sys, CgroupRoot: sys.root, PanelInstalled: noPanel, DpkgLock: freeLock,
		Containers: &sandboxed{fakeContainers: fakeContainers{log: sys.log}},
		EnvFile:    filepath.Join(base, "halvod.env"), TLSDir: filepath.Join(base, "tls"), InstallLog: filepath.Join(base, "install.log")}
	o.Mountinfo = noMounts
	return o, sys, out
}

// SPEC-0017 D6: --purge removes the tables and the slices of the servers in the
// host network, the filter on the macvlan parent interface and the containers
// that hold a network, in an order in which each is free. What only has a
// similar name stays.
// Task: TASK-0559 AC-05
func TestUninstallPurgeRemovesTheNetworkModes(t *testing.T) {
	o, sys, out := networkHost(t)
	for _, s := range foreignSlices {
		sys.slice(t, s, "0")
	}
	if code := Uninstall(t.Context(), o); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	want := []string{
		"remove c1", "remove c2", "remove t1", "remove n1", "docker network rm -- halvo", "docker network rm -- halvo-macvlan",
		"systemctl stop -- " + hostSlice, "nft delete table inet halvo", "nft delete table netdev halvo_macvlan", "nft delete table inet halvo_host", "nft delete table " + hostServerTable, "dpkg --purge halvod",
	}
	if !slices.Equal(*sys.log, want) {
		t.Fatalf("steps\n%s\nwant\n%s", strings.Join(*sys.log, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Equal(sys.tables, foreignTables) {
		t.Fatalf("tables left: %q", sys.tables)
	}
	for _, s := range foreignSlices {
		if !sys.exists(s) {
			t.Fatalf("the slice %s of somebody else is gone", s)
		}
	}
	for _, f := range []string{macvlan.StateFile, hostnet.StateFile} {
		if !sys.has("rm -rf --one-file-system -- " + filepath.Join(o.Config.StateDir, f)) {
			t.Fatalf("%s not deleted: %q", f, sys.calls)
		}
	}
	for _, text := range []string{"n1 (network of server srv_a)", "4 Halvo container(s)", "inet halvo_host and inet halvo_host_<server>", "halvo-host-<server>.slice"} {
		if !strings.Contains(out.String(), text) {
			t.Fatalf("the list lacks %q: %s", text, out)
		}
	}
}

// The slices above those of the servers go once nothing else is in them, and a
// second run finds nothing.
// Task: TASK-0559 AC-05
func TestUninstallPurgeRemovesTheEmptyParentSlices(t *testing.T) {
	o, sys, out := networkHost(t)
	if code := Uninstall(t.Context(), o); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	var stops []string
	for _, call := range *sys.log {
		if slice, ok := strings.CutPrefix(call, "systemctl stop -- "); ok {
			stops = append(stops, slice)
		}
	}
	if want := []string{hostSlice, "halvo-host.slice", "halvo.slice"}; !slices.Equal(stops, want) || sys.exists("halvo.slice") {
		t.Fatalf("stopped %q, want %q", stops, want)
	}
	for _, tt := range []struct {
		name  string
		left  func(*netSystem)
		empty bool
	}{
		{"nothing", func(*netSystem) {}, true},
		{"objects of others", func(n *netSystem) {
			n.tables = slices.Clone(foreignTables)
			for _, s := range foreignSlices {
				n.slice(t, s, "0")
			}
		}, true},
		{"the table of a server", func(n *netSystem) { n.tables = []string{hostServerTable} }, false},
		{"the table for all servers", func(n *netSystem) { n.tables = []string{"inet halvo_host"} }, false},
		{"the filter of the parent", func(n *netSystem) { n.tables = []string{"netdev halvo_macvlan"} }, false},
		{"the slice of a server", func(n *netSystem) { n.slice(t, "halvo.slice/halvo-host.slice/"+hostSlice, "0") }, false},
		{"a parent slice", func(n *netSystem) { n.slice(t, "halvo.slice", "0") }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o := emptyHost(t)
			o.Mountinfo = noMounts
			sys := &netSystem{root: t.TempDir(), log: new([]string)}
			tt.left(sys)
			var out bytes.Buffer
			o.System, o.Out, o.CgroupRoot = sys, &out, sys.root
			Uninstall(t.Context(), o)
			if got := strings.Contains(out.String(), "nothing left to purge"); got != tt.empty {
				t.Fatalf("nothing left = %t: %s", got, out.String())
			}
		})
	}
}

// systemd ends what runs in a slice that it stops. So a slice that still holds a
// process stays, with the rules that guard this process, and the purge says so.
// Task: TASK-0559 AC-05
func TestUninstallPurgeKeepsASliceInUse(t *testing.T) {
	for name, spoil := range map[string]func(*testing.T, string){
		"a process": func(*testing.T, string) {},
		"unreadable": func(t *testing.T, events string) {
			if err := os.Remove(events); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(events, 0o700); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			o, sys, out := networkHost(t)
			sys.slice(t, "halvo.slice/halvo-host.slice/"+runtime.HostSlice(otherServer), "0")
			sys.slice(t, "halvo.slice/halvo-host.slice/"+hostSlice, "1")
			sys.tables = append(sys.tables, "inet halvo_host_"+otherServer)
			spoil(t, filepath.Join(sys.root, "halvo.slice/halvo-host.slice", hostSlice, "cgroup.events"))
			if code := Uninstall(t.Context(), o); code != 1 || !strings.Contains(out.String(), "the slice "+hostSlice+" and its rules stay: ") {
				t.Fatalf("exit %d: %s", code, out)
			}
			if want := append(slices.Clone(foreignTables), "inet halvo_host", hostServerTable); !slices.Equal(sys.tables, want) {
				t.Fatalf("tables left: %q", sys.tables)
			}
			if !sys.exists("halvo.slice/halvo-host.slice/"+hostSlice) || sys.exists("halvo.slice/halvo-host.slice/"+runtime.HostSlice(otherServer)) {
				t.Fatalf("steps %q", *sys.log)
			}
		})
	}
}

// Task: TASK-0559 AC-05
func TestUninstallPurgeStopsAtANetworkContainer(t *testing.T) {
	boom := errors.New("boom")
	for name, tt := range map[string]struct {
		containers sandboxed
		text       string
	}{
		"list":   {sandboxed{sandboxListErr: boom}, "listing Halvo's containers failed (boom). Nothing was changed."},
		"remove": {sandboxed{sandboxErr: boom}, "removing container n1 failed (boom); no data was deleted"},
	} {
		t.Run(name, func(t *testing.T) {
			o, sys, out := networkHost(t)
			tt.containers.log = sys.log
			o.Containers = &tt.containers
			if code := Uninstall(t.Context(), o); code != 1 || !strings.Contains(out.String(), tt.text) {
				t.Fatalf("exit %d: %s", code, out)
			}
			if sys.has("rm ") || sys.has("dpkg --purge") || sys.has("nft delete") || sys.has("systemctl stop") {
				t.Fatalf("calls %q", sys.calls)
			}
		})
	}
}

// Without --purge the servers go on, and so do the rules that guard them. Only
// the filter on the macvlan parent interface also sees the node's own traffic:
// it goes unless a macvlan server runs.
// Task: TASK-0559 AC-05
func TestUninstallReleasesTheMacvlanParent(t *testing.T) {
	const (
		ps  = "docker ps --quiet --filter label=halvo.netns_for --filter network=halvo-macvlan"
		del = "nft delete table netdev halvo_macvlan"
	)
	for _, tt := range []struct {
		name string
		set  func(UninstallOptions, *netSystem)
		gone bool
		text string
	}{
		{name: "no macvlan server runs", set: func(UninstallOptions, *netSystem) {}, gone: true, text: "delete the nftables table netdev halvo_macvlan: done"},
		{name: "one runs", set: func(_ UninstallOptions, n *netSystem) { n.out[ps] = "n1\n" }, text: "macvlan servers still run"},
		{name: "Docker is down", set: func(_ UninstallOptions, n *netSystem) { n.fail = map[string]error{ps: exitStatus(1)} }, text: "Docker did not say whether macvlan servers still run: exit status 1"},
		{name: "never had the mode", set: func(o UninstallOptions, _ *netSystem) {
			_ = os.Remove(filepath.Join(o.Config.StateDir, macvlan.StateFile))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o, sys, out := networkHost(t)
			o.Config.Purge = false
			tt.set(o, sys)
			before := slices.Clone(sys.tables)
			if code := Uninstall(t.Context(), o); code != 0 {
				t.Fatalf("exit %d: %s", code, out)
			}
			if tt.gone {
				before = slices.DeleteFunc(before, func(t string) bool { return t == "netdev halvo_macvlan" })
			}
			if !slices.Equal(sys.tables, before) || sys.has("systemctl stop") || !sys.exists("halvo.slice/halvo-host.slice/"+hostSlice) {
				t.Fatalf("tables %q, calls %q", sys.tables, sys.calls)
			}
			if !strings.Contains(out.String(), tt.text) || strings.Contains(out.String(), "delete it: "+del) != (tt.text != "" && !tt.gone) {
				t.Fatalf("output %s", out)
			}
		})
	}
}
