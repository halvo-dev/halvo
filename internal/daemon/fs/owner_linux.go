//go:build linux

package fs

import "golang.org/x/sys/unix"

func chownFD(fd int, owner Owner) error { return unix.Fchown(fd, owner.UID, owner.GID) }
