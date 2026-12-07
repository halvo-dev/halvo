//go:build !(linux || darwin || freebsd || netbsd || openbsd)

package health

import "errors"

// Statfs is unavailable on this platform; the disk check fails with
// health.disk_space.error.
func Statfs(string) (free, total uint64, err error) {
	return 0, 0, errors.New("health: file system statistics unavailable")
}
