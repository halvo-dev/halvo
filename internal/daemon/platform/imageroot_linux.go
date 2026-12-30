//go:build linux

package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// reclaimRoot gives the directories of the file system at root that belong to
// the owner of root to UID 0, and with them the named files, unless that is the
// owner already. Everything else keeps its owner: other files, which the change
// would copy into the container's layer, and what is mounted below root. The
// data of the servers is there, with the same UID.
func reclaimRoot(root string, files ...string) error {
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: root, Err: err}
	}
	dir := os.NewFile(uintptr(fd), root)
	defer func() { _ = dir.Close() }()
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return &os.PathError{Op: "stat", Path: root, Err: err}
	}
	if st.Uid == 0 {
		return nil
	}
	mount, err := mountID(fd)
	if err != nil {
		return &os.PathError{Op: "statx", Path: root, Err: err}
	}
	r := reclaimer{uid: st.Uid, gid: st.Gid, mount: mount, files: map[string]bool{}}
	for _, name := range files {
		r.files[filepath.Join(root, name)] = true
	}
	return r.dir(dir)
}

type reclaimer struct {
	uid, gid uint32 // the owner of the root directory
	mount    uint64
	files    map[string]bool
}

// dir changes the directories below d, then d itself: the root directory comes
// last, so an interrupted run is repeated at the next start.
func (r reclaimer) dir(d *os.File) error {
	entries, err := d.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() && (!e.Type().IsRegular() || !r.files[filepath.Join(d.Name(), e.Name())]) {
			continue
		}
		if err = r.child(d, e.Name(), e.IsDir()); err != nil {
			return err
		}
	}
	return r.own(d)
}

// own gives f to root if it belongs to the owner of the root directory.
func (r reclaimer) own(f *os.File) error {
	fd := int(f.Fd())
	var st unix.Stat_t
	err := unix.Fstat(fd, &st)
	if err != nil {
		return &os.PathError{Op: "stat", Path: f.Name(), Err: err}
	}
	if st.Uid != r.uid {
		return nil
	}
	gid := -1
	if st.Gid == r.gid {
		gid = 0
	}
	err = unix.Fchown(fd, 0, gid)
	if errors.Is(err, unix.EROFS) {
		return fmt.Errorf("the root file system of the container is read-only; remove read_only: true (docker run --read-only): %w", err)
	}
	if err != nil {
		return &os.PathError{Op: "chown", Path: f.Name(), Err: err}
	}
	return nil
}

// child opens name in d, a directory or one of the files, and changes it. The
// kernel refuses a symlink and a mount point, also a bind of the same file
// system; the mount ID says the same once more, because everything depends on
// it.
func (r reclaimer) child(d *os.File, name string, isDir bool) error {
	path := filepath.Join(d.Name(), name)
	flags := uint64(unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC)
	if isDir {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Openat2(int(d.Fd()), name, &unix.OpenHow{
		Flags:   flags,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if errors.Is(err, unix.EXDEV) {
		return nil
	}
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	c := os.NewFile(uintptr(fd), path)
	defer func() { _ = c.Close() }()
	mount, err := mountID(fd)
	if err != nil {
		return &os.PathError{Op: "statx", Path: path, Err: err}
	}
	if mount != r.mount {
		return nil
	}
	if !isDir {
		return r.own(c)
	}
	return r.dir(c)
}

func mountID(fd int) (uint64, error) {
	var stx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &stx); err != nil {
		return 0, err
	}
	if stx.Mask&unix.STATX_MNT_ID == 0 {
		return 0, errors.New("the kernel does not report the mount")
	}
	return stx.Mnt_id, nil
}
