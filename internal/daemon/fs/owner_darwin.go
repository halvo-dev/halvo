//go:build darwin

package fs

import "golang.org/x/sys/unix"

// macOS is a development platform: only the process's own IDs can be applied;
// any other owner is ErrUnsupported (SPEC-0002 § fs extensions).
func chownFD(fd int, owner Owner) error {
	if owner.UID != unix.Geteuid() || owner.GID != unix.Getegid() {
		return ErrUnsupported
	}
	return unix.Fchown(fd, owner.UID, owner.GID)
}
