package backup

import "golang.org/x/sys/unix"

// archiveFilterLegacy are the older forms of refused system calls, which
// arm64 does not have.
var archiveFilterLegacy = []uint32{unix.SYS_OPEN, unix.SYS_CREAT, unix.SYS_MKNOD, unix.SYS_FORK, unix.SYS_VFORK, unix.SYS_INOTIFY_INIT, unix.SYS_USELIB}
