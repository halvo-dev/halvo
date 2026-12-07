//go:build linux

package backup

import (
	"os"
	"os/exec"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

// Installing seccomp is irreversible for its thread. A dedicated subprocess
// exercises the actual filter, so the test runner never inherits it.
func TestSandboxFilterNamespaceAndIOUring(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "/proc/self/exe", "-test.run=^TestSandboxFilterHelper$")
	cmd.Env = append(os.Environ(), "HALVO_FILTER_HELPER=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
}

func TestSandboxFilterHelper(t *testing.T) {
	if os.Getenv("HALVO_FILTER_HELPER") != "1" {
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := installSandboxFilter(); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []uintptr{unix.CLONE_NEWCGROUP, unix.CLONE_NEWIPC, unix.CLONE_NEWNET, unix.CLONE_NEWNS, unix.CLONE_NEWPID, unix.CLONE_NEWUSER, unix.CLONE_NEWUTS, unix.CLONE_NEWTIME} {
		_, _, errno := unix.RawSyscall(unix.SYS_CLONE, flag|unix.CLONE_THREAD, 0, 0)
		if errno != unix.EPERM {
			t.Fatalf("namespace flag %x: %v", flag, errno)
		}
	}
	// Invalid ordinary clone flags reach the kernel, which returns EINVAL;
	// Go's ordinary thread creation must not be denied by the filter.
	if _, _, errno := unix.RawSyscall(unix.SYS_CLONE, unix.CLONE_THREAD, 0, 0); errno != unix.EINVAL {
		t.Fatal("ordinary clone refused", errno)
	}
	if _, _, errno := unix.RawSyscall(unix.SYS_CLONE3, 0, 0, 0); errno != unix.ENOSYS {
		t.Fatal("clone3 must force checked clone fallback", errno)
	}
	for _, nr := range []uintptr{unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER} {
		if _, _, errno := unix.RawSyscall(nr, 0, 0, 0); errno != unix.EPERM {
			t.Fatalf("io_uring %d: %v", nr, errno)
		}
	}
}
