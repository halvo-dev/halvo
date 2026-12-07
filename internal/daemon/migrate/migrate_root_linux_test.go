//go:build linux && halvo_root

package migrate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/legacyvolume"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

type stoppedServer struct{}

func (stoppedServer) Stop(context.Context, string) error { return nil }
func (stoppedServer) Running(string) bool                { return false }
func (stoppedServer) StopTimeout(string) time.Duration   { return time.Second }
func (stoppedServer) Evict(string)                       {}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type node struct {
	t       *testing.T
	db      *store.Store
	dirs    *datadir.Manager
	job     *Job
	servers string
	volumes string
	owner   idmap.IDs
	quota   *quota.Manager
}

// newNode: an XFS data filesystem with project quotas and an ext4 volume
// directory holding SPEC-0002 images.
func newNode(t *testing.T) *node {
	t.Helper()
	data := testfs.Filesystem(t, testfs.XFS, 3<<30)
	servers := filepath.Join(data, "servers")
	must(t, os.Mkdir(servers, 0o700))
	volumes := filepath.Join(t.TempDir(), "volumes")
	must(t, os.Mkdir(volumes, 0o700))
	db, err := store.Open(context.Background(), t.TempDir(), 1)
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	owner := idmap.IDs{UID: 100988, GID: 100988}
	q, report, err := quota.Detect(t.Context(), quota.Config{ServersDir: servers, FirstID: 1000000, LastID: 1000999, Owner: owner, UsernsRemap: true, Store: db, ProjidPath: filepath.Join(t.TempDir(), "projid")})
	if err != nil || report.ProbeError != "" {
		t.Fatal(err, report)
	}
	t.Cleanup(func() { _ = q.Close() })
	ledger := fs.NewLedger()
	dirs := datadir.New(datadir.Config{Quota: q, Ledger: ledger, ServersDir: servers, Reserve: 64 << 20, Store: db})
	ledger.SetCommitments(servers, dirs.Provider)
	job := &Job{DB: db, Dirs: dirs, Server: stoppedServer{}, Registry: stoppedServer{}, Host: legacyvolume.LinuxHost(), Ledger: ledger, VolumeDir: volumes, ServersDir: servers, StateDir: t.TempDir(), Owner: owner, Reserve: 64 << 20}
	t.Cleanup(func() {
		entries, _ := os.ReadDir(servers)
		for _, e := range entries {
			_ = unix.Unmount(filepath.Join(servers, e.Name()), unix.MNT_DETACH)
		}
	})
	return &node{t: t, db: db, dirs: dirs, job: job, servers: servers, volumes: volumes, owner: owner, quota: q}
}

// legacy builds a SPEC-0002 volume: an ext4 image with the D50 layout and
// a hostile tree (symlinks in every form, a hardlink, a FIFO, a device, a
// setuid file, remapped owners), attached and mounted on the data
// directory like the old daemon left it.
func (n *node) legacy(id string, extra int64) string {
	t := n.t
	img := filepath.Join(n.volumes, id+".img")
	testfs.Image(t, img, 256<<20, "100988:100988")
	mnt := filepath.Join(n.servers, id)
	must(t, os.Mkdir(mnt, 0o700))
	loop := testfs.Attach(t, img)
	must(t, unix.Mount(loop, mnt, "ext4", unix.MS_NOSUID|unix.MS_NODEV, ""))
	data := filepath.Join(mnt, "data")
	must(t, os.MkdirAll(filepath.Join(data, "world", "region"), 0o750))
	must(t, os.Mkdir(filepath.Join(mnt, "recovery"), 0o700))
	must(t, os.WriteFile(filepath.Join(data, "server.properties"), []byte("motd=hi\n"), 0o640))            //nolint:gosec // root test fixture
	must(t, os.WriteFile(filepath.Join(data, "world", "region", "r.0.0.mca"), make([]byte, 1<<20), 0o640)) //nolint:gosec // root test fixture
	if extra > 0 {
		must(t, os.WriteFile(filepath.Join(data, "big.bin"), make([]byte, extra), 0o640)) //nolint:gosec // root test fixture
	}
	must(t, os.Link(filepath.Join(data, "server.properties"), filepath.Join(data, "hard.properties")))
	must(t, os.Symlink("server.properties", filepath.Join(data, "rel")))
	must(t, os.Symlink("/etc/shadow", filepath.Join(data, "shadow")))
	must(t, os.Symlink("../../outside", filepath.Join(data, "outside")))
	must(t, os.Symlink("missing", filepath.Join(data, "dangling")))
	must(t, os.WriteFile(filepath.Join(data, "setuid"), []byte("x"), 0o4755)) //nolint:gosec // root test fixture
	must(t, syscall.Mkfifo(filepath.Join(data, "fifo"), 0o600))
	must(t, unix.Mknod(filepath.Join(data, "dev"), unix.S_IFCHR|0o600, int(unix.Mkdev(1, 3)))) //nolint:gosec // root test fixture
	for _, p := range []string{data, filepath.Join(data, "world"), filepath.Join(data, "world", "region"), filepath.Join(data, "server.properties"), filepath.Join(data, "world", "region", "r.0.0.mca"), filepath.Join(data, "setuid")} {
		must(t, os.Lchown(p, 100988, 100988))
	}
	must(t, os.Lchown(filepath.Join(data, "rel"), 165536, 165536))
	old := time.Unix(1600000000, 0)
	must(t, os.Chtimes(filepath.Join(data, "server.properties"), old, old))
	// The old daemon's records: a ready volume record with the layout done.
	must(t, n.db.Commit(context.Background(), &store.Server{ID: id, VolumeReady: true}, nil, nil))
	must(t, n.db.SetLayout(context.Background(), id, store.LayoutDone, ""))
	n.dirs.Track(id, 1<<30)
	return img
}

