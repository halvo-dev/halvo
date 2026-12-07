package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Units and binaries of the swap (SPEC-0012 D16). The package (TASK-0113)
// installs halvod as /usr/bin/halvod with the unit halvod.service.
const (
	DaemonUnit   = "halvod.service"
	Halvod       = "/usr/bin/halvod"
	UpdaterUnit  = "halvod-update-" // + run ID
	toolPath     = "/usr/sbin:/usr/bin:/sbin:/bin"
	maxToolBytes = 64 << 10
)

// System runs the host tools of the swap: systemd-run, systemctl, dpkg and
// halvod itself. name is a fixed tool name, never a user value (S-12);
// every argument is built by this package.
type System interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// ExitCoder is implemented by a tool error that carries the exit status
// (*exec.ExitError).
type ExitCoder interface{ ExitCode() int }

// exitCode is the exit status of err (0 for nil, -1 if unknown).
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var e ExitCoder
	if errors.As(err, &e) {
		return e.ExitCode()
	}
	return -1
}

// ExecSystem runs the tools with a fixed PATH and no inherited environment
// beyond it; output is bounded.
type ExecSystem struct{}

// Run implements System.
func (ExecSystem) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	bin := name
	if !strings.HasPrefix(name, "/") {
		var err error
		if bin, err = lookPath(name); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // fixed tool, arguments built by this package
	cmd.Env = []string{"PATH=" + toolPath, "LC_ALL=C", "DEBIAN_FRONTEND=noninteractive"}
	var out boundedBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err != nil {
		return out.Bytes(), fmt.Errorf("%s: %w", name, err)
	}
	return out.Bytes(), nil
}

func lookPath(name string) (string, error) {
	for _, dir := range strings.Split(toolPath, ":") {
		p := dir + "/" + name
		if path, err := exec.LookPath(p); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("selfupdate: %s not found", name)
}

// boundedBuffer keeps the last maxToolBytes of a tool's output.
type boundedBuffer struct{ bytes.Buffer }

func (b *boundedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > maxToolBytes {
		p = p[len(p)-maxToolBytes:]
	}
	if over := b.Len() + len(p) - maxToolBytes; over > 0 {
		b.Next(over)
	}
	_, _ = b.Buffer.Write(p)
	return n, nil
}

// toolErr wraps a tool failure with the tail of its output (redacted).
func toolErr(err error, out []byte) error {
	tail := strings.TrimSpace(string(out))
	if len(tail) > 1024 {
		tail = tail[len(tail)-1024:]
	}
	if tail == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, redact(tail))
}
