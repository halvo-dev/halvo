//go:build darwin

package fs

import (
	"os"

	"golang.org/x/sys/unix"
)

// purgeOpenRoot is openAt on the development backend (no mounts are claimed
// on macOS; openAt already refuses another device).
func purgeOpenRoot(fd int, name string) (*os.File, error) {
	return openAt(fd, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
}

// purgeChmodDir sets mode on the directory name below fd without following
// a link after re-proving its identity. macOS has no O_PATH; a directory
// without permissions cannot be opened, so fchmodat(AT_SYMLINK_NOFOLLOW)
// on the parent descriptor is used. Linux is the production backend.
func purgeChmodDir(fd int, name string, st unix.Stat_t, mode uint32) error {
	var again unix.Stat_t
	if err := unix.Fstatat(fd, name, &again, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if again.Dev != st.Dev || again.Ino != st.Ino || again.Mode&unix.S_IFMT != unix.S_IFDIR {
		return ErrIdentityUnproven
	}
	return unix.Fchmodat(fd, name, mode, unix.AT_SYMLINK_NOFOLLOW)
}
