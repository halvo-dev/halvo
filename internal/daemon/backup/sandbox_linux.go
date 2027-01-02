//go:build linux

// Package backup executes node-bound backup work through the restic sandbox.
package backup

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Mounts are already-open, trusted descriptors. Data must come from
// fs.Root.DupDataDir; the sandbox never resolves the tenant's host path.
type Mounts struct {
	DownloadLimitKiB       uint64
	Data, Meta, Repository *os.File
	SkipRepository         bool
	ReadOnlyRepository     bool
	AdmitGrowth            bool
	ReadsRepository        bool // a management command that shares the repository with readers
	GrowthBytes            uint64
	UID, GID               int
}
type sandboxMessage struct {
	Nonce                                   string
	Root                                    string
	Binary, Data, Meta, Repository, CA, Ack int
	Parent                                  int
	UID, GID                                int
	ReadOnlyRepository                      bool
}

// Sandbox owns only the helper's transient descriptors and empty mountpoint.
// Close is called after every runner operation, after its cgroup is fenced.
type Sandbox struct {
	mounts       Mounts
	group        *os.File
	files        []*os.File
	dirs         []string
	last, backup *exec.Cmd
}

func NewSandbox(m Mounts, group *os.File) *Sandbox { return &Sandbox{mounts: m, group: group} }
func (s *Sandbox) Close() {
	for _, f := range s.files {
		_ = f.Close()
	}
	for _, d := range s.dirs {
		_ = os.Remove(d)
	}
	s.files = nil
	s.dirs = nil
}

// Command is the sole production command factory passed to shared/restic.
// Clone-into-cgroup is atomic with process creation: no pre-cgroup writer exists.
func (s *Sandbox) Command(ctx context.Context, binary string, args ...string) *exec.Cmd {
	fail := func() *exec.Cmd { return exec.CommandContext(ctx, "/nonexistent/halvo-sandbox-refused") }
	// Runner commands are synchronous. Retire the preceding command's files
	// only after Wait: a child's acknowledgment does not synchronize access
	// to the os.File values that os/exec still owns during Start.
	if s.last != nil && s.last.Process != nil && s.last.ProcessState == nil {
		return fail()
	}
	s.Close()
	bin, err := strconv.Atoi(strings.TrimPrefix(binary, "/proc/self/fd/"))
	if err != nil || bin < 4 || bin > 5 || s.group == nil {
		return fail()
	}
	extra, nonce, err := s.prepare(bin, resticRoot)
	if err != nil {
		return fail()
	}
	cmd := exec.CommandContext(ctx, "/proc/self/exe")
	// The executable is fixed. Runner-validated arguments remain separate
	// argv entries behind the helper's literal separator, never shell input.
	cmd.Args = append(cmd.Args, "restic-sandbox", strconv.Itoa(bin+1), nonce, "--")
	cmd.Args = append(cmd.Args, args...)
	cmd.ExtraFiles = extra
	s.last = cmd
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "backup" {
			s.backup = cmd
			break
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWPID | unix.CLONE_NEWIPC, UseCgroupFD: true, CgroupFD: int(s.group.Fd()), Pdeathsig: syscall.SIGKILL}
	return cmd
}

// resticRoot is the name prefix of the empty host mountpoint of a restic
// sandbox.
const resticRoot = "halvo-restic-"

