package platform

import (
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// hostMountinfo opens this process's mount table; --purge runs in the host
// mount namespace like halvod run (SPEC-0011 D38).
func hostMountinfo() (io.ReadCloser, error) { return os.Open("/proc/self/mountinfo") }

// hostUnmount unmounts path without following its last component. A mount
// that is still busy after the containers are gone (a shell sitting in a
// server directory) is detached lazily: it leaves the mount table at once
// and the kernel frees it when the last user goes.
func hostUnmount(path string) error {
	err := unix.Unmount(path, unix.UMOUNT_NOFOLLOW)
	if errors.Is(err, unix.EBUSY) {
		err = unix.Unmount(path, unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW)
	}
	return err
}