func (n *node) detect(id string) *store.Migration {
	got, err := legacyvolume.Detect(context.Background(), legacyvolume.LinuxHost(), n.volumes, n.servers, []string{id}, map[string]bool{id: true})
	if err != nil || len(got) != 1 || got[0].Image == "" || !got[0].LoopMounted || !got[0].Record {
		n.t.Fatal("detection", got, err)
	}
	m := &store.Migration{Phase: Detected, Image: got[0].Image, DiskBytes: 1 << 30}
	must(n.t, n.db.SetMigration(context.Background(), id, m))
	return m
}

// checkTree asserts the migrated tree: content, owners (native and
// remapped), modes without setuid, mtimes, symlinks literal and never
// followed, the hardlink kept, special files skipped, the project set.
func (n *node) checkTree(id string) {
	t := n.t
	data := filepath.Join(n.servers, id, "data")
	b, err := os.ReadFile(filepath.Join(data, "server.properties")) //nolint:gosec // root test fixture
	if err != nil || string(b) != "motd=hi\n" {
		t.Fatal("content", err)
	}
	for link, want := range map[string]string{"rel": "server.properties", "shadow": "/etc/shadow", "outside": "../../outside", "dangling": "missing"} {
		if got, err := os.Readlink(filepath.Join(data, link)); err != nil || got != want {
			t.Fatalf("symlink %s → %q, %v", link, got, err)
		}
	}
	var a, h, rel unix.Stat_t
	must(t, unix.Lstat(filepath.Join(data, "server.properties"), &a))
	must(t, unix.Lstat(filepath.Join(data, "hard.properties"), &h))
	must(t, unix.Lstat(filepath.Join(data, "rel"), &rel))
	if a.Ino != h.Ino || a.Uid != 100988 || rel.Uid != 165536 || a.Mtim.Sec != 1600000000 || a.Mode&0o777 != 0o640 {
		t.Fatalf("metadata %+v %+v", a, rel)
	}
	var s unix.Stat_t
	must(t, unix.Lstat(filepath.Join(data, "setuid"), &s))
	if s.Mode&unix.S_ISUID != 0 {
		t.Fatal("setuid kept")
	}
	for _, special := range []string{"fifo", "dev"} {
		if _, err := os.Lstat(filepath.Join(data, special)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("special file copied:", special)
		}
	}
	var root unix.Stat_t
	must(t, unix.Stat(filepath.Join(n.servers, id), &root))
	if root.Uid != uint32(n.owner.UID) || root.Mode&0o777 != 0o750 { //nolint:gosec // root test fixture
		t.Fatalf("data directory owner/mode %+v", root)
	}
	if err := n.dirs.Check(context.Background(), id, 1<<30); err != nil {
		t.Fatal("verify after migration", err)
	}
	// Review M1: the tenant tree root belongs to the container user with
	// the data mode, and the container user can actually write into it.
	var dataDir unix.Stat_t
	must(t, unix.Lstat(data, &dataDir))
	if dataDir.Uid != uint32(n.owner.UID) || dataDir.Gid != uint32(n.owner.GID) || dataDir.Mode&0o777 != 0o750 { //nolint:gosec // root test fixture
		t.Fatalf("data/ owner/mode %d:%d %o", dataDir.Uid, dataDir.Gid, dataDir.Mode&0o777)
	}
	n.writeAs(filepath.Join(data, "written-by-tenant"))
}

