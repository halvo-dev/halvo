//go:build linux

package platform

import (
	"errors"

	"golang.org/x/sys/unix"
)

// openDirAt opens the directory name in the directory at, never through a symlink
// (errIsLink). "name/." makes the kernel mount an automount point, which
// O_PATH alone would not.
func openDirAt(at walked, name string) (int, error) {
	for {
		fd, err := unix.Openat2(at.fd, name+"/.", &unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
		switch {
		case errors.Is(err, unix.EINTR):
			continue
		case errors.Is(err, unix.ELOOP):
			return -1, errIsLink
		}
		return fd, err
	}
}

// readLinkAt returns the target and the owner of the symlink name in
// parent, both read from one descriptor of the symlink itself.
func readLinkAt(parent int, name string) (string, uint32, error) {
	fd, err := unix.Openat(parent, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return "", 0, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFLNK {
		return "", 0, errors.New("it was replaced during the check")
	}
	buf := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(fd, "", buf)
	if err != nil {
		return "", 0, err
	}
	return string(buf[:n]), st.Uid, nil
}

// readOnly reports whether this process sees the directory on a read-only
// mount, as the ones systemd makes for ProtectSystem= and the like.
func readOnly(fd int) bool {
	var st unix.Statfs_t
	return unix.Fstatfs(fd, &st) == nil && st.Flags&unix.ST_RDONLY != 0
}
