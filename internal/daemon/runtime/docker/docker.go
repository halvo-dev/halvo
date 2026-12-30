// Package docker is the only package that imports Docker API types.
package docker

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/containerd/errdefs"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	daemonnetwork "github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/cgroup"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/mounttarget"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

type Config struct {
	// Host is the address of Docker; "" is DOCKER_HOST or the default socket.
	Host string
	// Rootless is set for a Docker that does not run as root.
	Rootless   Rootless
	UID, GID   uint
	Policy     runtime.Policy
	LogMaxSize string
	LogMaxFile int
	// Timezone is TZ of server containers, the validated --timezone or
	// host zone (SPEC-0014 D8); "" is UTC.
	Timezone string
	// Values replaces the three above for every new container; nil keeps them.
	Values func() ContainerValues
	// Identity is the account files and machine IDs mounted read-only into
	// server containers (D9); nil mounts none (unit tests).
	Identity Identity
	// NodeSettings reads the durable defaults for each new game container.
	NodeSettings func(context.Context) (*daemonv1.NodeSettings, error)
}

// Identity is internal/daemon/accounts.Files.
type Identity interface {
	// Accounts are the host paths of the passwd and group files.
	Accounts() (passwd, group string)
	// MachineID is the host path of the server's machine-ID file.
	MachineID(serverID string) (string, error)
}

// networkName is the Halvo bridge (SPEC-0002 D14).
const networkName = "halvo"

type Runtime struct {
	client  *client.Client
	config  Config
	RootDir string
	// ServerVersion is the Docker version reported at startup (D47).
	ServerVersion string
	// CgroupDriver is Docker's cgroup driver, "systemd" or "cgroupfs".
	CgroupDriver            string
	swapAccountingSupported bool
	// sealCgroup and ownCgroup are cgroup.Seal and cgroup.Own; tests replace
	// them.
	sealCgroup  func(ctx context.Context, pid int, containerID string) error
	ownCgroup   func(ctx context.Context, pid int, containerID string) error
	sealWarning sync.Once
	// sealLeft has room for one value.
	sealLeft chan struct{}
	// kernelOOM finds the kernel's OOM-kill record of a container (D19,
	// TASK-0227); nil consults only Docker's OOMKilled.
	kernelOOM func(id string, started time.Time) oomVerdict
	images    imageGate
	looked    lookedUp
}

func New(ctx context.Context, cfg Config) (*Runtime, error) {
	if cfg.UID == 0 || cfg.GID == 0 || cfg.LogMaxSize == "" || cfg.LogMaxFile < 1 {
		return nil, errors.New("docker: invalid local policy")
	}
	options := []client.Opt{client.FromEnv}
	if cfg.Host != "" {
		options = append(options, client.WithHost(cfg.Host))
	}
	c, err := client.New(options...)
	if err != nil {
		return nil, err
	}
	info, err := c.Info(ctx, client.InfoOptions{})
	if err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("docker: Docker must be available: %w", err)
	}
	if info.Info.CgroupVersion != "2" {
		_ = c.Close()
		return nil, errors.New("docker: cgroup v2 required; switch the host to the unified hierarchy")
	}
	return &Runtime{client: c, config: cfg, RootDir: info.Info.DockerRootDir, ServerVersion: info.Info.ServerVersion, CgroupDriver: info.Info.CgroupDriver, swapAccountingSupported: info.Info.SwapLimit, kernelOOM: kernelOOM, sealCgroup: cgroup.Seal, ownCgroup: cgroup.Own, sealLeft: make(chan struct{}, 1)}, nil
}

func (r *Runtime) Close() error { return r.client.Close() }

// SwapAccountingSupported reports the capability returned by Docker at
// startup, independently of whether the host has configured swap space.
func (r *Runtime) SwapAccountingSupported() bool { return r.swapAccountingSupported }

// ComponentVersions returns the Engine, containerd and runc versions from
// Docker's /version components (SPEC-0012 D54, S-14); a component Docker
// does not list is "".
func (r *Runtime) ComponentVersions(ctx context.Context) (engine, containerd, runc string, err error) {
	v, err := r.client.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil {
		return "", "", "", fmt.Errorf("docker: version: %w", err)
	}
	engine = v.Version
	for _, c := range v.Components {
		switch strings.ToLower(c.Name) {
		case "engine":
			if c.Version != "" {
				engine = c.Version
			}
		case "containerd":
			containerd = c.Version
		case "runc":
			runc = c.Version
		}
	}
	return engine, containerd, runc, nil
}

