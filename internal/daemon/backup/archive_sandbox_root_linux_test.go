//go:build linux && halvo_root && halvo_restic

package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/testfs"
)

// The test binary stands in for halvod: it is the program the sandbox starts
// again, and its helper does what the archive tells it to.
func init() {
	if len(os.Args) < 2 {
		return
	}
	switch os.Args[1] {
	case ArchiveSandboxCommand:
		os.Exit(int(RunArchiveSandbox(os.Args[2:])))
	case ArchiveHelperCommand:
		os.Exit(archiveTestHelper())
	case "archive-test-daemon":
		os.Exit(archiveTestDaemon(os.Args[2:]))
	case "archive-test-root":
		os.Exit(archiveTestRoot())
	}
}

func archiveTestHelper() int {
	task := make([]byte, 16)
	n, _ := unix.Pread(3, task, 0) // an os.File would close the descriptor one day
	switch what := string(task[:max(n, 0)]); what {
	case "inspect":
		before := inspectSandbox()
		other := make(chan func())
		go func() { // a thread that exists before the filter
			runtime.LockOSThread()
			for f := range other {
				f()
			}
		}()
		other <- func() {}
		if failure := ConfineArchiveHelper(); failure != 0 {
			return int(failure)
		}
		report := map[string]map[string]string{"before": before, "after": inspectFilter()}
		done := make(chan map[string]string)
		other <- func() { done <- inspectFilter() }
		report["thread"] = <-done
		if json.NewEncoder(os.Stdout).Encode(report) != nil {
			return 1
		}
		return 0
	case "memory":
		if failure := ConfineArchiveHelper(); failure != 0 {
			return int(failure)
		}
		var keep [][]byte
		for range 16 { // 1 GiB
			b := make([]byte, 64<<20)
			for i := 0; i < len(b); i += 4096 {
				b[i] = 1
			}
			keep = append(keep, b)
		}
		runtime.KeepAlive(keep)
		return 0
	case "wait":
		if failure := ConfineArchiveHelper(); failure != 0 {
			return int(failure)
		}
		_, _ = os.Stdout.WriteString("ready")
		<-time.After(time.Hour)
	}
	return 1
}

// archiveTestRoot reads the size of the log of the kernel as root, before and
// after the filter.
func archiveTestRoot() int {
	size := func() string { return result(second(unix.Klogctl(10, nil))) }
	before := size()
	if err := installArchiveFilter(); err != nil {
		return 1
	}
	_, _ = fmt.Print(before, " ", size())
	return 0
}

func result(err error) string {
	var errno unix.Errno
	switch {
	case err == nil, errors.Is(err, unix.Errno(0)):
		return "ok"
	case errors.As(err, &errno):
		return unix.ErrnoName(errno)
	}
	return err.Error()
}

// inspectSandbox reports what a helper could do with the mounts, the network,
// the identity and the descriptors alone, without the second filter.
func inspectSandbox() map[string]string {
	r := map[string]string{}
	var fds []string
	for fd := range 1024 {
		if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0); err == nil {
			fds = append(fds, fmt.Sprintf("%d:%s", fd, map[int]string{unix.O_RDONLY: "r", unix.O_WRONLY: "w", unix.O_RDWR: "rw"}[flags&unix.O_ACCMODE]))
		}
	}
	r["descriptors"] = strings.Join(fds, " ")
	r["pid"], r["uid"], r["gid"] = strconv.Itoa(os.Getpid()), fmt.Sprint(unix.Getresuid()), fmt.Sprint(unix.Getresgid())
	groups, err := unix.Getgroups()
	r["groups"] = fmt.Sprint(groups, err)
	var caps [2]unix.CapUserData
	err = unix.Capget(&unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}, &caps[0])
	r["capabilities"] = fmt.Sprint(caps, err)
	bounding := 0
	for c := 0; c <= unix.CAP_LAST_CAP; c++ {
		if v, err := unix.PrctlRetInt(unix.PR_CAPBSET_READ, uintptr(c), 0, 0, 0); err == nil && v == 1 {
			bounding++
		}
	}
	r["bounding"] = strconv.Itoa(bounding)
	r["archive write"] = result(second(unix.Write(3, []byte("x"))))
	r["archive truncate"] = result(unix.Ftruncate(3, 0))
	r["archive chmod"] = result(unix.Fchmod(3, 0777))
	_, _, errno := unix.RawSyscall6(unix.SYS_UTIMENSAT, 3, 0, 0, 0, 0, 0)
	r["archive times"] = result(errno)
	var seen []string
	_ = filepath.WalkDir("/", func(p string, _ os.DirEntry, _ error) error { seen = append(seen, p); return nil })
	r["files"] = strings.Join(seen, " ")
	r["create"] = result(os.WriteFile("/x", nil, 0600))
	r["mkdir"] = result(os.Mkdir("/x", 0700))
	r["rewrite"] = result(second(os.OpenFile("/halvod", os.O_WRONLY, 0)))
	r["remove"] = result(os.Remove("/halvod"))
	r["mount"] = result(unix.Mount("tmpfs", "/", "tmpfs", 0, ""))
	r["remount"] = result(unix.Mount("", "/", "", unix.MS_REMOUNT|unix.MS_BIND, ""))
	r["namespace"] = result(unix.Unshare(unix.CLONE_NEWUSER))
	interfaces, err := net.Interfaces()
	// lo exists and is down. A kernel with a tunnel module puts a device like
	// tunl0 into every new network namespace, down as well.
	var up []string
	for _, i := range interfaces {
		if i.Flags&net.FlagUp != 0 {
			up = append(up, i.Name)
		}
	}
	r["interfaces"] = fmt.Sprint(len(interfaces) > 0, up, err)
	dialer := &net.Dialer{Timeout: time.Second}
	for _, address := range []string{"1.1.1.1:53", "127.0.0.1:80", "169.254.169.254:80"} {
		conn, err := dialer.DialContext(context.Background(), "udp", address)
		if err == nil {
			_, err = conn.Write([]byte("x"))
		}
		r["udp "+address] = result(err)
	}
	r["tcp loopback"] = result(second(dialer.DialContext(context.Background(), "tcp", "127.0.0.1:80")))
	return r
}

