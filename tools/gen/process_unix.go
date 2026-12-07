//go:build unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// Go tools spawn generator binaries. Kill their whole process group on timeout
// so neither parser nor plugin descendants can outlive generation.
func configureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
