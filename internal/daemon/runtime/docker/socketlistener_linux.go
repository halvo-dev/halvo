package docker

import (
	"cmp"
	"context"
	"errors"
	"net"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// listenerTimeout bounds the connection to a socket whose process hangs.
const listenerTimeout = 2 * time.Second

// SocketListener connects to a unix socket and asks the kernel which process
// listens on it. The process itself has no part in the answer.
func SocketListener(ctx context.Context, socket string) (int, error) {
	dialer := net.Dialer{Timeout: listenerTimeout}
	conn, err := dialer.DialContext(ctx, "unix", strings.TrimPrefix(socket, "unix://"))
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	raw, err := conn.(*net.UnixConn).SyscallConn()
	if err != nil {
		return 0, err
	}
	var peer *unix.Ucred
	var peerErr error
	err = raw.Control(func(fd uintptr) {
		peer, peerErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if err = cmp.Or(err, peerErr); err != nil {
		return 0, err
	}
	if peer.Pid <= 0 {
		return 0, errors.New("its process cannot be seen here") // in another PID namespace
	}
	return int(peer.Pid), nil
}
