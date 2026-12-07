//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	iofs "io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// AC-48 (fs): Options validation.
// AC: SPEC-0002 AC-48
func TestOptionsValidation(t *testing.T) {
	owner := testOwner()
	for name, o := range map[string]Options{
		"negative reserve": {MinFreeBytes: -1, Owner: owner},
		"missing owner":    {},
		"uid 0":            {Owner: Owner{UID: 0, GID: owner.GID}},
		"gid 0":            {Owner: Owner{UID: owner.UID, GID: 0}},
		"negative uid":     {Owner: Owner{UID: -1, GID: owner.GID}},
		"uid -1 as 32 bit": {Owner: Owner{UID: 1<<32 - 1, GID: owner.GID}},
		"file setuid":      {Owner: owner, FileMode: 04644},
		"file sticky":      {Owner: owner, FileMode: 01644},
		"dir setgid":       {Owner: owner, DirMode: 02755},
		"file type bit":    {Owner: owner, FileMode: iofs.ModeDir | 0644},
	} {
		_, err := New(context.Background(), t.TempDir(), Config{QuotaBytes: 1 << 20, Options: o})
		if !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("%s: err = %v, want ErrInvalidConfig", name, err)
		}
	}
	for _, o := range []Options{{Owner: owner}, {Owner: owner, FileMode: 0600, DirMode: 0700, MinFreeBytes: 4096}} {
		r, err := New(context.Background(), t.TempDir(), Config{QuotaBytes: 1 << 20, Options: o})
		must(t, err)
		must(t, r.Close(context.Background()))
	}
}

func ownerAndMode(t *testing.T, path string) (Owner, iofs.FileMode) {
	t.Helper()
	var st unix.Stat_t
	must(t, unix.Lstat(path, &st))
	return Owner{UID: int(st.Uid), GID: int(st.Gid)}, iofs.FileMode(st.Mode & 0777)
}

// AC-48 (fs): every file and directory created through Create, WriteFile,
// Mkdir and MkdirAll carries Owner and the defined modes before its name is
// visible, independent of the umask.
// AC: SPEC-0002 AC-48
func TestOwnerAndModesBeforePublication(t *testing.T) {
	old := syscall.Umask(0077)
	defer syscall.Umask(old)
	owner := testOwner()
	r, dir := fixture(t, Config{Options: Options{Owner: owner, FileMode: 0640, DirMode: 0750}})
	// targets lists the names in the order fchown must see them, each still
	// absent at that moment.
	var targets []string
	calls := 0
	fchown = func(fd int, o Owner) error {
		calls++
		if o != owner {
			t.Errorf("fchown owner %v, want %v", o, owner)
		}
		if len(targets) == 0 {
			t.Fatal("unexpected fchown")
		}
		target := targets[0]
		targets = targets[1:]
		if _, err := os.Lstat(filepath.Join(dir, target)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is visible before fchown: %v", target, err)
		}
		return chownFD(fd, o)
	}
	defer func() { fchown = chownFD }()
	ctx := context.Background()
	targets = []string{"created", "written", "explicit", "dir", "a", "a/b", "a/b/c"}
	must(t, r.Create(ctx, "created", strings.NewReader("x"), 1, 0))
	must(t, r.WriteFile(ctx, "written", strings.NewReader("x"), 1, 0))
	must(t, r.WriteFile(ctx, "explicit", strings.NewReader("x"), 1, 0600))
	must(t, r.Mkdir(ctx, "dir", 0))
	must(t, r.MkdirAll(ctx, "a/b/c", 0))
	if calls != 7 {
		t.Fatalf("fchown calls = %d, want 7", calls)
	}
	for name, want := range map[string]iofs.FileMode{"created": 0640, "written": 0640, "explicit": 0600, "dir": 0750, "a": 0750, "a/b": 0750, "a/b/c": 0750} {
		got, mode := ownerAndMode(t, filepath.Join(dir, name))
		if got != owner || mode != want {
			t.Errorf("%s: owner %v mode %o, want %v %o", name, got, mode, owner, want)
		}
	}
	// MkdirAll keeps existing directories and Mkdir refuses them.
	must(t, r.MkdirAll(ctx, "a/b/c", 0))
	wantError(t, r.Mkdir(ctx, "dir", 0), ErrExists)
	assertNoTemps(t, dir)
}

func assertNoTemps(t *testing.T, dir string) {
	t.Helper()
	must(t, filepath.WalkDir(dir, func(path string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), ".halvo-") {
			t.Errorf("leftover temporary entry %s", path)
		}
		return nil
	}))
}

// AC-48 (fs): a forced fchown failure publishes nothing and leaves no
// temporary entry; an existing destination keeps its content.
// AC: SPEC-0002 AC-48
func TestFailedFchownPublishesNothing(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	must(t, r.WriteFile(ctx, "old", strings.NewReader("old"), 3, 0))
	fchown = func(int, Owner) error { return unix.EPERM }
	defer func() { fchown = chownFD }()
	wantError(t, r.Create(ctx, "new", strings.NewReader("x"), 1, 0), ErrPermission)
	wantError(t, r.WriteFile(ctx, "old", strings.NewReader("replaced"), 8, 0), ErrPermission)
	wantError(t, r.Mkdir(ctx, "dir", 0), ErrPermission)
	wantError(t, r.MkdirAll(ctx, "x/y", 0), ErrPermission)
	for _, name := range []string{"new", "dir", "x"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s published after a failed fchown: %v", name, err)
		}
	}
	fchown = chownFD
	if got := read(t, r, "old"); got != "old" {
		t.Fatalf("old content %q", got)
	}
	assertNoTemps(t, dir)
	// Accounting stays consistent: the root still reconciles and writes.
	_, err := r.DiskUsage(ctx)
	must(t, err)
	must(t, r.Create(ctx, "after", strings.NewReader("x"), 1, 0))
}

// AC-48 (fs): the inner reserve is enforced for daemon writes: a write that
// would leave less than MinFreeBytes free on the root's filesystem is refused.
// AC: SPEC-0002 AC-48
func TestInnerReserveRefusesBeyond(t *testing.T) {
	r, _ := fixture(t, Config{})
	free, block, err := space(int(r.dir.Fd()))
	must(t, err)
	// A reserve above the current free space refuses every write (the host
	// filesystem's free space moves, so an exact boundary would be racy; the
	// exact boundary is TestInnerReserveOn256MiBVolume on its own volume).
	r.cfg.Options.MinFreeBytes = free + 1<<30
	wantError(t, r.WriteFile(context.Background(), "big", strings.NewReader(strings.Repeat("x", int(4*block))), 4*block, 0), ErrNoSpace)
}
