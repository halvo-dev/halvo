package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	daemonnetwork "github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/container"
	dockernetwork "github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// The macvlan side of SPEC-0013 (D2, D4, D22, D32(2)): halvo-macvlan, the
// holder image and the sandbox containers (macvlan.Docker).

// MacvlanNetwork inspects halvo-macvlan.
func (r *Runtime) MacvlanNetwork(ctx context.Context) (*macvlan.NetworkInfo, error) {
	res, err := r.client.NetworkInspect(ctx, macvlan.NetworkName, client.NetworkInspectOptions{})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if res.Network.Name != macvlan.NetworkName {
		return nil, nil
	}
	return networkInfo(res.Network)
}

// CustomNetwork inspects an operator's network (SPEC-0017 D4). Docker also answers to
// a part of an ID; the caller compares the name.
func (r *Runtime) CustomNetwork(ctx context.Context, name string) (*macvlan.NetworkInfo, error) {
	res, err := r.client.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return networkInfo(res.Network)
}

func networkInfo(n dockernetwork.Inspect) (*macvlan.NetworkInfo, error) {
	info := &macvlan.NetworkInfo{Name: n.Name, ID: n.ID, Scope: n.Scope, Bridge: n.Options["com.docker.network.bridge.name"],
		Driver: n.Driver, Parent: n.Options["parent"], Mode: n.Options["macvlan_mode"], IPv6: n.EnableIPv6, Internal: n.Internal, Labels: n.Labels, Containers: len(n.Containers)}
	for _, c := range n.IPAM.Config {
		if c.Subnet.Addr().Is4() {
			if info.Subnet.IsValid() {
				return nil, fmt.Errorf("docker: the network %s has more than one IPv4 subnet", n.Name)
			}
			info.Subnet, info.Gateway, info.Range = c.Subnet, c.Gateway, c.IPRange
		} else {
			info.IPv6 = true
		}
	}
	return info, nil
}

// CreateMacvlanNetwork creates halvo-macvlan exactly as D2 defines it.
func (r *Runtime) CreateMacvlanNetwork(ctx context.Context, s macvlan.NetworkSpec) error {
	yes, no := true, false
	_, err := r.client.NetworkCreate(ctx, macvlan.NetworkName, client.NetworkCreateOptions{
		Driver: "macvlan", EnableIPv4: &yes, EnableIPv6: &no,
		IPAM:    &dockernetwork.IPAM{Driver: "default", Config: []dockernetwork.IPAMConfig{{Subnet: s.Subnet, Gateway: s.Gateway}}},
		Options: map[string]string{"parent": s.Parent, "macvlan_mode": "private"},
		Labels:  s.Labels,
	})
	return err
}

// RemoveMacvlanNetwork removes halvo-macvlan; absent is no error.
func (r *Runtime) RemoveMacvlanNetwork(ctx context.Context) error {
	_, err := r.client.NetworkRemove(ctx, macvlan.NetworkName, client.NetworkRemoveOptions{})
	if isNotFound(err) {
		return nil
	}
	return err
}

// HolderImage inspects a local image by reference or ID: its
// content-addressed ID and its rootfs digest label (review F9).
func (r *Runtime) HolderImage(ctx context.Context, ref string) (*macvlan.HolderImage, error) {
	res, err := r.client.ImageInspect(ctx, ref)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	img := &macvlan.HolderImage{ID: res.ID}
	if res.Config != nil {
		img.Digest = res.Config.Labels["halvo.netns_holder.sha256"]
	}
	return img, nil
}

// ImportHolderImage imports the holder root filesystem as a local-only
// image (never pulled or pushed, SPEC-0002 D15) and returns the image ID
// the import reported.
func (r *Runtime) ImportHolderImage(ctx context.Context, ref, digest string, rootfs []byte) (string, error) {
	res, err := r.client.ImageImport(ctx, client.ImageImportSource{Source: bytes.NewReader(rootfs), SourceName: "-"}, ref, client.ImageImportOptions{
		Message: "halvod netns holder (SPEC-0013 D4)",
		Changes: []string{`ENTRYPOINT ["/halvod","` + macvlan.HoldCommand + `"]`, `LABEL halvo.netns_holder.sha256=` + digest},
	})
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Close() }()
	dec := json.NewDecoder(io.LimitReader(res, 1<<20))
	id := ""
	for {
		var frame struct {
			Status string `json:"status"`
			Error  string `json:"error"`
		}
		if err = dec.Decode(&frame); errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		if frame.Error != "" {
			return "", fmt.Errorf("docker: holder image import: %s", frame.Error)
		}
		if strings.HasPrefix(frame.Status, "sha256:") {
			id = strings.TrimSpace(frame.Status)
		}
	}
	if id == "" {
		return "", errors.New("docker: the holder image import reported no image ID")
	}
	return id, nil
}

