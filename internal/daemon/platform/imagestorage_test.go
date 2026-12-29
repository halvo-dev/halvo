package platform

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
)

const (
	// otherFilesystem is a real filesystem that is not the one of temporary
	// directories.
	otherFilesystem = "/dev"
	testSnapshotter = "overlayfs"
	testReserve     = 1 << 30
	gib             = 1 << 30
)

// containerdHost is a host on which a containerd runs that keeps the layers of
// testSnapshotter in its root.
type containerdHost struct{ root, proc, config string }

const testSocket = "/run/containerd/containerd.sock"

func newContainerdHost(t *testing.T) containerdHost {
	t.Helper()
	h := containerdHost{root: t.TempDir(), proc: t.TempDir()}
	h.config = filepath.Join(h.proc, "config.toml")
	db := filepath.Join(h.root, "io.containerd.metadata.v1.bolt", "meta.db")
	if err := errors.Join(
		os.Mkdir(h.layers(), 0o700),
		os.Mkdir(filepath.Dir(db), 0o700),
		os.WriteFile(db, nil, 0o600),
		os.WriteFile(h.config, []byte("root = \""+h.root+"\"\n"), 0o600),
		os.MkdirAll(filepath.Join(h.proc, "20", "fd"), 0o700),
		os.Symlink(db, filepath.Join(h.proc, "20", "fd", "7")),
	); err != nil {
		t.Fatal(err)
	}
	return h
}

// layers is the directory of the snapshotter.
func (h containerdHost) layers() string {
	return filepath.Join(h.root, "io.containerd.snapshotter.v1."+testSnapshotter)
}

// mount puts the directory of the snapshotter on another filesystem, as zfs and
// btrfs need it.
func (h containerdHost) mount(t *testing.T) { h.mountOn(t, otherFilesystem) }

func (h containerdHost) mountOn(t *testing.T, dir string) {
	t.Helper()
	if err := errors.Join(os.Remove(h.layers()), os.Symlink(dir, h.layers())); err != nil {
		t.Fatal(err)
	}
}

// listener is a docker.SocketListener: containerd listens on testSocket, until
// stop.
func (h containerdHost) listener(_ context.Context, socket string) (int, error) {
	if _, err := os.Stat(filepath.Join(h.proc, "20")); err != nil || socket != testSocket {
		return 0, errors.New("nobody listens")
	}
	return 20, nil
}

func (h containerdHost) stop(t *testing.T) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(h.proc, "20")); err != nil {
		t.Fatal(err)
	}
}

func (h containerdHost) storage(d interface {
	ImageStore(ctx context.Context) (docker.ImageStore, error)
}, dataRoot string, logger *slog.Logger) *imageStorage {
	return &imageStorage{docker: d, dataRoot: dataRoot, host: docker.Host{Proc: os.DirFS(h.proc), ContainerdConfig: h.config, Listener: h.listener}, logger: logger}
}

func storageCheck(t *testing.T, s *imageStorage) doctor.Check {
	t.Helper()
	store, dirs, err := s.find(t.Context())
	return imageStorageCheck(store, dirs, err, s.host.ContainerdConfig)
}

// pullNode is a node with an image puller as platform.Run builds it. Its Docker
// pulls an image of one GiB, so a pull reserves three.
type pullNode struct {
	store    docker.ImageStore
	storeErr error
	pulled   []string
	during   func()

	host                 containerdHost
	dataRoot, containerd string
	storage              *imageStorage
	disks                *diskAdmissions
	puller               *image.Puller
	log                  bytes.Buffer
}

func (n *pullNode) ImageStore(context.Context) (docker.ImageStore, error) { return n.store, n.storeErr }
func (n *pullNode) Present(context.Context, string) (bool, error)         { return false, nil }
func (n *pullNode) Tag(context.Context, string, string) error             { return nil }
func (n *pullNode) Pull(_ context.Context, ref string, _ *image.Credential) error {
	n.pulled = append(n.pulled, ref)
	if n.during != nil {
		n.during()
	}
	return nil
}

func (n *pullNode) Check(context.Context, image.Reference, int64) (image.Checked, error) {
	return image.Checked{Digest: "sha256:" + strings.Repeat("a", 64), Compressed: gib}, nil
}

var (
	overlay2   = docker.ImageStore{Driver: "overlay2"}
	containerd = docker.ImageStore{Driver: testSnapshotter, Containerd: true, Socket: testSocket}
)

