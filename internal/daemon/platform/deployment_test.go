package platform

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/mounts"
	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// The tests may run in a container themselves. Those of requireHost have a root
// of their own.
func init() { containerRoot = "/halvo-tests-are-no-container" }

// fakeImageHost is a container of the recipe: halvod and the process 77 behind
// Docker's socket share their namespaces, and 77 is in the visible cgroup tree.
func fakeImageHost(t *testing.T) imageHost {
	t.Helper()
	root := t.TempDir()
	h := imageHost{proc: filepath.Join(root, "proc"), cgroups: filepath.Join(root, "cgroup"),
		peer:     func(context.Context, string) (int, error) { return 77, nil },
		writable: func(string) error { return nil }}
	for _, process := range []string{"self", "77"} {
		for _, ns := range imageNamespaces {
			linkNamespace(t, h, process, ns.kind, ns.kind+":[1]")
		}
	}
	for _, file := range []string{"uid_map", "gid_map"} {
		put(t, filepath.Join(h.proc, "self", file), "         0          0 4294967295\n")
	}
	put(t, filepath.Join(h.proc, "77", "cgroup"), "0::/system.slice/docker.service\n")
	put(t, filepath.Join(h.cgroups, "system.slice", "docker.service", "cgroup.procs"), "12\n77\n")
	return h
}

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(content), 0o600)); err != nil {
		t.Fatal(err)
	}
}

func linkNamespace(t *testing.T, h imageHost, process, kind, target string) {
	t.Helper()
	path := filepath.Join(h.proc, process, "ns", kind)
	_ = os.Remove(path)
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.Symlink(target, path)); err != nil {
		t.Fatal(err)
	}
}

// Every way in which the container can differ from the recipe is refused with
// the option that is missing. The containers themselves are in
// TestRootImageRefusesTheWrongContainer.
//
// Task: TASK-0584 AC-01
// AC: SPEC-0017 AC-09 (D14)
func TestImageHostChecks(t *testing.T) {
	const socket = "unix:///run/docker.sock"
	for name, tc := range map[string]struct {
		dockerHost string
		change     func(t *testing.T, h *imageHost)
		want       string // "" is accepted
	}{
		"the recipe":             {},
		"another path of Docker": {dockerHost: socket},
		"Docker over TCP":        {dockerHost: "tcp://127.0.0.1:2375", want: "DOCKER_HOST must be unset"},
		"Docker over SSH":        {dockerHost: "ssh://root@192.0.2.1", want: "DOCKER_HOST must be unset"},
		"a relative socket":      {dockerHost: "unix://docker.sock", want: "DOCKER_HOST must be unset"},
		"no Docker": {want: "does not reach Docker on /var/run/docker.sock: gone", change: func(_ *testing.T, h *imageHost) {
			h.peer = func(context.Context, string) (int, error) { return 0, errors.New("gone") }
		}},
		"its own PID namespace": {want: "set pid: host", change: func(_ *testing.T, h *imageHost) {
			h.peer = func(context.Context, string) (int, error) { return 0, nil }
		}},
		"its own user namespace": {want: "set userns_mode: host", change: func(t *testing.T, h *imageHost) { linkNamespace(t, *h, "self", "user", "user:[2]") }},
		"its own network":        {want: "set network_mode: host", change: func(t *testing.T, h *imageHost) { linkNamespace(t, *h, "self", "net", "net:[2]") }},
		"its own cgroup namespace": {want: "set cgroup: host", change: func(t *testing.T, h *imageHost) {
			linkNamespace(t, *h, "self", "cgroup", "cgroup:[2]")
		}},
		"namespaces it may not read": {want: "set privileged: true", change: func(t *testing.T, h *imageHost) {
			if err := os.Remove(filepath.Join(h.proc, "77", "ns", "user")); err != nil {
				t.Fatal(err)
			}
		}},
		// halvod shares the namespaces of a rootless Docker, or of a proxy of the
		// socket that runs without root.
		"the user namespace of a rootless Docker": {want: "not root of the host", change: func(t *testing.T, h *imageHost) {
			put(t, filepath.Join(h.proc, "self", "uid_map"), "0 1000 1\n1 100000 65536\n")
		}},
		"groups of a rootless Docker": {want: "not root of the host", change: func(t *testing.T, h *imageHost) {
			put(t, filepath.Join(h.proc, "self", "gid_map"), "0 1000 4294967295\n")
		}},
		"a part of the users": {want: "not root of the host", change: func(t *testing.T, h *imageHost) {
			put(t, filepath.Join(h.proc, "self", "uid_map"), "0 0 65536\n")
		}},
		"no map of the users": {want: "cannot read its own user namespace", change: func(t *testing.T, h *imageHost) {
			if err := os.Remove(filepath.Join(h.proc, "self", "uid_map")); err != nil {
				t.Fatal(err)
			}
		}},
		"cgroup v1": {want: "no cgroup v2", change: func(t *testing.T, h *imageHost) {
			put(t, filepath.Join(h.proc, "77", "cgroup"), "4:memory:/system.slice/docker.service\n")
		}},
		"a process outside the tree": {want: "is outside it", change: func(t *testing.T, h *imageHost) {
			put(t, filepath.Join(h.proc, "77", "cgroup"), "0::/../../init.scope\n")
		}},
		"another tree": {want: "the process of Docker is not in it", change: func(t *testing.T, h *imageHost) {
			put(t, filepath.Join(h.cgroups, "system.slice", "docker.service", "cgroup.procs"), "7\n177\n")
		}},
		"no tree": {want: "does not have the cgroup tree", change: func(_ *testing.T, h *imageHost) { h.cgroups += "-missing" }},
		"a tree it cannot write to": {want: "read-only file system", change: func(_ *testing.T, h *imageHost) {
			h.writable = func(string) error { return errors.New("read-only file system") }
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := fakeImageHost(t)
			asked, peer := "", h.peer
			if tc.change != nil {
				tc.change(t, &h)
				peer = h.peer
			}
			h.peer = func(ctx context.Context, path string) (int, error) { asked = path; return peer(ctx, path) }
			pid, err := h.check(t.Context(), tc.dockerHost)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) || pid != 0 {
					t.Fatalf("pid %d, %v; want %q", pid, err, tc.want)
				}
				return
			}
			want := strings.TrimPrefix(tc.dockerHost, "unix://")
			if want == "" {
				want = "/var/run/docker.sock"
			}
			if err != nil || pid != 77 || asked != want {
				t.Fatalf("pid %d of %q, %v", pid, asked, err)
			}
		})
	}
}

