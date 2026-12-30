package platform

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// defaultDockerHost is where the Docker client connects without DOCKER_HOST.
const defaultDockerHost = "unix:///var/run/docker.sock"

// dockerPeerTimeout bounds the connection to Docker's socket.
const dockerPeerTimeout = 10 * time.Second

// imageHost checks that the container halvod runs in is the one of the recipe
// (SPEC-0017 D14): with the network, the cgroup tree and Docker of its host.
//
// It compares with the process behind Docker's socket, not with PID 1: in a
// PID namespace of its own PID 1 is the container's first process, so a private
// network would look like the host's, and the table of S-15 would be set in it
// and protect nothing.
type imageHost struct {
	proc, cgroups string // /proc and /sys/fs/cgroup
	// peer returns the PID of the process that listens on a Unix socket, 0 if
	// it has none in halvod's PID namespace.
	peer func(ctx context.Context, socket string) (int, error)
	// writable reports why a directory cannot be written to.
	writable func(dir string) error
}

// imageNamespaces are the namespaces halvod must share with Docker, in the order
// of the checks.
var imageNamespaces = []struct{ kind, name, fix string }{
	{"user", "user namespace", "userns_mode: host (docker run --userns host)"},
	{"net", "network namespace", "network_mode: host (docker run --network host); in a network of its own halvod would set the firewall that keeps servers away from the host where it protects nothing (S-15)"},
	{"cgroup", "cgroup namespace", "cgroup: host (docker run --cgroupns host)"},
}

// check returns the PID of the process behind Docker's socket. dockerHost is
// --docker-host or DOCKER_HOST.
func (h imageHost) check(ctx context.Context, dockerHost string) (int, error) {
	if dockerHost == "" {
		dockerHost = defaultDockerHost
	}
	socket, ok := strings.CutPrefix(dockerHost, "unix://")
	if !ok || !filepath.IsAbs(socket) {
		return 0, errors.New("the Docker image needs the Docker of its own host: DOCKER_HOST must be unset or the path of a socket (unix:///var/run/docker.sock)")
	}
	pid, err := h.peer(ctx, socket)
	if err != nil {
		return 0, fmt.Errorf("the Docker image does not reach Docker on %s: %w; bind the socket into the container (docker run -v /var/run/docker.sock:/var/run/docker.sock)", socket, err)
	}
	if pid <= 0 {
		return 0, errors.New("the container is not in the host's PID namespace; set pid: host (docker run --pid host)")
	}
	for _, ns := range imageNamespaces {
		own, err := os.Readlink(filepath.Join(h.proc, "self", "ns", ns.kind))
		if err != nil {
			return 0, fmt.Errorf("halvod cannot read its own %s: %w", ns.name, err)
		}
		docker, err := os.Readlink(filepath.Join(h.proc, strconv.Itoa(pid), "ns", ns.kind))
		if err != nil {
			return 0, fmt.Errorf("the container may not look at the processes of its host: %w; set privileged: true (docker run --privileged)", err)
		}
		if own != docker {
			return 0, fmt.Errorf("the container is not in the host's %s; set %s", ns.name, ns.fix)
		}
	}
	if err = h.checkInitialUser(); err != nil {
		return 0, err
	}
	if err = h.checkCgroups(pid); err != nil {
		return 0, fmt.Errorf("the container does not have the cgroup tree of its host below %s: %w; set privileged: true and cgroup: host (docker run --privileged --cgroupns host)", h.cgroups, err)
	}
	return pid, nil
}

// checkInitialUser refuses a user namespace, which halvod may share with a
// rootless Docker or with a Docker in an unprivileged container.
func (h imageHost) checkInitialUser() error {
	for _, file := range []string{"uid_map", "gid_map"} {
		b, err := iofs.ReadFile(os.DirFS(h.proc), "self/"+file)
		if err != nil {
			return fmt.Errorf("halvod cannot read its own user namespace: %w", err)
		}
		if !slices.Equal(strings.Fields(string(b)), []string{"0", "0", "4294967295"}) {
			return errors.New("root in this container is not root of the host, as with a rootless Docker or a Docker in an unprivileged container (LXC); use a Docker that runs as root of the host")
		}
	}
	return nil
}

// errRootless is the refusal of a Docker without root on the host (threat
// T-C13): its networks are not in the namespace of this container.
var errRootless = errors.New("this is a rootless Docker, which halvod does not support in its Docker image; use a Docker that runs as root")

// refuseRootless asks Docker itself. Its answer counts also if another process
// than dockerd is behind the socket, for example a proxy.
func refuseRootless(ctx context.Context, d idmap.DockerInfo) error {
	options, err := d.SecurityOptions(ctx)
	if err != nil {
		return fmt.Errorf("cannot read Docker's security options: %w", err)
	}
	if slices.ContainsFunc(options, func(o string) bool { return o == "name=rootless" || strings.HasPrefix(o, "name=rootless,") }) {
		return errRootless
	}
	return nil
}

