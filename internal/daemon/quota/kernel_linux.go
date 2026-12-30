//go:build linux

package quota

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

type linuxKernel struct {
	dir  *os.File
	kind string
	// docker is the root directory of Docker's process if halvod has a mount
	// namespace of its own (Config.DockerPID), else nil.
	docker *os.File
}

// Close releases the root directory of Docker's process.
func (k *linuxKernel) Close() error {
	if k.docker == nil {
		return nil
	}
	return k.docker.Close()
}

func platform(c Config) (*os.File, kernel, Report, error) {
	r := Report{Mode: ModeMeasured}
	fd, err := unix.Open(c.ServersDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, r, err
	}
	f := os.NewFile(uintptr(fd), "servers")
	var st unix.Stat_t
	var stat unix.Statfs_t
	if err = unix.Fstat(fd, &st); err == nil {
		err = unix.Fstatfs(fd, &stat)
	}
	if err == nil {
		err = checkDirectoryStat(c.ServersDir, uint64(st.Mode), st.Uid, st.Gid)
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, r, err
	}
	r.Device = st.Dev
	switch stat.Type {
	case unix.XFS_SUPER_MAGIC:
		r.Filesystem = "xfs"
	case unix.EXT4_SUPER_MAGIC:
		r.Filesystem = "ext4"
	case unix.TMPFS_MAGIC:
		r.Filesystem = "tmpfs"
	default:
		r.Filesystem = fmt.Sprintf("0x%x", stat.Type)
	}
	k := &linuxKernel{dir: f, kind: r.Filesystem}
	if c.DockerPID != 0 {
		if k.docker, err = os.OpenFile(fmt.Sprintf("/proc/%d/root", c.DockerPID), unix.O_PATH|unix.O_DIRECTORY, 0); err != nil {
			_ = f.Close()
			return nil, nil, r, fmt.Errorf("the root directory of Docker's process: %w", err)
		}
	}
	return f, k, r, nil
}

// Struct layouts and requests are Linux UAPI (linux/fs.h, linux/quota.h).
// x/sys v0.50.0 exposes the syscall numbers but no typed wrappers for them.
type fsxattr struct {
	Flags, ExtSize, Nextents, Project, CoWExtSize uint32
	Pad                                           [8]byte
}

var _ [28]byte = [unsafe.Sizeof(fsxattr{})]byte{}

func getAttr(f *os.File) (fsxattr, error) {
	var a fsxattr
	_, _, e := unix.Syscall(unix.SYS_IOCTL, f.Fd(), fsIocGetXattr, uintptr(unsafe.Pointer(&a))) // #nosec G103 -- audited 28-byte Linux fsxattr buffer on a pinned descriptor; kept alive below.
	runtime.KeepAlive(f)
	runtime.KeepAlive(&a)
	if e != 0 {
		return a, e
	}
	return a, nil
}
func (k *linuxKernel) attr(f *os.File) (attributes, error) {
	a, e := getAttr(f)
	return attributes{a.Project, a.Flags&0x200 != 0}, e
}
func (k *linuxKernel) assign(f *os.File, id uint32) error {
	a, err := getAttr(f)
	if err != nil {
		return err
	}
	a.Project = id
	var st unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		a.Flags |= 0x200
	}
	_, _, e := unix.Syscall(unix.SYS_IOCTL, f.Fd(), fsIocSetXattr, uintptr(unsafe.Pointer(&a))) // #nosec G103 -- audited Linux fsxattr write, only daemon-owned project values; kept alive below.
	runtime.KeepAlive(f)
	runtime.KeepAlive(&a)
	if e != 0 {
		return e
	}
	return nil
}

type dqblk struct {
	Hard, Soft, Space, IHard, ISoft, Inodes, BTime, ITime uint64
	Valid                                                 uint32
	Pad                                                   uint32
}

var _ [72]byte = [unsafe.Sizeof(dqblk{})]byte{}

