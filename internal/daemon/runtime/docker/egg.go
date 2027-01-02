package docker

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/mount"
	dockernetwork "github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
)

// SecurityOptions reports Docker's security options (idmap.DockerInfo).
func (r *Runtime) SecurityOptions(ctx context.Context) ([]string, error) {
	info, err := r.client.Info(ctx, client.InfoOptions{})
	if err != nil {
		return nil, err
	}
	return info.Info.SecurityOptions, nil
}

// Version is the Docker server version.
func (r *Runtime) Version(ctx context.Context) (string, error) {
	info, err := r.client.Info(ctx, client.InfoOptions{})
	if err != nil {
		return "", err
	}
	return info.Info.ServerVersion, nil
}

// Present reports whether an image is available locally (image.Engine). It
// waits for the removal of an image: the answer must hold until the server's
// container uses the image, and the prune knows only the specs stored before.
func (r *Runtime) Present(ctx context.Context, ref string) (bool, error) {
	if err := r.images.wait(ctx); err != nil {
		return false, err
	}
	_, err := r.client.ImageInspect(ctx, ref)
	if err == nil {
		return true, nil
	}
	if isNotFound(err) {
		return false, nil
	}
	return false, err
}

// Pull pulls a digest reference to completion, with the node's registry
// login when the puller found one for it (SPEC-0014 D53). The login goes
// only into the X-Registry-Auth header of this request, never into a log. The
// progress goes to the console.PullOutput of ctx, if the caller set one.
func (r *Runtime) Pull(ctx context.Context, ref string, login *image.Credential) error {
	if !strings.Contains(ref, "@sha256:") {
		return errors.New("docker: pulls are by digest only")
	}
	var opts client.ImagePullOptions
	if login != nil {
		header, err := registryAuth(*login)
		if err != nil {
			return err
		}
		opts.RegistryAuth = header
	}
	if err := r.images.pull(ctx, ref); err != nil {
		return err
	}
	err := r.pull(ctx, ref, opts)
	r.images.pulled(ref, err)
	return err
}

func (r *Runtime) pull(ctx context.Context, ref string, opts client.ImagePullOptions) error {
	res, err := r.client.ImagePull(ctx, ref, opts)
	if err != nil {
		return err
	}
	out := console.PullOutputFrom(ctx)
	err = readPull(ctx, res, out)
	out.Done(err)
	return err
}

// Limits of the engine's pull stream (S-07). It carries text of the registry;
// a real message is well below 1 KiB and three levels deep. The time limit is
// the pull deadline of ctx; the total size has none, because a long pull
// repeats its progress and only one message is ever held.
const (
	maxPullMessage = 64 << 10
	maxPullDepth   = 8
)

var errPullStream = errors.New("docker: the pull stream exceeds its limits")

// readPull reads the pull to its end and reports the progress to out. An
// error in the stream, a broken stream and a message beyond the limits all
// fail the pull.
func readPull(ctx context.Context, body io.ReadCloser, out *console.PullOutput) error {
	stop := context.AfterFunc(ctx, func() { _ = body.Close() })
	defer func() {
		stop()
		_ = body.Close()
	}()
	dec := json.NewDecoder(&pullStream{r: body})
	for {
		var m jsonstream.Message
		if err := dec.Decode(&m); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if m.Error != nil {
			return m.Error
		}
		var current, total int64
		if m.Progress != nil {
			current, total = m.Progress.Current, m.Progress.Total
		}
		out.Progress(m.ID, m.Status, current, total)
	}
}

// pullStream passes a sequence of JSON objects through and fails once one of
// them, with the space before it, is too long or too deep. It checks the bytes
// before the decoder buffers or parses them.
type pullStream struct {
	r               io.Reader
	size, depth     int
	quoted, escaped bool
}

func (s *pullStream) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	for i, c := range p[:n] {
		s.size++
		switch {
		case s.escaped:
			s.escaped = false
		case s.quoted:
			s.escaped, s.quoted = c == '\\', c != '"'
		case c == '"':
			s.quoted = true
		case c == '{' || c == '[':
			s.depth++
		case c == '}' || c == ']':
			if s.depth--; s.depth == 0 {
				s.size = 0
			}
		}
		if s.size > maxPullMessage || s.depth > maxPullDepth {
			return i, errPullStream
		}
	}
	return n, err
}

