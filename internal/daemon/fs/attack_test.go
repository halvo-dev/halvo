//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestAttackPaths(t *testing.T) {
	r, _ := fixture(t, Config{})
	ctx := context.Background()
	bad := []string{"../escape", "a/../../escape", "/etc/passwd", "\x00", "a\x00b", strings.Repeat("x", 4097), strings.Repeat("a/", 65) + "file", "a//b", "a/./b", "a/../b", "a\\..\\b", "\xff", ""}
	labels := []string{"traversal", "nested-traversal", "absolute", "nul", "embedded-nul", "overlong", "deep", "empty-component", "dot", "parent", "backslash", "invalid-utf8", "empty"}
	for i, name := range bad {
		t.Run(labels[i], func(t *testing.T) {
			checks := []error{r.WriteFile(ctx, name, strings.NewReader("attack"), 6, 0600), r.Create(ctx, name, strings.NewReader("attack"), 6, 0600), r.Mkdir(ctx, name, 0700), r.MkdirAll(ctx, name, 0700), r.Rename(ctx, name, "dest"), r.Rename(ctx, "source", name), r.Remove(ctx, name), r.RemoveAll(ctx, name), r.Chmod(ctx, name, 0777), r.Chtimes(ctx, name, time.Unix(1, 0), time.Unix(1, 0)), r.Symlink(ctx, "target", name)}
			_, err := r.Stat(ctx, name)
			checks = append(checks, err)
			_, err = r.Open(ctx, name, 0)
			checks = append(checks, err)
			_, err = r.ReadDir(ctx, name, 0, 1)
			checks = append(checks, err)
			for _, err := range checks {
				if !errors.Is(err, ErrOutsideRoot) && !errors.Is(err, ErrInvalidPath) && !errors.Is(err, ErrLimitExceeded) {
					t.Fatal(name, err)
				}
			}
		})
	}
	// Unicode lookalikes are literal filesystem names, never normalized into
	// traversal syntax. macOS may normalize accents; separators remain literal.
	for _, name := range []string{"．．", "․․", "..∕outside", "é", "e\u0301"} {
		must(t, r.WriteFile(ctx, name, strings.NewReader("inside"), 6, 0600))
		if got := read(t, r, name); got != "inside" {
			t.Fatal(got)
		}
	}
	for _, op := range []func() error{func() error { return r.Remove(ctx, ".") }, func() error { return r.RemoveAll(ctx, ".") }, func() error { return r.Rename(ctx, ".", "dest") }, func() error { return r.Rename(ctx, "source", ".") }, func() error { return r.Chmod(ctx, ".", 0777) }, func() error { return r.Chtimes(ctx, ".", time.Unix(1, 0), time.Unix(1, 0)) }} {
		wantError(t, op(), ErrInvalidPath)
	}
}

