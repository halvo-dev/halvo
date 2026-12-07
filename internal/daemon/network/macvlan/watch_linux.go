//go:build linux

package macvlan

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

// WatchAddresses subscribes to the kernel's address and link changes on a
// NETLINK_ROUTE socket (D5, D8) and calls changed for every notification
// batch (and on an overflow, which may have lost one) until ctx ends.
func WatchAddresses(ctx context.Context, changed func()) error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	if err = unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: unix.RTMGRP_IPV4_IFADDR | unix.RTMGRP_IPV6_IFADDR | unix.RTMGRP_LINK}); err != nil {
		_ = unix.Close(fd)
		return err
	}
	// A receive timeout lets the loop observe ctx without closing the fd
	// under a blocked read.
	tv := unix.NsecToTimeval(int64(time.Second))
	if err = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv); err != nil {
		_ = unix.Close(fd)
		return err
	}
	go func() {
		defer func() { _ = unix.Close(fd) }()
		buf := make([]byte, 1<<16)
		for ctx.Err() == nil {
			_, _, err := unix.Recvfrom(fd, buf, 0)
			switch {
			case err == nil, errors.Is(err, unix.ENOBUFS):
				changed()
			case errors.Is(err, unix.EAGAIN), errors.Is(err, unix.EINTR):
			default:
				// An unexpected socket error: the 10 s comparison of the
				// host addresses still covers every change (D8).
				changed()
				return
			}
		}
	}()
	return nil
}