// newPullNode has dataRoot and containerd's directory on two filesystems, or
// on one if dataRoot is a temporary directory.
func newPullNode(t *testing.T, dataRoot string, store docker.ImageStore) *pullNode {
	t.Helper()
	n := &pullNode{store: store, dataRoot: dataRoot, host: newContainerdHost(t)}
	n.containerd = n.host.root
	logger := slog.New(slog.NewTextHandler(&n.log, nil))
	n.disks = newDiskAdmissions(runtime.NewAdmission(nil, testReserve, 0), dataRoot, testReserve)
	n.storage = n.host.storage(n, dataRoot, logger)
	set, err := image.NewSet(nil, []string{"registry.test/eggs/"})
	if err != nil {
		t.Fatal(err)
	}
	n.puller = newPuller(config.Config{ImageMaxCompressed: 10 * gib}, set, n, n, n.storage, n.disks, logger)
	return n
}

// free sets the free space of the filesystem of path, above the reserve.
func (n *pullNode) free(path string, bytes uint64) {
	n.disks.For(path).Free = func(context.Context) (uint64, error) { return testReserve + bytes, nil }
}

func (n *pullNode) pull(t *testing.T) error {
	t.Helper()
	before := len(n.pulled)
	_, _, err := n.puller.Ensure(t.Context(), "srv", "registry.test/eggs/yolk:v1")
	if pulled := len(n.pulled) > before; pulled != (err == nil) {
		t.Fatalf("pulled %v, %v", pulled, err)
	}
	return err
}

// room is the most that another reservation on the filesystem of path can get
// in whole GiB.
func (n *pullNode) room(t *testing.T, path string) uint64 {
	t.Helper()
	a := n.disks.For(path)
	defer a.Unhold("room")
	got := uint64(0)
	for a.Hold(t.Context(), "room", (got+1)*gib) == nil {
		got++
	}
	return got
}

// D33, S-06: only the filesystem that receives the image decides about a pull,
// and the refusal names it.
//
// Task: TASK-0642 AC-01
func TestAttackPullChecksTheImageStore(t *testing.T) {
	for name, c := range map[string]struct {
		store docker.ImageStore
		// receives: the filesystem of containerd receives the image.
		receives bool
	}{
		"overlay2":   {overlay2, false},
		"containerd": {containerd, true},
	} {
		t.Run(name, func(t *testing.T) {
			n := newPullNode(t, otherFilesystem, c.store)
			images, rest := n.dataRoot, n.containerd
			if c.receives {
				images, rest = rest, images
			}
			n.free(images, 3*gib)
			n.free(rest, 0)
			n.during = func() {
				if n.room(t, images) != 0 {
					t.Error("the pull has no reservation")
				}
			}
			if err := n.pull(t); err != nil {
				t.Fatalf("refused although there is room for the image: %v", err)
			}
			if n.log.Len() != 0 || n.room(t, images) != 3 {
				t.Fatalf("after the pull: %d GiB of room, log %s", n.room(t, images), &n.log)
			}
			n.free(images, 3*gib-1)
			n.free(rest, 100*gib)
			err := n.pull(t)
			if runtime.Code(err) != "disk_reserve_exceeded" || !strings.Contains(err.Error(), "filesystem of "+images+":") {
				t.Fatalf("no room for the image: %v", err)
			}
			for _, want := range []string{"level=WARN", "path=" + images + " ", "server_id=srv ", "needed_bytes=3221225472 ", "reserve_bytes=1073741824 "} {
				if !strings.Contains(n.log.String(), want) {
					t.Errorf("the log has no %q: %s", want, &n.log)
				}
			}
		})
	}
}