func TestAttackSymlinks(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	must(t, r.Create(ctx, "file", strings.NewReader("inside"), 6, 0600))
	must(t, os.Mkdir(filepath.Join(dir, "sub"), 0700))
	for name, target := range map[string]string{"passwd": "/etc/passwd", "loop": "loop", "inside": "file", "parent": "sub", "magic": "/proc/self/fd/0"} {
		must(t, os.Symlink(target, filepath.Join(dir, name)))
	}
	for _, name := range []string{"passwd", "loop", "inside", "parent/file", "magic"} {
		_, err := r.Open(ctx, name, 0)
		wantError(t, err, ErrSymlinkRefused)
		_, err = r.Stat(ctx, name)
		wantError(t, err, ErrSymlinkRefused)
		wantError(t, r.WriteFile(ctx, name, strings.NewReader("bad"), 3, 0600), ErrSymlinkRefused)
		wantError(t, r.Chmod(ctx, name, 0777), ErrSymlinkRefused)
		wantError(t, r.Chtimes(ctx, name, time.Unix(1, 0), time.Unix(1, 0)), ErrSymlinkRefused)
	}
	_, err := r.ReadDir(ctx, "parent", 0, 1)
	wantError(t, err, ErrSymlinkRefused)
	wantError(t, r.MkdirAll(ctx, "parent/nested", 0755), ErrSymlinkRefused)
	wantError(t, r.Rename(ctx, "file", "passwd"), ErrSymlinkRefused)
	wantError(t, r.Rename(ctx, "passwd", "new"), ErrSymlinkRefused)
	wantError(t, r.Remove(ctx, "parent/file"), ErrSymlinkRefused)
	if got := read(t, r, "file"); got != "inside" {
		t.Fatal(got)
	}
	entries, err := r.ReadDir(ctx, ".", 0, 256)
	must(t, err)
	found := false
	for _, e := range entries {
		if e.Name == "passwd" {
			found = e.Mode&unix.S_IFMT == unix.S_IFLNK
		}
	}
	if !found {
		t.Fatal("symlink metadata missing")
	}
	for _, name := range []string{"passwd", "loop", "inside", "magic"} {
		must(t, r.Remove(ctx, name))
	}
	must(t, r.RemoveAll(ctx, "parent"))
	_, err = r.Stat(ctx, "sub")
	must(t, err)
}

func TestAttackHardlink(t *testing.T) {
	r, dir := fixture(t, Config{})
	outside := filepath.Join(t.TempDir(), "outside")
	must(t, os.WriteFile(outside, []byte("outside"), 0600))
	must(t, os.Link(outside, filepath.Join(dir, "link")))
	ctx := context.Background()
	_, err := r.Open(ctx, "link", 0)
	wantError(t, err, ErrHardlinkRefused)
	_, err = r.Stat(ctx, "link")
	wantError(t, err, ErrHardlinkRefused)
	for _, err := range []error{r.WriteFile(ctx, "link", strings.NewReader("bad"), 3, 0600), r.Create(ctx, "link", strings.NewReader("bad"), 3, 0600), r.Chmod(ctx, "link", 0777), r.Chtimes(ctx, "link", time.Unix(1, 0), time.Unix(1, 0)), r.Rename(ctx, "link", "renamed")} {
		wantError(t, err, ErrHardlinkRefused)
	}
	usage, err := r.DiskUsage(ctx)
	must(t, err)
	if usage < 7 {
		t.Fatal(usage)
	}
	b, err := readFixtureFile(outside)
	must(t, err)
	if string(b) != "outside" {
		t.Fatal(string(b))
	}
	must(t, r.Remove(ctx, "link"))
	must(t, os.Link(outside, filepath.Join(dir, "again")))
	must(t, r.RemoveAll(ctx, "again"))
	b, err = readFixtureFile(outside)
	must(t, err)
	if string(b) != "outside" {
		t.Fatal(string(b))
	}
	must(t, os.Link(outside, filepath.Join(dir, "link")))
	// A single remaining link has no filesystem provenance. After the external
	// name is unlinked it is indistinguishable from a native in-root file.
	must(t, os.Remove(outside))
	if got := read(t, r, "link"); got != "outside" {
		t.Fatal(got)
	}
}