// maxInspections bounds the concurrent container inspections of one List.
const maxInspections = 8

// List observes the servers' containers.
func (r *Runtime) List(ctx context.Context) ([]runtime.Container, error) {
	res, err := r.client.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", "halvo.server_id")})
	if err != nil {
		return nil, err
	}
	var out []runtime.Container
	var mu sync.Mutex
	var inspections sync.WaitGroup
	slots := make(chan struct{}, maxInspections)
	for _, c := range res.Items {
		if !isServer(c) {
			continue // an installer, a fixup or a container of somebody else
		}
		// Admission needs every known container, including one Docker cannot
		// currently inspect. Bound those observations independently at startup,
		// and their concurrency (DAEMON-05): a context that ends while one
		// waits for a slot counts it as an observation failure.
		inspections.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
			}
			inspectCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			observed, e := r.inspect(inspectCtx, c.ID)
			mu.Lock()
			defer mu.Unlock()
			if e != nil {
				generation, _ := strconv.ParseUint(c.Labels["halvo.generation"], 10, 64)
				out = append(out, runtime.Container{ID: c.ID, ServerID: c.Labels["halvo.server_id"], Generation: generation, ObservationFailed: true})
				return
			}
			if observed != nil {
				out = append(out, *observed)
			}
		})
	}
	inspections.Wait()
	return out, nil
}

// Labeled lists every container with the halvo.server_id label except
// installer and fixup containers (SPEC-0014 D2 orphan report); it reads the
// list only, no inspection, so a container Docker cannot inspect is listed
// too. So is one with a name that Halvo does not give: nothing acts on the
// report.
func (r *Runtime) Labeled(ctx context.Context) ([]runtime.Labeled, error) {
	res, err := r.client.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", "halvo.server_id")})
	if err != nil {
		return nil, err
	}
	out := make([]runtime.Labeled, 0, len(res.Items))
	for _, c := range res.Items {
		if c.Labels["halvo.task"] == "true" && !isServer(c) {
			continue
		}
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		out = append(out, runtime.Labeled{ID: c.ID, Name: name, ServerID: c.Labels["halvo.server_id"]})
	}
	return out, nil
}

func (r *Runtime) Find(ctx context.Context, id string) (*runtime.Container, error) {
	if !ids.Valid(ids.Server, id) {
		return nil, runtime.Failure("validation_failed")
	}
	return r.inspect(ctx, "halvo-"+id)
}

func (r *Runtime) inspect(ctx context.Context, id string) (*runtime.Container, error) {
	res, err := r.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	c := res.Container
	if c.Config == nil || c.State == nil || !ids.Valid(ids.Server, c.Config.Labels["halvo.server_id"]) {
		return nil, errors.New("docker: invalid managed container")
	}
	generation, err := strconv.ParseUint(c.Config.Labels["halvo.generation"], 10, 64)
	if err != nil || generation == 0 {
		return nil, errors.New("docker: invalid generation")
	}
	started, _ := time.Parse(time.RFC3339Nano, c.State.StartedAt)
	if c.State.ExitCode < 0 || c.State.ExitCode > 255 {
		return nil, errors.New("docker: invalid exit code")
	}
	out := &runtime.Container{ID: c.ID, ServerID: c.Config.Labels["halvo.server_id"], Generation: generation, Running: c.State.Running, StartedAt: started, ExitCode: int32(c.State.ExitCode), OOMKilled: c.State.OOMKilled, Dedicated: c.Config.Labels["halvo.cpu_mode"] == "dedicated"}
	if c.State.Running && c.State.Pid > 0 {
		out.Pid = c.State.Pid
	}
	out.OOMKilled = out.OOMKilled || r.killedByKernelOOM(out)
	if c.HostConfig != nil {
		out.Cpuset = c.HostConfig.CpusetCpus
		out.IOWeight = uint32(c.HostConfig.BlkioWeight)
		out.LogBytes = logBytes(c.HostConfig.LogConfig.Config)
		out.HostNetwork, out.CgroupParent = c.HostConfig.NetworkMode.IsHost(), c.HostConfig.CgroupParent
		if c.HostConfig.NetworkMode.IsContainer() {
			out.NetworkContainer = c.HostConfig.NetworkMode.ConnectedContainer()
		}
		seen := map[string]bool{}
		for _, m := range c.HostConfig.Mounts {
			// The second mount of a source is on a volume path of the image
			// (coverVolumes).
			if m.Type == mount.TypeBind && !seen[m.Source] {
				seen[m.Source] = true
				out.Mounts = append(out.Mounts, runtime.Mount{Source: r.mountSource(m.Source), Target: m.Target, ReadOnly: m.ReadOnly})
			}
		}
	}
	return out, nil
}

