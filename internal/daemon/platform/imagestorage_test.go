package platform

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
)

const (
	// otherFilesystem is a real filesystem that is not the one of temporary
	// directories.
	otherFilesystem = "/dev"
	testSnapshotter = "overlayfs"
	testReserve     = 1 << 30
	gib             = 1 << 30
)

// containerdRoot is a directory with the layers of testSnapshotter, and the
// containerd configuration that names it.
func containerdRoot(t *testing.T) (root, configFile string) {
	t.Helper()
	root = t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "io.containerd.snapshotter.v1."+testSnapshotter), 0o700); err != nil {
		t.Fatal(err)
	}
	configFile = filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(configFile, []byte("root = \""+root+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, configFile
}

// pullNode is a node with an image puller as platform.Run builds it. Its Docker
// pulls an image of one GiB, so a pull reserves three.
type pullNode struct {
	store    docker.ImageStore
	storeErr error
	pulled   []string
	during   func()

	dataRoot, containerd string
	storage              imageStorage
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
	containerd = docker.ImageStore{Driver: testSnapshotter, Containerd: true}
)

// newPullNode has dataRoot and containerd's directory on two filesystems, or
// on one if dataRoot is a temporary directory.
func newPullNode(t *testing.T, dataRoot string, store docker.ImageStore) *pullNode {
	t.Helper()
	n := &pullNode{store: store, dataRoot: dataRoot}
	var configFile string
	n.containerd, configFile = containerdRoot(t)
	n.disks = newDiskAdmissions(runtime.NewAdmission(nil, testReserve, 0), dataRoot, testReserve)
	n.storage = imageStorage{docker: n, dataRoot: dataRoot, containerdConfig: configFile}
	set, err := image.NewSet(nil, []string{"registry.test/eggs/"})
	if err != nil {
		t.Fatal(err)
	}
	n.puller = newPuller(config.Config{ImageMaxCompressed: 10 * gib}, set, n, n, n.storage, n.disks, slog.New(slog.NewTextHandler(&n.log, nil)))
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
		"overlay2":              {overlay2, false},
		"containerd":            {containerd, true},
		"containerd of dockerd": {docker.ImageStore{Driver: testSnapshotter, Containerd: true, Embedded: true}, false},
		"containerd not found":  {docker.ImageStore{Driver: "elsewhere", Containerd: true}, false},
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
			s, _, err := installerScratch(t.Context(), config.Config{InstallerScratch: scratch * gib, DiskReserve: testReserve}, &fakeScratchDocker{support: docker.ScratchSupport{Store: c.store}}, true, n.storage, n.disks)
			if err != nil {
				t.Fatal(err)
			}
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
	for _, n.store = range []docker.ImageStore{overlay2, containerd} {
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

// D69, S-06: a limit of the kernel counts only in the store that was probed at
// the start. Containerd accepts the size and ignores it.
//
// Task: TASK-0642 AC-01
// AC: SPEC-0002 AC-61
func TestAttackScratchStorageAfterADockerUpgrade(t *testing.T) {
	n := newPullNode(t, otherFilesystem, overlay2)
	s, state, err := installerScratch(t.Context(), config.Config{InstallerScratch: gib, DiskReserve: testReserve}, &fakeScratchDocker{support: docker.ScratchSupport{Quota: true, Store: overlay2}}, true, n.storage, n.disks)
	if err != nil || !state.Kernel || !slices.Equal(state.Paths, []string{n.dataRoot}) {
		t.Fatalf("%+v, %v", state, err)
	}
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
		"not found":    {docker.ImageStore{Driver: "elsewhere", Containerd: true}, nil, doctor.Warning, "containerd's directory was not found; image pulls are checked against the free space of /var/lib/docker instead", "set root in " + n.storage.containerdConfig},
		"no answer":    {overlay2, errors.New("no socket"), doctor.Warning, "no socket", "docker info"},
		"of dockerd":   {docker.ImageStore{Driver: testSnapshotter, Containerd: true, Embedded: true}, nil, doctor.OK, "free space of /var/lib/docker (containerd image store)", ""},
		"other driver": {docker.ImageStore{Driver: "btrfs"}, nil, doctor.OK, "free space of /var/lib/docker (storage driver btrfs)", ""},
	} {
		n.store, n.storeErr = c.store, c.err
		got := imageStorageCheck(t.Context(), n.storage)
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