// checkCgroups finds the process in the tree halvod sees, where halvod must be
// able to write.
func (h imageHost) checkCgroups(pid int) error {
	b, err := os.ReadFile(filepath.Join(h.proc, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return err
	}
	var path string
	for line := range strings.Lines(string(b)) {
		if p, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "0::"); ok {
			path = p
		}
	}
	if path == "" {
		return errors.New("no cgroup v2")
	}
	// A path that leaves the tree ("/../..") is of another cgroup namespace.
	if path != filepath.Clean(path) || !filepath.IsAbs(path) {
		return errors.New("the process of Docker is outside it")
	}
	dir := filepath.Join(h.cgroups, path)
	procs, err := os.ReadFile(filepath.Join(dir, "cgroup.procs")) //nolint:gosec // a cgroup the kernel named
	if err != nil {
		return err
	}
	if !slices.Contains(strings.Fields(string(procs)), strconv.Itoa(pid)) {
		return errors.New("the process of Docker is not in it")
	}
	return h.writable(dir)
}

// hostOfImage checks the container of the Docker image; tests replace it.
var hostOfImage = func(ctx context.Context, dockerHost string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, dockerPeerTimeout)
	defer cancel()
	return imageHost{proc: procRoot, cgroups: "/sys/fs/cgroup", peer: socketPeer, writable: writableDir}.check(ctx, dockerHost)
}

// imageDockerHost is the Docker that docker.New connects to.
func imageDockerHost(c config.Config) string { return cmp.Or(c.DockerHost, os.Getenv("DOCKER_HOST")) }

// containerRoot is the directory with the files of containerFile; tests replace
// it.
var containerRoot = "/"

// containerFile returns the file with which Docker or Podman marks a container,
// "" without one.
func containerFile() (string, error) {
	for _, name := range []string{".dockerenv", "run/.containerenv"} {
		_, err := os.Lstat(filepath.Join(containerRoot, name))
		if err == nil {
			return "/" + name, nil
		}
		if !errors.Is(err, iofs.ErrNotExist) {
			return "", fmt.Errorf("halvod cannot tell whether it runs in a container: %w", err)
		}
	}
	return "", nil
}

// requireHost refuses a container for the service of a host. Without the switch
// of the image halvod would make none of its checks, and Docker would mount the
// data of the servers without nosuid and nodev.
func requireHost(c config.Config) error {
	if c.TestHost {
		return nil
	}
	file, err := containerFile()
	if err != nil || file == "" {
		return err
	}
	return fmt.Errorf("halvod runs in a container (%s exists), but %s is not set. The Docker image of halvod sets it to %q: create the container as the operator guide describes (The node daemon in a container) and do not override the variable. If this is not a container, the file is left over from one; delete it", file, config.DeploymentKey, config.DeploymentImage)
}

// dockerProcess is the check of the image, before the daemon reads or changes
// anything: 0 for the service of a host, else a process of dockerd's
// namespaces. halvod does not start in a container that fails it.
func dockerProcess(ctx context.Context, c config.Config) (int, error) {
	if !c.ImageMode {
		if err := requireHost(c); err != nil {
			return 0, fmt.Errorf("halvod: %w", err)
		}
		if c.TestHost {
			slog.Warn("halvod takes its container for a host, which is only for tests: Docker mounts the data of the servers without the options of the image mode (nosuid, nodev)", "variable", config.DeploymentKey)
		}
		return 0, nil
	}
	pid, err := hostOfImage(ctx, imageDockerHost(c))
	if err != nil {
		return 0, fmt.Errorf("halvod: %w", err)
	}
	return pid, nil
}

// deploymentCheck is dockerProcess for the doctor.
func deploymentCheck(ctx context.Context, c config.Config) (int, doctor.Check) {
	pid, err := hostOfImage(ctx, imageDockerHost(c))
	if err != nil {
		return 0, failedDeployment(err)
	}
	return pid, doctor.Check{ID: "deployment", Status: doctor.OK, Detail: "Docker image, with the network, the cgroups and the Docker of the host"}
}

func failedDeployment(err error) doctor.Check {
	return doctor.Check{ID: "deployment", Status: doctor.Failed, Detail: err.Error(), Fix: "create the container of halvod again with the options of the recipe; halvod does not start in this one"}
}

// errImageMode ends the commands that change the service of a host. In the
// container there is neither the service nor the package, and halvod runs on
// while its data would be deleted.
var errImageMode = errors.New("refused: halvod runs in its Docker image, and this command only knows the service of a host. Nothing was changed")

// reportedDeployment is SystemInfo.deployment, which exists from NodeLink v1.13
// on (SPEC-0017 D14).
func reportedDeployment(contract string, image bool) daemonv1.DaemonDeployment {
	switch {
	case !speaks(contract, 13):
		return daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_UNSPECIFIED
	case image:
		return daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_IMAGE
	}
	return daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_NATIVE
}