// killedByKernelOOM: a SIGKILL exit (137) for which the kernel log records
// an OOM kill in the container's memory cgroup since its start. Docker's
// OOMKilled misses some on cgroup v2 (D19, TASK-0227); a record that is
// not (or no longer) in the log leaves Docker's flag as the answer.
func (r *Runtime) killedByKernelOOM(c *runtime.Container) bool {
	if r.kernelOOM == nil || c.Running || c.ExitCode != 137 || c.StartedAt.IsZero() {
		return false
	}
	return r.kernelOOM(c.ID, c.StartedAt) == oomFound
}

func (r *Runtime) Create(ctx context.Context, spec *daemonv1.ServerSpec, l runtime.Launch) (*runtime.Container, error) {
	if err := r.config.Policy.Validate(spec); err != nil {
		return nil, err
	}
	if l.Image == "" {
		l.Image = spec.GetImage()
	}
	if !r.config.Policy.Images.Allowed(l.Image) {
		return nil, runtime.Failure("image_not_allowed")
	}
	old, err := r.Find(ctx, spec.GetServerId())
	if err != nil {
		return nil, err
	}
	if old != nil {
		if old.Generation == spec.GetGeneration() {
			return old, nil
		}
		return nil, runtime.Failure("server_busy")
	}
	// Inspect only; pulls happen before, by the checked digest (D33).
	image, err := r.client.ImageInspect(ctx, l.Image)
	if err != nil {
		if isNotFound(err) {
			return nil, runtime.Failure("image_unavailable")
		}
		return nil, err
	}
	if l.ImageID != "" && image.ID != l.ImageID {
		return nil, fmt.Errorf("the image changed while the start looked up its mount targets: %w", runtime.Failure("runtime_failed"))
	}
	if runtime.ShellMode(spec) && (image.Config == nil || len(image.Config.Entrypoint)+len(image.Config.Cmd) == 0) {
		return nil, fmt.Errorf("the egg runs in shell mode, but its image has neither an entrypoint nor a command: %w", runtime.Failure("runtime_failed"))
	}
	var defaults *daemonv1.NodeSettings
	if r.config.NodeSettings != nil {
		defaults, err = r.config.NodeSettings(ctx)
		if err != nil {
			return nil, err
		}
	}
	options, err := r.createOptions(spec, l, defaults)
	if err != nil {
		return nil, err
	}
	if err = r.restrictImage(ctx, image, options.Config, options.HostConfig, spec.GetServerId(), l.Command); err != nil {
		return nil, err
	}
	if !r.SwapAccountingSupported() {
		slog.WarnContext(ctx, "Docker host lacks swap accounting", "server_id", spec.GetServerId(), "swap_mib", spec.GetLimits().GetSwapMib())
	}
	res, err := r.create(ctx, options)
	if err != nil {
		if runtime.Unanswered(err) { // whether Docker created it is open (SPEC-0014 D68)
			return r.reobserveCreate(ctx, spec, l, err)
		}
		return nil, err
	}
	return r.inspect(ctx, res.ID)
}

// unanswered marks the error of one request to Docker that ended at a time limit
// (runtime.ErrUnanswered). It is only for the request itself: an answer of Docker
// is never such an error, and the daemon's own work has limits as well.
func unanswered(err error) error {
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout() {
		return fmt.Errorf("%w: %w", runtime.ErrUnanswered, err)
	}
	return err
}

// reobserveTimeout bounds the re-observation after an ambiguous create.
const reobserveTimeout = 10 * time.Second

// reobserveCreate lists the containers labeled with the server's ID after
// an ambiguous create (SPEC-0014 D68): one whose generation and command
// labels match this create is adopted; any other one that is not running is
// removed, so no container stays behind for a failed create. Without a
// match the create fails with its original error. Only a container with this
// server's name and label is touched.
func (r *Runtime) reobserveCreate(ctx context.Context, spec *daemonv1.ServerSpec, l runtime.Launch, cause error) (*runtime.Container, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reobserveTimeout)
	defer cancel()
	res, err := r.client.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", "halvo.server_id="+spec.GetServerId())})
	if err != nil {
		return nil, errors.Join(cause, err)
	}
	generation := strconv.FormatUint(spec.GetGeneration(), 10)
	for _, c := range res.Items {
		if c.Labels["halvo.server_id"] != spec.GetServerId() || !isServer(c) {
			continue
		}
		if c.Labels["halvo.generation"] == generation && c.Labels["halvo.command_id"] == l.Command {
			return r.inspect(ctx, c.ID)
		}
		if c.State != container.StateRunning {
			if _, err := r.client.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{}); err != nil && !isNotFound(err) {
				cause = errors.Join(cause, err)
			}
		}
	}
	return nil, cause
}

