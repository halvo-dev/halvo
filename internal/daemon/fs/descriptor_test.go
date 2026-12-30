//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestDupDataDirPinsIdentity(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	f, err := r.DupDataDir(ctx)
	must(t, err)
	defer func() { _ = f.Close() }()
	var st unix.Stat_t
	must(t, unix.Fstat(int(f.Fd()), &st))
	if identity(st) != r.key || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		t.Fatal("duplicate changed identity or type")
	}
	flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFD, 0)
	must(t, err)
	if flags&unix.FD_CLOEXEC == 0 {
		t.Fatal("duplicate leaked across exec")
	}
	must(t, os.Rename(dir, dir+"-pinned"))
	t.Cleanup(func() { _ = os.Rename(dir+"-pinned", dir) })
	must(t, os.Symlink(t.TempDir(), dir))
	t.Cleanup(func() { _ = os.Remove(dir) })
	dup, err := r.DupDataDir(ctx)
	must(t, err)
	defer func() { _ = dup.Close() }()
	must(t, unix.Fstat(int(dup.Fd()), &st))
	if identity(st) != r.key {
		t.Fatal("on-disk symlink swap redirected the duplicate")
	}
	// Registry retirement eventually closes the fs handle. A prior duplicate
	// remains caller-owned; no new descriptor can be acquired afterwards.
	must(t, r.Close(ctx))
	_, err = r.DupDataDir(ctx)
	wantError(t, err, ErrClosed)
	must(t, unix.Fstat(int(f.Fd()), &st))
}

func TestDupDataDirRefusesFenceAndCancellation(t *testing.T) {
	g := NewRepairGate()
	r, _ := fixture(t, Config{Gate: g})
	g.mu.Lock()
	g.fenced = true
	g.mu.Unlock()
	_, err := r.DupDataDir(context.Background())
	wantError(t, err, ErrFenced)
	g.mu.Lock()
	g.fenced = false
	g.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = r.DupDataDir(ctx)
	wantError(t, err, context.Canceled)
}

// readOnlyNeeded is set by the root suite, which must get a descriptor.
var readOnlyNeeded = runtime.GOOS != "linux"

// readOnlyFixture opens "archive" and returns its read-only descriptor, or
// nil where the kernel does not allow one: Linux without CAP_SYS_ADMIN.
func readOnlyFixture(t *testing.T) (*Reader, *os.File, string) {
	t.Helper()
	r, dir := fixture(t, Config{})
	name := filepath.Join(dir, "archive")
	must(t, os.WriteFile(name, []byte("content"), 0600))
	src, err := r.Open(t.Context(), "archive", 0)
	must(t, err)
	t.Cleanup(func() { _ = src.Close() })
	f, err := src.ReadOnlyFile()
	if err != nil && !readOnlyNeeded {
		wantError(t, err, ErrPermission)
		if f != nil {
			t.Fatal("a refusal came with a descriptor")
		}
		return src, nil, name
	}
	must(t, err)
	t.Cleanup(func() { _ = f.Close() })
	return src, f, name
}

// Task: TASK-0577 AC-01
// SPEC-0003 D60: the helper's descriptor reads the opened file, also after its
// name is gone, and cannot write.
func TestReadOnlyFileReadsAndNeverWrites(t *testing.T) {
	src, f, name := readOnlyFixture(t)
	if f == nil {
		return
	}
	flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0)
	must(t, err)
	if flags&unix.O_ACCMODE != unix.O_RDONLY {
		t.Fatal("not opened for reading only", flags)
	}
	flags, err = unix.FcntlInt(f.Fd(), unix.F_GETFD, 0)
	must(t, err)
	if flags&unix.FD_CLOEXEC == 0 {
		t.Fatal("leaked across exec")
	}
	if _, err = f.WriteAt([]byte("x"), 0); !errors.Is(err, unix.EBADF) {
		t.Fatal("write", err)
	}
	if err = f.Truncate(0); err == nil {
		t.Fatal("truncated")
	}
	// Another file with the same name changes nothing, nor does Close.
	must(t, os.Rename(name, name+"-old"))
	must(t, os.WriteFile(name, []byte("another"), 0600))
	must(t, src.Close())
	got := make([]byte, 7)
	if _, err = f.ReadAt(got, 0); err != nil || string(got) != "content" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err = src.ReadOnlyFile(); err == nil {
		t.Fatal("a closed reader gave out a descriptor")
	}
}

// Task: TASK-0577 AC-01
// The descriptor's own name in /dev/fd (on Linux /proc/self/fd) opens the file
// for reading and never for writing.
func TestReadOnlyFileCannotBeReopenedForWriting(t *testing.T) {
	_, f, _ := readOnlyFixture(t)
	if f == nil {
		return
	}
	self := fmt.Sprintf("/dev/fd/%d", f.Fd())
	again, err := unix.Open(self, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	must(t, err)
	_ = unix.Close(again)
	for _, flag := range []int{unix.O_WRONLY, unix.O_RDWR, unix.O_WRONLY | unix.O_TRUNC, unix.O_WRONLY | unix.O_APPEND} {
		if w, err := unix.Open(self, flag|unix.O_CLOEXEC, 0); err == nil {
			_ = unix.Close(w)
			t.Errorf("opened for writing with flags %#x", flag)
		}
	}
	if runtime.GOOS == "linux" {
		for what, change := range map[string]func() error{
			"truncate": func() error { return os.Truncate(self, 0) },
			"chmod":    func() error { return os.Chmod(self, 0600) },
			"chown":    func() error { return os.Chown(self, 1, 1) },
			"times":    func() error { return os.Chtimes(self, time.Unix(1, 0), time.Unix(1, 0)) },
			"fchmod":   func() error { return f.Chmod(0777) },
			"xattr":    func() error { return unix.Setxattr(self, "user.halvo", []byte("x"), 0) },
		} {
			if err := change(); !errors.Is(err, unix.EROFS) {
				t.Errorf("%s: %v", what, err)
			}
		}
	}
	if b, err := io.ReadAll(io.NewSectionReader(f, 0, 64)); err != nil || string(b) != "content" {
		t.Fatalf("%q %v", b, err)
	}
}
