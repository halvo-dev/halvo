package docker

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// D33: the kernel names the process that listens on a socket.
//
// Task: TASK-0642 AC-01
func TestSocketListener(t *testing.T) {
	dir, err := os.MkdirTemp("", "halvo") // the path of a socket has to be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	var config net.ListenConfig
	l, err := config.Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	// Docker reports the address with or without the scheme.
	for _, address := range []string{socket, "unix://" + socket} {
		if pid, err := SocketListener(t.Context(), address); err != nil || pid != os.Getpid() {
			t.Errorf("%s: process %d, %v; want %d", address, pid, err, os.Getpid())
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if pid, err := SocketListener(ctx, socket); !errors.Is(err, context.Canceled) {
		t.Errorf("without time: process %d, %v", pid, err)
	}
	if pid, err := SocketListener(t.Context(), filepath.Join(dir, "none")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no socket: process %d, %v", pid, err)
	}
}