func second[T any](_ T, err error) error { return err }

// call makes a system call that must not get far, with arguments the kernel
// would refuse in another way.
func call(nr uintptr, args ...uintptr) string {
	var a [6]uintptr
	copy(a[:], args)
	_, _, errno := unix.RawSyscall6(nr, a[0], a[1], a[2], a[3], a[4], a[5])
	return result(errno)
}

// inspectFilter reports what is left after ConfineArchiveHelper.
func inspectFilter() map[string]string {
	r := map[string]string{}
	// No other program.
	r["exec"] = result(unix.Exec("/halvod", []string{"halvod", "version"}, nil))
	r["fork"] = result(second(syscall.ForkExec("/halvod", []string{"halvod", "version"}, nil)))
	r["execveat"] = call(unix.SYS_EXECVEAT, 3, 0, 0, 0, unix.AT_EMPTY_PATH)
	// No other process, and no way into one.
	r["clone"] = call(unix.SYS_CLONE, uintptr(unix.SIGCHLD))
	r["clone3"] = call(unix.SYS_CLONE3)
	r["ptrace"] = call(unix.SYS_PTRACE, unix.PTRACE_TRACEME)
	r["process memory"] = call(unix.SYS_PROCESS_VM_WRITEV, 1)
	r["pidfd"] = call(unix.SYS_PIDFD_OPEN, 1)
	// No file.
	r["open"] = result(second(unix.Open("/halvod", unix.O_RDONLY, 0)))
	r["openat2"] = result(second(unix.Openat2(unix.AT_FDCWD, "/halvod", &unix.OpenHow{})))
	r["open by handle"] = call(unix.SYS_OPEN_BY_HANDLE_AT)
	r["open tree"] = call(unix.SYS_OPEN_TREE)
	r["mknod"] = result(unix.Mknodat(unix.AT_FDCWD, "/x", unix.S_IFIFO, 0))
	r["memfd"] = result(second(unix.MemfdCreate("x", 0)))
	r["secret memfd"] = call(unix.SYS_MEMFD_SECRET)
	r["message queue"] = call(unix.SYS_MQ_OPEN)
	r["io_uring"] = call(unix.SYS_IO_URING_SETUP, 1) // it has requests to open files and to make sockets
	for name, nr := range archiveLegacyCalls {
		if got := call(nr); got != "EPERM" {
			r["legacy "+name] = got
		}
	}
	// No socket.
	r["socket"] = result(second(unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)))
	r["unix socket"] = result(second(unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)))
	// No code of its own.
	const readImpliesExec = 0x0400000
	r["personality"] = call(unix.SYS_PERSONALITY, readImpliesExec)
	r["executable memory"] = result(second(unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_EXEC, unix.MAP_PRIVATE|unix.MAP_ANON)))
	page, err := unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANON)
	r["memory"] = result(err)
	if err == nil {
		r["make executable"] = result(unix.Mprotect(page, unix.PROT_READ|unix.PROT_EXEC))
		r["make executable with a key"] = call(unix.SYS_PKEY_MPROTECT, 0, 0, unix.PROT_READ|unix.PROT_EXEC, ^uintptr(0))
		r["make read-only"] = result(unix.Mprotect(page, unix.PROT_READ))
	}
	r["shared memory"] = call(unix.SYS_SHMGET, 0, 4096, 0o1700)
	r["executable shared memory"] = call(unix.SYS_SHMAT, 0, 0, 0o100000)
	done := make(chan struct{}) // new threads still work
	for range 4 {
		go func() { runtime.LockOSThread(); done <- struct{}{} }()
	}
	for range 4 {
		<-done
	}
	n, err := unix.Pread(3, make([]byte, 1), 0)
	r["read archive"] = fmt.Sprint(n, err)
	return r
}

