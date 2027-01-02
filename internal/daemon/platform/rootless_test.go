package platform

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/server"
)

// optionsRuntime is a Docker with these security options.
type optionsRuntime struct {
	fakeDoctorRuntime
	options []string
	kit     string // the version of RootlessKit
	err     error
}

func (r *optionsRuntime) SecurityOptions(context.Context) ([]string, error) { return r.options, r.err }
func (r *optionsRuntime) Component(context.Context, string) (string, error) { return r.kit, r.err }

// halvod refuses a rootless Docker, and one that does not say what it is. A
// name that only contains the word is not rootless.
//
// Task: TASK-0585 AC-02
func TestRootlessDockerIsRefused(t *testing.T) {
	down := errors.New("down")
	for name, tc := range map[string]struct {
		options []string
		err     error
		want    error
	}{
		"root":                     {options: []string{"name=seccomp,profile=builtin", "name=cgroupns"}},
		"userns-remap":             {options: []string{"name=seccomp,profile=builtin", "name=userns"}},
		"no options":               {},
		"another option":           {options: []string{"name=rootlessness", "profile=rootless"}},
		"rootless":                 {options: []string{"name=seccomp,profile=builtin", "name=rootless", "name=cgroupns"}, want: errRootlessDocker},
		"rootless with attributes": {options: []string{"name=rootless,driver=slirp4netns"}, want: errRootlessDocker},
		"no answer":                {err: down, want: down},
	} {
		t.Run(name, func(t *testing.T) {
			docker := &optionsRuntime{options: tc.options, err: tc.err}
			var root *rootlessDocker
			if err := root.require(t.Context(), docker); !errors.Is(err, tc.want) || (err == nil) != (tc.want == nil) {
				t.Errorf("%v, want %v", err, tc.want)
			}
			check := root.check(t.Context(), docker)
			if (check.Status == doctor.OK) != (tc.want == nil) || (check.Fix == "") != (tc.want == nil) {
				t.Errorf("%+v", check)
			}
		})
	}
}

// Both doctors fail with a rootless Docker and say what to do. The updater
// goes by the quick one, so it rolls an update back that would not start.
//
// Task: TASK-0585 AC-02
func TestDoctorReportsRootlessDocker(t *testing.T) {
	saved := openDoctorRuntime
	t.Cleanup(func() { openDoctorRuntime = saved })
	docker := &optionsRuntime{}
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return docker, nil }
	for _, args := range [][]string{nil, {"--quick"}} {
		docker.options = []string{"name=rootless"}
		check := doctorChecks(t, args...)["docker_mode"]
		if check.Status != doctor.Failed || !strings.Contains(check.Detail, "rootless") || !strings.Contains(check.Fix, "DOCKER_HOST") {
			t.Errorf("doctor %v: %+v", args, check)
		}
		docker.options = []string{"name=userns"}
		if check = doctorChecks(t, args...)["docker_mode"]; check.Status != doctor.OK || check.Detail != "" || check.Fix != "" {
			t.Errorf("doctor %v with a Docker that runs as root: %+v", args, check)
		}
	}
}

// fakeRootless is the rootless Docker of a machine.
type fakeRootless struct {
	ns       *fakeNetns
	prefixes []netip.Prefix
	err      error
	ids      error // of Mapping
	facts    rootlessFacts
}

func (f *fakeRootless) Open(context.Context) (rootlessNetns, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.ns.opened++
	return f.ns, nil
}
func (f *fakeRootless) OpenBridge(string) func(context.Context) (rootlessNetns, error) { return f.Open }
func (f *fakeRootless) Prefixes() ([]netip.Prefix, error) {
	return f.prefixes, nil
}
func (f *fakeRootless) Mapping(context.Context) (idmap.Mapping, error) {
	if f.ids != nil {
		return idmap.Mapping{}, f.ids
	}
	return idmap.Rootless("0 995 1\n1 300000 65536\n", "0 994 1\n1 300000 65536\n")
}
func (f *fakeRootless) Facts(context.Context) (rootlessFacts, error) { return f.facts, f.err }
func (f *fakeRootless) Binds() rootlessMounts                        { return nil }
func (f *fakeRootless) Dial(context.Context) (net.Conn, netnsID, error) {
	return f.ns.dial(f.err)
}

