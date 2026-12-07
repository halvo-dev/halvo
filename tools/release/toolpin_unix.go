//go:build unix

package main

import (
	"fmt"
	"os"
	"syscall"
)

// checkTrustedEntry refuses a file or directory not owned by root, and one
// that is not a symlink and writable by group or others.
func checkTrustedEntry(p string) error {
	fi, err := os.Lstat(p) //nolint:gosec // inspects the owner and mode of a tool path, opens nothing
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: no owner information", p)
	}
	if st.Uid != 0 {
		return fmt.Errorf("%w: %s is owned by uid %d", errUntrustedPath, p, st.Uid)
	}
	if fi.Mode()&os.ModeSymlink == 0 && fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%w: %s has mode %s", errUntrustedPath, p, fi.Mode().Perm())
	}
	return nil
}
