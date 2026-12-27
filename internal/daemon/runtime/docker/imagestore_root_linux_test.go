//go:build linux && halvo_root

package docker

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// AC-01, D33: a pulled image lands on the filesystem that the daemon reserves
// its space on, in the store that the Docker of this host uses: the containerd
// image store of a fresh Docker, or overlay2 with userns-remap.
//
// Task: TASK-0642 AC-01
func TestRootPulledImageIsInTheImageStore(t *testing.T) {
	r := testEggRuntime(t)
	store, err := r.ImageStore(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	dirs := store.Dirs(t.Context(), r.RootDir, Host{Proc: os.DirFS("/proc"), ContainerdConfig: ContainerdConfig, Listener: SocketListener})
	t.Logf("the host's Docker: %+v, images in %q, layers in %q, data-root %s", store, dirs.Pull, dirs.Layers, r.RootDir)
	if dirs.Doubt != nil || len(dirs.Layers) != 1 || store.Containerd == slices.Contains(dirs.Pull, r.RootDir) {
		t.Fatalf("the image store was not found: %+v", dirs)
	}

	// An image with a file that no other one has, which leaves the engine after
	// the push to a registry of the test.
	name := "halvo-image-store-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	content := make([]byte, 8<<20)
	_, _ = rand.Read(content)
	file := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(file, content, 0o600); err != nil {
		t.Fatal(err)
	}
	pattern := filepath.Join(dirs.Layers[0], "overlay2", "*", "diff", name)
	if store.Containerd {
		pattern = filepath.Join(dirs.Layers[0], "snapshots", "*", "fs", name)
	}
	find := func() string {
		found, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(found, "\n")
	}
	const registry, source, ref = "halvo-it-registry", "halvo-it-image-store", "localhost:5000/eggs/image-store:v1"
	clean := func() {
		for _, args := range [][]string{{"rm", "-f", registry, source}, {"rmi", ref}} {
			_ = exec.CommandContext(context.Background(), "docker", args...).Run() //nolint:gosec // fixed test names
		}
	}
	clean()
	t.Cleanup(clean)
	docker(t, "run", "-d", "--name", registry, "-p", "127.0.0.1:5000:5000", "registry:3")
	waitFor(t, "the registry", func() bool {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:5000/v2/", nil)
		res, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = res.Body.Close()
		}
		return err == nil
	})
	docker(t, "create", "--name", source, "halvo/test-installer:m2")
	docker(t, "cp", file, source+":/"+name)
	docker(t, "commit", source, ref)
	docker(t, "rm", source)
	docker(t, "push", "-q", ref)
	docker(t, "rmi", ref)
	waitFor(t, "the removal of the image", func() bool { return find() == "" })

	set, err := image.NewSet(nil, []string{"localhost:5000/eggs/"})
	if err != nil {
		t.Fatal(err)
	}
	p := &image.Puller{Set: set, Engine: r, Registry: image.Registry{Client: http.DefaultClient, Scheme: "http", Platform: image.HostPlatform()},
		Disk: runtime.NewLedgerAdmission(&sync.Mutex{}, fs.NewLedger(), dirs.Layers[0], 1<<20, 0)}
	if _, _, err := p.Ensure(t.Context(), "k", ref); err != nil {
		t.Fatal(err)
	}
	layer := find()
	if layer == "" {
		t.Fatalf("the pulled image is not in %s", dirs.Layers[0])
	}
	var admitted, received syscall.Stat_t
	if err := syscall.Stat(dirs.Layers[0], &admitted); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Stat(layer, &received); err != nil {
		t.Fatal(err)
	}
	if admitted.Dev != received.Dev || received.Size != int64(len(content)) {
		t.Fatalf("%s is on device %d with %d bytes, the admission looks at device %d", layer, received.Dev, received.Size, admitted.Dev)
	}
}

// D33: a real containerd is found by its socket, with a root that is given as a
// flag while its configuration names another directory, which still exists. There
// is no doubt after its start either, before the snapshotter is used.
//
// Task: TASK-0642 AC-01
func TestRootContainerdIsFoundByItsSocket(t *testing.T) {
	// A socket's path has to be short.
	dir, err := os.MkdirTemp("/run", "halvo-it-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	const plugin = "io.containerd.snapshotter.v1.overlayfs"
	root, old, config, socket := filepath.Join(dir, "root"), filepath.Join(dir, "old"), filepath.Join(dir, "config.toml"), filepath.Join(dir, "c.sock")
	if err := errors.Join(os.MkdirAll(filepath.Join(old, plugin), 0o700),
		os.WriteFile(config, []byte("version = 2\nroot = \""+old+"\"\ndisabled_plugins = [\"io.containerd.grpc.v1.cri\"]\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "containerd", "--config", config, "--root", root, "--state", filepath.Join(dir, "state"), "--address", socket) //nolint:gosec // paths of the test
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() {
		cancel()
		_ = cmd.Wait()
	}
	defer stop()
	store := ImageStore{Driver: "overlayfs", Containerd: true, Socket: socket}
	var dirs ImageDirs
	host := Host{Proc: os.DirFS("/proc"), ContainerdConfig: config, Listener: SocketListener}
	find := func() ImageDirs { return store.Dirs(t.Context(), "/data-root", host) }
	waitFor(t, "containerd", func() bool { dirs = find(); return dirs.Doubt == nil })
	if layers := filepath.Join(root, plugin); !slices.Equal(dirs.Layers, []string{layers}) || !slices.Equal(dirs.Pull, []string{root, filepath.Join(root, contentDir), layers}) {
		t.Errorf("%+v", dirs)
	}
	stop()
	// Without containerd it is the guess, and it says so.
	if dirs = find(); dirs.Doubt == nil || !slices.Equal(dirs.Layers, []string{filepath.Join(old, plugin)}) {
		t.Errorf("without containerd: %+v", dirs)
	}
	if t.Failed() {
		t.Logf("containerd: %s", &log)
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !done(); time.Sleep(200 * time.Millisecond) { //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
	}
}