func rootlessNode(t *testing.T) (*rootlessDocker, *fakeRootless) {
	t.Helper()
	host := &fakeRootless{ns: &fakeNetns{id: netnsID{4, 7}}, prefixes: parsePrefixes("203.0.113.5/32", "172.29.0.1/32"), facts: rootlessFacts{Controllers: []string{"cpu", "memory", "pids"}, Userland: resources.UserlandDisabled, Settings: "/home/games/.config/docker/daemon.json", PortDriver: "builtin"}}
	saved := openRootless
	t.Cleanup(func() { openRootless = saved })
	openRootless = func(config.Config, bool) (rootlessHost, error) { return host, nil }
	r, err := newRootless(config.Config{DockerMode: config.DockerRootless}, true)
	if err != nil || r == nil {
		t.Fatal(r, err)
	}
	return r, host
}

// With --docker-mode rootless, halvod starts only on a rootless Docker that
// meets the conditions, and says what is wrong with another one.
//
// Task: TASK-0585 AC-02
func TestAttackRootlessModeConditions(t *testing.T) {
	unsafe := errors.New("RootlessKit runs without --disable-host-loopback")
	down := errors.New("down")
	rootless := []string{"name=rootless"}
	for name, tc := range map[string]struct {
		docker *optionsRuntime
		host   error
		ids    error
		want   error
		fix    string
	}{
		"meets them":    {docker: &optionsRuntime{options: rootless}},
		"does not":      {docker: &optionsRuntime{options: rootless}, host: unsafe, want: errRootlessUnsafe, fix: "as described"},
		"names why":     {docker: &optionsRuntime{options: rootless}, host: unsafe, want: unsafe, fix: "as described"},
		"shares IDs":    {docker: &optionsRuntime{options: rootless}, ids: idmap.ErrShared, want: idmap.ErrShared, fix: "/etc/subuid"},
		"runs as root":  {docker: &optionsRuntime{options: []string{"name=userns"}}, want: errRootDocker, fix: "HALVOD_DOCKER_HOST"},
		"does not tell": {docker: &optionsRuntime{err: down}, want: down, fix: "Docker socket"},
	} {
		t.Run(name, func(t *testing.T) {
			r, host := rootlessNode(t)
			host.err, host.ids = tc.host, tc.ids
			if err := r.require(t.Context(), tc.docker); !errors.Is(err, tc.want) || (err == nil) != (tc.want == nil) {
				t.Errorf("%v, want %v", err, tc.want)
			}
			check := r.check(t.Context(), tc.docker)
			if (check.Status == doctor.OK) != (tc.want == nil) || !strings.Contains(check.Fix, tc.fix) || (check.Fix == "") != (tc.want == nil) {
				t.Errorf("%+v", check)
			}
			if host.ns.opened != 0 {
				t.Errorf("%d namespaces stay open", host.ns.opened)
			}
		})
	}
	down = errors.New("no Linux")
	openRootless = func(config.Config, bool) (rootlessHost, error) { return nil, down }
	if r, err := newRootless(config.Config{DockerMode: config.DockerRootless}, true); r != nil || !errors.Is(err, down) {
		t.Errorf("%v, %v", r, err)
	}
	if r, err := newRootless(config.Config{DockerMode: config.DockerRoot}, true); r != nil || err != nil {
		t.Errorf("--docker-mode root: %v, %v", r, err)
	}
}