// createOptions is the server container of SPEC-0002 § Container: the
// rendered argv as entrypoint without a shell, the base environment plus the
// egg variables, the volume at /home/container, /tmp tmpfs, the Halvo
// bridge, and the M1 hardening (non-root, CapDrop ALL, no-new-privileges,
// read-only rootfs, limits, local log driver).
//
// User, working directory and health check are always set, so the image's own
// have no effect; Create adds what depends on the image (D71).
//
// An egg in shell mode gets the same container (D64). It differs only where
// the process starts: the image's own entrypoint and command run, and the
// rendered line is in STARTUP. Nothing else here may look at the mode.
func (r *Runtime) createOptions(s *daemonv1.ServerSpec, l runtime.Launch, defaults *daemonv1.NodeSettings) (client.ContainerCreateOptions, error) {
	shell := runtime.ShellMode(s)
	if shell && !runtime.ShellLineAllowed(l.Argv) || !shell && (len(l.Argv) == 0 || !runtime.ProgramAllowed(l.Argv)) {
		return client.ContainerCreateOptions{}, runtime.Failure("validation_failed")
	}
	if l.HeapMiB == 0 {
		l.HeapMiB = resources.HeapMiB(s) // a launch without a start plan
	}
	if l.HeapMiB == 0 || !validCpuset(l.Cpuset) || (l.Dedicated && l.Cpuset == "") {
		return client.ContainerCreateOptions{}, runtime.Failure("validation_failed")
	}
	values := r.values()
	if l.Host != nil && !validHostNetwork(s, l) || runtime.OffBridge(s) && l.Network {
		return client.ContainerCreateOptions{}, runtime.Failure("validation_failed")
	}
	ip, port := runtime.Endpoint(s)
	env := []string{
		// SPEC-0004 D18: SERVER_MEMORY is the planner heap, not the limit.
		"SERVER_MEMORY=" + strconv.FormatUint(uint64(l.HeapMiB), 10),
		"SERVER_IP=" + ip,
		"SERVER_PORT=" + strconv.FormatUint(uint64(port), 10),
		"TZ=" + cmp.Or(l.Timezone, values.Timezone, "UTC"),
	}
	vars := make([]string, 0, len(s.GetEnvironment()))
	for k, v := range s.GetEnvironment() {
		vars = append(vars, k+"="+v)
	}
	sort.Strings(vars)
	env = append(env, vars...)
	if !runtime.ValidContainerDefaults(defaults) {
		return client.ContainerCreateOptions{}, runtime.Failure("validation_failed")
	}
	pids := int64(s.GetLimits().GetPids())
	if pids == 0 {
		pids = int64(defaults.GetPids())
		if pids == 0 {
			pids = 512
		}
	}
	tmpSize := defaults.GetTmpfsSizeMib()
	if s.TmpfsSizeMib != nil {
		tmpSize = s.GetTmpfsSizeMib()
	}
	if tmpSize == 0 {
		tmpSize = 100
	}
	tmpExec := defaults.GetTmpfsExec()
	if s.TmpfsExec != nil {
		tmpExec = s.GetTmpfsExec()
	}
	execMode := "noexec"
	if tmpExec {
		// Docker supplies noexec unless the mount explicitly allows exec.
		execMode = "exec"
	}
	tmpOptions := fmt.Sprintf("%s,nosuid,nodev,size=%dm", execMode, tmpSize)
	memory := s.GetLimits().GetMemoryBytes()
	if memory > resources.MaxMemoryMiB<<20 {
		return client.ContainerCreateOptions{}, runtime.Failure("validation_failed")
	}
	swap := int64(-1)
	if mib := s.GetLimits().GetSwapMib(); mib >= 0 {
		swap = int64(memory) + (int64(mib) << 20)
	}
	weight := l.IOWeight
	if weight > 1000 || (weight != 0 && weight < 10) {
		return client.ContainerCreateOptions{}, runtime.Failure("validation_failed")
	}
	host := &container.HostConfig{
		ShmSize: 64 << 20, NetworkMode: "none", ReadonlyRootfs: true, ReadonlyPaths: readonlyPaths(), CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges:true"}, Tmpfs: map[string]string{"/tmp": tmpOptions},
		Resources: container.Resources{Memory: int64(memory), MemorySwap: swap, NanoCPUs: NanoCPUs(s, l.Dedicated), CpusetCpus: l.Cpuset, PidsLimit: &pids, BlkioWeight: uint16(weight)},
		LogConfig: logConfig(values),
	}
	config := &container.Config{
		Image: l.Image, Entrypoint: append([]string{}, l.Argv...), Cmd: []string{}, Env: env, User: fmt.Sprintf("%d:%d", r.config.UID, r.config.GID), WorkingDir: "/home/container", Healthcheck: noHealthcheck(), Tty: false, OpenStdin: true, StdinOnce: false, AttachStdin: true, AttachStdout: true, AttachStderr: true,
		Labels: map[string]string{"halvo.server_id": s.GetServerId(), "halvo.generation": strconv.FormatUint(s.GetGeneration(), 10), "halvo.command_id": l.Command, "halvo.cpu_mode": cpuMode(l.Dedicated)},
	}
	if shell {
		// No value enters the line (D65), and no variable can be named STARTUP.
		config.Entrypoint, config.Cmd = nil, nil
		config.Env = append(config.Env, "STARTUP="+l.Argv[0])
	}
	for key, value := range s.GetDockerLabels() {
		if _, reserved := config.Labels[key]; !reserved {
			config.Labels[key] = value
		}
	}
	if l.Volume != "" {
		host.Mounts = []mount.Mount{{Type: mount.TypeBind, Source: l.Volume, Target: "/home/container", BindOptions: &mount.BindOptions{Propagation: mount.PropagationRPrivate}}}
	}
	// SPEC-0014 D9: the daemon's passwd, group and the server's own
	// machine ID, read-only; the host's machine ID is never mounted.
	if r.config.Identity != nil {
		passwd, group := r.config.Identity.Accounts()
		if l.Host != nil {
			passwd, group = l.Host.Passwd, l.Host.Group
		}
		machineID, err := r.config.Identity.MachineID(s.GetServerId())
		if err != nil || !mounttarget.ValidPath(passwd) || !mounttarget.ValidPath(group) || !mounttarget.ValidPath(machineID) {
			return client.ContainerCreateOptions{}, runtime.Failure("runtime_failed")
		}
		for _, m := range [][2]string{{passwd, "/etc/passwd"}, {group, "/etc/group"}, {machineID, "/etc/machine-id"}} {
			host.Mounts = append(host.Mounts, mount.Mount{Type: mount.TypeBind, Source: m[0], Target: m[1], ReadOnly: true, BindOptions: &mount.BindOptions{Propagation: mount.PropagationRPrivate, NonRecursive: true}})
		}
	}
	// SPEC-0011 D31: staged admin mounts, each a non-recursive rprivate
	// bind of the daemon's staging point (already nosuid,nodev and ro or
	// noexec), read-only again in Docker when read_only.
	for _, m := range l.Mounts {
		if !mounttarget.ValidPath(m.Source) || !mounttarget.Valid(m.Target) {
			return client.ContainerCreateOptions{}, runtime.Failure("validation_failed")
		}
		host.Mounts = append(host.Mounts, mount.Mount{Type: mount.TypeBind, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly, BindOptions: &mount.BindOptions{Propagation: mount.PropagationRPrivate, NonRecursive: true}})
	}
	options := client.ContainerCreateOptions{Name: "halvo-" + s.GetServerId(), Config: config, HostConfig: host}
	if l.Host != nil {
		// SPEC-0017 D3: the host's network, in the slice the verified rules of
		// this server match. Docker refuses it together with a user namespace.
		// The extra host replaces the copy of the host's own hosts file.
		name := hostname(s.GetServerId())
		host.NetworkMode, host.UsernsMode, host.CgroupParent = "host", "host", l.Host.Slice
		config.User = fmt.Sprintf("%d:%d", l.Host.UID, l.Host.GID)
		config.Hostname, host.ExtraHosts = name, []string{name + ":127.0.0.1"}
		host.Mounts = append(host.Mounts, mount.Mount{Type: mount.TypeBind, Source: l.Host.Resolver, Target: "/etc/resolv.conf", ReadOnly: true, BindOptions: &mount.BindOptions{Propagation: mount.PropagationRPrivate, NonRecursive: true}})
		return options, nil
	}
	if l.NetworkContainer != "" {
		// SPEC-0013 D4, D22, SPEC-0017 D4: the server joins its verified sandbox's
		// netns by full container ID; no bridge, no published ports.
		if l.Network || len(l.Ports) > 0 || !validContainerID(l.NetworkContainer) {
			return client.ContainerCreateOptions{}, runtime.Failure("validation_failed")
		}
		host.NetworkMode = container.NetworkMode("container:" + l.NetworkContainer)
		return options, nil
	}
	if len(l.Ports) > 0 {
		// SPEC-0005 D12: published only on the Halvo bridge, checked again.
		if !l.Network || runtime.CheckBindings(l.Ports) != nil {
			return client.ContainerCreateOptions{}, runtime.Failure("validation_failed")
		}
		config.ExposedPorts, host.PortBindings = publish(l.Ports)
	}
	if l.Network {
		dns, err := daemonnetwork.ContainerDNS(defaults)
		if err != nil {
			return client.ContainerCreateOptions{}, runtime.Failure("validation_failed")
		}
		host.DNS = dns
		host.NetworkMode = container.NetworkMode(networkName)
		// Docker's default range can contain only unmapped host groups under
		// userns-remap. Set it in container IDs so ordinary ICMP egress works
		// without CAP_NET_RAW; the S-15 network guard still filters its traffic.
		host.Sysctls = map[string]string{"net.ipv4.ping_group_range": fmt.Sprintf("%d %d", r.config.GID, r.config.GID)}
		config.Hostname = hostname(s.GetServerId())
		// SPEC-0004 D12: the bridge alias srv-<26 chars>, derived from the
		// validated server ID only (S-12); stable across recreation.
		options.NetworkingConfig = &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{networkName: {Aliases: []string{hostname(s.GetServerId())}}}}
	}
	return options, nil
}

