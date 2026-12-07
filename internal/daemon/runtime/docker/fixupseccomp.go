package docker

import (
	"encoding/json"
	"sync"
)

// Fixup seccomp profile (threat model T-C06).
//
// The fixup container keeps CAP_DAC_READ_SEARCH: the volume root is 0750
// and owned by the container user, and tenant directories may be 0700, so
// root with only CAP_CHOWN cannot traverse the tree it must hand over
// (TASK-0018). CAP_DAC_OVERRIDE would also allow writes, and moving the
// recursive chown into halvod would walk tenant data as host root. But
// Docker's default seccomp profile allows open_by_handle_at as soon as a
// container holds CAP_DAC_READ_SEARCH, and with it the "shocker" read of
// host files by handle on a node without userns-remap.
//
// So every task with CAP_DAC_READ_SEARCH runs with this profile instead of
// Docker's default. It is an allowlist built from the unconditional
// allowlist of Docker's default profile (moby profiles/seccomp
// default.json), minus open_by_handle_at and name_to_handle_at, minus every
// socket call (the fixup has no network; this also keeps AF_ALG and with it
// CVE-2026-31431 out), and without the default's conditional additions
// (ptrace, personality, socket, capability-gated calls). clone keeps the
// default's namespace-flag mask and clone3 its ENOSYS, so glibc falls back
// to clone. Everything else returns EPERM, Docker's default action. Every
// allowed call is also allowed by the default for a container with only
// CAP_CHOWN and CAP_DAC_READ_SEARCH, so the profile is never weaker than
// the default. The same handle denial guards the restic sandbox (SPEC-0006
// D109).

type seccompArg struct {
	Index    uint   `json:"index"`
	Value    uint64 `json:"value"`
	ValueTwo uint64 `json:"valueTwo"`
	Op       string `json:"op"`
}

type seccompFilter struct {
	Arches []string `json:"arches,omitempty"`
}

type seccompSyscall struct {
	Names    []string       `json:"names"`
	Action   string         `json:"action"`
	ErrnoRet *uint          `json:"errnoRet,omitempty"`
	Args     []seccompArg   `json:"args,omitempty"`
	Includes *seccompFilter `json:"includes,omitempty"`
}

type seccompArch struct {
	Architecture     string   `json:"architecture"`
	SubArchitectures []string `json:"subArchitectures"`
}

type seccompProfile struct {
	DefaultAction   string           `json:"defaultAction"`
	DefaultErrnoRet uint             `json:"defaultErrnoRet"`
	ArchMap         []seccompArch    `json:"archMap"`
	Syscalls        []seccompSyscall `json:"syscalls"`
}

// cloneNamespaceFlags is CLONE_NEWNS|NEWCGROUP|NEWUTS|NEWIPC|NEWUSER|NEWPID|
// NEWNET, the mask of the default profile's clone rule.
const cloneNamespaceFlags = 0x7E020000

