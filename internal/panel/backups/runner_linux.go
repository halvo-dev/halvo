package backups

import (
	"context"
	"os/exec"
	"runtime"
	"syscall"
)

// The caller pins its OS thread until Run/Wait returns. Linux Pdeathsig is tied
// to the creating thread, so thread recycling must not kill an active restic.
func pinRunnerThread() func() { runtime.LockOSThread(); return runtime.UnlockOSThread }

func parentBoundCommand(ctx context.Context, path string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path)
	cmd.Args = append(cmd.Args, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	return cmd
}
