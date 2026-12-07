//go:build darwin || freebsd || netbsd || openbsd

package health

import "syscall"

// Statfs reports the bytes available to the panel user and the size of the
// file system of path (block counts in units of f_bsize on the BSDs).
func Statfs(path string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bsize := uint64(st.Bsize)                                        //nolint:gosec,unconvert,nolintlint // block size is positive; its type differs per OS
	return uint64(st.Bavail) * bsize, uint64(st.Blocks) * bsize, nil //nolint:unconvert // field types differ per OS
}
