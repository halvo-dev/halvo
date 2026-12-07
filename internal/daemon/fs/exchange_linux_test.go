//go:build linux

package fs

import "golang.org/x/sys/unix"

func exchangeEntries(from, to string) error {
	return unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_EXCHANGE)
}
