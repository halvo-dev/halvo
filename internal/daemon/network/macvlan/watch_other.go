//go:build !linux

package macvlan

import (
	"context"
	"errors"
)

// WatchAddresses needs NETLINK_ROUTE (Linux only).
func WatchAddresses(context.Context, func()) error {
	return errors.New("macvlan: address notifications need Linux")
}
