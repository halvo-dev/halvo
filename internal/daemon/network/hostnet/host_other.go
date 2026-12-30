//go:build !linux

package hostnet

import (
	"context"
	"errors"
	"net/netip"
)

var errPlatform = errors.New("hostnet: only on Linux")

// System is only there on Linux.
type System struct{}

func (System) StartSlice(context.Context, string) error { return errPlatform }
func (System) StopSlice(context.Context, string) error  { return errPlatform }
func (System) Cgroup(string) (Cgroup, bool, error)      { return Cgroup{}, false, errPlatform }
func (System) CgroupOf(int) (string, error)             { return "", errPlatform }
func (System) Bindable(netip.AddrPort) error            { return errPlatform }
func (System) Idle(string) (bool, error)                { return false, errPlatform }

// Holders finds nothing.
func Holders(context.Context, netip.AddrPort) ([]string, error) { return nil, nil }