// What differs on a node with a rootless Docker: the firewall is in its
// namespace, servers have no outgoing address of their own, and a limit works
// only with the controller that systemd hands to the user of Docker.
//
// Task: TASK-0585 AC-02
func TestRootlessDifferences(t *testing.T) {
	var root *rootlessDocker
	r, host := rootlessNode(t)
	bridge := guardConfig(netip.MustParsePrefix("172.29.0.0/16"), netip.MustParsePrefix("fd48:616c:766f::/64"), 8443)
	if _, ok := root.nft(&network.Guard{Config: bridge}, t.TempDir(), slog.New(slog.DiscardHandler)).(network.ExecNFT); !ok {
		t.Error("a Docker that runs as root has the firewall of the machine")
	}
	if err := r.nft(&network.Guard{Config: bridge}, t.TempDir(), slog.New(slog.DiscardHandler)).Apply(t.Context(), guardScript); err != nil || !strings.Contains(host.ns.host, `iifname "halvo0" ip daddr 203.0.113.5/32 drop`) || strings.Contains(host.ns.host, "172.29.0.1") {
		t.Errorf("%v: %s", err, host.ns.host)
	}

	// No start before the firewall is written, nor after Docker has a new
	// namespace.
	adapter := r.adapter()
	if conn, err := adapter.Dial(t.Context()); err != nil {
		t.Error(err)
	} else {
		_ = conn.Close()
	}
	host.ns.id.Ino++
	if _, err := adapter.Dial(t.Context()); !errors.Is(err, network.ErrUnavailable) {
		t.Errorf("a new namespace: %v", err)
	}
	host.ns.id.Ino--
	if _, err := (&rootlessDocker{host: host}).adapter().Dial(t.Context()); !errors.Is(err, network.ErrUnavailable) {
		t.Errorf("without a firewall: %v", err)
	}

	next := egressRecorder{}
	if root.egress(next) != server.Egress(next) || r.egress(next) != nil {
		t.Error("only a Docker that runs as root offers egress addresses")
	}

	before := hostFacts{Controllers: []string{"cpu", "io", "memory", "pids"}, ControllersKnown: true, Burst: true, Userland: resources.UserlandEnabled}
	if f, err := root.facts(t.Context(), before); err != nil || !reflect.DeepEqual(f, before) {
		t.Errorf("%+v, %v", f, err)
	}
	io := resources.IOWeightProbe{Supported: true}
	f, err := r.facts(t.Context(), before)
	if err != nil || !slices.Equal(f.Controllers, host.facts.Controllers) || !f.Burst || f.Userland != resources.UserlandDisabled || f.DockerSettings != host.facts.Settings {
		t.Errorf("%+v, %v", f, err)
	}
	if !root.ioWeight(io, f).Supported || r.ioWeight(io, f).Supported || !r.ioWeight(io, before).Supported {
		t.Error("the IO weight needs the io controller")
	}
	host.facts.Controllers = []string{"io", "memory", "pids"}
	if f, err = r.facts(t.Context(), before); err != nil || f.Burst {
		t.Errorf("CPU burst without the cpu controller: %+v, %v", f, err)
	}
	host.err = errors.New("down")
	if f, err = r.facts(t.Context(), before); err == nil || f.ControllersKnown || f.Burst || f.Userland != resources.UserlandUnknown {
		t.Errorf("%+v, %v", f, err)
	}

	m, err := r.mapping(t.Context(), &optionsRuntime{}, config.Config{})
	if ids, herr := m.HostIDs(idmap.IDs{UID: 988, GID: 988}); err != nil || herr != nil || ids != (idmap.IDs{UID: 300987, GID: 300987}) {
		t.Errorf("%v, %v, %v", ids, err, herr)
	}

	for contract, want := range map[string]daemonv1.DockerMode{"1.12": daemonv1.DockerMode_DOCKER_MODE_UNSPECIFIED, "1.13": daemonv1.DockerMode_DOCKER_MODE_ROOTLESS} {
		s := &daemonv1.SystemInfo{}
		if r.system(contract, s); s.GetDockerMode() != want {
			t.Errorf("NodeLink %s: %v", contract, s.GetDockerMode())
		}
	}
	s := &daemonv1.SystemInfo{}
	if root.system("1.13", s); s.GetDockerMode() != daemonv1.DockerMode_DOCKER_MODE_ROOT {
		t.Error(s.GetDockerMode())
	}
}

// swappedDocker is a Docker with the bridge of the servers.
type swappedDocker struct {
	optionsRuntime
	created, disconnected int
}

func (d *swappedDocker) Network(context.Context, string) (*network.NetworkInfo, error) {
	return nil, nil
}
func (d *swappedDocker) CreateNetwork(context.Context, string, network.Config) error {
	d.created++
	return errors.New("not in this test")
}
func (d *swappedDocker) Subnets(context.Context, string) ([]netip.Prefix, error) { return nil, nil }
func (*swappedDocker) LocalNetworks(context.Context) ([]network.LocalNetwork, error) {
	return nil, nil
}
func (d *swappedDocker) Disconnect(context.Context, string) (int, error) {
	d.disconnected++
	return 1, nil
}
func (d *swappedDocker) RemoveNetwork(context.Context, string) error {
	d.created++ // a change as well
	return errors.New("not in this test")
}

// Every check of the firewall looks at the kind of Docker again. Another one
// than at the start cuts the servers off, and halvod changes nothing in it.
//
// Task: TASK-0585 AC-02
func TestAttackDockerModeChanges(t *testing.T) {
	r, _ := rootlessNode(t)
	var root *rootlessDocker
	bridge := guardConfig(netip.MustParsePrefix("172.29.0.0/16"), netip.MustParsePrefix("fd48:616c:766f::/64"), 8443)
	for name, tc := range map[string]struct {
		r       *rootlessDocker
		options []string
		want    error
	}{
		"rootless instead of root": {root, []string{"name=rootless"}, errRootlessDocker},
		"root instead of rootless": {r, []string{"name=userns"}, errRootDocker},
	} {
		docker := &swappedDocker{optionsRuntime: optionsRuntime{options: tc.options}}
		guard := tc.r.guard(docker, bridge, t.TempDir(), slog.New(slog.DiscardHandler))
		if err := guard.Mode(t.Context()); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
		guard.Tick(t.Context(), false)
		if docker.disconnected != 1 || docker.created != 0 || guard.Require() == nil {
			t.Errorf("%s: %d times disconnected, %d networks created, Require() = %v", name, docker.disconnected, docker.created, guard.Require())
		}
	}
}