// replaceHostOfImage makes the container of the image look right (nil) or wrong,
// and counts the checks.
func replaceHostOfImage(t *testing.T, pid int, err error) *int {
	t.Helper()
	saved, calls := hostOfImage, 0
	t.Cleanup(func() { hostOfImage = saved })
	hostOfImage = func(context.Context) (int, error) { calls++; return pid, err }
	return &calls
}

// In the image a failed check ends halvod with its text, before the state
// directory is touched and never as the service of a host; that one is not
// checked.
//
// Task: TASK-0584 AC-01
// AC: SPEC-0017 AC-09 (D14)
func TestRunInTheWrongContainer(t *testing.T) {
	wrong := errors.New("set network_mode: host")
	calls := replaceHostOfImage(t, 0, wrong)
	state := filepath.Join(t.TempDir(), "state")
	c := config.Config{StateDir: state, ImageMode: true}
	if err := Run(t.Context(), c); !errors.Is(err, wrong) || err.Error() != "halvod: set network_mode: host" {
		t.Fatalf("image: %v", err)
	}
	if _, err := os.Lstat(state); !errors.Is(err, os.ErrNotExist) || *calls != 1 {
		t.Fatalf("state directory %v, %d checks", err, *calls)
	}
	c.ImageMode = false
	if err := Run(t.Context(), c); err == nil || errors.Is(err, wrong) || *calls != 1 {
		t.Fatalf("service of a host: %v, %d checks", err, *calls)
	}
}

