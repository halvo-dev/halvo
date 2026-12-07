//go:build linux

package fs

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// purgeOpenRoot opens the single component name below fd as a directory
// without following a link. Unlike openAt it may enter a mount on name
// itself (the root's self bind mount, D69); Purge then requires the root's
// device to equal the parent's, and every open below the root uses openAt
// with RESOLVE_NO_XDEV.
func purgeOpenRoot(fd int, name string) (*os.File, error) {
	opened, err := unix.Openat2(fd, name, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOCTTY,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(opened), name), nil
}

// purgeChmodDir sets mode on the directory name below fd through its own
// pinned O_PATH descriptor after proving it is the directory st describes.
// The change goes through the trusted host procfs link of that checked
// descriptor (as checkedOpenAt's reopen), never through a tenant path.
func purgeChmodDir(fd int, name string, st unix.Stat_t, mode uint32) error {
	f, err := openAt(fd, name, unix.O_PATH|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var held unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &held); err != nil {
		return err
	}
	if held.Dev != st.Dev || held.Ino != st.Ino || held.Mode&unix.S_IFMT != unix.S_IFDIR {
		return ErrIdentityUnproven
	}
	return unix.Chmod(fmt.Sprintf("/proc/self/fd/%d", f.Fd()), mode)
}