type archiveRun struct {
	groups ArchiveGroups
	name   string
	cmd    *exec.Cmd
	out    *os.File
	end    func()
}

// startArchive starts the helper of this binary on an archive with content, as
// the daemon does: through fs and with the limits of the cgroup.
func startArchive(ctx context.Context, t *testing.T, content string) *archiveRun {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("root suite requires root")
	}
	root := backupRoot(t)
	if err := root.WriteFile(t.Context(), "archive", strings.NewReader(content), int64(len(content)), 0600); err != nil {
		t.Fatal(err)
	}
	return startArchiveAt(ctx, t, root, ArchiveGroups{Root: testfs.Cgroup(t)})
}

func startArchiveAt(ctx context.Context, t testing.TB, root *fs.Root, groups ArchiveGroups, change ...func(*Sandbox, *exec.Cmd)) *archiveRun {
	t.Helper()
	src, err := root.Open(ctx, "archive", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	archive, err := src.ReadOnlyFile()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = archive.Close() }()
	a := &archiveRun{groups: groups}
	name, group, err := a.groups.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a.name = name
	out, in, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	a.out = out
	unlock := LockHelperThread()
	s := NewArchiveSandbox(group)
	if a.cmd, err = s.ArchiveHelper(ctx, archive, in); err == nil {
		for _, f := range change {
			f(s, a.cmd)
		}
		err = a.cmd.Start()
	}
	_ = in.Close()
	if err != nil {
		t.Fatal(err)
	}
	a.end = func() {
		unlock()
		clean, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := groups.Fence(clean, name); err != nil {
			t.Error(err)
		}
		_ = group.Close()
		_ = out.Close()
		s.Close()
	}
	return a
}

// Task: TASK-0577 AC-01
// AC: SPEC-0003 AC-55
// From inside the helper: no network, no capability, nothing to write to, no
// path of the node, and no second program.
func TestRootArchiveHelperFromInside(t *testing.T) {
	leaked, err := os.CreateTemp(t.TempDir(), "leaked")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = leaked.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	a := startArchive(ctx, t, "inspect")
	defer a.end()
	var out bytes.Buffer
	if _, err = out.ReadFrom(a.out); err != nil {
		t.Fatal(err)
	}
	if err = a.cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	var got map[string]map[string]string
	if err = json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	nobody := fmt.Sprint(archiveHelperID, archiveHelperID, archiveHelperID)
	want := map[string]string{
		// 0 and 2 are /dev/null, 1 is the pipe to the daemon, 3 the archive.
		"descriptors": "0:r 1:w 2:w 3:r",
		"pid":         "1", "uid": nobody, "gid": nobody, "groups": "[] <nil>",
		"capabilities": "[{0 0 0} {0 0 0}] <nil>", "bounding": "0",
		"archive write": "EBADF", "archive truncate": "EINVAL", "archive chmod": "EROFS", "archive times": "EROFS",
		"files": "/ /halvod", "create": "EROFS", "mkdir": "EROFS", "rewrite": "EACCES", "remove": "EROFS",
		"mount": "EPERM", "remount": "EPERM", "namespace": "EPERM",
		"interfaces":       "true [] <nil>",
		"udp 1.1.1.1:53":   "ENETUNREACH",
		"udp 127.0.0.1:80": "ENETUNREACH", "udp 169.254.169.254:80": "ENETUNREACH", "tcp loopback": "ENETUNREACH",
	}
	compare := func(where string, want map[string]string) {
		for _, k := range slices.Sorted(mapsKeys(want, got[where])) {
			if got[where][k] != want[k] {
				t.Errorf("%s: %s: got %q, want %q", where, k, got[where][k], want[k])
			}
		}
	}
	compare("before", want)
	filter := map[string]string{
		"exec": "EPERM", "fork": "EPERM", "execveat": "EPERM",
		"clone": "EPERM", "clone3": "ENOSYS", "ptrace": "EPERM", "process memory": "EPERM", "pidfd": "EPERM",
		"open": "EPERM", "openat2": "EPERM", "open by handle": "EPERM", "open tree": "EPERM", "mknod": "EPERM",
		"memfd": "EPERM", "secret memfd": "EPERM", "message queue": "EPERM", "io_uring": "EPERM",
		"socket": "EPERM", "unix socket": "EPERM",
		"personality": "EPERM", "executable memory": "EPERM", "memory": "ok", "make executable": "EPERM",
		"make executable with a key": "EPERM", "make read-only": "ok", "shared memory": "EPERM", "executable shared memory": "EPERM",
		"read archive": "1 <nil>",
	}
	compare("after", filter)
	compare("thread", filter)
}

