package platform

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/daemon/server"
)

// SPEC-0017 D15 (T-C13): halvod runs as root, and Docker as a user without
// rights. The containers of a rootless Docker reach the network through
// RootlessKit, so the firewall of this machine never sees their packets. They
// may start only behind a RootlessKit that keeps them from 127.0.0.1, with the
// firewall in the network namespace of the containers.

// rootlessBindDir holds what a rootless Docker mounts into containers. It is
// not below /run, of which RootlessKit has a copy, nor below the state
// directory, which is private to root. Tests set it.
var rootlessBindDir = "/var/lib/halvod-rootless"

// rootlessFirewallState is the file of rootlessNFT.Save in the state directory.
const rootlessFirewallState = "rootless-firewall.state"

// bindName is the last element of a path below it.
const bindName = "@"

// rootlessHost is the rootless Docker of the machine; tests replace it.
type rootlessHost interface {
	// Open proves the conditions of T-C13 and holds the network namespace of the
	// containers. OpenBridge also wants the bridge of the servers in it.
	Open(ctx context.Context) (rootlessNetns, error)
	OpenBridge(bridge string) func(context.Context) (rootlessNetns, error)
	// Dial opens a connection to Docker and names the network namespace of the
	// containers that the process at its other end starts.
	Dial(ctx context.Context) (net.Conn, netnsID, error)
	// Prefixes are the addresses and networks that exist only on this machine.
	Prefixes() ([]netip.Prefix, error)
	Mapping(ctx context.Context) (idmap.Mapping, error)
	Facts(ctx context.Context) (rootlessFacts, error)
	Binds() rootlessMounts
}

// rootlessMounts is docker.Rootless without the connection for the starts.
type rootlessMounts interface {
	Stage(sources []string) (paths []string, done func(), err error)
	Restore(paths []string) (done func(), err error)
	Source(path string) (string, error)
	Sweep(inUse func() ([]string, error)) error
	Lend(ctx context.Context, pid int, containerID string, fn func() error) error
}

type rootlessFacts struct {
	Controllers []string // what systemd hands to the user of Docker
	Userland    resources.Userland
	Settings    string // its daemon.json
	PortDriver  string
}

// openRootless is newKitDocker; tests replace it.
var openRootless = newKitDocker

// rootlessDocker adapts halvod to --docker-mode rootless. Its methods leave
// everything as it is on a nil value, which is a Docker that runs as root.
type rootlessDocker struct {
	host rootlessHost
	// firewall is the last value of nft.
	firewall atomic.Pointer[rootlessNFT]
}

// rootlessAdapter is docker.Rootless.
type rootlessAdapter struct {
	rootlessMounts
	docker *rootlessDocker
}

// Dial starts no container before the firewall is written.
func (a rootlessAdapter) Dial(ctx context.Context) (net.Conn, error) {
	firewall := a.docker.firewall.Load()
	if firewall == nil {
		return nil, network.ErrUnavailable
	}
	return firewall.DialGuarded(ctx)
}

// newRootless is nil without --docker-mode rootless. The doctors need no binds.
func newRootless(c config.Config, binds bool) (*rootlessDocker, error) {
	if c.DockerMode != config.DockerRootless {
		return nil, nil
	}
	host, err := openRootless(c, binds)
	if err != nil {
		return nil, fmt.Errorf("halvod: %w", err)
	}
	return &rootlessDocker{host: host}, nil
}

// adapter is docker.Config.Rootless.
func (r *rootlessDocker) adapter() docker.Rootless {
	if r == nil {
		return nil
	}
	return rootlessAdapter{rootlessMounts: r.host.Binds(), docker: r}
}

var (
	errRootlessDocker = errors.New("halvod: this Docker is rootless, but halvod is not set up for it (--docker-mode root): the firewall that keeps servers away from the services of this machine and of the panel would have no effect on it")
	errRootDocker     = errors.New("halvod: this Docker runs as root, but halvod is set up for a rootless one (--docker-mode rootless)")
	errRootlessUnsafe = errors.New("halvod: this rootless Docker does not keep servers away from the services of this machine")
	errRootlessIDs    = errors.New("halvod: this rootless Docker gives servers user IDs that halvod cannot use")
)

// dockerModeFix names the way out of a refusal by require.
func dockerModeFix(err error) string {
	switch {
	case errors.Is(err, errRootlessDocker):
		return "connect halvod to a Docker that runs as root: remove DOCKER_HOST and HALVOD_DOCKER_HOST from the settings of halvod.service and restart it; for a node with a rootless Docker see node.sh --docker-mode rootless"
	case errors.Is(err, errRootDocker):
		return "set HALVOD_DOCKER_HOST in the settings of halvod.service to the socket of the rootless Docker, or remove HALVOD_DOCKER_MODE and HALVOD_DOCKER_HOST there, and restart it"
	case errors.Is(err, errRootlessUnsafe):
		return "correct the settings of the rootless Docker as described, then restart it and halvod"
	case errors.Is(err, errRootlessIDs):
		return "the user of the rootless Docker needs exactly one range in /etc/subuid and in /etc/subgid, whose IDs belong to no user, group or other range of this machine"
	}
	return "check the Docker socket and run halvod doctor again"
}

