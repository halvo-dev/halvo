//go:build darwin

package fs

import (
	"os"
	"path"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func probePlatform(int) error { return nil }

// macOS development uses a no-follow open per component, retaining each parent
// descriptor. Linux uses one openat2 resolution and also rejects bind mounts.
func openAt(fd int, name string, flags int, mode uint32) (*os.File, error) {
	parts := strings.Split(name, "/")
	current := fd
	var owned *os.File
	defer func() {
		if owned != nil {
			_ = owned.Close()
		}
	}()
	var original unix.Stat_t
	if err := unix.Fstat(fd, &original); err != nil {
		return nil, err
	}
	for i, part := range parts {
		f := unix.O_RDONLY | unix.O_DIRECTORY
		m := uint32(0)
		if i == len(parts)-1 {
			f, m = flags, mode
		}
		opened, err := unix.Openat(current, part, f|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOCTTY, m)
		if err != nil {
			// Classify without following links. macOS reports EOPNOTSUPP
			// for Unix sockets and ENOTDIR for no-follow directory opens.
			var st unix.Stat_t
			if unix.Fstatat(current, part, &st, unix.AT_SYMLINK_NOFOLLOW) == nil {
				switch st.Mode & unix.S_IFMT {
				case unix.S_IFLNK:
					return nil, ErrSymlinkRefused
				case unix.S_IFREG, unix.S_IFDIR:
				default:
					return nil, ErrNotRegular
				}
			}
			return nil, err
		}
		next := os.NewFile(uintptr(opened), part)
		var st unix.Stat_t
		if err = unix.Fstat(opened, &st); err != nil {
			_ = next.Close()
			return nil, err
		}
		if st.Dev != original.Dev {
			_ = next.Close()
			return nil, unix.EXDEV
		}
		if owned != nil {
			_ = owned.Close()
		}
		owned = next
		current = opened
	}
	result := owned
	owned = nil
	return result, nil
}

func renameExclusive(fromFD int, from string, toFD int, to string) error {
	return unix.RenameatxNp(fromFD, from, toFD, to, unix.RENAME_EXCL)
}

// ownLink sets the owner of the symbolic link name without following it.
// The development backend has no descriptor of a link.
func ownLink(parent *os.File, name string, owner Owner) (unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return st, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFLNK {
		return st, ErrIO
	}
	return st, unix.Fchownat(int(parent.Fd()), name, owner.UID, owner.GID, unix.AT_SYMLINK_NOFOLLOW)
}

func rawMode(st unix.Stat_t) uint32       { return uint32(st.Mode) }
func blockSize(st unix.Statfs_t) int64    { return int64(st.Bsize) }
func fragmentSize(st unix.Statfs_t) int64 { return blockSize(st) }

func modificationTime(st unix.Stat_t) time.Time {
	return time.Unix(st.Mtim.Sec, st.Mtim.Nsec)
}

func nodeStatAt(fd int, name string) (unix.Stat_t, error) {
	parent, err := openAt(fd, path.Dir(name), unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return unix.Stat_t{}, err
	}
	defer func() { _ = parent.Close() }()
	var st unix.Stat_t
	err = unix.Fstatat(int(parent.Fd()), path.Base(name), &st, unix.AT_SYMLINK_NOFOLLOW)
	return st, err
}

func checkedOpenAt(fd int, name string, directoryOK bool) (*os.File, error) {
	return checkedOpenAtWith(fd, name, func(st unix.Stat_t) error { return checkNode(st, directoryOK) })
}

// checkedOpenAtWith is checkedOpenAt with the node check of the caller
// (the trusted linked-file hash of the migration allows several links).
func checkedOpenAtWith(fd int, name string, check func(unix.Stat_t) error) (*os.File, error) {
	st, err := nodeStatAt(fd, name)
	if err != nil {
		return nil, err
	}
	if err = check(st); err != nil {
		return nil, err
	}
	f, err := openAt(fd, name, unix.O_EVTONLY, 0)
	if err != nil {
		return nil, err
	}
	// The development backend has no O_PATH. O_EVTONLY opens metadata only;
	// hold that identity while opening the checked regular file for I/O.
	defer func() { _ = f.Close() }()
	var held unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &held); err != nil {
		return nil, err
	}
	if err = check(held); err != nil {
		return nil, err
	}
	if st.Dev != held.Dev || st.Ino != held.Ino {
		return nil, ErrIO
	}
	result, err := openAt(fd, name, unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	var again unix.Stat_t
	if err = unix.Fstat(int(result.Fd()), &again); err == nil && (again.Dev != held.Dev || again.Ino != held.Ino) {
		err = ErrIO
	}
	if err == nil {
		err = check(again)
	}
	if err != nil {
		_ = result.Close()
		return nil, err
	}
	return result, nil
}
