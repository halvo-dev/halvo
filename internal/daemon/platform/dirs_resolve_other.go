//go:build !linux

package platform

import (
	"errors"
	"slices"

	"golang.org/x/sys/unix"
)

// openDirAt and readLinkAt are for development on macOS, which has neither
// openat2 nor O_PATH: a name is looked up again in the same open directory.
// halvod runs servers on Linux only. The system's own symlinks /var, /tmp and
// /etc count as directories.
func openDirAt(at walked, name string) (int, error) {
	if at.path == "/" && slices.Contains([]string{"var", "tmp", "etc"}, name) {
		return unix.Openat(at.fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	}
	var st unix.Stat_t
	if err := unix.Fstatat(at.fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return -1, err
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return -1, errIsLink
	}
	return unix.Openat(at.fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

func readLinkAt(parent int, name string) (string, uint32, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(parent, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return "", 0, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFLNK {
		return "", 0, errors.New("it was replaced during the check")
	}
	buf := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(parent, name, buf)
	if err != nil {
		return "", 0, err
	}
	return string(buf[:n]), st.Uid, nil
}

func readOnly(int) bool { return false }