// validHostNetwork checks a launch into the host's network (SPEC-0017 D3): only
// for a server in that mode, in its own slice, never as root, and with nothing
// of the other modes.
func validHostNetwork(s *daemonv1.ServerSpec, l runtime.Launch) bool {
	h := l.Host
	return runtime.IsHost(s) && !l.Network && len(l.Ports) == 0 && l.NetworkContainer == "" &&
		h.Slice == runtime.HostSlice(s.GetServerId()) && h.UID > 0 && h.GID > 0 && mounttarget.ValidPath(h.Resolver)
}

// validContainerID accepts only a full 64-hex Docker container ID.
func validContainerID(id string) bool {
	if len(id) != 64 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// NanoCPUs is the Docker CPU ceiling of a server (D13, D14, D40): cpu_percent
// × 10⁷, and 0 (cpu.max = max) for dedicated cores and unlimited CPU.
func NanoCPUs(s *daemonv1.ServerSpec, dedicated bool) int64 {
	if dedicated || s.GetLimits().GetUnlimitedCpu() {
		return 0
	}
	return int64(s.GetLimits().GetCpuPercent()) * 10000000
}

func cpuMode(dedicated bool) string {
	if dedicated {
		return "dedicated"
	}
	return "shared"
}

// validCpuset accepts a daemon-built cpuset list ("0-3,6") of at most 512
// CPUs below 4096; nothing panel- or tenant-controlled reaches it unparsed.
func validCpuset(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > 4096 {
		return false
	}
	for _, part := range strings.Split(s, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.ParseUint(lo, 10, 12)
		if err != nil || strconv.FormatUint(a, 10) != lo {
			return false
		}
		if isRange {
			b, err := strconv.ParseUint(hi, 10, 12)
			if err != nil || strconv.FormatUint(b, 10) != hi || b < a {
				return false
			}
		}
	}
	return true
}

// hostname is the server ID as a DNS label (the ID's underscore is not valid
// in a hostname).
func hostname(id string) string { return strings.ReplaceAll(id, "_", "-") }

func (r *Runtime) Remove(ctx context.Context, id string) error {
	defer r.Sweep(ctx)
	_, err := r.client.ContainerRemove(ctx, id, client.ContainerRemoveOptions{})
	if isNotFound(err) {
		return nil
	}
	return err
}

func isNotFound(err error) bool {
	var marker interface{ NotFound() }
	return errors.Is(err, errdefs.ErrNotFound) || errors.As(err, &marker)
}

// Start starts the container. A host port Docker cannot bind (held by
// another process or container) is allocation_in_use and an address the
// host does not have allocation_unavailable (SPEC-0005 § Behavior 3); the
// container is removed in both cases and the start fails.
func (r *Runtime) Start(ctx context.Context, id string) error {
	done, err := r.restage(ctx, id)
	if err != nil {
		return err
	}
	defer done()
	err = r.start(ctx, id)
	if err == nil {
		return r.sealStarted(ctx, id)
	}
	if runtime.Unanswered(err) || ctx.Err() != nil {
		r.leaveSeal() // Docker may start it all the same
	}
	code := bindFailure(err)
	if code == "" {
		return err
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if _, rerr := r.client.ContainerRemove(cleanup, id, client.ContainerRemoveOptions{Force: true}); rerr != nil && !isNotFound(rerr) {
		return errors.Join(code, rerr)
	}
	return code
}

// bindFailure maps Docker's port-publishing errors to catalog codes, or "".
func bindFailure(err error) runtime.Failure {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "address already in use"), strings.Contains(msg, "port is already allocated"):
		return "allocation_in_use"
	case strings.Contains(msg, "cannot assign requested address"):
		return "allocation_unavailable"
	}
	return ""
}