// networkDocker is a rootless Docker that makes the network it is told to.
type networkDocker struct {
	optionsRuntime
	network *settingsDocker
}

func (d *networkDocker) Network(ctx context.Context, name string) (*network.NetworkInfo, error) {
	if d.network == nil {
		return nil, nil
	}
	return d.network.Network(ctx, name)
}
func (d *networkDocker) CreateNetwork(_ context.Context, _ string, c network.Config) error {
	d.network = &settingsDocker{config: c}
	return nil
}
func (d *networkDocker) RemoveNetwork(context.Context, string) error { d.network = nil; return nil }
func (d *networkDocker) Subnets(context.Context, string) ([]netip.Prefix, error) {
	return nil, nil
}
func (*networkDocker) LocalNetworks(context.Context) ([]network.LocalNetwork, error) {
	return nil, nil
}
func (d *networkDocker) Disconnect(context.Context, string) (int, error) { return 0, nil }

// listedNetns lists the table of the Guard as nft does.
type listedNetns struct{ *fakeNetns }

func (n listedNetns) List(ctx context.Context) ([]byte, error) {
	var nft settingsNFT
	err := nft.Apply(ctx, n.halvo)
	return nft.data, err
}

// The rules follow the subnets that halvod chose. The VPN that has the default
// ones is a network of this machine like any other: servers do not reach it, as
// they would if the rules took the default for the bridge of the servers.
//
// Task: TASK-0585 AC-02, TASK-0710 AC-05
func TestAttackRootlessFirewallWithChosenSubnets(t *testing.T) {
	r, host := rootlessNode(t)
	host.prefixes = parsePrefixes("203.0.113.5/32", "172.28.0.0/14", "172.28.0.1/32", network.DefaultIPv6)
	docker := &networkDocker{optionsRuntime: optionsRuntime{options: []string{"name=rootless"}}}
	var log strings.Builder
	guard := r.guard(docker, guardConfig(netip.MustParsePrefix(network.DefaultIPv4), netip.MustParsePrefix(network.DefaultIPv6), 8443), t.TempDir(), slog.New(slog.NewTextHandler(&log, nil)))
	guard.ChooseIPv4, guard.ChooseIPv6, guard.PanelKnown = true, true, true
	guard.Routes = func(string) ([]netip.Prefix, error) {
		return parsePrefixes("172.28.0.0/14", network.DefaultIPv6), nil
	}
	guard.NFT.(*rootlessNFT).Open = func(context.Context) (rootlessNetns, error) { host.ns.opened++; return listedNetns{host.ns}, nil }
	if _, quarantined, err := guard.Start(t.Context(), ""); err != nil || quarantined {
		t.Fatalf("quarantined %t: %v\n%s", quarantined, err, log.String())
	}
	if ipv4, ipv6 := guard.Subnets(); ipv4.String() != "172.16.208.0/20" || ipv6.String() != "fd48:616c:766f:1::/64" {
		t.Fatalf("the network has %s and %s", ipv4, ipv6)
	}
	for _, drop := range []string{"ip daddr 172.28.0.0/14", "ip daddr 172.28.0.1/32", "ip6 daddr " + network.DefaultIPv6, "ip daddr 203.0.113.5/32"} {
		if !strings.Contains(host.ns.host, `iifname "halvo0" `+drop+" drop\n") {
			t.Errorf("servers reach %s:\n%s", drop, host.ns.host)
		}
	}

	// A later network of this machine around the chosen subnet is the one that the
	// operator hears of, and it does not cut the servers off from each other.
	if strings.Contains(log.String(), "servers can reach these networks") {
		t.Error(log.String())
	}
	host.prefixes = append(host.prefixes, netip.MustParsePrefix("172.16.0.0/16"))
	guard.Tick(t.Context(), false)
	if strings.Contains(host.ns.host, "172.16.") || !strings.Contains(log.String(), "servers can reach these networks") || !strings.Contains(log.String(), "172.16.0.0/16") || guard.Require() != nil {
		t.Errorf("Require() = %v\n%s\n%s", guard.Require(), host.ns.host, log.String())
	}
}

