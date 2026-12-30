//go:build halvo_root && halvo_restic

package backup

import "golang.org/x/sys/unix"

// archiveLegacyCalls are the older forms of calls that the archive helper must
// not make. The names are here once more, so that one which is missing in
// archiveFilterLegacy fails the test.
var archiveLegacyCalls = map[string]uintptr{
	"open": unix.SYS_OPEN, "creat": unix.SYS_CREAT, "mknod": unix.SYS_MKNOD, "uselib": unix.SYS_USELIB,
	"fork": unix.SYS_FORK, "vfork": unix.SYS_VFORK, "inotify_init": unix.SYS_INOTIFY_INIT,
}
