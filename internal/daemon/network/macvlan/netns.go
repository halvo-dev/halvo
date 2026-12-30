package macvlan

import (
	"context"
	"errors"
)

// ErrProcessGone says that a process ended before its namespace was read. It
// has no network anymore.
var ErrProcessGone = errors.New("the process exited")

// NSID is a namespace identity: the nsfs device and inode of
// /proc/<pid>/ns/net (D22).
type NSID struct{ Dev, Ino uint64 }

// Valid reports a non-zero identity.
func (n NSID) Valid() bool { return n.Ino != 0 }

// Namespaces opens network namespaces by process (implemented with pidfd,
// setns and nsenter on Linux, faked in tests).
type Namespaces interface {
	// Open is D22 and D27(4): pidfd_open on pid, owned() (the PID still
	// belongs to the sandbox), open /proc/<pid>/ns/net and fstat it, then
	// the pidfd must still be alive and owned() true again; otherwise the
	// fd is discarded and Open fails.
	Open(pid int, owned func() error) (Netns, error)
	// Identity is the netns identity of pid, read while a pidfd on it is
	// held and confirmed alive afterwards (the server process, D22). A
	// process that ended before or meanwhile is ErrProcessGone.
	Identity(pid int) (NSID, error)
	// PathIdentity is the identity of an nsfs file (Docker's SandboxKey).
	PathIdentity(path string) (NSID, error)
}

// Netns is an opened sandbox network namespace.
type Netns interface {
	ID() NSID
	// Alive reports that the sandbox process the namespace was opened
	// through has not exited.
	Alive() bool
	// NFT runs `nsenter --net=/proc/self/fd/3 nft <args>` with the
	// namespace as fd 3 and stdin as the script (D22).
	NFT(ctx context.Context, stdin []byte, args ...string) ([]byte, error)
	// IPv6Disabled checks net.ipv6.conf.*.disable_ipv6 = 1 on every
	// interface of the namespace (D32(2)); a kernel without IPv6 passes.
	IPv6Disabled() error
	// Isolate sets every non-loopback interface of the namespace down
	// (D33: a quarantined server sends nothing while it stops).
	Isolate() error
	Close() error
}
