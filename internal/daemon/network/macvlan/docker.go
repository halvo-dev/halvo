package macvlan

import (
	"context"
	"net/netip"
)

// NetworkInfo is the observed Docker network halvo-macvlan.
type NetworkInfo struct {
	Driver, Parent, Mode string
	Subnet               netip.Prefix
	Gateway              netip.Addr
	IPv6, Internal       bool
	Labels               map[string]string
	// Containers counts the endpoints attached to the network.
	Containers int
}

// NetworkSpec is halvo-macvlan as D2 defines it: driver macvlan,
// macvlan_mode=private on the parent, the pool's subnet and gateway, IPv4
// only (D32(2)).
type NetworkSpec struct {
	Parent  string
	Subnet  netip.Prefix
	Gateway netip.Addr
	Labels  map[string]string
}

// SandboxSpec is the sandbox container of D4 and D22: image
// halvo/netns-holder, `halvod netns-hold`, RestartPolicy no, CapDrop ALL,
// no-new-privileges, read-only rootfs, non-root, no mounts, on
// halvo-macvlan with the server's address and IPv6 disabled by sysctl.
type SandboxSpec struct {
	Name, ServerID, Image string
	Address               netip.Addr
	UID, GID              uint32
}

// SandboxState is an observed sandbox container.
type SandboxState struct {
	ID, Name, ServerID string
	Running            bool
	Pid                int
	// Address is the container's IPv4 address on halvo-macvlan.
	Address netip.Addr
	// SandboxKey is Docker's nsfs bind mount of the container's netns.
	SandboxKey string
}

// HolderImage is the observed local holder image.
type HolderImage struct {
	// ID is the content-addressed image ID, Digest its rootfs label.
	ID, Digest string
}

// ServerState is the server container as the guard sees it: the container
// whose network namespace it joined (NetworkMode container:<id>) and its
// process.
type ServerState struct {
	ID               string
	NetworkContainer string
	Running          bool
	Pid              int
}

// Docker is the Docker side of the macvlan mode (implemented in
// runtime/docker). Find-style methods return nil when absent.
type Docker interface {
	MacvlanNetwork(ctx context.Context) (*NetworkInfo, error)
	CreateMacvlanNetwork(ctx context.Context, s NetworkSpec) error
	RemoveMacvlanNetwork(ctx context.Context) error
	// HolderImage inspects a local image by reference or ID (nil when
	// absent).
	HolderImage(ctx context.Context, ref string) (*HolderImage, error)
	// ImportHolderImage imports the rootfs under ref and returns the image
	// ID the import reported.
	ImportHolderImage(ctx context.Context, ref, digest string, rootfs []byte) (string, error)
	CreateSandbox(ctx context.Context, s SandboxSpec) (string, error)
	StartSandbox(ctx context.Context, id string) error
	InspectSandbox(ctx context.Context, nameOrID string) (*SandboxState, error)
	// RemoveSandbox force-removes the sandbox; absent is no error.
	RemoveSandbox(ctx context.Context, nameOrID string) error
	// WaitSandbox returns once the sandbox is not running.
	WaitSandbox(ctx context.Context, id string) error
	ListSandboxes(ctx context.Context) ([]SandboxState, error)
	ServerContainer(ctx context.Context, serverID string) (*ServerState, error)
}

// HostNFT runs nft in the host network namespace.
type HostNFT interface {
	Apply(ctx context.Context, script string) error
	List(ctx context.Context, family, table string) ([]byte, error)
}