func (k *linuxKernel) quota(id uint32, command uintptr, q *dqblk) error {
	_, _, e := unix.Syscall6(unix.SYS_QUOTACTL_FD, k.dir.Fd(), command<<8|2, uintptr(id), uintptr(unsafe.Pointer(q)), 0, 0) // #nosec G103 -- audited 72-byte Linux if_dqblk, fixed quota commands and pinned filesystem; kept alive below.
	runtime.KeepAlive(k.dir)
	runtime.KeepAlive(q)
	if e != 0 {
		return e
	}
	return nil
}

// noDquot is the quotactl answer for an ID without a dquot: nothing charged
// and no limit set.
func noDquot(err error) bool { return errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ESRCH) }

func (k *linuxKernel) get(id uint32) (kernelQuota, error) {
	q := new(dqblk)
	err := k.quota(id, 0x800007, q)
	if noDquot(err) {
		return kernelQuota{}, nil
	}
	if err != nil {
		return kernelQuota{}, err
	}
	if q.Space > math.MaxInt64 || q.Hard > math.MaxInt64/1024 {
		return kernelQuota{}, ErrInvalidConfig
	}
	return kernelQuota{int64(q.Space), int64(q.Hard) * 1024, q.Hard != 0 || q.Soft != 0 || q.Space != 0 || q.IHard != 0 || q.ISoft != 0 || q.Inodes != 0}, nil
}
func (k *linuxKernel) set(id uint32, limit int64) error {
	if limit < 0 {
		return ErrInvalidArgument
	}
	return k.quota(id, 0x800008, &dqblk{Hard: uint64(limit) / 1024, Valid: 5})
}

// stNoSymfollow is ST_NOSYMFOLLOW from <linux/statfs.h> (Linux 5.10); x/sys
// v0.50.0 does not define it.
const stNoSymfollow = 0x2000

// mounted decides from the top mount at target, as a fresh path lookup sees
// it: STATX_ATTR_MOUNT_ROOT says whether a mount is rooted there, fstatfs
// gives that mount's flags. A bind left without nosuid,nodev by a crash
// between bind and remount is mountBound, so Ensure only remounts it.
func (k *linuxKernel) mounted(target string) (mountState, error) {
	fd, err := unix.Open(target, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return mountNone, err
	}
	defer func() { _ = unix.Close(fd) }()
	state, err := mountStateOf(fd)
	if err != nil || state != mountOK || k.docker == nil {
		return state, err
	}
	return k.mountedForDocker(fd, target)
}

// mountedForDocker is the state of a mount that is complete for halvod in the
// mount namespace of Docker. A mount that Docker does not have, or has without
// nosuid,nodev, is mountBound: servers would run without its flags.
func (k *linuxKernel) mountedForDocker(own int, target string) (mountState, error) {
	fd, err := unix.Openat2(int(k.docker.Fd()), strings.TrimPrefix(target, "/"), &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_IN_ROOT | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	})
	if errors.Is(err, unix.ENOENT) {
		return mountBound, nil
	}
	if err != nil {
		return mountNone, err
	}
	defer func() { _ = unix.Close(fd) }()
	var here, there unix.Stat_t
	if err = errors.Join(unix.Fstat(own, &here), unix.Fstat(fd, &there)); err != nil {
		return mountNone, err
	}
	state, err := mountStateOf(fd)
	if err == nil && (state != mountOK || here.Dev != there.Dev || here.Ino != there.Ino) {
		return mountBound, nil
	}
	return state, err
}

func mountStateOf(fd int) (mountState, error) {
	var stx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BASIC_STATS, &stx); err != nil {
		return mountNone, err
	}
	if stx.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT == 0 {
		return mountNone, ErrUnsupported
	}
	if stx.Attributes&unix.STATX_ATTR_MOUNT_ROOT == 0 {
		return mountNone, nil
	}
	var st unix.Statfs_t
	if err := unix.Fstatfs(fd, &st); err != nil {
		return mountNone, err
	}
	if st.Flags&unix.ST_NOSUID != 0 && st.Flags&unix.ST_NODEV != 0 {
		return mountOK, nil
	}
	return mountBound, nil
}