// registryAuth encodes a login as Docker's X-Registry-Auth value: base64url
// of the AuthConfig JSON.
func registryAuth(login image.Credential) (string, error) {
	host, _, _ := strings.Cut(login.Prefix, "/")
	b, err := json.Marshal(registry.AuthConfig{Username: login.Username, Password: login.Password.Reveal(), ServerAddress: host})
	if err != nil {
		return "", errors.New("docker: encoding the registry login failed")
	}
	defer clear(b)
	return base64.URLEncoding.EncodeToString(b), nil
}

// Tag tags a pulled digest with the configured tag reference.
func (r *Runtime) Tag(ctx context.Context, source, target string) error {
	_, err := r.client.ImageTag(ctx, client.ImageTagOptions{Source: source, Target: target})
	if err == nil {
		r.images.tagged(source)
	}
	return err
}

// Network inspects the Halvo network (network.Docker).
func (r *Runtime) Network(ctx context.Context, name string) (*network.NetworkInfo, error) {
	res, err := r.client.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	n := res.Network
	if n.Name != name {
		return nil, nil
	}
	mtu, _ := strconv.ParseUint(n.Options["com.docker.network.driver.mtu"], 10, 32)
	setting, err := strconv.ParseUint(n.Labels[mtuLabel], 10, 32)
	if err != nil {
		setting = mtu // created before the label, or not by halvod
	}
	info := &network.NetworkInfo{ID: n.ID, Own: n.Labels[networkLabel] == "bridge", Containers: len(n.Containers), MTUSetting: uint32(setting), Driver: n.Driver, BridgeName: n.Options["com.docker.network.bridge.name"], IPv6Enabled: n.EnableIPv6, Internal: n.Internal, MTU: uint32(mtu),
		ICC: n.Options["com.docker.network.bridge.enable_icc"] != "false", IPMasquerade: n.Options["com.docker.network.bridge.enable_ip_masquerade"] != "false"}
	for _, c := range n.IPAM.Config {
		switch {
		case c.Subnet.Addr().Is4():
			info.IPv4, info.GatewayIPv4 = c.Subnet, c.Gateway
		case c.Subnet.Addr().Is6():
			info.IPv6 = c.Subnet
		}
	}
	if !info.GatewayIPv4.IsValid() && info.IPv4.IsValid() {
		info.GatewayIPv4 = info.IPv4.Addr().Next()
	}
	return info, nil
}

// Labels of the Halvo bridge: who created it, and for which MTU setting.
const (
	networkLabel = "halvo.network"
	mtuLabel     = "halvo.network.mtu"
)

// RemoveNetwork removes a network by ID (network.Docker).
func (r *Runtime) RemoveNetwork(ctx context.Context, id string) error {
	_, err := r.client.NetworkRemove(ctx, id, client.NetworkRemoveOptions{})
	if isNotFound(err) {
		return nil
	}
	return err
}

// CreateNetwork creates the Halvo bridge exactly as D14 defines it.
func (r *Runtime) CreateNetwork(ctx context.Context, name string, c network.Config) error {
	yes := true
	options := map[string]string{"com.docker.network.bridge.name": c.Bridge, "com.docker.network.bridge.enable_icc": "true", "com.docker.network.bridge.enable_ip_masquerade": "true"}
	if c.MTU != 0 {
		options["com.docker.network.driver.mtu"] = strconv.FormatUint(uint64(c.MTU), 10)
	}
	_, err := r.client.NetworkCreate(ctx, name, client.NetworkCreateOptions{
		Driver: "bridge", EnableIPv4: &yes, EnableIPv6: &yes,
		IPAM:    &dockernetwork.IPAM{Driver: "default", Config: []dockernetwork.IPAMConfig{{Subnet: c.IPv4, Gateway: c.IPv4.Addr().Next()}, {Subnet: c.IPv6}}},
		Options: options,
		Labels:  map[string]string{networkLabel: "bridge", mtuLabel: strconv.FormatUint(uint64(c.MTU), 10)},
	})
	return err
}