// dockerIsRootless reads the "name=rootless" security option of Docker, with
// or without further comma-separated attributes.
func dockerIsRootless(ctx context.Context, docker idmap.DockerInfo) (bool, error) {
	options, err := docker.SecurityOptions(ctx)
	if err != nil {
		return false, fmt.Errorf("halvod: cannot read whether Docker is rootless: %w", err)
	}
	return slices.ContainsFunc(options, func(option string) bool {
		return slices.Contains(strings.Split(option, ","), "name=rootless")
	}), nil
}

// require is the check of halvod run and halvod doctor: Docker is what
// --docker-mode says, and a rootless one meets the conditions of T-C13. A
// Docker that does not answer is refused as well (S-15 fails closed).
func (r *rootlessDocker) require(ctx context.Context, docker idmap.DockerInfo) error {
	if err := r.mode(ctx, docker); err != nil || r == nil {
		return err
	}
	ns, err := r.host.Open(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", errRootlessUnsafe, err)
	}
	if err := ns.Close(); err != nil {
		return err
	}
	if _, err := r.host.Mapping(ctx); err != nil {
		return fmt.Errorf("%w: %w", errRootlessIDs, err)
	}
	return nil
}

// mode compares Docker with --docker-mode.
func (r *rootlessDocker) mode(ctx context.Context, docker idmap.DockerInfo) error {
	rootless, err := dockerIsRootless(ctx, docker)
	switch {
	case err != nil:
		return err
	case rootless && r == nil:
		return errRootlessDocker
	case !rootless && r != nil:
		return errRootDocker
	}
	return nil
}

// check is the "docker_mode" check of both doctors. The updater runs halvod
// doctor --quick, so an update that would not start is rolled back.
func (r *rootlessDocker) check(ctx context.Context, docker idmap.DockerInfo) doctor.Check {
	check := doctor.Check{ID: "docker_mode", Status: doctor.OK}
	if err := r.require(ctx, docker); err != nil {
		check.Status, check.Detail, check.Fix = doctor.Failed, strings.TrimPrefix(err.Error(), "halvod: "), dockerModeFix(err)
	} else if r != nil {
		check.Detail = "rootless, behind RootlessKit without a way to 127.0.0.1 of this machine"
	}
	return check
}

// mapping is idmap.Detect, on a rootless Docker the one of its user namespace.
func (r *rootlessDocker) mapping(ctx context.Context, docker idmap.DockerInfo, c config.Config) (idmap.Mapping, error) {
	if r == nil {
		return idmap.Detect(ctx, docker, "/etc/subuid", "/etc/subgid", c.UsernsRemapUser)
	}
	return r.host.Mapping(ctx)
}

// guardedDocker is the Docker of the Guard, docker.Runtime.
type guardedDocker interface {
	network.Docker
	idmap.DockerInfo
}

// guard is the Guard for this kind of Docker, which it looks at with every
// check: the firewall of one kind has no effect on the other.
func (r *rootlessDocker) guard(docker guardedDocker, bridge network.Config, stateDir string, logger *slog.Logger) *network.Guard {
	g := &network.Guard{Docker: docker, NFT: r.nft(bridge, stateDir, logger), Config: bridge, Routes: HostRoutes, Logger: logger,
		Mode: func(ctx context.Context) error {
			err := r.mode(ctx, docker)
			if errors.Is(err, errRootlessDocker) || errors.Is(err, errRootDocker) {
				return fmt.Errorf("%w: %w", network.ErrOtherDocker, err)
			}
			return err
		}}
	if r == nil {
		g.Interface = interfaceHere // of a rootless Docker, OpenBridge looks for it
	}
	return g
}

// nft is where the Guard keeps the table inet halvo.
func (r *rootlessDocker) nft(g network.Config, stateDir string, logger *slog.Logger) network.NFT {
	if r == nil {
		return network.ExecNFT{}
	}
	firewall := &rootlessNFT{busy: make(chan struct{}, 1), Open: r.host.OpenBridge(g.Bridge), Dial: r.host.Dial, Host: r.host.Prefixes, Bridge: g.Bridge, Own: []netip.Prefix{g.IPv4, g.IPv6},
		Load: func() string { return readStateFile(stateDir, rootlessFirewallState) }, Save: func(state string) error {
			err := persistStateFile(stateDir, rootlessFirewallState, state)
			if err != nil {
				logger.Error("the firewall of the rootless Docker could not be kept for the next start of halvod", "error", err.Error())
			}
			return err
		}, Uncovered: func(networks []netip.Prefix) {
			if len(networks) > 0 {
				logger.Warn("servers can reach these networks of this machine: they contain the subnet of the halvo bridge; give one of them another subnet", "networks", networks)
			}
		}}
	r.firewall.Store(firewall)
	return firewall
}

