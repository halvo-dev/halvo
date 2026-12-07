package layout

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

// fakeVolumes is a volume manager whose "volume" is a directory.
type fakeVolumes struct {
	dir     string
	created []string
}

func (f *fakeVolumes) Create(_ context.Context, id string, _ int64, ready func() error) error {
	f.created = append(f.created, id)
	if err := os.MkdirAll(f.Mountpoint(id), 0o750); err != nil {
		return err
	}
	return ready()
}
func (f *fakeVolumes) Remount(context.Context, string, int64) error { return nil }
func (f *fakeVolumes) Mountpoint(id string) string                  { return filepath.Join(f.dir, id) }

func owner() idmap.IDs {
	uid, gid := unix.Geteuid(), unix.Getegid()
	if uid == 0 {
		return idmap.IDs{UID: 1000, GID: 1000}
	}
	return idmap.IDs{UID: uid, GID: gid}
}

func newManager(t *testing.T, dir string, db *store.Store) *Manager {
	return &Manager{Volumes: &fakeVolumes{dir: dir}, Journal: db, Owner: owner()}
}

func openStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	db, err := store.Open(context.Background(), dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func listNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

// legacy builds an M1/M2 volume root holding the tenant tree, including
// tenant entries named data and recovery and a symlink to a host path.
func legacy(t *testing.T, mp string) {
	t.Helper()
	for name, content := range map[string]string{"server.properties": "motd=x", "world/level.dat": "lvl", "data/own": "tenant data dir", "recovery": "tenant file"} {
		p := filepath.Join(mp, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc/shadow", filepath.Join(mp, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(mp, "lost+found"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func checkMigrated(t *testing.T, m *Manager, id string) {
	t.Helper()
	mp := m.Volumes.Mountpoint(id)
	if got := listNames(t, mp); len(got) != 3 || got[0] != DataName || got[1] != "lost+found" || got[2] != RecoveryName {
		t.Fatal("volume root", got)
	}
	data := m.DataPath(id)
	if got := listNames(t, data); len(got) != 5 {
		t.Fatal("tenant tree", got)
	}
	if b, _ := os.ReadFile(filepath.Clean(filepath.Join(data, "data", "own"))); string(b) != "tenant data dir" {
		t.Fatal("tenant data/ entry lost")
	}
	if b, _ := os.ReadFile(filepath.Clean(filepath.Join(data, "recovery"))); string(b) != "tenant file" {
		t.Fatal("tenant recovery entry lost")
	}
	if target, err := os.Readlink(filepath.Join(data, "link")); err != nil || target != "/etc/shadow" {
		t.Fatal("symlink not moved as a link", target, err)
	}
	var st unix.Stat_t
	if err := unix.Lstat(m.RecoveryPath(id), &st); err != nil || st.Mode&0o7777 != 0o700 || int(st.Uid) != unix.Geteuid() {
		t.Fatal("recovery area", st.Mode&0o7777, st.Uid)
	}
	if err := unix.Lstat(data, &st); err != nil || st.Mode&0o7777 != DataMode || int(st.Uid) != m.Owner.UID {
		t.Fatal("data directory", st.Mode&0o7777, st.Uid)
	}
	if m.Mountpoint(id) != data {
		t.Fatal("containers would still mount the volume root")
	}
}

// D50: a legacy volume migrates into data/ with a journaled, idempotent
// sequence; a crash injected at every step resumes to the same tree.
func TestLegacyMigrationResumesAfterACrashAtEveryStep(t *testing.T) {
	for _, step := range []string{"mkdir", "fill", "publish", "recovery", ""} {
		t.Run("crash at "+step, func(t *testing.T) {
			stateDir, volumes := t.TempDir(), t.TempDir()
			db := openStore(t, stateDir)
			m := newManager(t, volumes, db)
			id := ids.New(ids.Server)
			legacy(t, m.Volumes.Mountpoint(id))
			errCrash := errors.New("crash")
			m.Hook = func(s string) error {
				if s == step {
					return errCrash
				}
				return nil
			}
			err := m.Ensure(context.Background(), id)
			if step != "" && !errors.Is(err, errCrash) {
				t.Fatal(err)
			}
			// Restart: a new manager on the same journal.
			_ = db.Close()
			db = openStore(t, stateDir)
			m = newManager(t, volumes, db)
			if err = m.Ensure(context.Background(), id); err != nil {
				t.Fatal(err)
			}
			checkMigrated(t, m, id)
			// Idempotent: a second run changes nothing.
			if err = m.Ensure(context.Background(), id); err != nil {
				t.Fatal(err)
			}
			checkMigrated(t, m, id)
		})
	}
}

// A legacy volume with a container of the server (here: a running
// installer task) is not migrated; the migration waits until no container
// of the server exists.
func TestNoMigrationWhileAContainerUsesTheVolume(t *testing.T) {
	db := openStore(t, t.TempDir())
	m := newManager(t, t.TempDir(), db)
	running := true
	m.InUse = func(context.Context, string) (bool, error) { return running, nil }
	id := ids.New(ids.Server)
	legacy(t, m.Volumes.Mountpoint(id))
	if err := m.Ensure(context.Background(), id); !errors.Is(err, ErrInUse) {
		t.Fatal(err)
	}
	if p, err := m.DataDir(context.Background(), id); err != nil || p != m.Volumes.Mountpoint(id) {
		t.Fatal("DataDir while running", p, err)
	}
	if err := m.Remount(context.Background(), id, 1<<30); err != nil {
		t.Fatal("remount refused", err)
	}
	if _, err := os.Lstat(filepath.Join(m.Volumes.Mountpoint(id), "server.properties")); err != nil {
		t.Fatal("moved while in use")
	}
	running = false // the start path removed the old container
	p, err := m.DataDir(context.Background(), id)
	if err != nil || p != m.DataPath(id) {
		t.Fatal(p, err)
	}
	checkMigrated(t, m, id)
}

// A fresh volume (SPEC-0002 create) gets the layout before any container.
func TestFreshVolumeGetsTheLayoutAtCreate(t *testing.T) {
	db := openStore(t, t.TempDir())
	m := newManager(t, t.TempDir(), db)
	id := ids.New(ids.Server)
	if err := m.Create(context.Background(), id, 1<<30, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := listNames(t, m.Volumes.Mountpoint(id)); len(got) != 2 {
		t.Fatal(got)
	}
	if got := listNames(t, m.DataPath(id)); len(got) != 0 {
		t.Fatal(got)
	}
	// A missing recovery area is recreated; a wrong mode is corrected.
	if err := os.Remove(m.RecoveryPath(id)); err != nil {
		t.Fatal(err)
	}
	if err := m.Ensure(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(m.RecoveryPath(id), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Ensure(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Lstat(m.RecoveryPath(id)); st.Mode().Perm() != 0o700 {
		t.Fatal(st.Mode())
	}
	// SPEC-0004 review M1: a data directory left 0700 (a migration) is
	// repaired to DataMode for the container user.
	if err := os.Chmod(m.DataPath(id), 0o700); err != nil { //nolint:gosec // a wrong mode under test
		t.Fatal(err)
	}
	if err := m.Ensure(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Lstat(m.DataPath(id)); st.Mode().Perm() != DataMode {
		t.Fatal("data mode not repaired", st.Mode())
	}
}

// A staging directory replaced by something else stops the migration
// (fail closed) instead of moving the tenant tree into it.
func TestSwappedStagingFailsClosed(t *testing.T) {
	db := openStore(t, t.TempDir())
	m := newManager(t, t.TempDir(), db)
	id := ids.New(ids.Server)
	mp := m.Volumes.Mountpoint(id)
	legacy(t, mp)
	m.Hook = func(s string) error {
		if s == "fill" {
			return errors.New("crash")
		}
		return nil
	}
	_ = m.Ensure(context.Background(), id)
	m.Hook = nil
	_, staging, _ := db.Layout(context.Background(), id)
	name := staging[:len(".halvo-layout-")+32]
	// Retain the original inode so the replacement cannot reuse its identity.
	if err := os.Rename(filepath.Join(mp, name), filepath.Join(mp, "original-staging")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(mp, name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := m.Ensure(context.Background(), id); !errors.Is(err, ErrLayout) {
		t.Fatal("swapped staging accepted", err)
	}
	if _, err := os.Lstat(filepath.Join(mp, "server.properties")); err != nil {
		t.Fatal("tenant tree moved into a swapped staging directory")
	}
}

// Review S2: a migration interrupted in "filling" does not resume while a
// container of the server (installer, fixup or server) exists; it resumes
// at the next quiescent point.
func TestInterruptedMigrationWaitsForQuiescence(t *testing.T) {
	db := openStore(t, t.TempDir())
	m := newManager(t, t.TempDir(), db)
	id := ids.New(ids.Server)
	mp := m.Volumes.Mountpoint(id)
	legacy(t, mp)
	m.Hook = func(s string) error {
		if s == "publish" {
			return errors.New("crash")
		}
		return nil
	}
	_ = m.Ensure(context.Background(), id)
	m.Hook = nil
	inUse := true
	m.InUse = func(context.Context, string) (bool, error) { return inUse, nil }
	if err := m.Ensure(context.Background(), id); !errors.Is(err, ErrInUse) {
		t.Fatal("resumed while a container exists", err)
	}
	if err := m.Remount(context.Background(), id, 1<<30); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := db.Layout(context.Background(), id); state != "filling" {
		t.Fatal("migration advanced while in use", state)
	}
	inUse = false
	if err := m.Ensure(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	checkMigrated(t, m, id)
}
