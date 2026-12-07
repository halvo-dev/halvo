//go:build linux && !amd64 && !arm64

package backup

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func setSandboxFilter(*unix.SockFprog) syscall.Errno { return syscall.ENOSYS }