// writeAs creates path as the container user: on a locked OS thread whose
// filesystem IDs are the container user's (setfsuid drops the filesystem
// capabilities, so root's DAC override does not apply). The thread is never
// unlocked and ends with the goroutine.
func (n *node) writeAs(path string) {
	t := n.t
	for d := filepath.Dir(filepath.Dir(path)); d != "/" && d != "/tmp"; d = filepath.Dir(d) {
		_ = os.Chmod(d, 0o711) //nolint:gosec // root test: let the container user traverse the test directories
	}
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		_, _, _ = unix.Syscall(unix.SYS_SETFSGID, uintptr(n.owner.GID), 0, 0)
		_, _, _ = unix.Syscall(unix.SYS_SETFSUID, uintptr(n.owner.UID), 0, 0)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // test path
		if err == nil {
			err = f.Close()
		}
		done <- err
	}()
	if err := <-done; err != nil {
		t.Fatal("write as the container user:", err)
	}
	var st unix.Stat_t
	must(t, unix.Lstat(path, &st))
	if st.Uid != uint32(n.owner.UID) { //nolint:gosec // root test fixture
		t.Fatal("file not created as the container user", st.Uid)
	}
}

// AC-12: detection, every phase to switched, blocked until then, the image
// removed only after the next successful start, a second run does nothing.
// AC: SPEC-0004 AC-12
func TestMigrationEndToEnd(t *testing.T) {
	n := newNode(t)
	id := ids.New(ids.Server)
	img := n.legacy(id, 0)
	n.dirs.Block(id, datadir.ErrMigrationRequired)
	m := n.detect(id)
	if err := n.dirs.Check(context.Background(), id, 1<<30); !errors.Is(err, datadir.ErrMigrationRequired) {
		t.Fatal("not blocked", err)
	}
	must(t, n.job.Migrate(context.Background(), id, m))
	if m.Phase != AwaitingStart || m.Skipped != 2 {
		t.Fatalf("phase %s skipped %d", m.Phase, m.Skipped)
	}
	if _, err := os.Stat(img); err != nil {
		t.Fatal("image removed before the next start")
	}
	n.checkTree(id)
	n.job.Started(context.Background(), id)
	m, _ = n.db.Migration(context.Background(), id)
	if m.Phase != Done {
		t.Fatal(m.Phase)
	}
	if _, err := os.Stat(img); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("image kept after the start")
	}
	must(t, n.job.Pass(context.Background(), true))
	if again, _ := n.db.Migration(context.Background(), id); again.Phase != Done {
		t.Fatal("a done migration ran again")
	}
}

// AC-12, AC-23: a crash injected after the journal write of every phase
// resumes and ends with the same tree.
// AC: SPEC-0004 AC-12
func TestMigrationCrashEveryPhase(t *testing.T) {
	for _, phase := range []string{Stopping, SourceMounted, Sized, Staged, Copying, Verifying, Quiescing, Exchanging, Finalizing, Switched, AwaitingStart} {
		t.Run(phase, func(t *testing.T) {
			n := newNode(t)
			id := ids.New(ids.Server)
			n.legacy(id, 0)
			m := n.detect(id)
			crashed := false
			n.job.Hook = func(p string) error {
				if p == phase && !crashed {
					crashed = true
					return ErrCrash
				}
				return nil
			}
			if err := n.job.Migrate(context.Background(), id, m); !errors.Is(err, ErrCrash) {
				t.Fatal("no crash", err)
			}
			// A restarted daemon: a new job with the journal.
			old := n.job
			job := &Job{DB: old.DB, Dirs: old.Dirs, Server: old.Server, Registry: old.Registry, Host: old.Host, Ledger: old.Ledger, VolumeDir: old.VolumeDir, ServersDir: old.ServersDir, StateDir: old.StateDir, Owner: old.Owner, Reserve: old.Reserve}
			old.release(id, &store.Migration{})
			must(t, job.Restore(context.Background()))
			n.job = job
			m, _ = n.db.Migration(context.Background(), id)
			must(t, n.job.Migrate(context.Background(), id, m))
			if m.Phase != AwaitingStart {
				t.Fatal(m.Phase, m.ErrorCode)
			}
			n.checkTree(id)
		})
	}
}