// unmount detaches the top mount at target (Deprovision, SPEC-0005 D69);
// target is the daemon's own data directory path and the last component is
// never followed.
func (k *linuxKernel) unmount(target string) error {
	return unix.Unmount(target, unix.UMOUNT_NOFOLLOW)
}

// bind creates the self bind mount; remount sets its flags. They are two
// syscalls, so Ensure re-reads the state and never stacks a second bind.
//
// With a mount namespace of its own halvod attaches the finished mount instead:
// Docker's namespace gets a copy of a mount as it is when it is attached, and no
// later change of its flags.
func (k *linuxKernel) bind(f *os.File) error {
	if k.docker != nil {
		return attach(f)
	}
	name := "/proc/self/fd/" + strconv.FormatUint(uint64(f.Fd()), 10)
	return unix.Mount(name, name, "", unix.MS_BIND, "")
}

func (k *linuxKernel) remount(f *os.File) error {
	if k.docker != nil {
		return k.attachForDocker(f)
	}
	// A self bind creates a new mount object. A descriptor opened before the
	// bind still points at the covered mount, so a bind-remount through it
	// would fail EINVAL. Reopen its trusted host pathname and check the pinned
	// directory identity and that it is the root of the bind before changing it.
	target, err := os.Readlink("/proc/self/fd/" + strconv.FormatUint(uint64(f.Fd()), 10))
	if err != nil {
		return err
	}
	fd, err := unix.Open(target, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	var before, after unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &before); err == nil {
		err = unix.Fstat(fd, &after)
	}
	if err != nil {
		return err
	}
	if before.Dev != after.Dev || before.Ino != after.Ino {
		return ErrForeignProject
	}
	state, err := mountStateOf(fd)
	if err != nil {
		return err
	}
	if state == mountNone {
		return ErrInvalidConfig // never remount the parent mount
	}
	var st unix.Statfs_t
	if err := unix.Fstatfs(fd, &st); err != nil {
		return err
	}
	return unix.Mount("", "/proc/self/fd/"+strconv.Itoa(fd), "", remountFlags(st.Flags), "")
}

// attach puts a self bind with nosuid,nodev and the other flags of its parent on
// top of the directory, in one step. The mount is private until then, so it does
// not join the peer group of its parent.
func attach(f *os.File) error {
	tree, err := unix.OpenTree(int(f.Fd()), "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_EMPTY_PATH)
	if err != nil {
		return fmt.Errorf("open_tree: %w", err)
	}
	defer func() { _ = unix.Close(tree) }()
	if err = unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV, Propagation: unix.MS_PRIVATE}); err != nil {
		return fmt.Errorf("mount_setattr: %w", err)
	}
	if err = unix.MoveMount(tree, "", int(f.Fd()), "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH); err != nil {
		return fmt.Errorf("move_mount: %w", err)
	}
	return nil
}

// attachForDocker is remount with a mount namespace of its own: a mount without
// the flags, for example of a halvod that was the service of the host, gets a
// complete one on top. It fails if Docker still does not have that, and then
// leaves no further mount behind.
func (k *linuxKernel) attachForDocker(f *os.File) error {
	target, err := os.Readlink("/proc/self/fd/" + strconv.FormatUint(uint64(f.Fd()), 10))
	if err != nil {
		return err
	}
	state, err := k.mounted(target)
	if err != nil || state == mountOK {
		return err
	}
	if err = attach(f); err != nil {
		return err
	}
	if state, err = k.mounted(target); err == nil && state != mountOK {
		_ = k.unmount(target)
		err = errors.New("quota: Docker does not see the mount of the data directory; the servers directory must be shared with the host")
	}
	return err
}