// sandboxSysctls disable IPv6 (D32(2)) and router advertisements and
// SLAAC (D24) in the sandbox netns before any server joins it.
var sandboxSysctls = map[string]string{
	"net.ipv6.conf.all.disable_ipv6":     "1",
	"net.ipv6.conf.default.disable_ipv6": "1",
	"net.ipv6.conf.all.accept_ra":        "0",
	"net.ipv6.conf.default.accept_ra":    "0",
	"net.ipv6.conf.all.autoconf":         "0",
	"net.ipv6.conf.default.autoconf":     "0",
}

// CreateSandbox creates the sandbox container of D4 and D22.
func (r *Runtime) CreateSandbox(ctx context.Context, s macvlan.SandboxSpec) (string, error) {
	var defaults *daemonv1.NodeSettings
	if s.Custom && r.config.NodeSettings != nil {
		var err error
		if defaults, err = r.config.NodeSettings(ctx); err != nil {
			return "", err
		}
	}
	options, err := sandboxOptions(s, defaults)
	if err != nil {
		return "", err
	}
	res, err := r.client.ContainerCreate(ctx, options)
	if err != nil {
		return "", err
	}
	return res.ID, nil
}

// validSandbox checks a sandbox once more before Docker gets it: halvo-macvlan
// with an address, or an operator's network, where ports go without an address
// (a bridge) and never with one.
func validSandbox(s macvlan.SandboxSpec) bool {
	if !ids.Valid(ids.Server, s.ServerID) || s.Name != macvlan.SandboxPrefix+s.ServerID || s.UID == 0 || s.GID == 0 || !strings.HasPrefix(s.Image, "sha256:") {
		return false
	}
	if !s.Custom {
		return s.Network == macvlan.NetworkName && s.Address.Is4() && len(s.Ports) == 0
	}
	if !daemonnetwork.ValidCustomName(s.Network) || daemonnetwork.ReservedName(s.Network) {
		return false
	}
	if s.Address.IsValid() {
		return s.Address.Is4() && len(s.Ports) == 0
	}
	return runtime.CheckBindings(s.Ports) == nil
}

func sandboxOptions(s macvlan.SandboxSpec, defaults *daemonv1.NodeSettings) (client.ContainerCreateOptions, error) {
	if !validSandbox(s) {
		return client.ContainerCreateOptions{}, runtime.Failure("validation_failed")
	}
	pids := int64(32)
	host := &container.HostConfig{
		NetworkMode:   container.NetworkMode(s.Network),
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyDisabled},
		CapDrop:       []string{"ALL"}, SecurityOpt: []string{"no-new-privileges:true"}, ReadonlyRootfs: true, ReadonlyPaths: readonlyPaths(),
		Sysctls:   sandboxSysctls,
		Resources: container.Resources{Memory: 32 << 20, MemorySwap: 32 << 20, NanoCPUs: 100_000_000, PidsLimit: &pids},
		LogConfig: container.LogConfig{Type: "local", Config: map[string]string{"max-size": "1m", "max-file": "2"}},
	}
	config := &container.Config{
		Image: s.Image, Entrypoint: []string{"/halvod", macvlan.HoldCommand}, Cmd: []string{},
		User:   strconv.FormatUint(uint64(s.UID), 10) + ":" + strconv.FormatUint(uint64(s.GID), 10),
		Labels: map[string]string{"halvo.netns_for": s.ServerID},
	}
	endpoint := &dockernetwork.EndpointSettings{}
	if s.Address.IsValid() {
		endpoint.IPAMConfig = &dockernetwork.EndpointIPAMConfig{IPv4Address: s.Address}
	}
	if s.Custom {
		// SPEC-0017 D4: the server shares the resolv.conf of its sandbox, so
		// the resolvers of the node go here. The alias is the one that a server
		// has on the Halvo bridge; Docker's own bridge has none.
		dns, err := daemonnetwork.ContainerDNS(defaults)
		if err != nil {
			return client.ContainerCreateOptions{}, runtime.Failure("validation_failed")
		}
		host.DNS = dns
		if s.Network != dockernetwork.NetworkBridge {
			endpoint.Aliases = []string{hostname(s.ServerID)}
		}
		if len(s.Ports) > 0 {
			config.ExposedPorts, host.PortBindings = publish(s.Ports)
		}
	}
	return client.ContainerCreateOptions{Name: s.Name, Config: config, HostConfig: host,
		NetworkingConfig: &dockernetwork.NetworkingConfig{EndpointsConfig: map[string]*dockernetwork.EndpointSettings{s.Network: endpoint}}}, nil
}