func TestAttackQuota(t *testing.T) {
	t.Run("many-small-writes", func(t *testing.T) {
		r, _ := fixture(t, Config{QuotaBytes: 64 << 10})
		denied := false
		for i := 0; i < 100; i++ {
			err := r.Create(context.Background(), strings.Repeat("a", i+1), strings.NewReader("x"), 1, 0600)
			if errors.Is(err, ErrQuotaExceeded) {
				denied = true
				break
			}
			must(t, err)
		}
		if !denied {
			t.Fatal("small files bypassed quota")
		}
		usage, err := r.DiskUsage(context.Background())
		must(t, err)
		if usage > r.cfg.QuotaBytes {
			t.Fatal(usage)
		}
	})
	t.Run("streaming", func(t *testing.T) {
		r, dir := fixture(t, Config{QuotaBytes: 64 << 10})
		wantError(t, r.WriteFile(context.Background(), "big", io.LimitReader(zeroReader{}, 1<<20), 16<<10, 0644), ErrQuotaExceeded)
		entries, err := os.ReadDir(dir)
		must(t, err)
		if len(entries) != 0 {
			t.Fatal(entries)
		}
	})
	t.Run("sparse", func(t *testing.T) {
		r, dir := fixture(t, Config{QuotaBytes: 64 << 10})
		anchor, err := os.OpenRoot(dir)
		must(t, err)
		defer func() { must(t, anchor.Close()) }()
		f, err := anchor.Create("sparse")
		must(t, err)
		must(t, f.Truncate(1<<20))
		must(t, f.Close())
		usage, err := r.DiskUsage(context.Background())
		must(t, err)
		if usage < 1<<20 {
			t.Fatal(usage)
		}
		wantError(t, r.Create(context.Background(), "new", strings.NewReader("x"), 1, 0600), ErrQuotaExceeded)
		wantError(t, r.Mkdir(context.Background(), "dir", 0700), ErrQuotaExceeded)
		must(t, r.Rename(context.Background(), "sparse", "moved"))
		must(t, r.Chmod(context.Background(), "moved", 0640))
	})
	t.Run("integer-overflow", func(t *testing.T) {
		r, _ := fixture(t, Config{})
		wantError(t, r.Create(context.Background(), "file", strings.NewReader(""), math.MaxInt64, 0600), ErrQuotaExceeded)
	})
}

func readFixtureFile(name string) ([]byte, error) {
	anchor, err := os.OpenRoot(filepath.Dir(name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = anchor.Close() }()
	return anchor.ReadFile(filepath.Base(name))
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestAttackSpecialFilesAndChmod(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	must(t, unix.Mkfifo(filepath.Join(dir, "fifo"), 0600))
	for _, call := range []func() error{func() error {
		f, err := r.Open(ctx, "fifo", 0)
		if f != nil {
			_ = f.Close()
		}
		return err
	}, func() error { _, err := r.Stat(ctx, "fifo"); return err }, func() error { return r.WriteFile(ctx, "fifo", strings.NewReader("bad"), 3, 0600) }, func() error { return r.Chmod(ctx, "fifo", 0777) }, func() error { return r.Chtimes(ctx, "fifo", time.Unix(1, 0), time.Unix(1, 0)) }} {
		wantError(t, call(), ErrNotRegular)
	}
	must(t, r.Create(ctx, "file", strings.NewReader(""), 0, 0600))
	for _, mode := range []iofs.FileMode{04755, 02755, 01755, 0755 | iofs.ModeSetuid | iofs.ModeSetgid | iofs.ModeSticky} {
		must(t, r.Chmod(ctx, "file", mode))
		var st unix.Stat_t
		must(t, unix.Stat(filepath.Join(dir, "file"), &st))
		if st.Mode&07000 != 0 {
			t.Fatalf("privileged mode: %o", st.Mode)
		}
	}
}

func TestAttackUnixSocket(t *testing.T) {
	// Unix socket names have a much smaller platform path limit than files.
	// A short temporary root keeps this attack independent of t.TempDir names.
	dir, err := os.MkdirTemp("", "fs-socket-")
	must(t, err)
	t.Cleanup(func() { must(t, os.RemoveAll(dir)) })
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(context.Background(), "unix", filepath.Join(dir, "socket"))
	must(t, err)
	defer func() { must(t, listener.Close()) }()
	r, err := New(context.Background(), dir, Config{QuotaBytes: 1 << 20, Options: Options{MinFreeBytes: 1, Owner: testOwner()}})
	must(t, err)
	defer func() { must(t, r.Close(context.Background())) }()
	_, err = r.Open(context.Background(), "socket", 0)
	wantError(t, err, ErrNotRegular)
	_, err = r.Stat(context.Background(), "socket")
	wantError(t, err, ErrNotRegular)
}