// prepare makes the empty mountpoint, the handshake and the acknowledgment of
// one start, for both modes of the sandbox. It returns the descriptors that
// follow the binary, which is descriptor bin of the child, and the nonce.
func (s *Sandbox) prepare(bin int, prefix string) ([]*os.File, string, error) {
	fail := func() ([]*os.File, string, error) { return nil, "", errors.New("backup: sandbox not prepared") }
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		return fail()
	}
	s.dirs = append(s.dirs, dir)
	r, w, err := os.Pipe()
	if err != nil {
		return fail()
	}
	s.files = append(s.files, r)
	m := sandboxMessage{Nonce: rand.Text(), Root: dir, Binary: bin, UID: s.mounts.UID, GID: s.mounts.GID, ReadOnlyRepository: s.mounts.ReadOnlyRepository}
	if s.mounts.Data != nil {
		var stat unix.Stat_t
		if unix.Fstat(int(s.mounts.Data.Fd()), &stat) != nil {
			return fail()
		}
		m.UID, m.GID = int(stat.Uid), int(stat.Gid)
	}
	if m.UID < 1 || m.GID < 1 || uint64(m.UID) >= 1<<32-1 || uint64(m.GID) >= 1<<32-1 {
		return fail()
	}
	if bin == 5 {
		m.CA = 4
	}
	extra := []*os.File{r}
	for _, v := range []struct {
		file *os.File
		fd   *int
	}{{s.mounts.Data, &m.Data}, {s.mounts.Meta, &m.Meta}, {s.mounts.Repository, &m.Repository}} {
		if v.file != nil {
			extra = append(extra, v.file)
			*v.fd = bin + len(extra)
		}
	}
	ackRead, ackWrite, e := os.Pipe()
	if e != nil {
		_ = w.Close()
		return fail()
	}
	s.files = append(s.files, ackRead, ackWrite)
	extra = append(extra, ackWrite)
	m.Ack = bin + len(extra)
	parentFD, e := unix.PidfdOpen(os.Getpid(), 0)
	if e != nil {
		_ = w.Close()
		return fail()
	}
	parent := os.NewFile(uintptr(parentFD), "sandbox-parent")
	s.files = append(s.files, parent)
	extra = append(extra, parent)
	m.Parent = bin + len(extra)
	// Remove the empty host mountpoint once the child has pivoted away. Keep
	// ExtraFiles alive until the next synchronous command or Sandbox.Close;
	// closing them here races with exec.Cmd.Start in the parent.
	go func() {
		var one [1]byte
		n, e := ackRead.Read(one[:])
		if e == nil && n == 1 {
			_ = os.Remove(dir)
		}
	}()
	go func() { defer func() { _ = w.Close() }(); _ = json.NewEncoder(w).Encode(m) }()
	return extra, m.Nonce, nil
}

// RunSandbox is an internal re-exec entry point; all errors are deliberately
// generic because the inherited environment contains repository credentials.
func RunSandbox(args []string) error {
	m, err := receiveHandshake(args, resticRoot)
	if err != nil {
		return err
	}
	if err = enterSandbox(m, args[3:]); err != nil {
		return fmt.Errorf("backup: sandbox setup failed: %w", err)
	}
	return nil
}

// receiveHandshake is the first step of both modes in the child: it proves
// that prepare started this process.
func receiveHandshake(args []string, prefix string) (m sandboxMessage, err error) {
	if err := unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{}); err != nil { //nolint:forbidigo // RLIMIT_CORE (no core dumps with credentials), not the RLIMIT_NOFILE that GA-03 routes through connlimit
		return m, err
	}
	if len(args) < 4 || args[2] != "--" || os.Geteuid() != 0 || os.Getpid() != 1 {
		return m, errors.New("backup: sandbox handshake refused")
	}
	fd, err := strconv.Atoi(args[0])
	if err != nil || fd < 5 || fd > 6 {
		return m, errors.New("backup: sandbox handshake refused")
	}
	f := os.NewFile(uintptr(fd), "handshake")
	if f == nil {
		return m, errors.New("backup: sandbox handshake refused")
	}
	st, err := f.Stat()
	if err != nil || st.Mode()&os.ModeNamedPipe == 0 {
		return m, errors.New("backup: sandbox handshake refused")
	}
	d := json.NewDecoder(io.LimitReader(f, 4097))
	d.DisallowUnknownFields()
	if d.Decode(&m) != nil || m.Nonce != args[1] || len(m.Nonce) != 26 || m.Binary != fd-1 || m.Ack < fd+1 || m.Ack > fd+4 || m.Parent != m.Ack+1 || m.UID < 1 || m.GID < 1 || uint64(m.UID) >= 1<<32-1 || uint64(m.GID) >= 1<<32-1 || !filepath.IsAbs(m.Root) || !strings.HasPrefix(filepath.Base(m.Root), prefix) {
		return m, errors.New("backup: sandbox handshake refused")
	}
	_ = f.Close()
	return m, nil
}