// AC-12: a quota smaller than the data fails with disk_usage_above_limit,
// keeps the image and the loop volume, and a raised quota retries to done.
// AC: SPEC-0004 AC-12
func TestMigrationQuotaTooSmall(t *testing.T) {
	n := newNode(t)
	id := ids.New(ids.Server)
	img := n.legacy(id, 200<<20)
	m := n.detect(id)
	m.DiskBytes = 64 << 20
	must(t, n.db.SetMigration(context.Background(), id, m))
	must(t, n.job.Migrate(context.Background(), id, m))
	if m.Phase != Failed || m.ErrorCode != codeUsage {
		t.Fatal(m.Phase, m.ErrorCode)
	}
	if _, err := os.Stat(img); err != nil {
		t.Fatal("image touched")
	}
	if err := n.dirs.Check(context.Background(), id, 1<<30); !errors.Is(err, datadir.ErrMigrationRequired) {
		t.Fatal("unblocked after a failure", err)
	}
	m.DiskBytes = 1 << 30
	must(t, n.db.SetMigration(context.Background(), id, m))
	must(t, n.job.Pass(context.Background(), true))
	if m, _ = n.db.Migration(context.Background(), id); m.Phase != AwaitingStart {
		t.Fatal("retry", m.Phase, m.ErrorCode)
	}
}

// AC-12: an image that needs journal recovery fails storage_failed with the
// doctor fix; a foreign entry at the staging name fails storage_failed.
// AC: SPEC-0004 AC-12
func TestMigrationRefusals(t *testing.T) {
	n := newNode(t)
	id := ids.New(ids.Server)
	img := n.legacy(id, 0)
	must(t, unix.Unmount(filepath.Join(n.servers, id), 0))
	// Set needs_recovery in the unmounted image's superblock.
	f, err := os.OpenFile(img, os.O_RDWR, 0) //nolint:gosec // root test fixture
	must(t, err)
	var b [4]byte
	_, err = f.ReadAt(b[:], 1024+0x60)
	must(t, err)
	b[0] |= 0x04
	_, err = f.WriteAt(b[:], 1024+0x60)
	must(t, err)
	_ = f.Close()
	m := &store.Migration{Phase: Detected, Image: img, DiskBytes: 1 << 30}
	must(t, n.job.Migrate(context.Background(), id, m))
	if m.Phase != Failed || m.ErrorCode != codeStorage {
		t.Fatal(m.Phase, m.ErrorCode)
	}
	other := ids.New(ids.Server)
	n.legacy(other, 0)
	must(t, os.Mkdir(filepath.Join(n.servers, ".migrating-"+other), 0o700))
	m = n.detect(other)
	must(t, n.job.Migrate(context.Background(), other, m))
	if m.Phase != Failed || m.ErrorCode != codeStorage || !strings.Contains(m.ErrorCode, "storage") {
		t.Fatal("foreign staging entry", m.Phase, m.ErrorCode)
	}
}

// Review minors 3 and 4: a volume without the D50 layout is copied without
// lost+found; a symlinked data/ in a layout volume is never followed.
func TestMigrationWithoutLayoutAndSymlinkedData(t *testing.T) {
	n := newNode(t)
	id := ids.New(ids.Server)
	n.legacy(id, 0)
	// The pre-SPEC-0003 layout: no layout record, lost+found at the root.
	must(t, n.db.SetLayout(context.Background(), id, "", ""))
	m := n.detect(id)
	must(t, n.job.Migrate(context.Background(), id, m))
	if m.Phase != AwaitingStart {
		t.Fatal(m.Phase, m.ErrorCode)
	}
	if _, err := os.Lstat(filepath.Join(n.servers, id, "lost+found")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("lost+found copied", err)
	}
	if _, err := os.Lstat(filepath.Join(n.servers, id, "data", "server.properties")); err != nil {
		t.Fatal(err)
	}

	other := ids.New(ids.Server)
	n.legacy(other, 0)
	mnt := filepath.Join(n.servers, other)
	must(t, os.Rename(filepath.Join(mnt, "data"), filepath.Join(mnt, "real")))
	must(t, os.Symlink("/", filepath.Join(mnt, "data")))
	m = n.detect(other)
	must(t, n.job.Migrate(context.Background(), other, m))
	if m.Phase != Failed || m.ErrorCode != codeStorage {
		t.Fatal("symlinked data/ followed", m.Phase, m.ErrorCode)
	}
}