// remountFlags keeps every per-mount flag the bind inherited from its parent
// (read-only, noexec, atime mode, nosymfollow) and adds nosuid,nodev.
func remountFlags(st int64) uintptr {
	flags := uintptr(unix.MS_REMOUNT | unix.MS_BIND | unix.MS_NOSUID | unix.MS_NODEV)
	for _, m := range [...]struct {
		st    int64
		mount uintptr
	}{{unix.ST_RDONLY, unix.MS_RDONLY}, {unix.ST_NOEXEC, unix.MS_NOEXEC}, {unix.ST_NOATIME, unix.MS_NOATIME}, {unix.ST_NODIRATIME, unix.MS_NODIRATIME}, {unix.ST_RELATIME, unix.MS_RELATIME}, {stNoSymfollow, unix.MS_NOSYMFOLLOW}} {
		if st&m.st != 0 {
			flags |= m.mount
		}
	}
	if st&(unix.ST_NOATIME|unix.ST_RELATIME) == 0 {
		flags |= unix.MS_STRICTATIME
	}
	return flags
}

// probeWrite is the child's write size; probeBytes bounds everything one
// probe run writes (the 2 MiB control write, then the 1 MiB-limited probe).
const probeWrite, probeBytes = 4096, 4 << 20

const probeArg = "--halvo-internal-project-quota-probe"
const controlArg = "--halvo-internal-project-quota-control"

// init handles only the private re-exec, before main can start listeners or
// initialize daemon services. It receives a writable descriptor, never a path.
// The exec credentials are non-root; clear capabilities and set no_new_privs
// again in the child before the first write, independently of the parent.
func init() {
	if len(os.Args) != 2 || (os.Args[1] != probeArg && os.Args[1] != controlArg) {
		return
	}
	if os.Geteuid() == 0 || unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != nil {
		os.Exit(3)
	}
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	caps := [2]unix.CapUserData{}
	if unix.Capset(&header, &caps[0]) != nil {
		os.Exit(3)
	}
	// XFS checks the opener credentials as well. Reopen the pinned inode after
	// dropping privileges so the write cannot retain the parent's root creds.
	fd, err := unix.Open("/proc/self/fd/3", unix.O_WRONLY|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		os.Exit(3)
	}
	var inherited, reopened unix.Stat_t
	if unix.Fstat(3, &inherited) != nil || unix.Fstat(fd, &reopened) != nil || inherited.Dev != reopened.Dev || inherited.Ino != reopened.Ino || reopened.Mode&unix.S_IFMT != unix.S_IFREG {
		os.Exit(3)
	}
	f := os.NewFile(uintptr(fd), "probe")
	buf := make([]byte, probeWrite)
	written := 0
	for written < 2<<20 {
		n, err := f.Write(buf)
		written += n
		if err == nil {
			err = f.Sync()
		}
		if errors.Is(err, unix.EDQUOT) && written <= (1<<20)+probeWrite && os.Args[1] == probeArg {
			os.Exit(0)
		}
		if errors.Is(err, unix.ENOSPC) && written <= (1<<20)+probeWrite && os.Args[1] == probeArg {
			os.Exit(4)
		}
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(3)
		}
	}
	if os.Args[1] == controlArg {
		os.Exit(0)
	}
	os.Exit(2)
}

