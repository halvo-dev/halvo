//go:build darwin

package fs

import "golang.org/x/sys/unix"

func exchangeEntries(from, to string) error {
	return unix.RenameatxNp(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_SWAP)
}