func mapsKeys(maps ...map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		seen := map[string]bool{}
		for _, m := range maps {
			for k := range m {
				if !seen[k] {
					seen[k] = true
					if !yield(k) {
						return
					}
				}
			}
		}
	}
}

// Task: TASK-0577 AC-01
// AC: SPEC-0003 AC-55
func TestRootArchiveHelperLimits(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	a := startArchive(ctx, t, "memory")
	defer a.end()
	groups, err := os.OpenRoot(a.groups.root())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = groups.Close() }()
	for file, want := range map[string]string{"memory.max": "536870912", "memory.oom.group": "1", "pids.max": "16"} {
		b, err := groups.ReadFile(filepath.Join(a.name, file))
		if err != nil || strings.TrimSpace(string(b)) != want {
			t.Errorf("%s: %q %v, want %s", file, b, err, want)
		}
	}
	if b, err := groups.ReadFile("cpu.weight"); err != nil || strings.TrimSpace(string(b)) != "20" {
		t.Errorf("cpu.weight: %q %v", b, err)
	}
	if err := a.cmd.Wait(); err == nil {
		t.Fatal("a helper with 1 GiB survived")
	}
	if killed, err := a.groups.OutOfMemory(a.name); err != nil || !killed {
		t.Fatal("not seen as out of memory", killed, err)
	}
}

func waitReady(t *testing.T, a *archiveRun) {
	t.Helper()
	b := make([]byte, 5)
	if n, err := a.out.Read(b); err != nil || string(b[:n]) != "ready" {
		t.Fatalf("%q %v", b[:n], err)
	}
}

// Task: TASK-0577 AC-01
func TestRootArchiveHelperEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := startArchive(ctx, t, "wait")
	defer a.end()
	waitReady(t, a)
	cancel()
	var exit *exec.ExitError
	if err := a.cmd.Wait(); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL { //nolint:forcetypeassert // Linux
		t.Fatal(err)
	}
	if killed, err := a.groups.OutOfMemory(a.name); err != nil || killed {
		t.Fatal("seen as out of memory", killed, err)
	}
}

// archiveTestDaemon is a daemon that starts a helper for the archive on its
// standard input and waits for its end.
func archiveTestDaemon(args []string) int {
	name, group, err := (ArchiveGroups{Root: args[0]}).Open(context.Background())
	if err != nil {
		return 1
	}
	defer LockHelperThread()()
	s := NewArchiveSandbox(group)
	cmd, err := s.ArchiveHelper(context.Background(), os.Stdin, os.Stdout)
	if err != nil || cmd.Start() != nil {
		return 1
	}
	_, _ = os.Stderr.WriteString(name)
	_ = cmd.Wait()
	return 0
}

