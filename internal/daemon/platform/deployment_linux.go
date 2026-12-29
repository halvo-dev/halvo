//go:build linux

package platform

import (
	"context"
	"errors"
	"net"

	"golang.org/x/sys/unix"
)

// socketPeer reads SO_PEERCRED of a connection to the socket: the process that
// called listen on it, which is dockerd or, with socket activation, systemd.
func socketPeer(ctx context.Context, socket string) (int, error) {
	conn, err := new(net.Dialer).DialContext(ctx, "unix", socket)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, errors.New("not a Unix socket")
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var optErr error
	if err = raw.Control(func(fd uintptr) {
		cred, optErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if optErr != nil {
		return 0, optErr
	}
	return int(cred.Pid), nil
}

// writableDir fails for a directory on a read-only mount, too.
func writableDir(dir string) error { return unix.Access(dir, unix.W_OK) }
