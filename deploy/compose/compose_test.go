// Package compose starts the Compose recipe of the panel with a freshly built
// panel image. The scripts are tested in deploy/install/test/compose.bats.
package compose

import (
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const partitionAndEvent = `SET ROLE halvo_maintenance;
SELECT activity.ensure_partition(date_trunc('month', now() AT TIME ZONE 'UTC')::date);
RESET ROLE;
INSERT INTO activity.events (occurred_at, event, scope, actor_kind, properties) VALUES (now(), 'server:power.start', 'server', 'system', '{}');`

// Every start dumps the database first, also when it holds activity:
// `docker compose up -d` works again on a running panel and after a `down`,
// which is how a Compose panel is updated.
// Task: TASK-0711 AC-01, AC-05
func TestTheRecipeStartsAgain(t *testing.T) {
	name := "halvo-compose-test-" + strings.ToLower(rand.Text()[:8])
	recipe, err := os.ReadFile("compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	postgres := regexp.MustCompile(`image: (postgres:\S+)`).FindSubmatch(recipe)
	if postgres == nil {
		t.Fatal("no PostgreSQL image in compose.yaml")
	}
	image := name + ":test"
	buildImage(t, image)

	// The recipe lives in a volume: its files need owners only root can set,
	// and Docker finds them there on every host.
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	docker(t, nil, "volume", "create", name)
	t.Cleanup(func() { cleanup(t, nil, "volume", "rm", name) })
	docker(t, nil, "run", "--rm", "--volume", here+":/src:ro", "--volume", name+":/recipe", "--entrypoint", "bash", string(postgres[1]),
		"-c", "cp -p /src/*.sh /recipe/ && bash /recipe/init.sh")
	directory := docker(t, nil, "volume", "inspect", "--format", "{{.Mountpoint}}", name)
	env := []string{"HALVO_IMAGE=" + image, "HALVO_PUBLIC_URL=https://panel.example.com", "HALVO_HTTPS_PORT=0", "HALVO_HTTP_PORT=0"}
	args := []string{"compose", "--project-name", name, "--project-directory", directory, "--file", "compose.yaml"}
	compose := func(rest ...string) string {
		t.Helper()
		return docker(t, env, append(args[:len(args):len(args)], rest...)...)
	}
	t.Cleanup(func() { cleanup(t, env, append(args[:len(args):len(args)], "down", "--volumes", "--timeout", "5")...) })
	started := func(when string, dumps int) {
		t.Helper()
		if compose("ps", "--status", "running", "--quiet", "panel") == "" {
			t.Fatalf("%s: the panel does not run", when)
		}
		files := strings.Fields(compose("run", "--rm", "-T", "--no-deps", "--entrypoint", "ls", "volume-init", "/var/lib/halvo/backups/db"))
		if len(files) != dumps {
			t.Fatalf("%s: dumps %q, want %d", when, files, dumps)
		}
	}

	compose("up", "--detach")
	started("first start", 1)
	compose("exec", "-T", "postgres", "psql", "--username", "postgres", "--dbname", "halvo", "--set", "ON_ERROR_STOP=1",
		"--command", "SET SESSION AUTHORIZATION halvo_owner", "--command", partitionAndEvent)
	compose("up", "--detach")
	started("second start", 2)
	compose("down", "--timeout", "5")
	compose("up", "--detach")
	started("start after down", 3)
}

// buildImage builds the panel image like a release does, from the Go sources
// of this checkout.
func buildImage(t *testing.T, image string) {
	t.Helper()
	const root = "../.."
	dir := t.TempDir()
	build, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = build.Close() }()
	for _, name := range []string{"LICENSE", "packaging/image/packages.txt", "packaging/image/third-party-sources.txt"} {
		data, err := os.ReadFile(filepath.Join(root, name)) //nolint:gosec // fixed names
		if err != nil {
			t.Fatal(err)
		}
		if err := build.WriteFile(filepath.Base(name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	compile := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(dir, "halvo"), root+"/cmd/halvo") //nolint:gosec // fixed command
	compile.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+docker(t, nil, "version", "--format", "{{.Server.Arch}}"))
	if out, err := compile.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, out)
	}
	docker(t, nil, "build", "--quiet", "--tag", image, "--file", filepath.Join(root, "packaging/image/Dockerfile"), dir)
	t.Cleanup(func() { cleanup(t, nil, "image", "rm", image) })
}

// docker runs the docker client and returns its trimmed output.
func docker(t *testing.T, env []string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "docker", args...) //nolint:gosec // commands of the test
	cmd.Env = append(os.Environ(), env...)
	var errOut strings.Builder
	cmd.Stderr = &errOut
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker %s: %v: %s%s", strings.Join(args, " "), err, out, errOut.String())
	}
	return strings.TrimSpace(string(out))
}

// cleanup runs after the test, whose context is canceled by then.
func cleanup(t *testing.T, env []string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...) //nolint:gosec // commands of the test
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("docker %s: %v: %s", strings.Join(args, " "), err, out)
	}
}