// D33, S-06: the directory of a snapshotter can be on a filesystem of its own.
// Containerd downloads the image to its root and unpacks it there, so a pull
// needs room on both, or it takes none.
//
// Task: TASK-0642 AC-01
func TestAttackPullChecksBothFilesystems(t *testing.T) {
	n := newPullNode(t, t.TempDir(), containerd)
	n.host.mount(t)
	for name, c := range map[string]struct {
		root, layers uint64
		refused      string
	}{
		"room on both":      {3 * gib, 3 * gib, ""},
		"no room to unpack": {100 * gib, 3*gib - 1, n.host.layers()},
		"no room for the download, which comes to the root": {3*gib - 1, 100 * gib, n.containerd},
	} {
		n.free(n.containerd, c.root)
		n.free(otherFilesystem, c.layers)
		held := false
		n.during = func() {
			held = n.room(t, n.containerd) == 0 && n.room(t, otherFilesystem) == 0
		}
		n.log.Reset()
		err := n.pull(t)
		switch {
		case c.refused == "":
			if err != nil || !held {
				t.Errorf("%s: %v, reserved on both: %v", name, err, held)
			}
		case runtime.Code(err) != "disk_reserve_exceeded" || !strings.Contains(err.Error(), "filesystem of "+c.refused+":") || !strings.Contains(n.log.String(), "path="+c.refused+" "):
			t.Errorf("%s: %v, log %s", name, err, &n.log)
		}
		if a, b := n.room(t, n.containerd), n.room(t, otherFilesystem); a != c.root/gib || b != c.layers/gib {
			t.Errorf("%s: %d and %d GiB of room are left", name, a, b)
		}
	}
	if c := storageCheck(t, n.storage); c.Status != doctor.OK || !strings.Contains(c.Detail, "free space of "+n.containerd+" and "+n.host.layers()+" (containerd image store)") {
		t.Errorf("the doctor names not both: %+v", c)
	}
}

// D33: if nobody can say where containerd keeps the images, a guess decides,
// and the log says so once.
//
// Task: TASK-0642 AC-01
func TestPullWithoutAViewOfContainerd(t *testing.T) {
	n := newPullNode(t, otherFilesystem, containerd)
	n.host.stop(t)
	n.free(n.containerd, 3*gib)
	n.free(n.dataRoot, 0)
	for range 2 {
		if err := n.pull(t); err != nil {
			t.Fatal(err)
		}
	}
	doubts := func(want int, path string) {
		t.Helper()
		log := n.log.String()
		if got := strings.Count(log, "level=WARN msg=\"Docker's image storage may be in another place"); got != want || !strings.Contains(log, path) || !strings.Contains(log, "containerd on "+testSocket+": nobody listens") {
			t.Fatalf("%d doubts in the log, want %d: %s", got, want, log)
		}
	}
	doubts(1, n.containerd)
	// Containerd's configuration names a directory without this snapshotter.
	n.store.Driver = "elsewhere"
	if err := n.pull(t); runtime.Code(err) != "disk_reserve_exceeded" || !strings.Contains(err.Error(), "filesystem of "+n.dataRoot+":") {
		t.Fatalf("%v", err)
	}
	doubts(2, "paths=["+n.dataRoot+"]")
	// The same doubt is a new one after a time without any.
	n.free(n.dataRoot, 3*gib)
	for _, n.store = range []docker.ImageStore{containerd, overlay2, containerd} {
		if err := n.pull(t); err != nil {
			t.Fatal(err)
		}
	}
	doubts(4, n.containerd)
}

