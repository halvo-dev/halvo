//go:build unix

package cli

import "golang.org/x/sys/unix"

// noEcho turns the terminal's echo off and returns the restore function;
// on any error it changes nothing.
func noEcho(f terminal) func() {
	fd := int(f.Fd())
	old, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return func() {}
	}
	next := *old
	next.Lflag &^= unix.ECHO
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, &next); err != nil {
		return func() {}
	}
	return func() { _ = unix.IoctlSetTermios(fd, ioctlSetTermios, old) }
}
