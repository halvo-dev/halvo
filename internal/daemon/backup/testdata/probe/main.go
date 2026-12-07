//go:build linux

// Command probe is the static, deliberately small sandbox acceptance probe.
package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

func main() {
	fail := func(what string) { fmt.Fprintln(os.Stderr, what); os.Exit(1) }
	if os.Getpid() != 1 {
		fail("not a private PID namespace")
	}
	var deathSignal int32
	if unix.Prctl(unix.PR_GET_PDEATHSIG, uintptr(unsafe.Pointer(&deathSignal)), 0, 0, 0) != nil || deathSignal != int32(unix.SIGKILL) {
		fail("parent-death signal absent after uid drop and exec")
	}
	// Inspect before Go lazily creates its own runtime poll descriptors.
	for fd := 4; fd < 256; fd++ {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil {
			fail(fmt.Sprintf("inherited descriptor %d", fd))
		}
	}
	fd, err := unix.Open("/proc/self/fd/3", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		fail("private procfs FD3 unavailable")
	}
	var b [128]byte
	n, err := unix.Read(fd, b[:])
	_ = unix.Close(fd)
	if err != nil || string(b[:n]) != "public-probe-password\n" {
		fail("FD3 password mismatch")
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		fail("status unavailable")
	}
	for _, field := range []string{"CapEff", "CapPrm", "CapInh", "CapBnd", "CapAmb"} {
		if !strings.Contains(string(status), field+":\t0000000000000000") {
			fail("nonzero capabilities: " + field)
		}
	}
	if !strings.Contains(string(status), "NoNewPrivs:\t1") || !strings.Contains(string(status), "Seccomp:\t2") {
		fail("wrong capabilities or no_new_privs")
	}
	if os.Getuid() != 988 || os.Getgid() != 988 {
		fail("wrong container identity: " + strconv.Itoa(os.Getuid()))
	}
	for _, path := range []string{"/proc/sys", "/proc/sysrq-trigger"} {
		if _, err = os.Stat(path); !os.IsNotExist(err) {
			fail("host control reachable: " + path)
		}
	}
	var core unix.Rlimit
	if unix.Getrlimit(unix.RLIMIT_CORE, &core) != nil || core.Cur != 0 || core.Max != 0 {
		fail("core dumps enabled")
	}
	for _, nr := range []uintptr{unix.SYS_OPEN_BY_HANDLE_AT, unix.SYS_NAME_TO_HANDLE_AT, unix.SYS_MOUNT, unix.SYS_OPEN_TREE, unix.SYS_PTRACE, unix.SYS_PROCESS_VM_READV, unix.SYS_BPF, unix.SYS_KEYCTL, unix.SYS_SETNS} {
		_, _, errno := unix.Syscall6(nr, ^uintptr(0), 0, 0, 0, 0, 0)
		if !errors.Is(errno, unix.EPERM) {
			fail(fmt.Sprintf("syscall %d escaped seccomp: %v", nr, errno))
		}
	}
	entries, err := os.ReadDir("/")
	if err != nil {
		fail("root unavailable")
	}
	for _, e := range entries {
		if !strings.Contains(" data meta repo proc etc restic tmp ", " "+e.Name()+" ") {
			fail("unexpected root path")
		}
	}
	if _, err = os.Stat("/etc/passwd"); !os.IsNotExist(err) {
		fail("host /etc visible")
	}
	if err = os.WriteFile("/data/forbidden", nil, 0600); err == nil {
		fail("writable data mount")
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		fail("mountinfo unavailable")
	}
	found := false
	procReadOnly := false
	for _, line := range strings.Split(string(mounts), "\n") {
		if strings.Contains(line, " /data ") {
			found = strings.Contains(line, "ro,nosuid,nodev,noexec")
		}
		if strings.Contains(line, " /proc ") {
			procReadOnly = strings.Contains(line, "ro,nosuid,nodev,noexec")
		}
	}
	if !found {
		fail("missing read-only nosuid,nodev,noexec data mount")
	}
	if !procReadOnly {
		fail("writable procfs")
	}
	fmt.Println("probe-ok")
	if os.Getenv("HALVO_PARENT_WAIT") == "1" {
		for {
			_ = unix.Pause()
		}
	}
}