func enterSandbox(m sandboxMessage, args []string) error {
	runtime.LockOSThread()
	// Only daemon-owned private metadata and descriptors are adjusted. The
	// read-only tenant data tree is never chowned or made more permissive.
	for _, fd := range []int{0, 3} {
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			return err
		}
		if st.Mode&unix.S_IFMT == unix.S_IFIFO {
			if err := unix.Fchown(fd, m.UID, m.GID); err != nil {
				return err
			}
		}
	}
	if m.Repository != 0 && !m.ReadOnlyRepository {
		if err := unix.Fchown(m.Repository, m.UID, m.GID); err != nil {
			return err
		}
	}
	if m.Meta != 0 {
		if err := unix.Fchown(m.Meta, m.UID, m.GID); err != nil {
			return err
		}
		for _, name := range []string{".halvo", ".halvo/server.json", "excludes"} {
			if err := unix.Fchownat(m.Meta, name, m.UID, m.GID, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return err
			}
		}
	}
	// Clone detached mount trees while inherited FDs still belong to this
	// mount namespace. A proc-fd path pins its original mount, so cloning it
	// after unshare would fail the kernel current-namespace ownership check.
	resolver, err := os.Open("/etc/resolv.conf")
	if err != nil {
		return err
	}
	sources := []struct {
		fd         int
		name       string
		ro, noexec bool
	}{{m.Data, "data", true, true}, {m.Meta, "meta", true, true}, {m.Repository, "repo", m.ReadOnlyRepository, true}, {int(resolver.Fd()), "etc/resolv.conf", true, true}}
	trees := make([]int, len(sources))
	for i, b := range sources {
		if b.fd == 0 {
			continue
		}
		tree, e := unix.OpenTree(b.fd, "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_EMPTY_PATH)
		if e != nil {
			return fmt.Errorf("open-tree %s: %w", b.name, e)
		}
		trees[i] = tree
	}
	anchor, err := privateRoot(m)
	if err != nil {
		return err
	}
	defer func() { _ = anchor.Close() }()
	for _, d := range []string{"data", "meta", "repo", "proc", "etc", "oldroot", "tmp"} {
		if err = anchor.Mkdir(d, 0755); err != nil {
			return err
		}
		if err = anchor.Chmod(d, 0755); err != nil {
			return err
		}
	}
	if err = os.Chown(filepath.Join(m.Root, "tmp"), m.UID, m.GID); err != nil {
		return err
	}
	if err = installExecutable(anchor, m, "restic"); err != nil {
		return err
	}
	for i, b := range sources {
		if trees[i] == 0 {
			continue
		}
		p := filepath.Join(m.Root, b.name)
		if b.name == "restic" || b.name == "etc/resolv.conf" {
			f, e := anchor.OpenFile(b.name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if e != nil {
				return e
			}
			_ = f.Close()
		}
		e := unix.MoveMount(trees[i], "", unix.AT_FDCWD, p, unix.MOVE_MOUNT_F_EMPTY_PATH)
		_ = unix.Close(trees[i])
		if e != nil {
			return fmt.Errorf("move-mount %s: %w", b.name, e)
		}
		flags := uintptr(unix.MS_BIND | unix.MS_REMOUNT | unix.MS_NOSUID | unix.MS_NODEV)
		if b.ro {
			flags |= unix.MS_RDONLY
		}
		if b.noexec {
			flags |= unix.MS_NOEXEC
		}
		if e = unix.Mount("", p, "", flags, ""); e != nil {
			return e
		}
	}
	_ = resolver.Close()
	for _, fd := range []int{m.Data, m.Meta, m.Repository} {
		if fd > 3 {
			_ = unix.Close(fd)
		}
	}
	env := os.Environ()
	// The shared runner uses the normal-process stdin alias for key add.
	// Inside this root both password descriptors resolve through private procfs.
	for i, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--new-password-file=/dev/stdin" {
			args[i] = "--new-password-file=/proc/self/fd/0"
		}
	}
	for i, value := range env {
		if value == "RESTIC_NEW_PASSWORD_FILE=/dev/stdin" {
			env[i] = "RESTIC_NEW_PASSWORD_FILE=/proc/self/fd/0"
		}
	}
	if m.CA != 0 {
		ca := os.NewFile(uintptr(m.CA), "ca")
		b, e := io.ReadAll(io.LimitReader(ca, (16<<10)+1))
		_ = ca.Close()
		if e != nil || len(b) > 16<<10 {
			return errors.New("CA bounds")
		}
		if e = anchor.WriteFile("ca.pem", b, 0444); e != nil {
			return e
		}
		if e = anchor.Chmod("ca.pem", 0444); e != nil {
			return e
		}
		for i, v := range env {
			if strings.HasPrefix(v, "RESTIC_CACERT=") {
				env[i] = "RESTIC_CACERT=/ca.pem"
			}
		}
	}
	if err = leaveHost(m); err != nil {
		return err
	}
	procFlags := uintptr(unix.MS_RDONLY | unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC)
	err = unix.Mount("proc", "/proc", "proc", procFlags, "hidepid=invisible,subset=pid")
	if errors.Is(err, unix.EINVAL) {
		err = unix.Mount("proc", "/proc", "proc", procFlags, "subset=pid")
	}
	if err != nil {
		return err
	}
	if err = confine(m); err != nil {
		return err
	}
	return unix.Exec("/restic", append([]string{"restic"}, args...), env)
}

// The steps below serve both modes of the sandbox: restic (enterSandbox) and
// the archive helper (enterArchiveSandbox).

