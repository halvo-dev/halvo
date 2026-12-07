package backup

import (
	"errors"

	"golang.org/x/sys/unix"
)

var errSandboxParentEnded = errors.New("backup: sandbox parent ended")

// maxParentPollInterrupts bounds retries under a signal storm; each attempt is
// a zero-timeout poll, so the bound only limits how long a helper can spin.
const maxParentPollInterrupts = 1000

// checkSandboxParent polls the inherited daemon pidfd without blocking. A
// readable pidfd means the daemon has exited and the helper must not exec.
// The helper is itself a Go program: runtime signals (async preemption) can
// interrupt the syscall, and poll(2) is never restarted after a handler even
// with SA_RESTART. EINTR is retried and never mistaken for parent death; any
// other error or readiness still refuses the exec.
func checkSandboxParent(poll func([]unix.PollFd, int) (int, error), fd int32) error {
	for range maxParentPollInterrupts {
		parent := []unix.PollFd{{Fd: fd, Events: unix.POLLIN}}
		n, err := poll(parent, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || n != 0 {
			return errSandboxParentEnded
		}
		return nil
	}
	return errSandboxParentEnded
}