// fixupSyscalls is the allowlist; see the comment above for what is left
// out. Names unknown on the node's architecture are ignored by runc.
var fixupSyscalls = []string{
	"access", "adjtimex", "alarm", "brk", "capget", "capset", "chdir", "chmod", "chown", "chown32",
	"clock_adjtime", "clock_adjtime64", "clock_getres", "clock_getres_time64", "clock_gettime", "clock_gettime64",
	"clock_nanosleep", "clock_nanosleep_time64", "close", "close_range", "copy_file_range", "creat",
	"dup", "dup2", "dup3", "epoll_create", "epoll_create1", "epoll_ctl", "epoll_ctl_old", "epoll_pwait",
	"epoll_pwait2", "epoll_wait", "epoll_wait_old", "eventfd", "eventfd2", "execve", "execveat", "exit",
	"exit_group", "faccessat", "faccessat2", "fadvise64", "fadvise64_64", "fallocate", "fchdir", "fchmod",
	"fchmodat", "fchown", "fchown32", "fchownat", "fcntl", "fcntl64", "fdatasync", "fgetxattr", "flistxattr",
	"flock", "fork", "fremovexattr", "fsetxattr", "fstat", "fstat64", "fstatat64", "fstatfs", "fstatfs64",
	"fsync", "ftruncate", "ftruncate64", "futex", "futex_time64", "futex_waitv", "futimesat", "get_robust_list",
	"get_thread_area", "getcpu", "getcwd", "getdents", "getdents64", "getegid", "getegid32", "geteuid",
	"geteuid32", "getgid", "getgid32", "getgroups", "getgroups32", "getitimer", "getpgid", "getpgrp", "getpid",
	"getppid", "getpriority", "getrandom", "getresgid", "getresgid32", "getresuid", "getresuid32", "getrlimit",
	"getrusage", "getsid", "gettid", "gettimeofday", "getuid", "getuid32", "getxattr", "inotify_add_watch",
	"inotify_init", "inotify_init1", "inotify_rm_watch", "io_cancel", "io_destroy", "io_getevents",
	"io_pgetevents", "io_pgetevents_time64", "io_setup", "io_submit", "ioctl", "ioprio_get", "ioprio_set",
	"kill", "lchown", "lchown32", "lgetxattr", "link", "linkat", "listxattr", "llistxattr", "_llseek",
	"lremovexattr", "lseek", "lsetxattr", "lstat", "lstat64", "madvise", "membarrier", "memfd_create",
	"mincore", "mkdir", "mkdirat", "mknod", "mknodat", "mlock", "mlock2", "mlockall", "mmap", "mmap2",
	"mprotect", "mremap", "msync", "munlock", "munlockall", "munmap", "nanosleep", "newfstatat", "_newselect",
	"open", "openat", "openat2", "pause", "pidfd_open", "pidfd_send_signal", "pipe", "pipe2", "poll", "ppoll",
	"ppoll_time64", "prctl", "pread64", "preadv", "preadv2", "prlimit64", "pselect6", "pselect6_time64",
	"pwrite64", "pwritev", "pwritev2", "read", "readahead", "readlink", "readlinkat", "readv", "removexattr",
	"rename", "renameat", "renameat2", "restart_syscall", "rmdir", "rseq", "rt_sigaction", "rt_sigpending",
	"rt_sigprocmask", "rt_sigqueueinfo", "rt_sigreturn", "rt_sigsuspend", "rt_sigtimedwait",
	"rt_sigtimedwait_time64", "rt_tgsigqueueinfo", "sched_get_priority_max", "sched_get_priority_min",
	"sched_getaffinity", "sched_getattr", "sched_getparam", "sched_getscheduler", "sched_rr_get_interval",
	"sched_rr_get_interval_time64", "sched_setaffinity", "sched_setattr", "sched_setparam",
	"sched_setscheduler", "sched_yield", "seccomp", "select", "sendfile", "sendfile64", "set_robust_list",
	"set_thread_area", "set_tid_address", "setfsgid", "setfsgid32", "setfsuid", "setfsuid32", "setgid",
	"setgid32", "setgroups", "setgroups32", "setitimer", "setpgid", "setpriority", "setregid", "setregid32",
	"setresgid", "setresgid32", "setresuid", "setresuid32", "setreuid", "setreuid32", "setrlimit", "setsid",
	"setuid", "setuid32", "setxattr", "sigaltstack", "signalfd", "signalfd4", "sigprocmask", "sigreturn",
	"splice", "stat", "stat64", "statfs", "statfs64", "statx", "symlink", "symlinkat", "sync",
	"sync_file_range", "syncfs", "sysinfo", "tee", "tgkill", "time", "timer_create", "timer_delete",
	"timer_getoverrun", "timer_gettime", "timer_gettime64", "timer_settime", "timer_settime64",
	"timerfd_create", "timerfd_gettime", "timerfd_gettime64", "timerfd_settime", "timerfd_settime64", "times",
	"tkill", "truncate", "truncate64", "ugetrlimit", "umask", "uname", "unlink", "unlinkat", "utime",
	"utimensat", "utimensat_time64", "utimes", "vfork", "vmsplice", "wait4", "waitid", "waitpid", "write",
	"writev",
}

// fixupSeccomp is the profile as the JSON Docker takes in SecurityOpt.
var fixupSeccomp = sync.OnceValue(func() string {
	enosys := uint(38)
	p := seccompProfile{
		DefaultAction:   "SCMP_ACT_ERRNO",
		DefaultErrnoRet: 1, // EPERM
		ArchMap: []seccompArch{
			{Architecture: "SCMP_ARCH_X86_64", SubArchitectures: []string{"SCMP_ARCH_X86", "SCMP_ARCH_X32"}},
			{Architecture: "SCMP_ARCH_AARCH64", SubArchitectures: []string{"SCMP_ARCH_ARM"}},
		},
		Syscalls: []seccompSyscall{
			{Names: fixupSyscalls, Action: "SCMP_ACT_ALLOW"},
			{Names: []string{"clone"}, Action: "SCMP_ACT_ALLOW", Args: []seccompArg{{Index: 0, Value: cloneNamespaceFlags, Op: "SCMP_CMP_MASKED_EQ"}}},
			{Names: []string{"clone3"}, Action: "SCMP_ACT_ERRNO", ErrnoRet: &enosys},
			{Names: []string{"arch_prctl"}, Action: "SCMP_ACT_ALLOW", Includes: &seccompFilter{Arches: []string{"amd64", "x32"}}},
		},
	}
	b, err := json.Marshal(p)
	if err != nil {
		panic(err) // a fixed value of plain types
	}
	return string(b)
})