// Without the switch of the image halvod would take its container for the host:
// no checks, and the data of the servers without nosuid and nodev. It does not
// start there, and the doctor says why. The value for tests has to be explicit
// and is logged at every start.
//
// Task: TASK-0584 AC-01
// SPEC-0017 D14
func TestAttackServiceInAContainer(t *testing.T) {
	calls := replaceHostOfImage(t, 0, errors.New("the checks of the image"))
	savedRoot, savedLog := containerRoot, slog.Default()
	t.Cleanup(func() { containerRoot = savedRoot; slog.SetDefault(savedLog) })
	var logged bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	const warning = "without the options of the image mode"
	for _, tc := range []struct{ name, file, want string }{
		{"a host", "", ""},
		{"Docker", ".dockerenv", "halvod runs in a container (/.dockerenv exists)"},
		{"Podman", "run/.containerenv", "halvod runs in a container (/run/.containerenv exists)"},
		{"unknown", "run", "halvod cannot tell whether it runs in a container"}, // a file, not a directory
	} {
		t.Run(tc.name, func(t *testing.T) {
			containerRoot = t.TempDir()
			if tc.file != "" {
				put(t, filepath.Join(containerRoot, tc.file), "")
			}
			c, err := config.Parse([]string{"doctor", "--json", "--state-dir", filepath.Join(t.TempDir(), "state")})
			if err != nil {
				t.Fatal(err)
			}
			logged.Reset()
			err = Run(t.Context(), c)
			if tc.want == "" {
				if err == nil || !errors.Is(err, os.ErrNotExist) { // the next step: no state directory
					t.Errorf("start: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) || errors.Is(err, os.ErrNotExist) {
				t.Errorf("start: %v", err)
			}
			if tc.file != "" && tc.file != "run" && !strings.Contains(err.Error(), config.DeploymentKey+" is not set. The Docker image of halvod sets it to \"image\"") {
				t.Errorf("the refusal does not name the way to start the image: %v", err)
			}
			if strings.Contains(err.Error(), config.DeploymentTestHost) {
				t.Errorf("the refusal names the value for tests: %v", err)
			}
			if check, ok := runDoctor(t, c)["deployment"]; ok != (tc.want != "") || ok && (check.Status != doctor.Failed || !strings.Contains(check.Detail, tc.want)) {
				t.Errorf("doctor: %+v", check)
			}
			if strings.Contains(logged.String(), warning) {
				t.Errorf("warned about a host: %s", logged.String())
			}
			// In a test the container stands for the host.
			c.TestHost = true
			if err = Run(t.Context(), c); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a test: %v", err)
			}
			if strings.Count(logged.String(), warning) != 1 || !strings.Contains(logged.String(), "level=WARN") {
				t.Errorf("a test, logged: %s", logged.String())
			}
			if check, ok := runDoctor(t, c)["deployment"]; ok {
				t.Errorf("a test, doctor: %+v", check)
			}
			// The image has its own checks.
			c.TestHost, c.ImageMode = false, true
			*calls = 0
			if err = Run(t.Context(), c); err == nil || err.Error() != "halvod: the checks of the image" || *calls != 1 {
				t.Errorf("image: %v, %d checks", err, *calls)
			}
		})
	}
}

// Task: TASK-0584 AC-02
// SPEC-0017 D14
func TestReportedDeployment(t *testing.T) {
	for _, tc := range []struct {
		contract string
		image    bool
		want     daemonv1.DaemonDeployment
	}{
		{"v1.13", false, daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_NATIVE},
		{"v1.13", true, daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_IMAGE},
		{"v1.14", true, daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_IMAGE},
		{"v1.12", false, daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_UNSPECIFIED},
		{"v1.12", true, daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_UNSPECIFIED},
	} {
		if got := reportedDeployment(tc.contract, tc.image); got != tc.want {
			t.Errorf("%s, image %v: %v", tc.contract, tc.image, got)
		}
	}
}

// securityOptions is a Docker with these security options.
type securityOptions struct {
	idmap.DockerInfo
	options []string
	err     error
}

func (s securityOptions) SecurityOptions(context.Context) ([]string, error) {
	return s.options, s.err
}

// A rootless Docker is refused also if halvod is not in its user namespace, for
// example behind a proxy of the socket (threat T-C13).
//
// Task: TASK-0584 AC-01
// SPEC-0017 D14
func TestAttackRootlessDockerIsRefused(t *testing.T) {
	for _, options := range [][]string{{"name=rootless"}, {"name=seccomp,profile=builtin", "name=rootless", "name=cgroupns"}, {"name=rootless,x=y"}} {
		if err := refuseRootless(t.Context(), securityOptions{options: options}); !errors.Is(err, errRootless) {
			t.Errorf("%v: %v", options, err)
		}
	}
	if err := refuseRootless(t.Context(), securityOptions{options: []string{"name=apparmor", "name=seccomp,profile=rootless", "name=userns"}}); err != nil {
		t.Errorf("a Docker with root: %v", err)
	}
	gone := errors.New("gone")
	if err := refuseRootless(t.Context(), securityOptions{err: gone}); !errors.Is(err, gone) {
		t.Errorf("no answer: %v", err)
	}
}

// Each directory with mounts needs its own direction between the container and
// the host: Docker must see the mounts halvod makes, and halvod the disks that
// are mounted later. The kernel's side is TestRootSharedStaging and
// TestRootHostMountsArrive.
//
// Task: TASK-0584 AC-01, AC-03
// SPEC-0017 D14
func TestImageDirs(t *testing.T) {
	c := config.Config{ImageMode: true, ServersDir: "/srv/servers", BackupsDir: "/srv/backups", MountStagingDir: "/run/halvo/mounts"}
	roots := c
	roots.MountRoots = []string{"/srv/a", "/srv/b"}
	// views answers like the kernel for directories with these propagations; the
	// others are bound with rshared.
	views := func(bound map[string]string) hostViews {
		return hostViews{
			shared: func(dir string) error {
				if bound[dir] != "" {
					return mounts.ErrNotShared
				}
				return nil
			},
			receives: func(dir string) error {
				if bound[dir] == "private" {
					return mounts.ErrNotReceived
				}
				return nil
			},
		}
	}
	for name, tc := range map[string]struct {
		c           config.Config
		dir, bound  string
		flag, needs string // "" is accepted
	}{
		"the recipe":                       {c: roots},
		"private servers":                  {c, "/srv/servers", "private", "--servers-dir", "rshared"},
		"servers with rslave":              {c, "/srv/servers", "rslave", "--servers-dir", "rshared"},
		"private backups":                  {c, "/srv/backups", "private", "--backups-dir", "rslave"},
		"backups with rslave":              {c: c, dir: "/srv/backups", bound: "rslave"},
		"private staging":                  {roots, "/run/halvo/mounts", "private", "--mount-staging-dir", "rshared"},
		"staging with rslave":              {roots, "/run/halvo/mounts", "rslave", "--mount-staging-dir", "rshared"},
		"private staging without roots":    {c: c, dir: "/run/halvo/mounts", bound: "private"},
		"a private mount root":             {roots, "/srv/b", "private", "--mount-root", "rslave"},
		"a mount root with rslave":         {c: roots, dir: "/srv/a", bound: "rslave"},
		"a private directory halvod lacks": {c: c, dir: "/srv/b", bound: "private"},
	} {
		t.Run(name, func(t *testing.T) {
			v := views(map[string]string{tc.dir: tc.bound})
			fix, err := imageDirs(tc.c, v)
			check := imageDirsCheck(tc.c, v)
			if tc.needs == "" {
				if err != nil || fix != "" || check.Status != doctor.OK || check.ID != "mount_namespace" {
					t.Fatalf("%q, %v, %+v", fix, err, check)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), tc.flag+" "+tc.dir+": ") || !strings.Contains(fix, "docker run -v "+tc.dir+":"+tc.dir+":"+tc.needs+")") {
				t.Fatalf("%q, %v", fix, err)
			}
			if check.Status != doctor.Failed || check.Detail != err.Error() || check.Fix != fix {
				t.Fatalf("doctor: %+v", check)
			}
		})
	}
	// The service of a host is not checked.
	if err := requireImageDirs(config.Config{ServersDir: "/missing", BackupsDir: "/missing"}, 0); err != nil {
		t.Fatal(err)
	}
}

// The doctor in the image names the missing option of the container and looks
// for the directories the image shares with the host instead of the host's mount
// namespace.
//
// Task: TASK-0584 AC-01, AC-03
func TestDoctorInTheImage(t *testing.T) {
	replaceHostOfImage(t, 0, errors.New("set pid: host"))
	if _, check := deploymentCheck(t.Context()); check.Status != doctor.Failed || check.Detail != "set pid: host" || check.Fix == "" {
		t.Errorf("wrong container: %+v", check)
	}
	replaceHostOfImage(t, 77, nil)
	if pid, check := deploymentCheck(t.Context()); pid != 77 || check.Status != doctor.OK || check.ID != "deployment" {
		t.Errorf("the recipe: %d, %+v", pid, check)
	}

	saved := openDoctorRuntime
	t.Cleanup(func() { openDoctorRuntime = saved })
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return nil, errors.New("no Docker") }
	replaceHostOfImage(t, 0, errors.New("set pid: host"))
	for _, image := range []bool{false, true} {
		c, err := config.Parse([]string{"doctor", "--json", "--state-dir", t.TempDir(), "--mount-root", "/srv/halvo/mounts"})
		if err != nil {
			t.Fatal(err)
		}
		c.ImageMode = image
		checks := runDoctor(t, c)
		if check, ok := checks["deployment"]; ok != image || image && check.Status != doctor.Failed {
			t.Errorf("image %v: deployment %+v", image, check)
		}
		if check := checks["mount_namespace"]; image && (check.Status != doctor.Failed || !strings.Contains(check.Detail, "deployment check failed")) {
			t.Errorf("image: mount_namespace %+v", check)
		}
	}
	// The container fits its Docker, but that one has no root.
	replaceHostOfImage(t, os.Getpid(), nil)
	for _, rootless := range []bool{false, true} {
		openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) {
			return &fakeDoctorRuntime{rootless: rootless}, nil
		}
		c, err := config.Parse([]string{"doctor", "--json", "--state-dir", t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		c.ImageMode = true
		if check := runDoctor(t, c)["deployment"]; (check.Status == doctor.Failed) != rootless || rootless && !strings.Contains(check.Detail, "rootless Docker") {
			t.Errorf("rootless %v: %+v", rootless, check)
		}
	}
}

// The commands that change the service of a host end in the image before
// anything is stopped or deleted: the container runs on, and a purge would take
// its data away while it does.
//
// Task: TASK-0584 AC-01
// AC: SPEC-0017 AC-09 (D14)
func TestAttackImageRefusesTheCommandsOfTheService(t *testing.T) {
	c, base := purgeHost(t)
	c.ImageMode = true
	var log []string
	sys, containers := &loggedSystem{log: &log}, loggedContainers(&log)
	mounted := &fakeMounts{log: &log, points: []string{filepath.Join(realBase(t, base), "servers", "srv_a")}}
	// The command follows symlinks before it uninstalls. In the image it does
	// not get that far, so it does not speak of a disk to mount.
	link := filepath.Join(base, "link")
	if err := os.Symlink(filepath.Join(base, "missing"), link); err != nil {
		t.Fatal(err)
	}
	for _, purge := range []bool{false, true} {
		c.Purge = purge
		var out bytes.Buffer
		o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: sys, Containers: containers, PanelInstalled: noPanel,
			EnvFile: filepath.Join(base, "halvod.env"), TLSDir: filepath.Join(base, "tls")}
		mounted.attach(&o)
		if code := Uninstall(t.Context(), o); code != 1 || !strings.Contains(out.String(), "Nothing was changed") || !strings.Contains(out.String(), "Remove the node") {
			t.Errorf("purge %v: exit %d, %s", purge, code, out.String())
		}
		refusal, linked := out.String(), c
		linked.BackupsDir = link
		out.Reset()
		if code := UninstallDirs(t.Context(), linked, strings.NewReader("purge\n"), &out); code != 1 || out.String() != refusal {
			t.Errorf("the command, purge %v: exit %d, %s", purge, code, out.String())
		}
	}
	if err := UpdateApply(t.Context(), c); !errors.Is(err, errImageMode) {
		t.Errorf("update apply: %v", err)
	}
	c.DockerConfig = filepath.Join(base, "daemon.json")
	for _, fresh := range []bool{false, true} {
		c.FreshInstall = fresh
		var out bytes.Buffer
		if code := SetupDocker(c, &out); code != 1 || !strings.HasPrefix(out.String(), errImageMode.Error()) {
			t.Errorf("setup-docker, fresh %v: exit %d, %s", fresh, code, out.String())
		}
		if _, err := os.Lstat(c.DockerConfig); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("setup-docker, fresh %v, wrote the file: %v", fresh, err)
		}
	}
	if len(sys.calls) != 0 || len(containers.removed) != 0 || len(log) != 0 {
		t.Errorf("changed the host: %q, %q, %q", sys.calls, containers.removed, log)
	}
	for _, kept := range []string{"state/node.key", "state/daemon.db", "servers", "backups"} {
		if _, err := os.Lstat(filepath.Join(base, kept)); err != nil {
			t.Error(err)
		}
	}
}

// The facts of the host come from its root directory. Without the process that
// has it they are unknown, not those of the container.
//
// Task: TASK-0584 AC-02
// SPEC-0017 D14
func TestHostRootOfTheImage(t *testing.T) {
	if native, image, unknown := hostRoot(false, 0), hostRoot(true, 77), hostRoot(true, 0); native != "/" || image != "/proc/77/root" || unknown != "" {
		t.Errorf("%q, %q, %q", native, image, unknown)
	}
	dir := t.TempDir()
	if own := separate(dir, dir); own == nil || *own {
		t.Errorf("a directory and itself: %v", own)
	}
	if own := separate("", dir); own != nil {
		t.Errorf("without the host's root: %v", *own)
	}
	if h := gatherHost("", dir, dir); h.DockerRootSeparate != nil || h.ServersDirSeparate != nil {
		t.Errorf("without the host's root: %+v", h)
	}
	if h := gatherHost(dir, dir, dir); h.DockerRootSeparate == nil || *h.DockerRootSeparate || h.ServersDirSeparate == nil || *h.ServersDirSeparate {
		t.Errorf("on the disk of the host's root: %+v", h)
	}
}