// Subnets lists the subnets of every other Docker network (overlap check).
func (r *Runtime) Subnets(ctx context.Context, except string) ([]netip.Prefix, error) {
	res, err := r.client.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return nil, err
	}
	var out []netip.Prefix
	for _, n := range res.Items {
		if n.Name == except {
			continue
		}
		for _, c := range n.IPAM.Config {
			if c.Subnet.IsValid() {
				out = append(out, c.Subnet)
			}
		}
	}
	return out, nil
}

// BridgeSubnets lists the subnets of Docker's networks that are on this node
// only: all but those of the drivers macvlan and ipvlan, which are the network
// of the node itself. A server in network mode HOST must not reach them
// (SPEC-0017 D3).
func (r *Runtime) BridgeSubnets(ctx context.Context) ([]netip.Prefix, error) {
	networks, err := r.LocalNetworks(ctx)
	if err != nil {
		return nil, err
	}
	var out []netip.Prefix
	for _, n := range networks {
		out = append(out, n.Subnets...)
	}
	return out, nil
}

// LocalNetworks lists the networks of BridgeSubnets, one by one.
func (r *Runtime) LocalNetworks(ctx context.Context) ([]network.LocalNetwork, error) {
	res, err := r.client.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return nil, err
	}
	var out []network.LocalNetwork
	for _, n := range res.Items {
		if n.Driver == "macvlan" || n.Driver == "ipvlan" {
			continue
		}
		local := network.LocalNetwork{Name: n.Name}
		if n.Driver == "bridge" {
			// The name that Docker gives a bridge without the option.
			local.Bridge = cmp.Or(n.Options["com.docker.network.bridge.name"], "br-"+n.ID[:min(len(n.ID), 12)])
		}
		for _, c := range n.IPAM.Config {
			if c.Subnet.IsValid() {
				local.Subnets = append(local.Subnets, c.Subnet.Masked())
			}
		}
		out = append(out, local)
	}
	return out, nil
}

