//go:build linux && (amd64 || arm64)

package backup

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// setSandboxFilter is a synchronous, typed prctl(PR_SET_SECCOMP) bridge.
// Assembly keeps the Go pointer typed through the call instead of converting
// it to uintptr in Go. The kernel copies the bounded BPF array before return.
func setSandboxFilter(program *unix.SockFprog) syscall.Errno