// publish builds Docker's ExposedPorts and PortBindings: every binding for
// TCP and UDP with HostIP the binding address (0.0.0.0 and :: for the
// wildcards) and HostPort its port (SPEC-0005 D6, D-DOCK-01).
func publish(b []runtime.PortBinding) (network.PortSet, network.PortMap) {
	exposed := network.PortSet{}
	bindings := network.PortMap{}
	for _, p := range b {
		for _, proto := range []network.IPProtocol{network.TCP, network.UDP} {
			port, _ := network.PortFrom(p.ContainerPort, proto)
			exposed[port] = struct{}{}
			bindings[port] = append(bindings[port], network.PortBinding{HostIP: p.HostIP, HostPort: strconv.FormatUint(uint64(p.HostPort), 10)})
		}
	}
	return exposed, bindings
}

// BridgeAddrs returns the container's addresses on the Halvo bridge (the
// input of the egress rule set, SPEC-0005 D48).
func (r *Runtime) BridgeAddrs(ctx context.Context, id string) (v4, v6 netip.Addr, err error) {
	res, err := r.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return netip.Addr{}, netip.Addr{}, err
	}
	ns := res.Container.NetworkSettings
	if ns == nil || ns.Networks[networkName] == nil {
		return netip.Addr{}, netip.Addr{}, errors.New("docker: container is not on the halvo bridge")
	}
	e := ns.Networks[networkName]
	if e.IPAddress.Is4() {
		v4 = e.IPAddress
	}
	if e.GlobalIPv6Address.Is6() && !e.GlobalIPv6Address.Is4In6() {
		v6 = e.GlobalIPv6Address
	}
	return v4, v6, nil
}
func (r *Runtime) Kill(ctx context.Context, id string) error {
	_, err := r.client.ContainerKill(ctx, id, client.ContainerKillOptions{Signal: "SIGKILL"})
	return err
}

