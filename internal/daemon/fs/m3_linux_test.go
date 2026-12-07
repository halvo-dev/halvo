//go:build linux

package fs

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// SPEC-0003 AC-05: Lstat reports a FIFO and a device without opening either
// for I/O (inotify sees no IN_OPEN on the node).
// AC: SPEC-0003 AC-05
func TestAttackLstatDoesNotOpenFIFOOrDevice(t *testing.T) {
	r, dir := fixture(t, Config{})
	fifo := filepath.Join(dir, "fifo")
	must(t, unix.Mkfifo(fifo, 0600))
	nodes := []string{fifo}
	device := filepath.Join(dir, "device")
	err := unix.Mknod(device, unix.S_IFCHR|0600, 0x105) // /dev/zero
	switch {
	case err == nil:
		nodes = append(nodes, device)
	case errors.Is(err, unix.EPERM), errors.Is(err, unix.EACCES):
		t.Log("no CAP_MKNOD: the device half runs in the privileged container suite")
	default:
		t.Fatal(err)
	}
	watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	must(t, err)
	defer func() { must(t, unix.Close(watch)) }()
	for _, n := range nodes {
		_, err = unix.InotifyAddWatch(watch, n, unix.IN_OPEN)
		must(t, err)
	}
	for _, n := range nodes {
		e, err := r.Lstat(context.Background(), filepath.Base(n))
		must(t, err)
		want := uint32(unix.S_IFIFO)
		if filepath.Base(n) == "device" {
			want = unix.S_IFCHR
		}
		if e.Mode&unix.S_IFMT != want || e.Identity == "" {
			t.Fatalf("%s: %+v", n, e)
		}
	}
	buffer := make([]byte, 4096)
	if _, err = unix.Read(watch, buffer); !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("Lstat opened a node for I/O, inotify error=%v events=%x", err, buffer)
	}
}