// D33, D69, S-06: a pull while an installer holds its scratch reservation. On
// one filesystem both count, each of them once. On two the pull needs only its
// own bytes next to the scratch on the filesystem of the images.
//
// Task: TASK-0642 AC-01
func TestAttackPullDuringAnInstaller(t *testing.T) {
	const scratch = 4
	for name, c := range map[string]struct {
		dataRoot string
		store    docker.ImageStore
	}{
		"one filesystem, overlay2":    {t.TempDir(), overlay2},
		"one filesystem, containerd":  {t.TempDir(), containerd},
		"two filesystems, overlay2":   {otherFilesystem, overlay2},
		"two filesystems, containerd": {otherFilesystem, containerd},
	} {
		t.Run(name, func(t *testing.T) {
			n := newPullNode(t, c.dataRoot, c.store)
			images := n.dataRoot
			if c.store.Containerd {
				images = n.containerd
			}
			limit, err := newInstallerScratch(t.Context(), config.Config{InstallerScratch: scratch * gib, DiskReserve: testReserve, StateDir: t.TempDir()}, &fakeScratchDocker{support: docker.ScratchSupport{Store: c.store}}, true, n.storage, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			s := limit.budget(n.disks)
			st, err := s.Storage(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			n.free(n.dataRoot, scratch*gib)
			n.free(n.containerd, scratch*gib)
			n.free(images, (scratch+3)*gib)
			for _, d := range st.Disks {
				if err := d.Admission.Hold(t.Context(), "scratch:cmd", s.Limit); err != nil {
					t.Fatal(err)
				}
			}
			n.during = func() {
				if n.room(t, images) != 0 {
					t.Error("the reservations do not add up")
				}
			}
			if err := n.pull(t); err != nil {
				t.Fatalf("refused although both fit: %v", err)
			}
			if got := n.room(t, images); got != 3 {
				t.Fatalf("%d GiB of room after the pull, want 3 next to the scratch", got)
			}
			n.free(images, (scratch+3)*gib-1)
			if err := n.pull(t); runtime.Code(err) != "disk_reserve_exceeded" {
				t.Fatalf("the pull takes the space of the installer: %v", err)
			}
		})
	}
}

// D33: Docker's store changes with an upgrade while the daemon runs. The next
// pull is checked where the images are then, and the reservation of a pull
// ends on the filesystem where it was made.
//
// Task: TASK-0642 AC-01
func TestPullAfterADockerUpgrade(t *testing.T) {
	n := newPullNode(t, otherFilesystem, overlay2)
	n.free(n.dataRoot, 3*gib)
	n.free(n.containerd, 0)
	n.during = func() { n.store = containerd }
	if err := n.pull(t); err != nil {
		t.Fatal(err)
	}
	if got := n.room(t, n.dataRoot); got != 3 {
		t.Fatalf("%d GiB of room in the data-root, the reservation is still there", got)
	}
	if err := n.pull(t); runtime.Code(err) != "disk_reserve_exceeded" || !strings.Contains(err.Error(), n.containerd) {
		t.Fatalf("checked against the old store: %v", err)
	}
	n.free(n.containerd, 3*gib)
	n.free(n.dataRoot, 0)
	if err := n.pull(t); err != nil {
		t.Fatalf("checked against the old store: %v", err)
	}

	// A second Hold of the same key replaces the first one, wherever it was.
	p := &pullAdmission{storage: n.storage, disks: n.disks, logger: slog.New(slog.DiscardHandler)}
	n.free(n.dataRoot, 3*gib)
	for _, n.store = range []docker.ImageStore{overlay2, containerd, containerd} {
		if err := p.Hold(t.Context(), "pull:srv", 3*gib); err != nil {
			t.Fatal(err)
		}
	}
	if a, b := n.room(t, n.dataRoot), n.room(t, n.containerd); a != 3 || b != 0 {
		t.Fatalf("%d and %d GiB of room", a, b)
	}
	p.Unhold("pull:srv")
	p.Unhold("pull:srv")
	if a, b := n.room(t, n.dataRoot), n.room(t, n.containerd); a != 3 || b != 3 {
		t.Fatalf("%d and %d GiB of room", a, b)
	}
}

// S-06: pulls and installs of several servers ask for the account of a
// filesystem at the same time and get the same one.
//
// Task: TASK-0642 AC-01
func TestDiskAdmissionsAreShared(t *testing.T) {
	base := runtime.NewAdmission(nil, testReserve, 0)
	disks := newDiskAdmissions(base, otherFilesystem, testReserve)
	dir := t.TempDir()
	got := make([]*runtime.Admission, 64)
	var wg sync.WaitGroup
	for i := range got {
		wg.Go(func() { got[i] = disks.For(dir) })
	}
	wg.Wait()
	for _, a := range got {
		if a != got[0] || a == base {
			t.Fatal("one filesystem has several accounts")
		}
	}
	if disks.For(otherFilesystem) != base {
		t.Fatal("the data-root lost its account")
	}
}

// D33: a Docker that does not say where its images are is no lack of space.
//
// Task: TASK-0642 AC-01
func TestPullWithoutAnAnswerOfDocker(t *testing.T) {
	n := newPullNode(t, otherFilesystem, overlay2)
	n.free(n.dataRoot, 100*gib)
	n.storeErr = errors.New("docker restarts")
	if err := n.pull(t); !errors.Is(err, n.storeErr) || runtime.Code(err) != "runtime_failed" {
		t.Fatalf("%v", err)
	}
	if got := n.room(t, n.dataRoot); got != 100 {
		t.Fatalf("%d GiB of room", got)
	}
}

// D69, S-06: a limit of the kernel counts only in the store that was probed.
// Containerd accepts the size and ignores it.
//
// Task: TASK-0642 AC-01
// AC: SPEC-0002 AC-61
func TestAttackScratchStorageAfterADockerUpgrade(t *testing.T) {
	n := newPullNode(t, otherFilesystem, overlay2)
	limit, err := newInstallerScratch(t.Context(), config.Config{InstallerScratch: gib, DiskReserve: testReserve, StateDir: t.TempDir()}, &fakeScratchDocker{support: docker.ScratchSupport{Quota: true, Store: overlay2}}, true, n.storage, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	s := limit.budget(n.disks)
	for _, c := range []struct {
		store  docker.ImageStore
		kernel bool
		disks  []*runtime.Admission
	}{
		{overlay2, true, []*runtime.Admission{n.disks.For(n.dataRoot)}},
		{containerd, false, []*runtime.Admission{n.disks.For(n.dataRoot), n.disks.For(n.containerd)}},
		{docker.ImageStore{Driver: "btrfs"}, false, []*runtime.Admission{n.disks.For(n.dataRoot)}},
		{overlay2, true, []*runtime.Admission{n.disks.For(n.dataRoot)}},
	} {
		n.store = c.store
		st, err := s.Storage(t.Context())
		if err != nil || st.Kernel != c.kernel || len(st.Disks) != len(c.disks) {
			t.Fatalf("%+v: %+v, %v", c.store, st, err)
		}
		for i, d := range st.Disks {
			if d.Admission != c.disks[i] {
				t.Errorf("%+v: disk %d is another one", c.store, i)
			}
		}
	}
	n.storeErr = errors.New("docker restarts")
	if st, err := s.Storage(t.Context()); !errors.Is(err, n.storeErr) || st.Kernel || st.Disks != nil {
		t.Fatalf("%+v, %v", st, err)
	}
}

// D69, S-06: with a snapshotter on a filesystem of its own, the budget of an
// installer is reserved there; containerd's root gets nothing of it.
//
// Task: TASK-0642 AC-01
// AC: SPEC-0002 AC-61
func TestAttackScratchStorageOfAMountedSnapshotter(t *testing.T) {
	for name, dataRoot := range map[string]string{
		"data-root next to containerd's root": t.TempDir(),
		"data-root next to the snapshotter":   otherFilesystem,
	} {
		n := newPullNode(t, dataRoot, containerd)
		n.host.mount(t)
		limit, err := newInstallerScratch(t.Context(), config.Config{InstallerScratch: gib, StateDir: t.TempDir()}, &fakeScratchDocker{support: docker.ScratchSupport{Store: containerd}}, true, n.storage, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		want := []*runtime.Admission{n.disks.For(dataRoot)}
		if dataRoot != otherFilesystem {
			want = append(want, n.disks.For(otherFilesystem))
		}
		st, err := limit.budget(n.disks).Storage(t.Context())
		if err != nil || !slices.EqualFunc(st.Disks, want, func(d server.ScratchDisk, a *runtime.Admission) bool { return d.Admission == a }) {
			t.Errorf("%s: %+v, %v", name, st, err)
		}
		if got, _ := limit.current(t.Context()); !slices.Equal(got.Paths, []string{dataRoot, n.host.layers()}) {
			t.Errorf("%s: paths %q", name, got.Paths)
		}
	}
}

// D69, D72: Docker's store changes with an upgrade while the daemon runs. The
// next Hello reports the limit that installers have then, and halvod doctor
// shows it.
//
// Task: TASK-0642 AC-01
// AC: SPEC-0002 AC-61
// AC: SPEC-0002 AC-63
func TestReportedScratchAfterADockerUpgrade(t *testing.T) {
	n := newPullNode(t, otherFilesystem, overlay2)
	dir := t.TempDir()
	quota := docker.ScratchSupport{Quota: true, Store: overlay2}
	fake := &fakeScratchDocker{support: quota}
	var log bytes.Buffer
	limit, err := newInstallerScratch(t.Context(), config.Config{InstallerScratch: gib, StateDir: dir}, fake, true, n.storage, slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	none := docker.ScratchSupport{Store: containerd, Reason: "containerd has none"}
	other := docker.ImageStore{Driver: "zfs"}
	down := errors.New("docker restarts")
	for i, c := range []struct {
		store   docker.ImageStore
		down    error
		support docker.ScratchSupport
		probe   error
		// What the panel and the doctor get.
		kernel bool
		reason string
		paths  []string
		// probes and lines are the ones so far.
		probes, lines int
	}{
		{overlay2, nil, quota, nil, true, "", []string{n.dataRoot}, 1, 1},
		{containerd, nil, none, nil, false, "containerd has none", []string{n.dataRoot, n.host.layers()}, 2, 2},
		{containerd, nil, none, nil, false, "containerd has none", []string{n.dataRoot, n.host.layers()}, 2, 2},
		{overlay2, nil, quota, nil, true, "", []string{n.dataRoot}, 3, 3},
		// Without an answer the last state stays.
		{containerd, down, none, nil, true, "", []string{n.dataRoot}, 3, 3},
		// The old answer is none for a new store, and the next Hello asks again.
		{other, nil, quota, down, false, "another image store", []string{n.dataRoot}, 4, 4},
		{other, nil, docker.ScratchSupport{Store: other, Reason: "zfs has none"}, nil, false, "zfs has none", []string{n.dataRoot}, 5, 5},
	} {
		n.store, n.storeErr, fake.support, fake.err = c.store, c.down, c.support, c.probe
		got, dirs := limit.current(t.Context())
		// The directories for the check docker_data_root are the ones of the store.
		if want := append([]string{n.dataRoot}, dirs.Layers...); len(dirs.Pull) == 0 || !slices.Equal(slices.Compact(want), c.paths) {
			t.Errorf("%d: directories %+v", i, dirs)
		}
		if got.Kernel != c.kernel || got.LimitBytes != gib || !strings.Contains(got.Reason, c.reason) || (got.Reason == "") != c.kernel || !slices.Equal(got.Paths, c.paths) {
			t.Errorf("%d: %+v", i, got)
		}
		if lines := strings.Count(log.String(), "level=INFO msg=\"installer scratch\""); fake.probes != c.probes || lines != c.lines {
			t.Errorf("%d: %d probes, %d lines in the log", i, fake.probes, lines)
		}
		if failed := strings.Contains(log.String(), "not checked again"); failed != (i >= 4) {
			t.Errorf("%d: log %s", i, &log)
		}
		if b, err := fs.ReadFile(os.DirFS(dir), doctor.ScratchStateFile); err != nil || string(b) != got.Record() {
			t.Errorf("%d: the doctor reads %s, %v", i, b, err)
		}
	}
}

// D69: a Docker that hangs does not keep the daemon from its panel, and what it
// says after that time does not count.
//
// Task: TASK-0642 AC-01
func TestHelloDoesNotWaitForDocker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newPullNode(t, otherFilesystem, overlay2)
		fake := &fakeScratchDocker{support: docker.ScratchSupport{Quota: true, Store: overlay2}}
		limit, err := newInstallerScratch(t.Context(), config.Config{InstallerScratch: gib, StateDir: t.TempDir()}, fake, true, n.storage, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		n.store = docker.ImageStore{Driver: "zfs"}
		fake.hang, fake.support = true, docker.ScratchSupport{Store: n.store, Reason: "context deadline exceeded"}
		start := time.Now()
		if got, _ := limit.current(t.Context()); got.Kernel || !strings.Contains(got.Reason, "another image store") || time.Since(start) != scratchRecheck {
			t.Fatalf("%+v after %s", got, time.Since(start))
		}
		fake.hang, fake.support.Reason = false, "no quota"
		if got, _ := limit.current(t.Context()); got.Reason != "no quota" {
			t.Fatalf("%+v", got)
		}
	})
}

// D33, S-07: the same for a containerd that hangs. The guess that is left without
// its answer is no news about the directories.
//
// Task: TASK-0642 AC-01
func TestHelloDoesNotWaitForContainerd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newPullNode(t, otherFilesystem, containerd)
		limit, err := newInstallerScratch(t.Context(), config.Config{InstallerScratch: gib, StateDir: t.TempDir()}, &fakeScratchDocker{support: docker.ScratchSupport{Store: containerd}}, true, n.storage, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		before, dirs := limit.current(t.Context())
		n.storage.host.Listener = func(ctx context.Context, _ string) (int, error) {
			<-ctx.Done()
			return 0, ctx.Err()
		}
		start := time.Now()
		after, sameDirs := limit.current(t.Context())
		if time.Since(start) != scratchRecheck || after.Record() != before.Record() || !slices.Equal(dirs.Layers, sameDirs.Layers) || sameDirs.Doubt != nil {
			t.Errorf("after %s: %+v, %+v", time.Since(start), after, sameDirs)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, _, err := n.storage.find(ctx); !errors.Is(err, context.Canceled) || n.log.Len() != 0 {
			t.Errorf("%v, log %s", err, &n.log)
		}
	})
}

// D33: `halvod doctor` names the filesystem that decides about image pulls,
// and says so if that is not the one with the images.
//
// Task: TASK-0642 AC-02
func TestDoctorNamesTheImageStorage(t *testing.T) {
	n := newPullNode(t, "/var/lib/docker", containerd)
	for name, c := range map[string]struct {
		store  docker.ImageStore
		err    error
		status string
		detail string
		fix    string
	}{
		"overlay2":     {overlay2, nil, doctor.OK, "image pulls are checked against the free space of /var/lib/docker (storage driver overlay2)", ""},
		"containerd":   {containerd, nil, doctor.OK, "image pulls are checked against the free space of " + n.containerd + " (containerd image store)", ""},
		"a guess":      {docker.ImageStore{Driver: testSnapshotter, Containerd: true, Socket: "/other"}, nil, doctor.Warning, "free space of " + n.containerd + " (containerd image store), but it is not certain that the images are there: containerd on /other: nobody listens", "run halvod doctor as root on the host of Docker while Docker runs; if the warning stays, see whether Docker's images are on these filesystems. If not, set root in " + n.host.config + " to the directory of containerd"},
		"not found":    {docker.ImageStore{Driver: "elsewhere", Containerd: true}, nil, doctor.Warning, "free space of /var/lib/docker (containerd image store), but it is not certain that the images are there: no answer from Docker", "set root in " + n.host.config},
		"no answer":    {overlay2, errors.New("no socket"), doctor.Warning, "no socket", "docker info"},
		"other driver": {docker.ImageStore{Driver: "btrfs"}, nil, doctor.OK, "free space of /var/lib/docker (storage driver btrfs)", ""},
	} {
		n.store, n.storeErr = c.store, c.err
		got := storageCheck(t, n.storage)
		if got.ID != "image_storage" || got.Status != c.status || !strings.Contains(got.Detail, c.detail) || !strings.Contains(got.Fix, c.fix) || (got.Fix == "") != (c.status == doctor.OK) {
			t.Errorf("%s: %+v", name, got)
		}
	}

	saved := openDoctorRuntime
	t.Cleanup(func() { openDoctorRuntime = saved })
	fake := &fakeDoctorRuntime{store: overlay2}
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return fake, nil }
	if c := doctorChecks(t)["image_storage"]; c.Status != doctor.OK || !strings.Contains(c.Detail, "/var/lib/docker (") {
		t.Errorf("overlay2: %+v", c)
	}
	if c := doctorChecks(t, "--dev", "--docker-root-dir", "/stand-in")["image_storage"]; !strings.Contains(c.Detail, "/stand-in (") {
		t.Errorf("--docker-root-dir: %+v", c)
	}
	// No containerd has a snapshotter of this name, whatever runs on this host.
	fake.store = docker.ImageStore{Driver: "halvo-test-none", Containerd: true}
	if c := doctorChecks(t)["image_storage"]; c.Status != doctor.Warning || !strings.Contains(c.Fix, "set root in /etc/containerd/config.toml") {
		t.Errorf("not found: %+v", c)
	}
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return nil, errors.New("no socket") }
	if c, ok := doctorChecks(t)["image_storage"]; ok {
		t.Errorf("without Docker: %+v", c)
	}
}

