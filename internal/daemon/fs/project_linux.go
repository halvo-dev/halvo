//go:build linux

package fs

import (
	"errors"
	"math"
	"os"
	"runtime"
	"strconv"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Linux UAPI struct fsxattr, include/uapi/linux/fs.h. x/sys v0.50.0
// supplies SYS_IOCTL but has no typed fsxattr wrapper.
type projectAttr struct {
	Flags, ExtSize, Nextents, ID, CoWExtSize uint32
	Pad                                      [8]byte
}

type projectDqblk struct {
	Hard, Soft, Space, IHard, ISoft, Inodes, BTime, ITime uint64
	Valid, Pad                                            uint32
}

var _ [28]byte = [unsafe.Sizeof(projectAttr{})]byte{}
var _ [72]byte = [unsafe.Sizeof(projectDqblk{})]byte{}

const projectInherit = 0x200

func syncCopyFS(dir *os.File) error { return unix.Syncfs(int(dir.Fd())) }

func readProject(fd int) (projectAttr, error) {
	var a projectAttr
	_, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), fsIocGetXattr, uintptr(unsafe.Pointer(&a))) // #nosec G103 -- audited 28-byte Linux fsxattr buffer, synchronous ioctl; kept alive below.
	runtime.KeepAlive(&a)
	if e != 0 {
		return a, e
	}
	return a, nil
}
func assignProject(f *os.File, id uint32) error {
	a, err := readProject(int(f.Fd()))
	if err != nil {
		return err
	}
	var st unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &st); err != nil {
		return err
	}
	if a.ID == id && (st.Mode&unix.S_IFMT != unix.S_IFDIR || a.Flags&projectInherit != 0) {
		return nil
	}
	a.ID = id
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		a.Flags |= projectInherit
	}
	_, _, e := unix.Syscall(unix.SYS_IOCTL, f.Fd(), fsIocSetXattr, uintptr(unsafe.Pointer(&a))) // #nosec G103 -- audited Linux fsxattr on a checked descriptor; kept alive below.
	runtime.KeepAlive(f)
	runtime.KeepAlive(&a)
	if e != 0 {
		return e
	}
	return nil
}

func (r *Root) ProjectID() (uint32, error) {
	id, err := projectOf(r.dir)
	return id, failure("project", ".", err)
}

func projectOf(f *os.File) (uint32, error) {
	a, err := readProject(int(f.Fd()))
	if errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.EOPNOTSUPP) {
		return 0, nil
	}
	return a.ID, err
}

// projectQuotaHit distinguishes XFS's project ENOSPC from physical disk
// exhaustion (D86). Missing kernel/host evidence retains ErrNoSpace. XFS
// refuses a write whose delayed-allocation reservation exceeds the remaining
// quota, so the remaining quota is compared with the attempted write rounded
// up to blocks (at least one block), not with a single block.
func (r *Root) projectQuotaHit(attempt int64) bool {
	r.accounting.Lock()
	defer r.accounting.Unlock()
	var st unix.Statfs_t
	if unix.Fstatfs(int(r.dir.Fd()), &st) != nil || st.Type != unix.XFS_SUPER_MAGIC || r.hostAccounting.sample == nil {
		return false
	}
	a, err := readProject(int(r.dir.Fd()))
	if err != nil || a.ID == 0 {
		return false
	}
	var q projectDqblk
	_, _, e := unix.Syscall6(unix.SYS_QUOTACTL_FD, r.dir.Fd(), 0x800007<<8|2, uintptr(a.ID), uintptr(unsafe.Pointer(&q)), 0, 0) // #nosec G103 -- audited 72-byte Linux if_dqblk, synchronous read; kept alive below.
	runtime.KeepAlive(r.dir)
	runtime.KeepAlive(&q)
	block := blockSize(st)
	if e != 0 || q.Hard == 0 || q.Hard > (^uint64(0)>>1)/1024 || block <= 0 || attempt < 0 || attempt > math.MaxInt64-block {
		return false
	}
	tolerance := uint64(max(block, (attempt+block-1)/block*block))
	if q.Space < q.Hard*1024-min(tolerance, q.Hard*1024) {
		return false
	}
	free, _, err := r.hostAccounting.space(int(r.hostAccounting.sample.Fd()))
	return err == nil && free > r.cfg.HostReserveBytes && r.hostAccounting.reserved < free-r.cfg.HostReserveBytes
}

// openTreeFile permits multiple links for trusted whole-tree operations only.
// The O_PATH preflight never opens a FIFO/device; the pinned descriptor is
// reopened through trusted procfs and checked before use, like checkedOpenAt.
func openTreeFile(dir *os.File, name string, expected unix.Stat_t) (*os.File, error) {
	f, err := openAt(int(dir.Fd()), name, unix.O_PATH, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var st unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &st); err != nil {
		return nil, err
	}
	if st.Dev != expected.Dev || st.Ino != expected.Ino || (st.Mode&unix.S_IFMT != unix.S_IFREG && st.Mode&unix.S_IFMT != unix.S_IFDIR) {
		return nil, ErrBusy
	}
	fd, err := unix.Open("/proc/self/fd/"+strconv.FormatUint(uint64(f.Fd()), 10), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	result := os.NewFile(uintptr(fd), name)
	if err = unix.Fstat(fd, &st); err != nil || st.Dev != expected.Dev || st.Ino != expected.Ino {
		_ = result.Close()
		if err == nil {
			err = ErrBusy
		}
		return nil, err
	}
	return result, nil
}
