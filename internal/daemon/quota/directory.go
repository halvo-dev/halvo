//go:build linux || darwin

package quota

import (
	"fmt"
	"strings"

	"golang.org/x/sys/unix"
)

// CheckDirectory checks the quota root without changing it or following a
// symlink at its final component. Missing directories return os.ErrNotExist
// through the syscall error; startup may create them privately afterwards.
func CheckDirectory(path string) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("quota directory %q: %w", path, err)
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("stat quota directory %q: %w", path, err)
	}
	return checkDirectoryStat(path, uint64(st.Mode), st.Uid, st.Gid)
}

// checkDirectoryStat is shared with startup's pinned quota descriptor, so
// doctor and startup use the same policy even without an enforcement probe.
func checkDirectoryStat(path string, mode uint64, uid, gid uint32) error {
	if mode&0o7777 == 0o700 && uid == 0 {
		return nil
	}
	quoted := "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"
	return fmt.Errorf("%w: quota directory %q: found mode %04o owner %d:%d; required mode 0700 owner UID 0 (root; any GID); after verifying this is the intended Halvo data directory, run: sudo chown 0 -- %s && sudo chmod 0700 -- %s (existing directories are never changed automatically)", ErrInvalidConfig, path, mode&0o7777, uid, gid, quoted, quoted)
}
