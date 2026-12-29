//go:build linux

package backup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

// This file is the second mode of the sandbox: the helper that decodes 7z and
// rar archives (SPEC-0003 D60). It takes the steps of the restic sandbox and
// gets less: no data directory, no metadata, no repository, no /proc, no
// network, and nothing it can write to but its standard output.
//
// The daemon chooses the mode when it starts the process, by the command and
// the arguments below, which are constants. The archive is an open descriptor
// that no step before the helper reads.

// archiveRoot is the name prefix of the empty host mountpoint.
const archiveRoot = "halvo-archive-"

// archiveHelperID is the user and the group of the helper: nobody. It owns no
// file of a server, so it can change neither the mode nor the times of the
// archive it reads, and it needs no permission to read an open descriptor.
const archiveHelperID = 65534

// archiveHelperEnv is the whole environment of both stages. Two processors
// keep the number of threads far below the limit of the cgroup, and the
// memory limit makes the collector work before the kernel ends the process.
func archiveHelperEnv() []string {
	return []string{"GOMAXPROCS=2", "GOMEMLIMIT=384MiB", "GOTRACEBACK=none"}
}

// NewArchiveSandbox returns a sandbox for one archive helper in the cgroup
// group. Close it after the helper ended and its cgroup is fenced.
func NewArchiveSandbox(group *os.File) *Sandbox {
	return NewSandbox(Mounts{UID: archiveHelperID, GID: archiveHelperID}, group)
}

// ArchiveHelper returns the command that runs this very program as the archive
// helper: it finds archive, which must be a read-only descriptor
// (fs.Reader.ReadOnlyFile), as descriptor 3 and writes to output. The program
// is the running one, from its open executable and never from a path that
// could name another file by now. Start it on a locked thread that lives until
// Wait returns (LockHelperThread).
func (s *Sandbox) ArchiveHelper(ctx context.Context, archive, output *os.File) (*exec.Cmd, error) {
	if s.group == nil || archive == nil || output == nil || s.last != nil {
		return nil, errors.New("backup: archive sandbox refused")
	}
	program, err := os.Open("/proc/self/exe")
	if err != nil {
		return nil, err
	}
	s.files = append(s.files, program)
	const bin = 4
	extra, nonce, err := s.prepare(bin, archiveRoot)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "/proc/self/exe")
	cmd.Args = append(cmd.Args, ArchiveSandboxCommand, "5", nonce, "--", ArchiveHelperCommand)
	cmd.ExtraFiles = append([]*os.File{archive, program}, extra...)
	cmd.Stdout = output
	cmd.Env = archiveHelperEnv()
	cmd.Dir = "/"
	s.last = cmd
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWPID | unix.CLONE_NEWIPC | unix.CLONE_NEWNET | unix.CLONE_NEWUTS, UseCgroupFD: true, CgroupFD: int(s.group.Fd()), Pdeathsig: syscall.SIGKILL}
	return cmd, nil
}

// RunArchiveSandbox is the re-exec entry point of ArchiveSandboxCommand. It
// returns only when it could not start the helper, with the step that failed.
func RunArchiveSandbox(args []string) ArchiveFailure {
	m, err := receiveHandshake(args, archiveRoot)
	if err != nil || len(args) != 4 || args[3] != ArchiveHelperCommand || m.Data != 0 || m.Meta != 0 || m.Repository != 0 || m.CA != 0 {
		return ArchiveRefused
	}
	runtime.LockOSThread()
	anchor, err := privateRoot(m)
	if err != nil {
		return ArchiveRootFailed
	}
	defer func() { _ = anchor.Close() }()
	if anchor.Mkdir("oldroot", 0700) != nil {
		return ArchiveRootFailed
	}
	if installExecutable(anchor, m, "halvod") != nil {
		return ArchiveCopyFailed
	}
	if leaveHost(m) != nil {
		return ArchiveLeaveFailed
	}
	// The root holds the program and nothing else, and nobody can write to it.
	if unix.Mount("", "/", "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV, "") != nil {
		return ArchiveLeaveFailed
	}
	if confine(m) != nil {
		return ArchiveConfineFailed
	}
	// The program is there, so what does not exist is the loader it asks for.
	if errors.Is(unix.Exec("/halvod", []string{"halvod", ArchiveHelperCommand}, archiveHelperEnv()), unix.ENOENT) {
		return ArchiveProgramDynamic
	}
	return ArchiveProgramFailed
}

// ConfineArchiveHelper is the last step, which only the helper itself can
// take: starting it was the last program start its process may do. The helper
// calls it before it reads a byte of the archive and ends with the result if
// that is not 0. It also refuses to run outside the sandbox.
func ConfineArchiveHelper() ArchiveFailure {
	if os.Getpid() != 1 || os.Getuid() == 0 || os.Geteuid() == 0 || os.Getgid() == 0 || os.Getegid() == 0 {
		return ArchiveRefused
	}
	if v, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0); err != nil || v != 1 {
		return ArchiveRefused
	}
	if v, err := unix.PrctlRetInt(unix.PR_GET_SECCOMP, 0, 0, 0, 0); err != nil || v != unix.SECCOMP_MODE_FILTER {
		return ArchiveRefused
	}
	if installArchiveFilter() != nil {
		return ArchiveFilterFailed
	}
	return 0
}

// LockHelperThread keeps the calling thread alive until the returned function
// runs, as the start of a sandbox needs it (lockExecutionThread).
func LockHelperThread() func() { return lockExecutionThread() }
