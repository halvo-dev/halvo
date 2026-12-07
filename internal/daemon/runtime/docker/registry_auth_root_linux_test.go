//go:build linux && halvo_root

package docker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/moby/moby/client"
	"golang.org/x/crypto/bcrypt"
)

// AC-04 (I root, SPEC-0014 D18, D53): a registry that requires a login is
// checked and pulled with the node's registry auth file (longest prefix);
// without the file the pull fails and nothing is pulled. Two registry
// containers share one storage: the open one only receives the push (no
// docker login on the host), the htpasswd one serves the pull.
// AC: SPEC-0014 AC-04
func TestRootPrivateRegistryPull(t *testing.T) {
	r := testEggRuntime(t)
	storage := t.TempDir()
	mapping, err := idmap.Detect(t.Context(), r, "/etc/subuid", "/etc/subgid", "dockremap")
	if err != nil {
		t.Fatal(err)
	}
	root, err := mapping.HostIDs(idmap.IDs{})
	if err != nil {
		t.Fatal(err)
	}
	// The registry's root is remapped too: keep the private 0700 bind mount,
	// but give its storage to the actual host identity of container root.
	if err := os.Chown(storage, root.UID, root.GID); err != nil {
		t.Fatal(err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("hunter2"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(storage, "htpasswd"), append([]byte("acme:"), append(hash, '\n')...), 0o644); err != nil { //nolint:gosec // test registry config, read by the container
		t.Fatal(err)
	}
	open, private := "halvo-it-registry-open", "halvo-it-registry-private"
	for _, n := range []string{open, private} {
		_ = exec.CommandContext(context.Background(), "docker", "rm", "-f", n).Run()                       //nolint:gosec // fixed test names
		t.Cleanup(func() { _ = exec.CommandContext(context.Background(), "docker", "rm", "-f", n).Run() }) //nolint:gosec // fixed test names
	}
	docker(t, "run", "-d", "--name", open, "-p", "127.0.0.1:5001:5000", "-v", storage+":/var/lib/registry", "registry:3")
	docker(t, "run", "-d", "--name", private, "-p", "127.0.0.1:5002:5000", "-v", storage+":/var/lib/registry",
		"-e", "REGISTRY_AUTH=htpasswd", "-e", "REGISTRY_AUTH_HTPASSWD_REALM=halvo-it", "-e", "REGISTRY_AUTH_HTPASSWD_PATH=/var/lib/registry/htpasswd", "registry:3")
	for _, port := range []string{"5001", "5002"} {
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) { //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:"+port+"/v2/", nil)
			if res, err := http.DefaultClient.Do(req); err == nil {
				_ = res.Body.Close()
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("registry did not start")
			}
		}
	}
	// A unique image that leaves the engine after the push: Docker's
	// graphdriver store (the one userns-remap uses) serves a digest pull of
	// content it still holds without asking the registry, which would hide
	// the missing login below.
	src := "halvo-it-registry-src"
	_ = exec.CommandContext(context.Background(), "docker", "rm", "-f", src).Run()
	t.Cleanup(func() { _ = exec.CommandContext(context.Background(), "docker", "rm", "-f", src).Run() })
	docker(t, "create", "--name", src, "halvo/test-installer:m2")
	docker(t, "commit", "--change", "LABEL halvo.test.registry="+strconv.FormatInt(time.Now().UnixNano(), 10), src, "localhost:5001/acme/yolk:v1")
	docker(t, "rm", src)
	docker(t, "push", "-q", "localhost:5001/acme/yolk:v1")
	docker(t, "rmi", "localhost:5001/acme/yolk:v1")
	ref := "localhost:5002/acme/yolk:v1"
	cleanImages := func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		list, _ := r.client.ImageList(ctx, client.ImageListOptions{All: true})
		for _, img := range list.Items {
			for _, ref := range append(append([]string{}, img.RepoTags...), img.RepoDigests...) {
				if strings.HasPrefix(ref, "localhost:5001/") || strings.HasPrefix(ref, "localhost:5002/") {
					_, _ = r.client.ImageRemove(ctx, ref, client.ImageRemoveOptions{})
				}
			}
		}
	}
	cleanImages()
	t.Cleanup(cleanImages)

	// The auth file: a wrong login for the whole registry, the right one for
	// the longer prefix; mode 0600 in a root-only directory.
	creds := t.TempDir()
	login := func(s string) map[string]string {
		return map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte(s))}
	}
	data, _ := json.Marshal(map[string]any{"auths": map[string]any{"localhost:5002": login("acme:wrong"), "localhost:5002/acme": login("acme:hunter2")}})
	if err = os.WriteFile(filepath.Join(creds, "registry-auth"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	auth, err := image.LoadAuth("credential:registry-auth", creds)
	if err != nil {
		t.Fatal(err)
	}
	set, err := image.NewSet(nil, []string{"localhost:5002/acme/"})
	if err != nil {
		t.Fatal(err)
	}
	disk := runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 40, nil }, 1<<30, 0)
	p := &image.Puller{Set: set, Engine: r, Registry: image.Registry{Client: http.DefaultClient, Scheme: "http", Platform: image.HostPlatform()}, Disk: disk}
	if _, _, err = p.Ensure(t.Context(), "k", ref); !errors.Is(err, image.ErrPullFailed) {
		t.Fatalf("without a login: %v", err)
	}
	// The manifest check alone passing must not let Docker pull
	// anonymously: a checker without Login hides the login from the engine.
	withAuth := image.Registry{Client: http.DefaultClient, Scheme: "http", Platform: image.HostPlatform(), Auth: auth}
	p.Registry = checkOnly{withAuth}
	if _, _, err = p.Ensure(t.Context(), "k", ref); !errors.Is(err, image.ErrPullFailed) {
		t.Fatalf("docker without a login: %v", err)
	}
	if present, _ := r.Present(t.Context(), ref); present {
		t.Fatal("pulled without a login")
	}
	p.Registry = withAuth
	got, digest, err := p.Ensure(t.Context(), "k", ref)
	if err != nil || got != ref || !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("with the login: %s %s %v", got, digest, err)
	}
	if present, _ := r.Present(t.Context(), ref); !present {
		t.Fatal("not pulled")
	}
}

// checkOnly exposes only Check, not Login.
type checkOnly struct{ inner image.Registry }

func (c checkOnly) Check(ctx context.Context, ref image.Reference, maxCompressed int64) (image.Checked, error) {
	return c.inner.Check(ctx, ref, maxCompressed)
}
