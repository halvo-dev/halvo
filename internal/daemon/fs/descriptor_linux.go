//go:build linux

package fs

import (
	"os"

	"golang.org/x/sys/unix"
)

func openDataDir(fd int) (*os.File, error) {
	return openAt(fd, ".", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
}
