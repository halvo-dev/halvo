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

// setThreadsFilter is the same bridge for
// seccomp(SECCOMP_SET_MODE_FILTER, SECCOMP_FILTER_FLAG_TSYNC): the filter holds
// for every thread of the process. It returns 0, a negative errno, or the ID
// of a thread that could not take it.
func setThreadsFilter(program *unix.SockFprog) int