// halvod looks for the bridge where the containers are: with a rootless Docker it
// is never in the network namespace of halvod.
//
// Task: TASK-0585 AC-02
func TestGuardLooksForTheBridge(t *testing.T) {
	var root *rootlessDocker
	r, _ := rootlessNode(t)
	docker := &networkDocker{}
	if g := root.guard(docker, network.Config{}, t.TempDir(), slog.New(slog.DiscardHandler)); g.Interface == nil {
		t.Error("with a Docker that runs as root halvod does not look for the bridge")
	}
	if g := r.guard(docker, network.Config{}, t.TempDir(), slog.New(slog.DiscardHandler)); g.Interface != nil {
		t.Error("with a rootless Docker halvod looks for the bridge in its own network namespace")
	}
}

// halvod doctor warns when the servers see one address for all players.
//
// Task: TASK-0585 AC-02
func TestDoctorRootlessClientAddresses(t *testing.T) {
	var root *rootlessDocker
	if check, ok := root.clientAddressCheck(t.Context(), &optionsRuntime{}); ok {
		t.Errorf("a Docker that runs as root: %+v", check)
	}
	for name, tc := range map[string]struct {
		kit      string
		driver   string
		userland resources.Userland
		err      error
		fix      string // "" is ok
	}{
		"builtin of RootlessKit 3": {kit: "3.0.2", driver: "builtin", userland: resources.UserlandDisabled},
		"slirp4netns":              {kit: "2.3.4", driver: "slirp4netns", userland: resources.UserlandEnabled},
		"RootlessKit 2":            {kit: "2.3.4", driver: "builtin", userland: resources.UserlandDisabled, fix: "docker-ce-rootless-extras"},
		"unknown version":          {driver: "builtin", userland: resources.UserlandDisabled, fix: "docker-ce-rootless-extras"},
		"userland proxy":           {kit: "v3.1.0", driver: "builtin", userland: resources.UserlandEnabled, fix: "/home/games/.config/docker/daemon.json"},
		"unknown proxy":            {kit: "3.1.0", driver: "builtin", userland: resources.UserlandUnknown, fix: "/home/games/.config/docker/daemon.json"},
		"Docker down":              {driver: "builtin", err: errors.New("down"), fix: "halvod doctor"},
	} {
		t.Run(name, func(t *testing.T) {
			r, host := rootlessNode(t)
			host.facts.PortDriver, host.facts.Userland = tc.driver, tc.userland
			check, ok := r.clientAddressCheck(t.Context(), &optionsRuntime{kit: tc.kit, err: tc.err})
			if want := map[bool]string{true: doctor.OK, false: doctor.Warning}[tc.fix == ""]; !ok || check.Status != want || !strings.Contains(check.Fix, tc.fix) {
				t.Errorf("%+v", check)
			}
		})
	}
}

// The doctors look at the rootless Docker that halvod is set up for.
//
// Task: TASK-0585 AC-02
func TestDoctorRootlessMode(t *testing.T) {
	_, host := rootlessNode(t)
	saved := openDoctorRuntime
	t.Cleanup(func() { openDoctorRuntime = saved })
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) {
		return &optionsRuntime{options: []string{"name=rootless"}, kit: "3.0.0"}, nil
	}
	for _, args := range [][]string{nil, {"--quick"}} {
		args = append(args, "--docker-mode=rootless", "--docker-host=unix:///run/user/995/docker.sock")
		host.err = nil
		if check := doctorChecks(t, args...)["docker_mode"]; check.Status != doctor.OK || check.Detail == "" {
			t.Errorf("%+v", check)
		}
		host.err = errors.New("RootlessKit runs without --disable-host-loopback")
		if check := doctorChecks(t, args...)["docker_mode"]; check.Status != doctor.Failed || !strings.Contains(check.Detail, "--disable-host-loopback") {
			t.Errorf("%+v", check)
		}
	}
}

// The limits of servers work only below the user manager, to which systemd
// hands the controllers.
//
// Task: TASK-0585 AC-02
func TestRootlessDelegatedCgroup(t *testing.T) {
	const slice = "user.slice/user-995.slice/user@995.service"
	for file, want := range map[string]string{
		"0::/" + slice + "/app.slice/docker.service\n":            slice,
		"0::/" + slice + "\n":                                     slice,
		"1:name=systemd:/x\n0::/" + slice + "/a\n":                slice,
		"0::/user.slice/user-995.slice/session-3.scope\n":         "",
		"0::/user.slice/user@996.service/app.slice\n":             "",
		"0::/" + slice + "/../../../system.slice\n":               "",
		"4:cpu:/user.slice/user-995.slice/user@995.service/app\n": "",
		"": "",
	} {
		if got, err := delegatedCgroup(file, 995); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", file, got, err)
		}
	}
}
