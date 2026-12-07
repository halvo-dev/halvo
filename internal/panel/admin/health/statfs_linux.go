//go:build linux

package health

import "syscall"

// Statfs reports the bytes available to the panel user and the size of the
// file system of path; on Linux the block counts are in units of f_frsize
// (rv0093 F11).
func Statfs(path string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	frsize := uint64(st.Frsize) //nolint:gosec // the fragment size is positive
	return st.Bavail * frsize, st.Blocks * frsize, nil
}