// Task: TASK-0577 AC-01
// The daemon dies in the middle: the helper dies with it, and the next start
// removes its cgroup.
func TestRootArchiveHelperEndsWithItsDaemon(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("root suite requires root")
	}
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	if err = dir.WriteFile("archive", []byte("wait"), 0600); err != nil {
		t.Fatal(err)
	}
	archive, err := dir.Open("archive")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = archive.Close() }()
	groups := ArchiveGroups{Root: testfs.Cgroup(t)}
	daemon := exec.CommandContext(t.Context(), "/proc/self/exe")
	daemon.Args = append(daemon.Args, "archive-test-daemon", groups.Root)
	daemon.Stdin = archive
	out, in, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	daemon.Stdout = in
	var name bytes.Buffer
	daemon.Stderr = &name
	err = daemon.Start()
	_ = in.Close()
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 5)
	if n, err := out.Read(b); err != nil || string(b[:n]) != "ready" {
		t.Fatalf("%q %v", b[:n], err)
	}
	if err = daemon.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	// The pipe ends when the last process that can write to it has ended.
	if err = out.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := out.Read(b); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatal("the helper lives on after its daemon was killed:", n, err)
	}
	_ = daemon.Wait()
	entries, err := os.ReadDir(groups.Root)
	if err != nil || !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == name.String() }) {
		t.Fatal("no cgroup left to clear", name.String(), err)
	}
	if err = groups.Clear(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(groups.Root, name.String())); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the cgroup is still there", err)
	}
}

// TestRootArchiveSandboxNamesTheFailedStep: what can go wrong on a node ends
// with a code of its own, before the archive was read. /bin/sh stands for a
// halvod that was linked against libc.
// Task: TASK-0577
func TestRootArchiveSandboxNamesTheFailedStep(t *testing.T) {
	root := backupRoot(t)
	if err := root.WriteFile(t.Context(), "archive", strings.NewReader("inspect"), 7, 0600); err != nil {
		t.Fatal(err)
	}
	groups := ArchiveGroups{Root: testfs.Cgroup(t)}
	program := func(f *os.File, err error) func(*Sandbox, *exec.Cmd) {
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return func(_ *Sandbox, cmd *exec.Cmd) { cmd.ExtraFiles[1] = f }
	}
	file := func(size int64) (*os.File, error) {
		f, err := os.CreateTemp(t.TempDir(), "program")
		if err != nil {
			return nil, err
		}
		_, err = f.WriteString("no program")
		return f, errors.Join(err, f.Truncate(size))
	}
	for name, c := range map[string]struct {
		change func(*Sandbox, *exec.Cmd)
		want   ArchiveFailure
	}{
		"wrong nonce":        {func(_ *Sandbox, cmd *exec.Cmd) { cmd.Args[3] = strings.Repeat("A", 26) }, ArchiveRefused},
		"no mountpoint":      {func(s *Sandbox, _ *exec.Cmd) { _ = os.Remove(s.dirs[0]) }, ArchiveRootFailed},
		"program too large":  {program(file(64<<20 + 1)), ArchiveCopyFailed},
		"daemon has ended":   {func(_ *Sandbox, cmd *exec.Cmd) { cmd.ExtraFiles[len(cmd.ExtraFiles)-1] = cmd.ExtraFiles[0] }, ArchiveConfineFailed},
		"no program":         {program(file(100)), ArchiveProgramFailed},
		"linked dynamically": {program(os.Open("/bin/sh")), ArchiveProgramDynamic},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			a := startArchiveAt(ctx, t, root, groups, c.change)
			defer a.end()
			err := a.cmd.Wait()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || ArchiveFailure(exit.ExitCode()) != c.want {
				t.Errorf("got %v, want %d: %v", err, c.want, c.want)
			}
		})
	}
}

// TestRootArchiveFilterKeepsTheKernelLog: a kernel may refuse the log to
// everybody but root (dmesg_restrict), so only root can show that the filter
// refuses it too.
// Task: TASK-0577
func TestRootArchiveFilterKeepsTheKernelLog(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "/proc/self/exe")
	cmd.Args = append(cmd.Args, "archive-test-root")
	if out, err := cmd.Output(); err != nil || string(out) != "ok EPERM" {
		t.Errorf("before and after the filter: %q, %v", out, err)
	}
}

// Task: TASK-0577 AC-01
// Neither entry point does anything without the daemon's handshake.
func TestRootArchiveCommandsRefuseOtherCallers(t *testing.T) {
	if failure := RunArchiveSandbox(nil); failure != ArchiveRefused {
		t.Fatal("no handshake:", failure)
	}
	if failure := ConfineArchiveHelper(); failure != ArchiveRefused {
		t.Fatal("outside the sandbox:", failure)
	}
	for _, args := range [][]string{{ArchiveSandboxCommand}, {ArchiveSandboxCommand, "5", "nonce", "--", ArchiveHelperCommand}, {ArchiveHelperCommand}} {
		cmd := exec.CommandContext(t.Context(), "/proc/self/exe")
		cmd.Args = append(cmd.Args, args...)
		out, err := cmd.Output()
		if err == nil || len(out) != 0 {
			t.Errorf("%v: %q %v", args, out, err)
		}
	}
}
