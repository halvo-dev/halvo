//go:build !linux

package backups

import (
	"context"
	"os/exec"
)

// Pinned production restic binaries run on Linux. Other platforms still build
// the panel and execute its unit tests with the injected Runner seam.
func pinRunnerThread() func() { return func() {} }
func parentBoundCommand(ctx context.Context, path string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path)
	cmd.Args = append(cmd.Args, args...)
	return cmd
}
