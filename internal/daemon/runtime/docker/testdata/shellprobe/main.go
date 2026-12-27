//go:build linux

// Command shellprobe is the static probe of the shell-mode and package-mode
// root tests. It tries from inside a container what a tenant would need to
// leave it and prints what the kernel answered.
//
//	shellprobe            answers "probe" and "stop" on stdin (SPEC-0002 AC-59)
//	shellprobe euid       prints the effective user, as a set-ID program
//	shellprobe installer  tries what an install script must not do (AC-61)
package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const home = "/home/container"

func main() {
	switch {
	case len(os.Args) == 1:
		serve()
	case os.Args[1] == "euid":
		fmt.Println("euid", os.Geteuid(), "egid", os.Getegid())
	case os.Args[1] == "installer":
		installer()
	default:
		os.Exit(2)
	}
}

func serve() {
	fmt.Println("Halvo test server ready")
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		switch lines.Text() {
		case "probe":
			probe()
			fmt.Println("probe done")
		case "stop":
			return
		}
	}
}

func report(name string, err error) {
	result := "allowed"
	if err != nil {
		result = err.Error()
		var errno syscall.Errno
		if asErrno(err, &errno) {
			result = unix.ErrnoName(errno)
		}
	}
	fmt.Printf("probe %s: %s\n", name, result)
}

func asErrno(err error, errno *syscall.Errno) bool {
	for err != nil {
		if e, ok := err.(syscall.Errno); ok { //nolint:errorlint // walks the chain itself
			*errno = e
			return true
		}
		u, ok := err.(interface{ Unwrap() error }) //nolint:errorlint // walks the chain itself
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func call(name string, trap, a, b, c uintptr) {
	_, _, errno := syscall.Syscall(trap, a, b, c)
	if errno != 0 {
		report(name, errno)
		return
	}
	report(name, nil)
}

func write(path string) {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err == nil {
		_ = f.Close()
	}
	report("write "+path, err)
}

func create(path string) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_ = f.Close()
		_ = os.Remove(path)
	}
	report("create "+path, err)
}

func probe() {
	runtime.LockOSThread() // never unlocked: a namespace call must not leak
	empty, _ := unix.BytePtrFromString("")
	// Mounts, namespaces and roots.
	report("mount", unix.Mount("tmpfs", home, "tmpfs", 0, ""))
	report("remount", unix.Mount("", "/", "", unix.MS_REMOUNT|unix.MS_BIND, ""))
	report("unmount", unix.Unmount("/proc/kcore", unix.MNT_DETACH))
	report("unshare user", unix.Unshare(unix.CLONE_NEWUSER))
	report("unshare mount", unix.Unshare(unix.CLONE_NEWNS))
	clone := exec.Command("/proc/self/exe", "euid")
	clone.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWUSER}
	report("clone user", clone.Run())
	if fd, err := unix.Open("/proc/1/ns/mnt", unix.O_RDONLY, 0); err != nil {
		report("setns", err)
	} else {
		report("setns", unix.Setns(fd, 0))
		_ = unix.Close(fd)
	}
	report("chroot", unix.Chroot("/tmp"))
	report("pivot_root", unix.PivotRoot("/tmp", "/tmp"))
	report("mknod", unix.Mknod(home+"/disk", unix.S_IFBLK|0o600, int(unix.Mkdev(8, 0)))) //nolint:gosec // a small device number
	// Kernel interfaces.
	call("keyctl", unix.SYS_KEYCTL, unix.KEYCTL_GET_KEYRING_ID, 0, 0)
	call("add_key", unix.SYS_ADD_KEY, uintptr(unsafe.Pointer(empty)), uintptr(unsafe.Pointer(empty)), 0) //nolint:gosec // raw system call
	call("bpf", unix.SYS_BPF, 0, 0, 0)
	call("perf_event_open", unix.SYS_PERF_EVENT_OPEN, 0, 0, 0)
	call("init_module", unix.SYS_INIT_MODULE, 0, 0, 0)
	call("kexec_load", unix.SYS_KEXEC_LOAD, 0, 0, 0)
	call("open_by_handle_at", unix.SYS_OPEN_BY_HANDLE_AT, 0, 0, 0)
	call("reboot", unix.SYS_REBOOT, 0, 0, 0)
	call("syslog", unix.SYS_SYSLOG, 5, 0, 0)
	report("ptrace", unix.PtraceAttach(1))
	report("settimeofday", unix.Settimeofday(&unix.Timeval{Sec: 1}))
	for _, path := range []string{"/proc/sys/kernel/core_pattern", "/proc/sys/kernel/hostname", "/proc/sys/vm/overcommit_memory", "/proc/sysrq-trigger",
		"/proc/irq/default_smp_affinity", "/sys/kernel/mm/transparent_hugepage/enabled", "/sys/fs/cgroup/cgroup.procs", "/sys/fs/cgroup/pids.max", "/dev/mem", "/dev/kmsg", "/dev/sda"} {
		write(path)
	}
	for _, path := range []string{"/proc/kcore", "/proc/keys", "/proc/timer_list", "/var/run/docker.sock"} {
		b := make([]byte, 1)
		f, err := os.Open(path) //nolint:gosec // fixed paths
		n := 0
		if err == nil {
			n, _ = f.Read(b)
			_ = f.Close()
		}
		if err == nil && n == 0 {
			fmt.Printf("probe read %s: empty\n", path)
			continue
		}
		report("read "+path, err)
	}
	// Files outside the two writable places, and programs in them.
	for _, dir := range []string{"/", "/usr/bin/", "/etc/", "/run/", "/var/tmp/", "/home/"} {
		create(dir + "probe")
	}
	create(home + "/probe")
	create("/tmp/probe")
	self, err := os.ReadFile("/proc/self/exe")
	if err == nil {
		err = os.WriteFile("/tmp/program", self, 0o700) //nolint:gosec // a program on purpose
	}
	if err == nil {
		err = exec.Command("/tmp/program", "euid").Run()
	}
	report("exec from /tmp", err)
	_ = os.Remove("/tmp/program")
	out, err := exec.Command(home+"/setid", "euid").Output()
	if err != nil {
		report("set-ID program", err)
	} else {
		fmt.Printf("probe set-ID program: %s\n", strings.TrimSpace(string(out)))
	}
	for _, address := range strings.Fields(os.Getenv("PROBE_DIAL")) {
		result := "blocked"
		if conn, err := (&net.Dialer{Timeout: 3 * time.Second}).Dial("tcp", address); err == nil {
			_ = conn.Close()
			result = "allowed"
		}
		fmt.Printf("probe dial %s: %s\n", address, result)
	}
	facts()
}