// StartSandbox starts a sandbox container. A port that Docker cannot bind has
// the codes of Start.
func (r *Runtime) StartSandbox(ctx context.Context, id string) error {
	if _, err := r.client.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
		if code := bindFailure(err); code != "" {
			return code
		}
		return err
	}
	return r.sealStarted(ctx, id)
}

// InspectSandbox returns nil when no such sandbox exists.
func (r *Runtime) InspectSandbox(ctx context.Context, nameOrID string) (*macvlan.SandboxState, error) {
	res, err := r.client.ContainerInspect(ctx, nameOrID, client.ContainerInspectOptions{})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	c := res.Container
	if c.Config == nil || c.State == nil || !ids.Valid(ids.Server, c.Config.Labels["halvo.netns_for"]) {
		return nil, errors.New("docker: invalid sandbox container")
	}
	st := &macvlan.SandboxState{ID: c.ID, Name: c.Name, ServerID: c.Config.Labels["halvo.netns_for"], Running: c.State.Running}
	if c.State.Running {
		st.Pid = c.State.Pid
	}
	if c.HostConfig != nil {
		st.Network = string(c.HostConfig.NetworkMode)
	}
	if c.NetworkSettings != nil {
		st.SandboxKey, st.Networks = c.NetworkSettings.SandboxKey, len(c.NetworkSettings.Networks)
		if e := c.NetworkSettings.Networks[st.Network]; e != nil {
			st.Address, st.NetworkID = e.IPAddress, e.NetworkID
		}
	}
	return st, nil
}

// RemoveSandbox force-removes a sandbox; absent is no error.
func (r *Runtime) RemoveSandbox(ctx context.Context, nameOrID string) error {
	_, err := r.client.ContainerRemove(ctx, nameOrID, client.ContainerRemoveOptions{Force: true})
	if isNotFound(err) {
		return nil
	}
	return err
}

// WaitSandbox returns once the sandbox is not running.
func (r *Runtime) WaitSandbox(ctx context.Context, id string) error {
	_, err := r.Wait(ctx, id)
	return err
}

// ListSandboxes lists every sandbox container. The label alone does not make
// one: a server's container can have it from its image.
func (r *Runtime) ListSandboxes(ctx context.Context) ([]macvlan.SandboxState, error) {
	res, err := r.client.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", "halvo.netns_for")})
	if err != nil {
		return nil, err
	}
	var out []macvlan.SandboxState
	for _, c := range res.Items {
		if !hasName(c, macvlan.SandboxPrefix+c.Labels["halvo.netns_for"]) {
			continue
		}
		st, err := r.InspectSandbox(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		if st != nil {
			out = append(out, *st)
		}
	}
	return out, nil
}

// ServerContainer is the server container's netns container and process.
func (r *Runtime) ServerContainer(ctx context.Context, serverID string) (*macvlan.ServerState, error) {
	c, err := r.Find(ctx, serverID)
	if err != nil || c == nil {
		return nil, err
	}
	return &macvlan.ServerState{ID: c.ID, NetworkContainer: c.NetworkContainer, Running: c.Running, Pid: c.Pid}, nil
}