func (k *linuxKernel) probe(ctx context.Context, c Config, id uint32, name string) (result error) {
	reserve := c.MinFreeBytes
	if reserve < 0 {
		return ErrInvalidConfig
	}
	if k.kind != "xfs" && k.kind != "ext4" {
		return ErrUnsupported
	}
	if !validProbeKey(name) {
		return ErrInvalidConfig
	}
	// Detect runs before the ledger is restored (§ 1.1), so the probe cannot
	// reserve through it. It writes at most probeBytes (control write, then
	// the limited probe write) and therefore requires that much free space
	// above the reserve before the first byte, like any ledger admission.
	var free unix.Statfs_t
	if err := unix.Fstatfs(int(k.dir.Fd()), &free); err != nil {
		return err
	}
	if block := max(free.Bsize, free.Frsize); block <= 0 || free.Bavail <= (uint64(reserve)+probeBytes+uint64(block)-1)/uint64(block) {
		return fmt.Errorf("quota probe needs %d bytes above the reserve: %w", probeBytes, ErrUnsupported)
	}
	if err := unix.Mkdirat(int(k.dir.Fd()), name, 0700); err != nil {
		return err
	}
	fd, err := unix.Openat(int(k.dir.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(fd), "probe-dir")
	defer func() {
		_ = dir.Close()
		result = errors.Join(result, k.cleanupProbe(context.WithoutCancel(ctx), c, id, name))
	}()
	if err = k.assign(dir, id); err != nil {
		return err
	}
	wfd, err := unix.Openat(fd, "probe", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(wfd), "probe")
	defer func() { _ = file.Close() }()
	if err = unix.Fchown(wfd, c.Owner.UID, c.Owner.GID); err != nil {
		return err
	}
	// Each write gets its own ProbeTimeout bound (TASK-0330). At the bound
	// the writer gets SIGKILL; Detect then keeps measured mode and the daemon
	// logs the cause once. A writer blocked in uninterruptible I/O (D state,
	// e.g. a hung device) ignores SIGKILL until that I/O returns, and Run
	// waits for it, so the bound does not limit that case (threat T-D09).
	bound := c.probeBound()
	run := func(arg string) error {
		bounded, cancel := context.WithTimeout(ctx, bound)
		defer cancel()
		return probeBoundError(ctx, bounded, bound, k.runProbe(bounded, c, file, arg))
	}
	if k.kind == "xfs" {
		if err = run(controlArg); err != nil {
			return err
		}
		if err = file.Truncate(0); err != nil {
			return err
		}
		if err = file.Sync(); err != nil {
			return err
		}
	}
	if err = k.set(id, 1<<20); err != nil {
		return err
	}
	err = run(probeArg)
	var exited *exec.ExitError
	if k.kind == "xfs" && errors.As(err, &exited) && exited.ExitCode() == 4 {
		q, e := k.get(id)
		if e != nil {
			return e
		}
		var host unix.Statfs_t
		if e = unix.Fstatfs(int(k.dir.Fd()), &host); e != nil {
			return e
		}
		// D86: the write that got ENOSPC did not fit the remaining quota. XFS
		// refuses a delayed-allocation reservation that exceeds it, so allow
		// the larger of one block and one probe write, not just one block.
		block := max(host.Bsize, host.Frsize)
		tolerance := max(block, probeWrite)
		if block > 0 && block <= 1<<20 && q.Limit == 1<<20 && q.Used >= q.Limit-tolerance && host.Bavail > uint64(reserve)/uint64(block) {
			return nil
		}
		return ErrUnsupported
	}
	return err
}

// probeExecutable is fd 4 in the child (ExtraFiles[1]).
const probeExecutable = "/proc/self/fd/4"

func (k *linuxKernel) runProbe(ctx context.Context, c Config, file *os.File, arg string) error {
	uid, gid := c.Owner.UID, c.Owner.GID
	if uid < 1 || gid < 1 || uid > math.MaxUint32-1 || gid > math.MaxUint32-1 {
		return ErrInvalidConfig
	}
	// /proc/self/exe is the running image's inode even after an in-place
	// binary upgrade replaced or unlinked its path; os.Executable would name
	// the new file.
	selfFD, err := unix.Open("/proc/self/exe", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	self := os.NewFile(uintptr(selfFD), "probe-executable")
	defer func() { _ = self.Close() }()
	// The child executes that pinned inode as its fd 4 with a constant argv.
	// A go-test binary may live under a root-only build directory, and the
	// descriptor avoids a pathname replacement after open.
	var command *exec.Cmd
	switch arg {
	case probeArg:
		command = exec.CommandContext(ctx, probeExecutable, probeArg)
	case controlArg:
		command = exec.CommandContext(ctx, probeExecutable, controlArg)
	default:
		return ErrInvalidArgument
	}
	command.ExtraFiles = []*os.File{file, self}
	// A fixed, empty environment: the child runs as the container user and
	// must not see daemon configuration or secrets passed by environment,
	// nor have GODEBUG/GOTRACEBACK or similar steer its runtime.
	command.Env = []string{}
	var diagnostic bytes.Buffer
	command.Stderr = &diagnostic
	command.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), NoSetGroups: false}}
	if err = command.Run(); err != nil {
		var exited *exec.ExitError
		if errors.As(err, &exited) {
			if exited.ExitCode() == 4 {
				return err
			}
			// Keep the ExitError in the chain: probeBoundError tells a
			// writer that exited by itself from one killed at the bound.
			return fmt.Errorf("probe writer exit %d (%s): %w: %w", exited.ExitCode(), strings.TrimSpace(diagnostic.String()), ErrUnsupported, err)
		}
		return ErrUnsupported
	}
	return nil
}