// Signal does not use ContainerStop for the container's own stop signal: that
// call waits for the exit and sends SIGKILL itself, so its deadline would be
// lost with the daemon, while the caller's is journaled.
func (r *Runtime) Signal(ctx context.Context, id string, s daemonv1.StopSignal) error {
	var signal string
	switch s {
	case daemonv1.StopSignal_STOP_SIGNAL_UNSPECIFIED:
		result, err := r.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		if c := result.Container.Config; c != nil {
			signal = c.StopSignal
		}
		if signal == "" {
			signal = "SIGTERM"
		}
	case daemonv1.StopSignal_STOP_SIGNAL_SIGTERM:
		signal = "SIGTERM"
	case daemonv1.StopSignal_STOP_SIGNAL_SIGINT:
		signal = "SIGINT"
	case daemonv1.StopSignal_STOP_SIGNAL_SIGABRT:
		signal = "SIGABRT"
	case daemonv1.StopSignal_STOP_SIGNAL_SIGKILL:
		signal = "SIGKILL"
	default:
		return runtime.Failure("validation_failed")
	}
	_, err := r.client.ContainerKill(ctx, id, client.ContainerKillOptions{Signal: signal})
	return err
}

func (r *Runtime) Wait(ctx context.Context, id string) (int32, error) {
	w := r.client.ContainerWait(ctx, id, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case err := <-w.Error:
		return 0, err
	case res := <-w.Result:
		if res.Error != nil {
			return 0, errors.New("docker: container wait failed")
		}
		if res.StatusCode < 0 || res.StatusCode > 255 {
			return 0, errors.New("docker: invalid exit code")
		}
		return int32(res.StatusCode), nil
	}
}

