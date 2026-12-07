//go:build linux || darwin

package fs

import "golang.org/x/sys/unix"

// testOwner is an owner the test process can apply: its own IDs, or 1000:1000
// when the tests run as root (Linux containers), since 0 is not a valid Owner.
func testOwner() Owner {
	uid, gid := unix.Geteuid(), unix.Getegid()
	if uid == 0 || gid == 0 {
		return Owner{UID: 1000, GID: 1000}
	}
	return Owner{UID: uid, GID: gid}
}