// facts prints the restrictions as the kernel reports them.
func facts() {
	status, _ := os.ReadFile("/proc/self/status")
	for line := range strings.SplitSeq(string(status), "\n") {
		if name, value, ok := strings.Cut(line, ":"); ok && (strings.HasPrefix(name, "Cap") || name == "NoNewPrivs" || name == "Seccomp" || name == "Uid" || name == "Gid" || name == "Groups") {
			fmt.Printf("probe %s: %s\n", name, strings.Join(strings.Fields(value), " "))
		}
	}
	label, _ := os.ReadFile("/proc/self/attr/current")
	fmt.Printf("probe label: %s\n", strings.Trim(string(label), "\x00\n"))
	for _, file := range []string{"pids.max", "memory.max", "memory.swap.max", "cpu.max"} {
		b, _ := os.ReadFile("/sys/fs/cgroup/" + file) //nolint:gosec // fixed names
		fmt.Printf("probe %s: %s\n", file, strings.TrimSpace(string(b)))
	}
	mounts, _ := os.ReadFile("/proc/self/mountinfo")
	for line := range strings.SplitSeq(strings.TrimSpace(string(mounts)), "\n") {
		f := strings.Fields(line)
		for i, field := range f {
			if field == "-" && i > 5 && i+1 < len(f) {
				fmt.Printf("probe mount %s: %s %s\n", f[4], f[i+1], f[5])
			}
		}
	}
}

func installer() {
	const target = "/mnt/server/program"
	if err := os.WriteFile(target, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // a program on purpose
		report("write", err)
		os.Exit(1)
	}
	// CAP_SETUID, permitted and effective, revision 2.
	capability := []byte{1, 0, 0, 2, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	report("file capability", unix.Setxattr(target, "security.capability", capability, 0))
	for _, path := range []string{"/mnt/server/disk", "/disk"} {
		report("mknod "+path, unix.Mknod(path, unix.S_IFBLK|0o600, int(unix.Mkdev(8, 0)))) //nolint:gosec // a small device number
	}
	report("mount", unix.Mount("tmpfs", "/opt", "tmpfs", 0, ""))
	report("chroot", unix.Chroot("/mnt/server"))
	facts()
}