// D33, ADR-0040 item 3: images on the filesystem of / can fill it, wherever
// Docker keeps them. The check names the directories that are there, and one
// below another only if it has a filesystem of its own.
//
// Task: TASK-0642 AC-02
func TestImageFacts(t *testing.T) {
	const own, shared = otherFilesystem, "/usr" // one filesystem of its own, one of /
	root := t.TempDir()
	mounted := filepath.Join(root, "mounted")
	if err := os.Symlink(own, mounted); err != nil {
		t.Fatal(err)
	}
	rootIsOwn := separate("/", root)
	if rootIsOwn == nil {
		t.Fatal("the filesystem of the temporary directory cannot be read")
	}
	for name, c := range map[string]struct {
		dataRoot string
		dirs     docker.ImageDirs
		want     []doctor.ImageDir
	}{
		"data-root":        {own, docker.ImageDirs{Pull: []string{own}, Layers: []string{own}}, []doctor.ImageDir{{Path: own, Separate: true}}},
		"data-root on /":   {shared, docker.ImageDirs{Pull: []string{shared}, Layers: []string{shared}}, []doctor.ImageDir{{Path: shared}}},
		"containerd on /":  {own, docker.ImageDirs{Pull: []string{shared, shared + "/lib"}, Layers: []string{shared + "/lib"}}, []doctor.ImageDir{{Path: own, Separate: true}, {Path: shared}}},
		"both on /":        {"/", docker.ImageDirs{Pull: []string{shared}, Layers: []string{shared}}, []doctor.ImageDir{{Path: "/"}, {Path: shared}}},
		"a snapshotter":    {own, docker.ImageDirs{Pull: []string{root, mounted}, Layers: []string{mounted}}, []doctor.ImageDir{{Path: own, Separate: true}, {Path: root, Separate: *rootIsOwn}, {Path: mounted, Separate: true}}},
		"only for root":    {own, docker.ImageDirs{Pull: []string{root, root + "/missing"}}, []doctor.ImageDir{{Path: own, Separate: true}, {Path: root, Separate: *rootIsOwn}}},
		"nothing readable": {"/missing", docker.ImageDirs{Pull: []string{"/missing", "/missing/layers"}}, []doctor.ImageDir{{Path: "/missing", Unreadable: true}, {Path: "/missing/layers", Unreadable: true}}},
	} {
		got, doubt := imageFacts("/", c.dataRoot, c.dirs)
		if !slices.Equal(got, c.want) || doubt != "" {
			t.Errorf("%s: %+v, %q, want %+v", name, got, doubt, c.want)
		}
	}
	if _, doubt := imageFacts("/", own, docker.ImageDirs{Doubt: errors.New("a guess")}); doubt != "a guess" {
		t.Errorf("doubt %q", doubt)
	}
}