// privateRoot makes the empty root of the sandbox at m.Root in a mount
// namespace of its own.
func privateRoot(m sandboxMessage) (*os.Root, error) {
	if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
		return nil, err
	}
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return nil, err
	}
	if err := unix.Mount("tmpfs", m.Root, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=0755,size=128m"); err != nil {
		return nil, err
	}
	return os.OpenRoot(m.Root)
}

// installExecutable puts the program m.Binary refers to into the root as name.
func installExecutable(anchor *os.Root, m sandboxMessage, name string) error {
	// Verified installations may use owner-only execute permissions. Copy
	// from the already-verified FD into private bounded tmpfs, then mount the
	// root-owned executable read-only; never chmod the host installation.
	binary := os.NewFile(uintptr(m.Binary), "verified-executable")
	if _, err := binary.Seek(0, io.SeekStart); err != nil {
		return err
	}
	executable := filepath.Join(m.Root, name)
	copy, err := anchor.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0555)
	if err != nil {
		return err
	}
	if err = copy.Chmod(0555); err != nil {
		_ = copy.Close()
		return err
	}
	n, copyErr := io.Copy(copy, io.LimitReader(binary, (64<<20)+1))
	binaryErr := binary.Close()
	closeErr := copy.Close()
	if copyErr != nil || binaryErr != nil || closeErr != nil || n > 64<<20 {
		return errors.New("backup: executable copy failed")
	}
	if err = unix.Mount(executable, executable, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	if err = unix.Mount("", executable, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV, ""); err != nil {
		return err
	}
	return nil
}

// leaveHost makes the private root the only file system of the process.
func leaveHost(m sandboxMessage) error {
	if err := unix.PivotRoot(m.Root, filepath.Join(m.Root, "oldroot")); err != nil {
		return err
	}
	if err := unix.Chdir("/"); err != nil {
		return err
	}
	if err := unix.Unmount("/oldroot", unix.MNT_DETACH); err != nil {
		return err
	}
	if err := os.Remove("/oldroot"); err != nil {
		return err
	}
	return nil
}

// confine gives up every privilege. The next step starts the program.
func confine(m sandboxMessage) error {
	var err error
	ack := os.NewFile(uintptr(m.Ack), "handshake-ack")
	if ack == nil {
		return errors.New("sandbox acknowledgment unavailable")
	}
	if _, err = ack.Write([]byte{1}); err != nil {
		return err
	}
	_ = ack.Close()
	if err = unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	// D109: no DAC bypass and no root identity, including management jobs.
	if err = unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		return err
	}
	for capID := 0; capID <= unix.CAP_LAST_CAP; capID++ {
		if err = unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(capID), 0, 0, 0); err != nil && !errors.Is(err, unix.EINVAL) {
			return err
		}
	}
	var caps [2]unix.CapUserData
	if err = unix.Setgroups(nil); err != nil {
		return err
	}
	if err = unix.Setresgid(m.GID, m.GID, m.GID); err != nil {
		return err
	}
	if err = unix.Setresuid(m.UID, m.UID, m.UID); err != nil {
		return err
	}
	if err = unix.Capset(&unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}, &caps[0]); err != nil {
		return err
	}
	// A UID change clears PR_SET_PDEATHSIG; re-arm it before exec. PID 1
	// could miss parent death during that change, so check the inherited
	// pidfd after arming the signal to close that race without PID reuse.
	if err = unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL), 0, 0, 0); err != nil {
		return err
	}
	if m.Parent < 0 || m.Parent > 2147483647 {
		return errors.New("backup: invalid parent descriptor")
	}
	if err = checkSandboxParent(unix.Poll, int32(m.Parent)); err != nil {
		return err
	}
	if err = unix.CloseRange(4, ^uint(0), unix.CLOSE_RANGE_UNSHARE); err != nil {
		return err
	}
	return installSandboxFilter()
}

func commandStatus(cmd *exec.Cmd) (int, uint32, bool) {
	if cmd == nil || cmd.ProcessState == nil {
		return 0, 0, false
	}
	status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	return cmd.ProcessState.ExitCode(), uint32(status), ok
}
func (s *Sandbox) BackupStatus() (int, uint32, bool) { return commandStatus(s.backup) }
func (s *Sandbox) Status() (int, uint32, bool)       { return commandStatus(s.last) }

// Keep the spawning thread alive until its children are reaped: Linux binds
// PR_SET_PDEATHSIG to that thread, rather than to the Go process as a whole.
func lockExecutionThread() func() {
	runtime.LockOSThread()
	return runtime.UnlockOSThread
}
