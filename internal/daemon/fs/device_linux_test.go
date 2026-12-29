//go:build linux

package fs

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestAttackMetadataDoesNotOpenFIFO(t *testing.T) {
	r, dir := fixture(t, Config{})
	fifo := filepath.Join(dir, "fifo")
	must(t, unix.Mkfifo(fifo, 0600))
	watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	must(t, err)
	defer func() { must(t, unix.Close(watch)) }()
	_, err = unix.InotifyAddWatch(watch, fifo, unix.IN_OPEN)
	must(t, err)
	_, err = r.Stat(context.Background(), "fifo")
	wantError(t, err, ErrNotRegular)
	_, err = r.Open(context.Background(), "fifo", 0)
	wantError(t, err, ErrNotRegular)
	wantError(t, r.Chmod(context.Background(), "fifo", 0600), ErrNotRegular)
	wantError(t, r.Chtimes(context.Background(), "fifo", time.Unix(1, 0), time.Unix(1, 0)), ErrNotRegular)
	buffer := make([]byte, 4096)
	_, err = unix.Read(watch, buffer)
	if !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("FIFO opened for I/O, inotify error=%v events=%x", err, buffer)
	}
}

func TestAttackDeviceRejectedBeforeDriverOpen(t *testing.T) {
	r, dir := fixture(t, Config{})
	// Linux makedev(1,5), /dev/zero, fits the syscall's int on both targets.
	err := unix.Mknod(filepath.Join(dir, "device"), unix.S_IFCHR|0600, 0x105)
	if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
		t.Skip("requires CAP_MKNOD; the required Docker run has this capability")
	}
	must(t, err)
	_, err = r.Stat(context.Background(), "device")
	wantError(t, err, ErrNotRegular)
	_, err = r.Open(context.Background(), "device", 0)
	wantError(t, err, ErrNotRegular)
	wantError(t, r.Chmod(context.Background(), "device", 0600), ErrNotRegular)
	wantError(t, r.Chtimes(context.Background(), "device", time.Unix(1, 0), time.Unix(1, 0)), ErrNotRegular)
	must(t, r.Remove(context.Background(), "device"))
}

func TestLinuxSeccompNoOpenat2(t *testing.T) {
	if os.Getenv("HALVO_TEST_NO_OPENAT2") != "1" {
		t.Skip("run explicitly under the review's openat2-ENOSYS seccomp profile")
	}
	r, err := New(context.Background(), t.TempDir(), Config{QuotaBytes: 1 << 20, Options: Options{MinFreeBytes: 1, Owner: testOwner()}})
	if r != nil {
		_ = r.Close(context.Background())
		t.Fatal("openat2 fallback was accepted")
	}
	wantError(t, err, ErrUnsupported)
}

func TestLinuxStatfsFragmentUnits(t *testing.T) {
	st := unix.Statfs_t{Bsize: 4096, Frsize: 1024, Bavail: 8}
	free, block, err := statfsSpace(st)
	must(t, err)
	if free != 8192 || block != 4096 {
		t.Fatal("mixed free/rounding units", free, block)
	}
	st.Frsize = 0
	free, block, err = statfsSpace(st)
	must(t, err)
	if free != 32768 || block != 4096 {
		t.Fatal("missing Bsize fallback", free, block)
	}
	st.Bavail = math.MaxUint64
	free, _, err = statfsSpace(st)
	must(t, err)
	if free != math.MaxInt64 {
		t.Fatal("free byte overflow", free)
	}
}

func TestLinuxProcReopenUnavailableIsReportedAtOpen(t *testing.T) {
	if os.Getenv("HALVO_TEST_NO_PROC_REOPEN") != "1" {
		t.Skip("run explicitly under the proc-reopen ENOENT fault profile")
	}
	dir := t.TempDir()
	anchor, err := os.OpenRoot(dir)
	must(t, err)
	probe, err := anchor.Open(".")
	must(t, err)
	must(t, probe.Close())
	must(t, anchor.Close())
	r, err := New(context.Background(), dir, Config{QuotaBytes: 1 << 20, Options: Options{MinFreeBytes: 1, Owner: testOwner()}})
	if r != nil {
		_ = r.Close(context.Background())
		t.Fatal("missing descriptor-reopen capability was accepted")
	}
	wantError(t, err, ErrUnsupported)
}