// D33: with the containerd image store on the filesystem of /, a data-root of
// its own is no reason to say ok.
//
// Task: TASK-0642 AC-02
func TestDoctorChecksTheFilesystemOfContainerd(t *testing.T) {
	savedProc, savedListener, savedRuntime := procRoot, socketListener, openDoctorRuntime
	t.Cleanup(func() { procRoot, socketListener, openDoctorRuntime = savedProc, savedListener, savedRuntime })
	host := newContainerdHost(t)
	host.mountOn(t, "/usr")
	procRoot, socketListener = host.proc, host.listener
	fake := &fakeDoctorRuntime{store: containerd}
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return fake, nil }
	check := func() doctor.Check {
		t.Helper()
		return doctorChecks(t, "--dev", "--docker-root-dir", otherFilesystem)["docker_data_root"]
	}
	// Either all of containerd is on the filesystem of /, or only the layers.
	if c := check(); c.Status != doctor.Warning || !strings.Contains(c.Fix, "put "+host.root) || strings.Contains(c.Fix, otherFilesystem) || strings.Contains(c.Detail, "certain") {
		t.Errorf("containerd: %+v", c)
	}
	fake.store = overlay2
	if c := check(); c.Status != doctor.OK || c.Detail+c.Fix != "" {
		t.Errorf("overlay2: %+v", c)
	}
	// Nobody sees which directories containerd uses, so ok would be a guess.
	// Where containerd's usual directory is closed to the user of the test, it
	// is the guess and gets advice, too.
	fake.store = docker.ImageStore{Driver: "halvo-test-none", Containerd: true, Socket: testSocket}
	host.stop(t)
	if c := check(); c.Status != doctor.Warning || !strings.Contains(c.Detail, "containerd on "+testSocket+": nobody listens") || !strings.HasSuffix(c.Fix, "see the check image_storage") {
		t.Errorf("a guess: %+v", c)
	}
	fake.storeErr = errors.New("no answer")
	if c := check(); c.Status != doctor.Warning || !strings.Contains(c.Detail, "no answer") {
		t.Errorf("no answer: %+v", c)
	}
}

// The checks that a node sends with a Hello look at the image directories of
// now.
//
// Task: TASK-0642 AC-02
func TestNodeChecksKnowTheImageDirectories(t *testing.T) {
	st, err := store.Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for dir, want := range map[string]string{otherFilesystem: doctor.OK, "/usr": doctor.Warning} {
		for _, c := range runChecks(t.Context(), hostFacts{}, "/", otherFilesystem, docker.ImageDirs{Pull: []string{dir}, Layers: []string{dir}}, &storage{quota: &quota.Manager{}}, st) {
			if c.ID == "docker_data_root" && c.Status != want {
				t.Errorf("%s: %+v", dir, c)
			}
		}
	}
}
