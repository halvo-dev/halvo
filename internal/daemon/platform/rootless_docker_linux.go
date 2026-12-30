//go:build linux

package platform

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/resources"
)

// kitDocker is the rootless Docker of this machine behind its socket.
type kitDocker struct {
	socket string
	binds  *rootlessBinds // nil for the doctors, which start nothing

	mu sync.Mutex
	// proven is the namespace, with its RootlessKit, whose way to 127.0.0.1 was
	// tried last.
	proven provenLoopback
}

type provenLoopback struct {
	ns  netnsID
	kit int
}

func newKitDocker(c config.Config, binds bool) (rootlessHost, error) {
	k := &kitDocker{socket: strings.TrimPrefix(c.DockerHost, "unix://")}
	if !binds {
		return k, nil
	}
	b, err := newRootlessBinds(rootlessBindDir, bindRoots(c), func(ctx context.Context) (*rootlessProcess, error) { return findRootless(ctx, k.socket) })
	if err != nil {
		return nil, err
	}
	k.binds = b
	return k, nil
}

func (k *kitDocker) Binds() rootlessMounts { return k.binds }

// Open holds the network namespace of the containers after it has proven the
// conditions of T-C13.
func (k *kitDocker) Open(ctx context.Context) (rootlessNetns, error) { return k.open(ctx) }

func (k *kitDocker) open(ctx context.Context) (*rootlessNS, error) {
	p, err := findRootless(ctx, k.socket)
	if err != nil {
		return nil, err
	}
	defer func() { _ = p.Close() }()
	if err := p.options.condition(); err != nil {
		return nil, err
	}
	ns, err := p.netns()
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if now := (provenLoopback{ns: ns.ID(), kit: p.kit}); k.proven != now {
		if err := ns.loopbackClosed(ctx); err != nil {
			_ = ns.Close()
			return nil, err
		}
		k.proven = now
	}
	return ns, nil
}

// Dial does not repeat the proofs of Open: they hold for a namespace as long as
// it exists, and the caller compares it with one that Open has proven.
func (k *kitDocker) Dial(ctx context.Context) (net.Conn, netnsID, error) {
	conn, err := dialRootless(ctx, k.socket)
	if err != nil {
		return nil, netnsID{}, err
	}
	in, err := netnsBehind(conn)
	if err != nil {
		_ = conn.Close()
		return nil, netnsID{}, err
	}
	return conn, in, nil
}

func netnsBehind(conn *net.UnixConn) (netnsID, error) {
	p, err := rootlessBehind(conn)
	if err != nil {
		return netnsID{}, err
	}
	defer func() { _ = p.Close() }()
	ns, err := p.netns()
	if err != nil {
		return netnsID{}, err
	}
	defer func() { _ = ns.Close() }()
	return ns.ID(), nil
}

// OpenBridge is Open for a namespace that has the bridge of the servers.
func (k *kitDocker) OpenBridge(bridge string) func(context.Context) (rootlessNetns, error) {
	return func(ctx context.Context) (rootlessNetns, error) {
		ns, err := k.open(ctx)
		if err != nil {
			return nil, err
		}
		if err := ns.hasBridge(bridge); err != nil {
			_ = ns.Close()
			return nil, err
		}
		return ns, nil
	}
}

func (k *kitDocker) Prefixes() ([]netip.Prefix, error) { return hostPrefixes() }

func (k *kitDocker) Mapping(ctx context.Context) (idmap.Mapping, error) {
	p, err := findRootless(ctx, k.socket)
	if err != nil {
		return idmap.Mapping{}, err
	}
	defer func() { _ = p.Close() }()
	m, err := p.mapping()
	if err != nil {
		return idmap.Mapping{}, err
	}
	a, err := machineAccounts(ctx)
	if err != nil {
		return idmap.Mapping{}, err
	}
	return m, m.Exclusive(a)
}

// accountsTimeout bounds a directory service that does not answer.
const accountsTimeout = 30 * time.Second

// machineAccounts asks getent, which also knows the users of a directory
// service if it lists them.
func machineAccounts(ctx context.Context) (idmap.Accounts, error) {
	ctx, cancel := context.WithTimeout(ctx, accountsTimeout)
	defer cancel()
	var a idmap.Accounts
	for _, source := range []struct {
		to  *string
		cmd *exec.Cmd
	}{{&a.Users, exec.CommandContext(ctx, "getent", "passwd")}, {&a.Groups, exec.CommandContext(ctx, "getent", "group")}} {
		b, err := runBounded(source.cmd, maxAccounts)
		if err != nil {
			return idmap.Accounts{}, fmt.Errorf("the users and groups of this machine: %w", err)
		}
		*source.to = string(b)
	}
	for path, to := range map[string]*string{"/etc/subuid": &a.SubUID, "/etc/subgid": &a.SubGID} {
		b, err := readForeign(path, maxAccounts)
		if err != nil {
			return idmap.Accounts{}, err
		}
		*to = string(b)
	}
	return a, nil
}

const maxAccounts = 32 << 20

func (k *kitDocker) Facts(ctx context.Context) (rootlessFacts, error) {
	p, err := findRootless(ctx, k.socket)
	if err != nil {
		return rootlessFacts{}, err
	}
	defer func() { _ = p.Close() }()
	f := rootlessFacts{PortDriver: p.options.PortDriver}
	if f.Controllers, err = p.controllers(); err != nil {
		return rootlessFacts{}, fmt.Errorf("the cgroup controllers of rootless Docker: %w", err)
	}
	line, err := readForeign(procFile(p.dockerd, "cmdline"), maxProcFile)
	if err != nil {
		return rootlessFacts{}, err
	}
	environ, err := readForeign(procFile(p.dockerd, "environ"), maxProcFile)
	if err != nil {
		return rootlessFacts{}, err
	}
	f.Settings = rootlessDaemonJSON(string(environ))
	settings, err := readForeign(f.Settings, resources.MaxDaemonJSON)
	f.Userland = resources.EffectiveUserlandProxy(line, settings, err)
	return f, p.alive()
}

// rootlessDaemonJSON is where a rootless dockerd with this environment looks
// for its settings.
func rootlessDaemonJSON(environ string) string {
	home, configHome := "", ""
	for entry := range strings.SplitSeq(environ, "\x00") {
		if v, ok := strings.CutPrefix(entry, "HOME="); ok {
			home = v
		}
		if v, ok := strings.CutPrefix(entry, "XDG_CONFIG_HOME="); ok {
			configHome = v
		}
	}
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	return filepath.Join(configHome, "docker", "daemon.json")
}
