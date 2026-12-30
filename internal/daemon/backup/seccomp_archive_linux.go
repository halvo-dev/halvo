//go:build linux

package backup

import (
	"errors"

	"golang.org/x/sys/unix"
)

// installArchiveFilter adds a second filter to the one every sandboxed process
// has: the archive helper cannot start a program or another process, open a
// file, make a socket or run code it has written itself. Reading descriptor 3
// and writing to descriptor 1 is all it needs. The filter holds for every
// thread of the process, because the Go runtime has started some already.
//
// Own code would need memory that can be executed. The checks of mmap and
// mprotect refuse to ask for it; personality could make the kernel add the
// permission to memory that is only readable, and shmat has a flag for it.
// The log of the kernel is not the helper's business either.
func installArchiveFilter() error {
	filter, err := filterStart()
	if err != nil {
		return err
	}
	ret := func(action uint32) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: action}
	}
	load := func(offset uint32) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: offset}
	}
	is := func(nr uint32, skip uint8) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: nr, Jf: skip}
	}
	has := func(bits uint32, yes, no uint8) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, K: bits, Jt: yes, Jf: no}
	}
	refuse, allow := ret(unix.SECCOMP_RET_ERRNO|uint32(unix.EPERM)), ret(unix.SECCOMP_RET_ALLOW)
	for _, nr := range append([]uint32{
		unix.SYS_EXECVE, unix.SYS_EXECVEAT,
		unix.SYS_OPENAT, unix.SYS_OPENAT2, unix.SYS_MKNODAT, unix.SYS_MEMFD_CREATE, unix.SYS_MEMFD_SECRET,
		unix.SYS_SOCKET, unix.SYS_SOCKETPAIR,
		unix.SYS_PIDFD_OPEN, unix.SYS_PIDFD_GETFD, unix.SYS_PIDFD_SEND_SIGNAL, unix.SYS_KCMP,
		unix.SYS_PERSONALITY, unix.SYS_SYSLOG,
		unix.SYS_SHMGET, unix.SYS_SHMAT, unix.SYS_MSGGET, unix.SYS_SEMGET, unix.SYS_MQ_OPEN,
		unix.SYS_USERFAULTFD, unix.SYS_PERF_EVENT_OPEN, unix.SYS_IOCTL,
		unix.SYS_INOTIFY_INIT1, unix.SYS_FANOTIFY_INIT,
	}, archiveFilterLegacy...) {
		filter = append(filter, is(nr, 1), refuse)
	}
	// The first argument of clone: only a new thread of this process. The
	// first filter answers clone3 with ENOSYS.
	filter = append(filter, is(unix.SYS_CLONE, 4), load(16), has(unix.CLONE_THREAD, 1, 0), refuse, allow)
	// The third argument of mmap and mprotect: no memory that can be executed.
	for _, nr := range []uint32{unix.SYS_MMAP, unix.SYS_MPROTECT, unix.SYS_PKEY_MPROTECT} {
		filter = append(filter, is(nr, 4), load(32), has(unix.PROT_EXEC, 0, 1), refuse, allow)
	}
	program, err := filterProgram(append(filter, allow))
	if err != nil {
		return err
	}
	switch result := setThreadsFilter(program); {
	case result < 0:
		return unix.Errno(-result)
	case result > 0:
		return errors.New("backup: a thread did not take the seccomp filter")
	}
	return nil
}
