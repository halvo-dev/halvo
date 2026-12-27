//go:build linux && halvo_root

package docker

import (
	"context"
	"crypto/rand"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
	dir, known := store.Dir(r.RootDir, ContainerdConfig)
	t.Logf("the host's Docker: %+v, images in %s, data-root %s", store, dir, r.RootDir)
	if !known || (dir == r.RootDir) != (!store.Containerd || store.Embedded) {
		t.Fatalf("the image store was not found: %q, %v", dir, known)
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
	// The layers of the graph driver, and those of a snapshotter of containerd.
	find := func() string {
		for _, pattern := range []string{filepath.Join("overlay2", "*", "diff", name), filepath.Join("io.containerd.snapshotter.v1."+store.Driver, "snapshots", "*", "fs", name)} {
			for _, root := range []string{dir, filepath.Join(dir, "containerd", "daemon")} {
				if found, err := filepath.Glob(filepath.Join(root, pattern)); err != nil {
					t.Fatal(err)
				} else if len(found) != 0 {
					return found[0]
				}
			}
		}
		return ""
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
		Disk: runtime.NewLedgerAdmission(&sync.Mutex{}, fs.NewLedger(), dir, 1<<20, 0)}
	if _, _, err := p.Ensure(t.Context(), "k", ref); err != nil {
		t.Fatal(err)
	}
	layer := find()
	if layer == "" {
		t.Fatalf("the pulled image is not below %s", dir)
	}
	var admitted, received syscall.Stat_t
	if err := syscall.Stat(dir, &admitted); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Stat(layer, &received); err != nil {
		t.Fatal(err)
	}
	if admitted.Dev != received.Dev || received.Size != int64(len(content)) {
		t.Fatalf("%s is on device %d with %d bytes, the admission looks at device %d", layer, received.Dev, received.Size, admitted.Dev)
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