// cleanupProbe uses the random directory name persisted in the probe row.
// Move our checked inodes back to project 0 before unlinking: XFS can retain
// quota charges for unlinked inodes until inodegc, even after syncfs.
func (k *linuxKernel) cleanupProbe(ctx context.Context, c Config, id uint32, name string) (result error) {
	defer func() {
		if result != nil {
			slog.Warn("quota probe cleanup deferred", "error", ErrProbeIDConflict)
		}
	}()
	uid := c.Owner.UID
	if uid < 1 || uid > math.MaxUint32-1 || !validProbeKey(name) {
		return ErrInvalidConfig
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fd, err := unix.Openat(int(k.dir.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return ErrProbeIDConflict
	}
	dir := os.NewFile(uintptr(fd), "probe-dir")
	defer func() { _ = dir.Close() }()
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Uid != 0 || st.Gid != 0 || st.Mode&07777 != 0700 {
		return ErrProbeIDConflict
	}
	a, err := k.attr(dir)
	if err != nil {
		return err
	}
	if a.ID != 0 && a.ID != id {
		return ErrProbeIDConflict
	}
	// No dquot (ENOENT/ESRCH, as in get) means no usage and no limit: XFS
	// drops it when a probe killed by its bound during the control write
	// never set the 1 MiB limit (TASK-0330).
	var initial dqblk
	if err = k.quota(id, 0x800007, &initial); err != nil && !noDquot(err) {
		return err
	}
	if initial.Hard != 0 && initial.Hard != 1024 {
		return ErrProbeIDConflict
	}
	items, err := dir.ReadDir(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(items) > 1 || (len(items) == 1 && items[0].Name() != "probe") {
		return ErrProbeIDConflict
	}
	if len(items) == 1 {
		fileFD, e := unix.Openat(fd, "probe", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if e != nil {
			return e
		}
		file := os.NewFile(uintptr(fileFD), "probe")
		var fst unix.Stat_t
		e = unix.Fstat(fileFD, &fst)
		if e == nil && (fst.Mode&unix.S_IFMT != unix.S_IFREG || fst.Nlink != 1 || fst.Size > 2<<20 || (fst.Uid != 0 && fst.Uid != uint32(uid))) {
			e = ErrProbeIDConflict
		}
		if e == nil {
			var attr attributes
			attr, e = k.attr(file)
			if e == nil && attr.ID != 0 && attr.ID != id {
				e = ErrProbeIDConflict
			}
			if e == nil && attr.ID != 0 {
				e = k.assign(file, 0)
			}
		}
		_ = file.Close()
		if e != nil {
			return e
		}
		if e = unix.Unlinkat(fd, "probe", 0); e != nil {
			return e
		}
	}
	if a.ID != 0 {
		if err = k.assign(dir, 0); err != nil {
			return err
		}
	}
	var again unix.Stat_t
	if err = unix.Fstatat(int(k.dir.Fd()), name, &again, unix.AT_SYMLINK_NOFOLLOW); err != nil || again.Dev != st.Dev || again.Ino != st.Ino {
		return ErrProbeIDConflict
	}
	if err = unix.Unlinkat(int(k.dir.Fd()), name, unix.AT_REMOVEDIR); err != nil {
		return err
	}
	var q dqblk
	if err = k.quota(id, 0x800007, &q); noDquot(err) {
		return nil
	} else if err != nil {
		return err
	}
	if q.Space != 0 || q.Inodes != 0 || (q.Hard != 0 && q.Hard != 1024) {
		return ErrProbeIDConflict
	}
	return k.set(id, 0)
}
