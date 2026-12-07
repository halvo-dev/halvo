//go:build linux && halvo_root

package docker

import (
	"context"
	"errors"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/moby/moby/client"
)

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(context.Background(), "docker", args...).CombinedOutput() //nolint:gosec // test input
	if err != nil {
		t.Fatalf("docker %q: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// AC-27 (I): against a local registry container, a manifest over the
// limit is refused with image_too_large without a pull; the pull uses the
// checked digest, so a tag swapped after the check does not change the
// pulled image; exact images are never pulled; a failed pull with a local
// image uses it.
func TestRootRegistryPull(t *testing.T) {
	r := testEggRuntime(t)
	name := "halvo-it-registry"
	_ = exec.CommandContext(context.Background(), "docker", "rm", "-f", name).Run()
	docker(t, "run", "-d", "--name", name, "-p", "127.0.0.1:5000:5000", "registry:3")
	t.Cleanup(func() { _ = exec.CommandContext(context.Background(), "docker", "rm", "-f", name).Run() })
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) { //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:5000/v2/", nil)
		if res, err := http.DefaultClient.Do(req); err == nil {
			_ = res.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("registry did not start")
		}
	}
	ref := "localhost:5000/eggs/yolk:v1"
	docker(t, "tag", "halvo/test-installer:m2", ref)
	docker(t, "push", "-q", ref)
	docker(t, "rmi", ref)
	set, err := image.NewSet([]string{"halvo/test-server:m1"}, []string{"localhost:5000/eggs/"})
	if err != nil {
		t.Fatal(err)
	}
	// Untag (never force-remove) every localhost:5000 reference, so the
	// locally built test images stay.
	cleanImages := func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		list, _ := r.client.ImageList(ctx, client.ImageListOptions{All: true})
		for _, img := range list.Items {
			for _, ref := range append(append([]string{}, img.RepoTags...), img.RepoDigests...) {
				if strings.HasPrefix(ref, "localhost:5000/") {
					_, _ = r.client.ImageRemove(ctx, ref, client.ImageRemoveOptions{})
				}
			}
		}
	}
	cleanImages()
	t.Cleanup(cleanImages)
	disk := runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 40, nil }, 1<<30, 0)
	checked := &recordingChecker{inner: image.Registry{Client: http.DefaultClient, Scheme: "http", Platform: image.HostPlatform()}}
	p := &image.Puller{Set: set, Engine: r, Registry: checked, Disk: disk}
	// Oversized: refused before any pull.
	p.MaxCompressed = 1024
	if _, _, err = p.Ensure(t.Context(), "k", ref); !errors.Is(err, image.ErrTooLarge) {
		t.Fatalf("oversized: %v", err)
	}
	if present, _ := r.Present(t.Context(), ref); present {
		t.Fatal("an oversized image was pulled")
	}
	// The registry swaps the tag after the check: the pull uses the digest.
	p.MaxCompressed = 0
	checked.after = func() {
		docker(t, "tag", "halvo/test-server:m1", ref)
		docker(t, "push", "-q", ref)
		docker(t, "rmi", ref)
	}
	got, digest, err := p.Ensure(t.Context(), "k", ref)
	if err != nil || got != ref || !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("%s %s %v", got, digest, err)
	}
	inspect, err := r.client.ImageInspect(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range inspect.RepoDigests {
		found = found || strings.HasSuffix(d, "@"+digest)
	}
	// The checked image is the installer (busybox, no entrypoint); the
	// swapped tag points at the test server (entrypoint /halvo-test-server).
	if !found || len(inspect.Config.Entrypoint) != 0 {
		t.Fatalf("pulled %v entrypoint %v, want the checked installer image", inspect.RepoDigests, inspect.Config.Entrypoint)
	}
	// Exact images are never pulled; a missing one is image_unavailable.
	if _, _, err = p.Ensure(t.Context(), "k", "halvo/test-server:m1"); err != nil {
		t.Fatal(err)
	}
	// Pull failure with a local image uses it; without one image_pull_failed.
	_ = exec.CommandContext(context.Background(), "docker", "rm", "-f", name).Run()
	if got, _, err = p.Ensure(t.Context(), "k", ref); err != nil || got != ref {
		t.Fatalf("local fallback: %s %v", got, err)
	}
	if _, _, err = p.Ensure(t.Context(), "k", "localhost:5000/eggs/missing:v1"); !errors.Is(err, image.ErrPullFailed) {
		t.Fatalf("no local image: %v", err)
	}
}

type recordingChecker struct {
	inner image.Registry
	after func()
}

func (c *recordingChecker) Check(ctx context.Context, ref image.Reference, max int64) (image.Checked, error) {
	checked, err := c.inner.Check(ctx, ref, max)
	if err == nil && c.after != nil {
		c.after()
		c.after = nil
	}
	return checked, err
}

func testEggRuntime(t *testing.T) *Runtime {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	policy, err := runtime.NewPolicy([]string{"halvo/test-server:m1", "halvo/test-installer:m2"}, []string{"localhost:5000/eggs/"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := New(ctx, Config{UID: 988, GID: 988, Policy: policy, LogMaxSize: "10m", LogMaxFile: 3})
	if err != nil {
		t.Fatal("Docker is required:", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	images := filepath.Join("..", "..", "..", "..", "test", "images")
	if err = buildTagged(ctx, r.client, filepath.Join(images, "halvo-test-server"), "halvo/test-server:m1", []string{"Dockerfile", "main.go", "project_linux.go", "project_other.go"}); err != nil {
		t.Fatal(err)
	}
	if err = buildTagged(ctx, r.client, filepath.Join(images, "halvo-test-installer"), "halvo/test-installer:m2", []string{"Dockerfile", "halvo-fill"}); err != nil {
		t.Fatal(err)
	}
	return r
}
