package atomicfile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func openRoot(t *testing.T) (string, *os.Root) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return dir, root
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, de := range des {
		names = append(names, de.Name())
	}
	return names
}

// countDirSyncs counts directory fsyncs for the test.
func countDirSyncs(t *testing.T) *int {
	t.Helper()
	n := new(int)
	saved := syncDir
	syncDir = func(d *os.File) error {
		*n++
		return saved(d)
	}
	t.Cleanup(func() { syncDir = saved })
	return n
}

func TestWriteReplacesAndSyncsDirectory(t *testing.T) {
	syncs := countDirSyncs(t)
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	dir, root := openRoot(t)
	if err := os.WriteFile(filepath.Join(dir, "state"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(root, "state", []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "state")) //nolint:gosec // test directory
	if err != nil || string(got) != "new" {
		t.Fatalf("content %q, %v", got, err)
	}
	st, _ := os.Stat(filepath.Join(dir, "state"))
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v despite umask, want 0644", st.Mode().Perm())
	}
	// GA-11: the rename is only durable once the directory is synced.
	if *syncs != 1 {
		t.Fatalf("directory synced %d times, want 1", *syncs)
	}
	if names := entries(t, dir); len(names) != 1 {
		t.Fatalf("leftovers %v", names)
	}
}

func TestWriteInSubdirectory(t *testing.T) {
	syncs := countDirSyncs(t)
	dir, root := openRoot(t)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Write(root, "sub/f", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if names := entries(t, filepath.Join(dir, "sub")); len(names) != 1 || names[0] != "f" || *syncs != 1 {
		t.Fatalf("entries %v, syncs %d", names, *syncs)
	}
	for _, bad := range []string{"", "sub/", ".", ".."} {
		if err := Write(root, bad, nil, 0o600); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	if err := Write(root, "../escape", []byte("x"), 0o600); err == nil {
		t.Fatal("wrote outside the root")
	}
}

func TestWriteOwner(t *testing.T) {
	dir, root := openRoot(t)
	uid, gid := os.Getuid(), os.Getgid()
	if err := WriteWith(root, "f", []byte("x"), Options{Perm: 0o640, Owner: &Owner{UID: uid, GID: gid}}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, "f"))
	if err != nil {
		t.Fatal(err)
	}
	if sys := st.Sys().(*syscall.Stat_t); int(sys.Uid) != uid || int(sys.Gid) != gid || st.Mode().Perm() != 0o640 {
		t.Fatalf("owner %d:%d mode %v", sys.Uid, sys.Gid, st.Mode().Perm())
	}
}

// Every failure before the rename leaves the target and the directory as
// they were.
func TestWriteFailureKeepsTarget(t *testing.T) {
	injected := errors.New("injected")
	for name, fault := range map[string]func(){
		"partial write": func() {
			writeData = func(f *os.File, b []byte) (int, error) {
				n, _ := f.Write(b[:len(b)/2])
				return n, injected
			}
		},
		"file fsync": func() { syncFile = func(*os.File) error { return injected } },
	} {
		t.Run(name, func(t *testing.T) {
			savedWrite, savedSync := writeData, syncFile
			t.Cleanup(func() { writeData, syncFile = savedWrite, savedSync })
			fault()
			dir, root := openRoot(t)
			if err := os.WriteFile(filepath.Join(dir, "state"), []byte("committed"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := Write(root, "state", []byte("next generation"), 0o600); !errors.Is(err, injected) {
				t.Fatalf("err = %v", err)
			}
			got, _ := os.ReadFile(filepath.Join(dir, "state")) //nolint:gosec // test directory
			if !bytes.Equal(got, []byte("committed")) || len(entries(t, dir)) != 1 {
				t.Fatalf("target %q, entries %v", got, entries(t, dir))
			}
		})
	}
	t.Run("before rename", func(t *testing.T) {
		dir, root := openRoot(t)
		if err := os.WriteFile(filepath.Join(dir, "state"), []byte("committed"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := WriteWith(root, "state", []byte("next"), Options{Perm: 0o600, BeforeRename: func() error { return injected }})
		got, _ := os.ReadFile(filepath.Join(dir, "state")) //nolint:gosec // test directory
		if !errors.Is(err, injected) || string(got) != "committed" || len(entries(t, dir)) != 1 {
			t.Fatalf("err %v, target %q, entries %v", err, got, entries(t, dir))
		}
	})
}

// A symlink at the target is replaced, never followed.
func TestWriteDoesNotFollowSymlink(t *testing.T) {
	dir, root := openRoot(t)
	outside := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "state")); err != nil {
		t.Fatal(err)
	}
	if err := Write(root, "state", []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(outside); string(got) != "keep" { //nolint:gosec // test directory
		t.Fatalf("symlink followed: %q", got)
	}
	if st, _ := os.Lstat(filepath.Join(dir, "state")); !st.Mode().IsRegular() {
		t.Fatal("symlink not replaced")
	}
}

func TestWriteFile(t *testing.T) {
	syncs := countDirSyncs(t)
	base := t.TempDir()
	p := filepath.Join(base, "a", "b", "f")
	if err := WriteFile(p, []byte("x"), Options{Perm: 0o600}); err == nil {
		t.Fatal("missing directory created without MkdirPerm")
	}
	if err := WriteFile(p, []byte("x"), Options{Perm: 0o600, MkdirPerm: 0o700}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(base, "a"))
	if err != nil || st.Mode().Perm() != 0o700 || *syncs != 1 {
		t.Fatalf("parent %v %v, syncs %d", st.Mode(), err, *syncs)
	}
}

// A failed directory sync after the rename is reported as ErrNotDurable.
func TestWriteDirectorySyncFailure(t *testing.T) {
	injected := errors.New("injected")
	dir, root := openRoot(t)
	err := WriteWith(root, "state", []byte("x"), Options{Perm: 0o600, SyncDir: func(*os.File) error { return injected }})
	if !errors.Is(err, ErrNotDurable) || !errors.Is(err, injected) {
		t.Fatalf("err = %v", err)
	}
	if names := entries(t, dir); len(names) != 1 || names[0] != "state" {
		t.Fatalf("entries %v", names)
	}
}

// Volatile replaces the file without syncing it or the directory.
func TestWriteVolatile(t *testing.T) {
	syncs := countDirSyncs(t)
	savedSync := syncFile
	t.Cleanup(func() { syncFile = savedSync })
	fileSyncs := 0
	syncFile = func(f *os.File) error { fileSyncs++; return savedSync(f) }
	dir, root := openRoot(t)
	if err := WriteWith(root, "answer", []byte("ok\n"), Options{Perm: 0o644, Volatile: true}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "answer")) //nolint:gosec // test directory
	if string(got) != "ok\n" || *syncs != 0 || fileSyncs != 0 {
		t.Fatalf("content %q, dir syncs %d, file syncs %d", got, *syncs, fileSyncs)
	}
}