// facts corrects what is another matter for a rootless Docker: the limits of a
// server can use only the controllers that systemd hands to the user of Docker.
func (r *rootlessDocker) facts(ctx context.Context, h hostFacts) (hostFacts, error) {
	if r == nil {
		return h, nil
	}
	f, err := r.host.Facts(ctx)
	if err != nil {
		h.Controllers, h.ControllersKnown, h.Burst, h.Userland = nil, false, false, resources.UserlandUnknown
		return h, err
	}
	h.Controllers, h.ControllersKnown, h.Userland, h.DockerSettings = f.Controllers, true, f.Userland, f.Settings
	h.Burst = h.Burst && slices.Contains(f.Controllers, "cpu")
	return h, nil
}

// ioWeight turns the IO weight off without the io controller.
func (r *rootlessDocker) ioWeight(p resources.IOWeightProbe, h hostFacts) resources.IOWeightProbe {
	if r != nil && p.Supported && !slices.Contains(h.Controllers, "io") {
		return resources.IOWeightProbe{Detail: "systemd does not hand the io controller to the user of the rootless Docker"}
	}
	return p
}

// egress is nil on a rootless Docker, which refuses servers with an outgoing
// address of their own: the addresses of this machine are not in the network
// namespace of the containers.
func (r *rootlessDocker) egress(next server.Egress) server.Egress {
	if r == nil {
		return next
	}
	return nil
}

// system tells the panel which one it is, from NodeLink v1.13 on.
func (r *rootlessDocker) system(contract string, s *daemonv1.SystemInfo) {
	if !speaks(contract, 13) {
		return
	}
	s.DockerMode = daemonv1.DockerMode_DOCKER_MODE_ROOT
	if r != nil {
		s.DockerMode = daemonv1.DockerMode_DOCKER_MODE_ROOTLESS
	}
}

// componentReader is docker.Runtime.Component.
type componentReader interface {
	Component(ctx context.Context, name string) (string, error)
}

// clientAddressCheck warns when the servers do not see the addresses of the
// players: without them bans by address and connection limits hit everybody.
func (r *rootlessDocker) clientAddressCheck(ctx context.Context, docker componentReader) (doctor.Check, bool) {
	if r == nil {
		return doctor.Check{}, false
	}
	check := doctor.Check{ID: "client_addresses", Status: doctor.OK, Detail: "servers see the addresses of the players"}
	f, err := r.host.Facts(ctx)
	if err == nil && f.PortDriver != "builtin" {
		return check, true
	}
	version := ""
	if err == nil {
		version, err = docker.Component(ctx, "rootlesskit")
	}
	switch {
	case err != nil:
		check.Detail = "cannot tell whether servers see the addresses of the players: " + err.Error()
		check.Fix = "run halvod doctor as root while Docker runs"
	case !keepsAddress(version):
		check.Detail = "servers see one address for all players: the port driver builtin of RootlessKit " + version + " hides them"
		check.Fix = "update docker-ce-rootless-extras (RootlessKit 3.0 or newer), or set DOCKERD_ROOTLESS_ROOTLESSKIT_PORT_DRIVER=slirp4netns, which is slower; then restart the rootless Docker"
	case f.Userland != resources.UserlandDisabled:
		check.Detail = "servers see one address for all players: the userland proxy of Docker is on, and with it the port driver builtin hides them"
		check.Fix = `set "userland-proxy": false in ` + f.Settings + ` and restart the rootless Docker`
	default:
		return check, true
	}
	check.Status = doctor.Warning
	return check, true
}

var kitVersion = regexp.MustCompile(`^v?(\d+)\.\d+`)

// keepsAddress: the port driver builtin passes the address of the client on
// since RootlessKit 3.0.
func keepsAddress(version string) bool {
	m := kitVersion.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	major, err := strconv.Atoi(m[1])
	return err == nil && major >= 3
}

// delegatedCgroup is the cgroup of the user manager in the content of
// /proc/<pid>/cgroup of a process of this user.
func delegatedCgroup(file string, uid uint32) (string, error) {
	manager := "user@" + strconv.FormatUint(uint64(uid), 10) + ".service"
	for line := range strings.Lines(file) {
		dir, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "0::/")
		if !ok {
			continue
		}
		parts := strings.Split(dir, "/")
		if i := slices.Index(parts, manager); i >= 0 && !slices.Contains(parts, "..") {
			return path.Join(parts[:i+1]...), nil
		}
	}
	return "", errors.New("the rootless Docker does not run as a service of its user (" + manager + "), so the limits of servers would have no effect")
}
