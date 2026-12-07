//go:build unix

package logs

import (
	"io/fs"
	"os"
	"syscall"
)

// ownedBySelf reports whether info belongs to the process's effective user.
func ownedBySelf(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}
