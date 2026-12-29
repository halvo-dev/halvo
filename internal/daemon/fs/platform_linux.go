//go:build linux

package fs

import (
	"errors"
	"fmt"
	"os"
	"path"
	"time"

	"golang.org/x/sys/unix"
)

func openAt(fd int, name string, flags int, mode uint32) (*os.File, error) {
	// RESOLVE_NO_SYMLINKS rejects the trailing component too. O_NOFOLLOW
	// would turn directory symlinks into ENOTDIR instead of ELOOP.
	flags |= unix.O_CLOEXEC
	if flags&unix.O_PATH == 0 {
		flags |= unix.O_NONBLOCK | unix.O_NOCTTY
	}
	if flags < 0 {
		return nil, ErrInvalidPath
	}
	opened, err := unix.Openat2(fd, name, &unix.OpenHow{
		Flags:   uint64(flags),
		Mode:    uint64(mode),
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(opened), path.Base(name)), nil
}

func renameExclusive(fromFD int, from string, toFD int, to string) error {
	err := unix.Renameat2(fromFD, from, toFD, to, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EINVAL) {
		return ErrUnsupported
	}
	return err
}

// ownLink sets the owner of the symbolic link name, through a descriptor of
// the link itself: an entry swapped in after its creation is left alone.
func ownLink(parent *os.File, name string, owner Owner) (unix.Stat_t, error) {
	var st unix.Stat_t
	f, err := openAt(int(parent.Fd()), name, unix.O_PATH|unix.O_NOFOLLOW, 0)
	if err != nil {
		return st, err
	}
	defer func() { _ = f.Close() }()
	if err = unix.Fstat(int(f.Fd()), &st); err != nil {
		return st, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFLNK {
		return st, ErrIO
	}
	return st, unix.Fchownat(int(f.Fd()), "", owner.UID, owner.GID, unix.AT_EMPTY_PATH)
}

func modificationTime(st unix.Stat_t) time.Time { return time.Unix(st.Mtim.Sec, st.Mtim.Nsec) }

func nodeStatAt(fd int, name string) (unix.Stat_t, error) {
	f, err := openAt(fd, name, unix.O_PATH, 0)
	if err != nil {
		return unix.Stat_t{}, err
	}
	defer func() { _ = f.Close() }()
	var st unix.Stat_t
	err = unix.Fstat(int(f.Fd()), &st)
	return st, err
}

func probePlatform(fd int) error {
	f, err := checkedOpenAt(fd, ".", true)
	if err != nil {
		return ErrUnsupported
	}
	return f.Close()
}

func checkedOpenAt(fd int, name string, directoryOK bool) (*os.File, error) {
	return checkedOpenAtWith(fd, name, func(st unix.Stat_t) error { return checkNode(st, directoryOK) })
}

// checkedOpenAtWith is checkedOpenAt with the node check of the caller
// (the trusted linked-file hash of the migration allows several links).
func checkedOpenAtWith(fd int, name string, check func(unix.Stat_t) error) (*os.File, error) {
	metadata, err := openAt(fd, name, unix.O_PATH, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = metadata.Close() }()
	var st unix.Stat_t
	if err = unix.Fstat(int(metadata.Fd()), &st); err != nil {
		return nil, err
	}
	if err = check(st); err != nil {
		return nil, err
	}
	// O_PATH cannot be read or fchmod'ed. Reopen only this already-checked,
	// pinned descriptor through the host's trusted procfs. Tenant path
	// resolution never uses procfs, nor is this a fallback for openat2.
	opened, err := unix.Open(fmt.Sprintf("/proc/self/fd/%d", metadata.Fd()), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(opened), path.Base(name))
	var again unix.Stat_t
	if err = unix.Fstat(opened, &again); err == nil && (again.Dev != st.Dev || again.Ino != st.Ino) {
		err = ErrIO
	}
	if err == nil {
		err = check(again)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func rawMode(st unix.Stat_t) uint32 { return st.Mode }
func blockSize(st unix.Statfs_t) int64 {
	return max(st.Bsize, st.Frsize)
}
func fragmentSize(st unix.Statfs_t) int64 {
	if st.Frsize != 0 {
		return st.Frsize
	}
	return st.Bsize
}
