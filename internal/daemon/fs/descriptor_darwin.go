//go:build darwin

package fs

import (
	"os"

	"golang.org/x/sys/unix"
)

func openDataDir(fd int) (*os.File, error) {
	return openAt(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
}

func readOnlyFile(fd int) (*os.File, error) {
	dup, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(dup), "read-only"), nil
}
