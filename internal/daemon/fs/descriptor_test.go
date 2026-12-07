//go:build linux || darwin

package fs

import (
	"context"
	"os"
	"testing"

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
