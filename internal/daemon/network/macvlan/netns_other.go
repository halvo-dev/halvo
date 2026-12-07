//go:build !linux

package macvlan

// HostNamespaces is unavailable off Linux: macvlan needs pidfd, setns and
// netdev egress hooks (SPEC-0013 D22, D23).
type HostNamespaces struct{}

func (HostNamespaces) Open(int, func() error) (Netns, error) { return nil, ErrGuardFailed }
func (HostNamespaces) Identity(int) (NSID, error)            { return NSID{}, ErrGuardFailed }
func (HostNamespaces) PathIdentity(string) (NSID, error)     { return NSID{}, ErrGuardFailed }