// Review minor 1: an entry that exists only in the copy fails the verify.
func TestMigrationVerifyDetectsExtraEntries(t *testing.T) {
	n := newNode(t)
	id := ids.New(ids.Server)
	n.legacy(id, 0)
	m := n.detect(id)
	n.job.Hook = func(phase string) error {
		if phase == Verifying {
			return os.WriteFile(filepath.Join(n.servers, ".migrating-"+id, "data", "extra"), []byte("x"), 0o600)
		}
		return nil
	}
	if err := n.job.Migrate(context.Background(), id, m); err != nil {
		t.Fatal(err)
	}
	if m.Phase != Failed || m.ErrorCode != codeStorage {
		t.Fatal("extra entry not detected", m.Phase, m.ErrorCode)
	}
}

// TASK-0066 finding: on a servers dir that lives on a loop-backed
// filesystem (newNode's D37 XFS), the quota self bind of a provisioned
// server has the loop device as its mountinfo source. After a daemon
// restart that server must not be detected as a legacy volume, and the
// migration's detach must neither unmount that bind nor detach the loop
// device backing the servers filesystem.
func TestSelfBindOnLoopBackedServersDirIsNotLegacy(t *testing.T) {
	n := newNode(t)
	id := ids.New(ids.Server)
	must(t, n.dirs.Create(t.Context(), id, 256<<20, func() error { return nil }))
	data := n.dirs.Mountpoint(id)
	bind := func() resources.Mount {
		t.Helper()
		f, err := os.Open("/proc/self/mountinfo")
		must(t, err)
		defer func() { _ = f.Close() }()
		mounts, err := resources.ParseMountinfo(f)
		must(t, err)
		m, ok := resources.Top(mounts, data)
		if !ok {
			t.Fatal("self bind missing on", data)
		}
		return m
	}
	before := bind()
	if !strings.HasPrefix(before.Source, "/dev/loop") || before.Root == "/" {
		t.Fatalf("fixture: want a self bind on a loop-backed filesystem, got %+v", before)
	}
	got, err := legacyvolume.Detect(t.Context(), legacyvolume.LinuxHost(), n.volumes, n.servers, []string{id}, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("self bind detected as legacy: %+v %v", got, err)
	}
	must(t, legacyvolume.DetachFromDataDir(t.Context(), legacyvolume.LinuxHost(), data, n.job.image(id)))
	if after := bind(); after != before {
		t.Fatalf("self bind changed: %+v -> %+v", before, after)
	}
	notDetached := func() {
		t.Helper()
		autoclear, err := os.ReadFile(filepath.Join("/sys/block", filepath.Base(before.Source), "loop", "autoclear"))
		if err != nil || strings.TrimSpace(string(autoclear)) != "0" {
			t.Fatalf("servers filesystem loop device %s detached: autoclear %q %v", before.Source, autoclear, err)
		}
	}
	notDetached()

	// Review F2: the whole servers filesystem (root "/" of its loop
	// device) on another server's data directory is a loop volume by
	// detection (b), but its device is neither that server's image nor
	// mounted only there: it is unmounted from the data directory and
	// never detached.
	other := ids.New(ids.Server)
	otherData := filepath.Join(n.servers, other)
	must(t, os.Mkdir(otherData, 0o700))
	must(t, unix.Mount(before.Source, otherData, "xfs", unix.MS_NOSUID|unix.MS_NODEV, "prjquota"))
	got, err = legacyvolume.Detect(t.Context(), legacyvolume.LinuxHost(), n.volumes, n.servers, []string{other}, nil)
	if err != nil || len(got) != 1 || !got[0].LoopMounted {
		t.Fatalf("root loop mount not detected: %+v %v", got, err)
	}
	must(t, legacyvolume.DetachFromDataDir(t.Context(), legacyvolume.LinuxHost(), otherData, n.job.image(other)))
	if mounted, err := n.job.mountPoint(otherData); err != nil || mounted {
		t.Fatalf("root loop mount left on the data directory: %v %v", mounted, err)
	}
	notDetached()
}