func (r *Runtime) Attach(ctx context.Context, id string) (runtime.Attachment, error) {
	res, err := r.client.ContainerAttach(ctx, id, client.ContainerAttachOptions{Stream: true, Stdin: true, Stdout: true, Stderr: true})
	if err != nil {
		return nil, err
	}
	return &attachment{muxReader: muxReader{reader: res.Reader, closer: res.Conn}, conn: res.Conn}, nil
}

func (r *Runtime) Logs(ctx context.Context, id string, since, until time.Time) (io.ReadCloser, error) {
	res, err := r.client.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Since: since.Format(time.RFC3339Nano), Until: until.Format(time.RFC3339Nano), Follow: false, Tail: "all"})
	if err != nil {
		return nil, err
	}
	return &muxReader{reader: res, closer: res}, nil
}

type attachment struct {
	muxReader
	conn net.Conn
	mu   sync.Mutex
}

func (a *attachment) Input(ctx context.Context, line string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := a.InputBytes(ctx, line)
	return err
}

// InputBytes reports physical stdin bytes, including the terminating newline.
func (a *attachment) InputBytes(ctx context.Context, line string) (uint32, error) {
	if !runtime.ValidLine(line) {
		return 0, runtime.Failure("validation_failed")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	deadline := time.Now().Add(5 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := a.conn.SetWriteDeadline(deadline); err != nil {
		return 0, err
	}
	canceled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = a.conn.SetWriteDeadline(time.Now())
		close(canceled)
	})
	defer func() {
		// Do not let a late cancellation overwrite the next line's deadline.
		if !stop() {
			<-canceled
		}
	}()
	n, err := io.WriteString(a.conn, line+"\n")
	if err == nil && n != len(line)+1 {
		err = io.ErrShortWrite
	}
	if err != nil && n > 0 {
		_ = a.CloseInput()
	}
	if n < 0 || n > 2049 {
		return 0, io.ErrShortWrite
	}
	return uint32(n), err
}

func (a *attachment) CloseInput() error {
	if writer, ok := a.conn.(interface{ CloseWrite() error }); ok {
		return writer.CloseWrite()
	}
	return a.conn.Close()
}

// muxReader streams frames without allocating a peer-selected frame length.
type muxReader struct {
	reader    io.Reader
	closer    io.Closer
	remaining uint32
}

func (m *muxReader) Close() error { return m.closer.Close() }
func (m *muxReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for m.remaining == 0 {
		var h [8]byte
		if _, err := io.ReadFull(m.reader, h[:]); err != nil {
			return 0, err
		}
		if (h[0] != 1 && h[0] != 2) || h[1] != 0 || h[2] != 0 || h[3] != 0 {
			return 0, errors.New("docker: malformed output frame")
		}
		m.remaining = binary.BigEndian.Uint32(h[4:])
		if m.remaining > 16<<20 {
			return 0, errors.New("docker: oversized output frame")
		}
	}
	if uint64(len(p)) > uint64(m.remaining) {
		p = p[:m.remaining]
	}
	n, err := m.reader.Read(p)
	if n < 0 || n > 16<<20 {
		return 0, errors.New("docker: invalid output length")
	}
	m.remaining -= uint32(n)
	return n, err
}

// Update applies live resources (SPEC-0004 § 8, § 17) with Docker's container
// update; a zero NanoCPUs keeps no ceiling only when it is part of r.
func (r *Runtime) Update(ctx context.Context, id string, res runtime.Resources, setCpuset bool) error {
	if !validCpuset(res.Cpuset) || res.NanoCPUs < 0 || res.MemoryBytes < 0 || res.MemorySwap < -1 {
		return runtime.Failure("validation_failed")
	}
	resources := &container.Resources{NanoCPUs: res.NanoCPUs, Memory: res.MemoryBytes, MemorySwap: res.MemorySwap}
	if setCpuset {
		resources.CpusetCpus = res.Cpuset
	}
	return r.update(ctx, id, client.ContainerUpdateOptions{Resources: resources})
}

// Resources reads the container's current live resources.
func (r *Runtime) Resources(ctx context.Context, id string) (runtime.Resources, error) {
	res, err := r.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return runtime.Resources{}, err
	}
	h := res.Container.HostConfig
	if h == nil {
		return runtime.Resources{}, errors.New("docker: container without host config")
	}
	return runtime.Resources{NanoCPUs: h.NanoCPUs, MemoryBytes: h.Memory, MemorySwap: h.MemorySwap, Cpuset: h.CpusetCpus}, nil
}