// Disconnect force-disconnects every container from the network (D42).
func (r *Runtime) Disconnect(ctx context.Context, name string) (int, error) {
	res, err := r.client.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if err != nil {
		if isNotFound(err) {
			return 0, nil
		}
		return 0, err
	}
	n := 0
	var errs []error
	for id := range res.Network.Containers {
		if _, err = r.client.NetworkDisconnect(ctx, name, client.NetworkDisconnectOptions{Container: id, Force: true}); err != nil && !isNotFound(err) {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// validTaskName accepts only the deterministic installer and fixup names.
func validTaskName(name string) bool {
	rest, ok := strings.CutPrefix(name, "halvo-")
	if !ok || len(rest) < 30 {
		return false
	}
	server := rest[:30]
	if !ids.Valid(ids.Server, server) {
		return false
	}
	rest = rest[30:]
	switch {
	case strings.HasPrefix(rest, "-install-"):
		return ids.Valid(ids.Command, rest[len("-install-"):])
	case strings.HasPrefix(rest, "-fixup-"):
		cmd, attempt, ok := strings.Cut(rest[len("-fixup-"):], "-")
		n, err := strconv.Atoi(attempt)
		return ok && ids.Valid(ids.Command, cmd) && err == nil && n >= 1 && n <= 3
	}
	return false
}

// installerName reports the name of an installer, not of a fixup.
func installerName(name string) bool {
	return validTaskName(name) && strings.HasPrefix(name[len("halvo-")+30:], "-install-")
}

// CreateTask creates an installer or fixup container (runtime.Tasks) with the
// hardening of § Container: CapDrop ALL plus only the requested
// capabilities, no-new-privileges, default seccomp and AppArmor (the fixup
// seccomp profile instead of the default seccomp for a task with
// DAC_READ_SEARCH, T-C06), read-only rootfs, only the requested bind
// mounts, limits, local log driver. Only an installer in package mode has a
// writable rootfs, with SETUID and SETGID (SPEC-0002 D68). The image's
// volumes, labels and health check have no effect (D71).
func (r *Runtime) CreateTask(ctx context.Context, t runtime.TaskRequest) (string, error) {
	if !validTaskName(t.Name) || !r.config.Policy.Images.Allowed(t.Image) || len(t.Cmd) == 0 || t.User == "" {
		return "", runtime.Failure("validation_failed")
	}
	host, err := taskHostConfig(t)
	if err != nil {
		return "", err
	}
	if id, err := r.existingTask(ctx, t.Name); id != "" || err != nil {
		return id, err
	}
	image, err := r.client.ImageInspect(ctx, t.Image)
	if err != nil {
		if isNotFound(err) {
			return "", runtime.Failure("image_unavailable")
		}
		return "", unanswered(err)
	}
	labels := map[string]string{"halvo.task": "true"}
	for k, v := range t.Labels {
		labels[k] = v
	}
	config := &container.Config{
		Image: t.Image, Entrypoint: append([]string{}, t.Cmd...), Cmd: []string{}, Env: append([]string{}, t.Env...), User: t.User, WorkingDir: "/mnt/server", Healthcheck: noHealthcheck(), Labels: labels, AttachStdout: true, AttachStderr: true,
	}
	if err = r.restrictImage(ctx, image, config, host, t.Name[len("halvo-"):][:30], t.Labels["halvo.command_id"]); err != nil {
		return "", unanswered(err) // everything in there that has a limit is a request
	}
	res, err := r.create(ctx, client.ContainerCreateOptions{Name: t.Name, Config: config, HostConfig: host})
	if errdefs.IsConflict(err) {
		// Docker takes the name first. The container that has it is only there
		// at the end of the create that nobody waited for.
		if id, err := r.existingTask(ctx, t.Name); id != "" || err != nil {
			return id, err
		}
		return "", fmt.Errorf("%w: %w", runtime.ErrUnanswered, err)
	}
	if err != nil {
		return "", err
	}
	return res.ID, nil
}

// existingTask is the ID of the container with the name, "" if there is none.
func (r *Runtime) existingTask(ctx context.Context, name string) (string, error) {
	st, err := r.InspectTask(ctx, name)
	if err != nil || st == nil {
		return "", err
	}
	if st.ID == "" {
		return "", runtime.ErrUnanswered // Docker gives no state of it
	}
	return st.ID, nil
}

// taskHostConfig validates a task's capabilities, mounts and limits and
// builds its host config.
func taskHostConfig(t runtime.TaskRequest) (*container.HostConfig, error) {
	if !t.ReadonlyRootfs && !installerName(t.Name) || t.ReadonlyRootfs && t.ScratchBytes != 0 {
		return nil, runtime.Failure("validation_failed")
	}
	security := []string{"no-new-privileges:true"}
	for _, c := range t.CapAdd {
		switch c {
		case "CHOWN", "DAC_OVERRIDE", "FOWNER":
		case "SETUID", "SETGID":
			// apt switches to its own user; nothing in a read-only installer
			// or a fixup needs to.
			if t.ReadonlyRootfs {
				return nil, runtime.Failure("validation_failed")
			}
		case "DAC_READ_SEARCH":
			// T-C06: Docker's default profile would allow
			// open_by_handle_at with this capability.
			if len(security) == 1 {
				security = append(security, "seccomp="+fixupSeccomp())
			}
		default:
			return nil, runtime.Failure("validation_failed")
		}
	}
	var mounts []mount.Mount
	for _, m := range t.Mounts {
		if !strings.HasPrefix(m.Source, "/") || !strings.HasPrefix(m.Target, "/mnt/") {
			return nil, runtime.Failure("validation_failed")
		}
		mounts = append(mounts, mount.Mount{Type: mount.TypeBind, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly, BindOptions: &mount.BindOptions{Propagation: mount.PropagationRPrivate}})
	}
	if t.MemoryBytes > resources.MaxMemoryMiB<<20 || t.CPUPercent > 6400 || t.Pids < 1 || t.Pids > 4096 || !validCpuset(t.Cpuset) {
		return nil, runtime.Failure("validation_failed")
	}
	pids := t.Pids
	host := &container.HostConfig{
		NetworkMode: "none", ReadonlyRootfs: t.ReadonlyRootfs, ReadonlyPaths: readonlyPaths(), CapDrop: []string{"ALL"}, CapAdd: append([]string{}, t.CapAdd...), SecurityOpt: security,
		Tmpfs: t.Tmpfs, Mounts: mounts,
		Resources: container.Resources{Memory: int64(t.MemoryBytes), MemorySwap: int64(t.MemoryBytes), NanoCPUs: int64(t.CPUPercent) * 10000000, CpusetCpus: t.Cpuset, PidsLimit: &pids},
		LogConfig: container.LogConfig{Type: "local", Config: map[string]string{"max-size": "10m", "max-file": "3"}},
	}
	if t.Network {
		host.NetworkMode = container.NetworkMode(networkName)
	}
	if t.ScratchBytes != 0 {
		host.StorageOpt = scratchOption(t.ScratchBytes)
	}
	return host, nil
}

// InspectTask maps Docker's state to the states of § Resume tables.
func (r *Runtime) InspectTask(ctx context.Context, name string) (*runtime.TaskState, error) {
	res, err := r.client.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return &runtime.TaskState{Name: name, Status: runtime.TaskUnknown}, nil
	}
	c := res.Container
	if c.State == nil || c.Config == nil || c.Config.Labels["halvo.task"] != "true" {
		return nil, errors.New("docker: unexpected container under a task name")
	}
	st := &runtime.TaskState{ID: c.ID, Name: name, Labels: c.Config.Labels}
	if h := c.HostConfig; h != nil && !h.ReadonlyRootfs {
		st.Writable, st.ScratchBytes = true, scratchBytes(h.StorageOpt)
	}
	if created, err := time.Parse(time.RFC3339Nano, c.Created); err == nil {
		st.Created = created
	}
	switch {
	case c.State.Status == "created":
		st.Status = runtime.TaskCreated
	case c.State.Running && !c.State.Paused && !c.State.Restarting:
		st.Status = runtime.TaskRunning
	case c.State.Status == "exited":
		st.Status = runtime.TaskExited
		if c.State.ExitCode < 0 || c.State.ExitCode > 255 {
			return nil, errors.New("docker: invalid exit code")
		}
		st.ExitCode = int32(c.State.ExitCode)
	case c.State.Dead || c.State.Status == "dead":
		st.Status = runtime.TaskDead
	default:
		st.Status = runtime.TaskUnknown
	}
	return st, nil
}

func (r *Runtime) StartTask(ctx context.Context, id string) error { return r.Start(ctx, id) }
func (r *Runtime) SealTask(ctx context.Context, id string) error  { return r.sealStarted(ctx, id) }
func (r *Runtime) KillTask(ctx context.Context, id string) error {
	err := r.Kill(ctx, id)
	if err != nil && (isNotFound(err) || strings.Contains(err.Error(), "is not running")) {
		return nil
	}
	return err
}
func (r *Runtime) RemoveTask(ctx context.Context, id string) error {
	defer r.Sweep(ctx)
	_, err := r.client.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true})
	if isNotFound(err) {
		return nil
	}
	return err
}

// TaskOutput reads the task's Docker log since it started (driver local);
// the daemon passes it only through the redactor (D41).
func (r *Runtime) TaskOutput(ctx context.Context, id string, follow bool) (io.ReadCloser, error) {
	res, err := r.client.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: follow, Tail: "all"})
	if err != nil {
		return nil, err
	}
	return &muxReader{reader: res, closer: res}, nil
}

func (r *Runtime) WaitTask(ctx context.Context, id string) (int32, error) { return r.Wait(ctx, id) }

// ListTasks lists installer and fixup containers, and the containers through
// which a start looks at an image (OpenImage), which a killed daemon can leave
// behind.
func (r *Runtime) ListTasks(ctx context.Context) ([]runtime.TaskState, error) {
	res, err := r.client.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", "halvo.task=true")})
	if err != nil {
		return nil, err
	}
	var out []runtime.TaskState
	for _, c := range res.Items {
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		if !validTaskName(name) && !lookName(name) {
			continue
		}
		out = append(out, runtime.TaskState{ID: c.ID, Name: name, Labels: c.Labels, Created: time.Unix(c.Created, 0)})
	}
	return out, nil
}
