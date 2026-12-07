package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const Label = "io.halvo.benchmark"
const ProductionState = "/var/lib/halvod/node.json" // SPEC-0012 D53: halvod's state root

// LocalDocker is the only daemon the driver talks to: the one systemctl
// restarts and whose configuration and /proc entries the fixture reads.
const LocalDocker = "unix:///var/run/docker.sock"

var dockerClientEnv = []string{"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_TLS", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH"}

// CheckDockerTarget refuses a remote or non-default Docker client target
// before anything touches the host.
func CheckDockerTarget(getenv func(string) string) error {
	if host := getenv("DOCKER_HOST"); host != "" && host != LocalDocker {
		return errors.New("refusing: DOCKER_HOST is not the local daemon socket")
	}
	if c := getenv("DOCKER_CONTEXT"); c != "" && c != "default" {
		return errors.New("refusing: DOCKER_CONTEXT selects a non-default Docker context")
	}
	return nil
}

// LocalEnv drops every inherited Docker client target from a child environment.
func LocalEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(dockerClientEnv, name) {
			out = append(out, kv)
		}
	}
	return out
}

func CheckSafety(optIn bool, stat func(string) (os.FileInfo, error)) error {
	if !optIn {
		return errors.New("refusing: --i-own-this-host is required")
	}
	if _, err := stat(ProductionState); !errors.Is(err, os.ErrNotExist) {
		return errors.New("refusing: production halvod state exists or cannot be checked")
	}
	return nil
}

type Executor interface {
	Output(context.Context, string, ...string) ([]byte, error)
}
type OSExecutor struct{}

// Output accepts an argv list and never invokes a host shell. Output is deliberately
// omitted from errors: fixture tools may print credentials during provisioning.
func (OSExecutor) Output(ctx context.Context, program string, args ...string) ([]byte, error) {
	var command *exec.Cmd
	switch program {
	case "docker":
		// Pinned to the local socket; this overrides any configured context.
		command = exec.CommandContext(ctx, "docker", "--host", LocalDocker)
	case "python3":
		command = exec.CommandContext(ctx, "python3")
	default:
		return nil, errors.New("executable is not in the benchmark allowlist")
	}
	// The executable is fixed above; arguments are appended as separate values.
	// Reject NUL before constructing argv, and never interpret shell syntax.
	for _, arg := range args {
		if strings.ContainsRune(arg, 0) {
			return nil, errors.New("NUL in benchmark argument")
		}
	}
	command.Args = append(command.Args, args...)
	command.Env = LocalEnv(os.Environ())
	if program == "python3" {
		// Let the fixture restore Docker and unmount its filesystem on cancellation.
		command.Cancel = func() error { return command.Process.Signal(os.Interrupt) }
		command.WaitDelay = 3 * time.Minute
	}
	out, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("%s failed: %w", filepath.Base(program), err)
	}
	return out, nil
}

var dockerID = regexp.MustCompile(`^[a-f0-9]{12,64}$`)

type Docker struct {
	Exec  Executor
	RunID string
}

func (d Docker) Cleanup(ctx context.Context) error {
	if !safeName.MatchString(d.RunID) {
		return errors.New("invalid cleanup run ID")
	}
	for _, kind := range []string{"container", "network", "volume"} {
		out, err := d.Exec.Output(ctx, "docker", kind, "ls", "--quiet", "--filter", "label="+Label+"="+d.RunID)
		if err != nil {
			return err
		}
		for _, id := range strings.Fields(string(out)) {
			// Volumes/networks created by this harness have an unambiguous prefix.
			if !dockerID.MatchString(id) && !strings.HasPrefix(id, "halvo-bench-"+d.RunID+"-") {
				return errors.New("unsafe Docker identifier")
			}
			inspect, err := d.Exec.Output(ctx, "docker", kind, "inspect", "--", id)
			if err != nil {
				return err
			}
			var objects []struct {
				Config struct{ Labels map[string]string }
				Labels map[string]string
			}
			if err = json.Unmarshal(inspect, &objects); err != nil || len(objects) != 1 {
				return errors.New("malformed Docker inspect")
			}
			labels := objects[0].Labels
			if kind == "container" {
				labels = objects[0].Config.Labels
			}
			if labels[Label] != d.RunID {
				return errors.New("refusing to remove unowned Docker object")
			}
			args := []string{kind, "rm"}
			if kind == "container" {
				args = append(args, "--force")
			}
			args = append(args, "--", id)
			if _, err = d.Exec.Output(ctx, "docker", args...); err != nil {
				return err
			}
		}
	}
	return nil
}

// NewWorkspace creates an exclusive directory; an existing directory is never adopted.
func NewWorkspace(parent, id string) (string, error) {
	if !safeName.MatchString(id) {
		return "", errors.New("invalid workspace ID")
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	if err = root.Mkdir(id, 0700); err != nil {
		return "", err
	}
	if err = root.WriteFile(id+"/.halvo-benchmark", []byte(id), 0600); err != nil {
		return "", err
	}
	return filepath.Join(parent, id), nil
}

func RemoveWorkspace(parent, id string) error {
	if !safeName.MatchString(id) {
		return errors.New("invalid workspace ID")
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(id)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("workspace is not an owned directory")
	}
	marker, err := root.ReadFile(id + "/.halvo-benchmark")
	if err != nil {
		return err
	}
	if string(marker) != id {
		return errors.New("workspace ownership mismatch")
	}
	return root.RemoveAll(id)
}
