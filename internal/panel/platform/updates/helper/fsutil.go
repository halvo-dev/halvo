package helper

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Dir is a directory opened with O_NOFOLLOW|O_DIRECTORY. Every file the
// helper writes is created relative to such a root-only directory fd
// (SPEC-0012 D29, D39), so no name is resolved through a symlink.
type Dir struct {
	fd   int
	path string
}

// openDir opens path as a directory without following a symlink at its
// last component and checks owner and permission bits: uid must own it and
// no bit of forbid may be set.
func openDir(path string, uid int, forbid uint32) (*Dir, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	if int(st.Uid) != uid || uint32(st.Mode)&forbid != 0 { //nolint:unconvert,nolintlint // Mode is uint16 on darwin
		_ = unix.Close(fd)
		return nil, fmt.Errorf("%s: owner %d mode %o, want owner %d without %o", path, st.Uid, st.Mode&0o7777, uid, forbid)
	}
	return &Dir{fd: fd, path: path}, nil
}

// ensureDir creates path with mode (if missing), opens it like openDir and
// sets exactly mode (an older 0700 directory becomes 0755, D50).
func ensureDir(path string, mode uint32, uid int, forbid uint32) (*Dir, error) {
	if err := unix.Mkdir(path, mode); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, fmt.Errorf("mkdir %s: %w", path, err)
	}
	d, err := openDir(path, uid, forbid)
	if err != nil {
		return nil, err
	}
	if err := unix.Fchmod(d.fd, mode); err != nil {
		_ = d.Close()
		return nil, err
	}
	return d, nil
}

// sub creates (if missing) and opens the child directory name of d.
func (d *Dir) sub(name string, mode uint32, uid int, forbid uint32) (*Dir, error) {
	if err := unix.Mkdirat(d.fd, name, mode); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, fmt.Errorf("mkdir %s/%s: %w", d.path, name, err)
	}
	fd, err := unix.Openat(d.fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s/%s: %w", d.path, name, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	if int(st.Uid) != uid || uint32(st.Mode)&forbid != 0 { //nolint:unconvert,nolintlint // Mode is uint16 on darwin
		_ = unix.Close(fd)
		return nil, fmt.Errorf("%s/%s: owner %d mode %o, want owner %d without %o", d.path, name, st.Uid, st.Mode&0o7777, uid, forbid)
	}
	// The bits must match exactly what the helper expects (0700 or 0755).
	if err := unix.Fchmod(fd, mode); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return &Dir{fd: fd, path: filepath.Join(d.path, name)}, nil
}

// Close closes the directory.
func (d *Dir) Close() error {
	if d == nil || d.fd < 0 {
		return nil
	}
	err := unix.Close(d.fd)
	d.fd = -1
	return err
}

// Path is the directory's path (for messages and for dpkg, D39).
func (d *Dir) Path() string { return d.path }

// create creates name exclusively without following a symlink (an existing
// entry of any type is EEXIST).
func (d *Dir) create(name string, mode uint32) (*os.File, error) {
	fd, err := unix.Openat(d.fd, name, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
	if err != nil {
		return nil, fmt.Errorf("create %s/%s: %w", d.path, name, err)
	}
	// The umask may have cleared bits: set them exactly.
	if err := unix.Fchmod(fd, mode); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), filepath.Join(d.path, name)), nil
}

// open opens the regular file name read-only without following a symlink.
func (d *Dir) open(name string) (*os.File, unix.Stat_t, error) {
	var st unix.Stat_t
	fd, err := unix.Openat(d.fd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, st, err
	}
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return nil, st, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		_ = unix.Close(fd)
		return nil, st, fmt.Errorf("%s/%s is not a regular file", d.path, name)
	}
	return os.NewFile(uintptr(fd), filepath.Join(d.path, name)), st, nil
}

// readFile reads the regular file name (at most limit bytes, more is an
// error) without following a symlink.
func (d *Dir) readFile(name string, limit int64) ([]byte, error) {
	f, _, err := d.open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s/%s is larger than %d bytes", d.path, name, limit)
	}
	return data, nil
}

// remove unlinks name (a symlink itself, never its target); a missing name
// is not an error.
func (d *Dir) remove(name string) error {
	if err := unix.Unlinkat(d.fd, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("remove %s/%s: %w", d.path, name, err)
	}
	return nil
}

// writeAtomic replaces name with data: a new temporary file created
// exclusively in d, synced, renamed over name, and the directory synced.
func (d *Dir) writeAtomic(name string, data []byte, mode uint32) error {
	tmp := "." + name + ".tmp"
	if err := d.remove(tmp); err != nil {
		return err
	}
	f, err := d.create(tmp, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = d.remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = d.remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = d.remove(tmp)
		return err
	}
	if err := unix.Renameat(d.fd, tmp, d.fd, name); err != nil {
		_ = d.remove(tmp)
		return fmt.Errorf("rename %s/%s: %w", d.path, name, err)
	}
	return unix.Fsync(d.fd)
}

// names lists the entry names of d.
func (d *Dir) names() ([]string, error) {
	fd, err := unix.Openat(d.fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), d.path)
	defer func() { _ = f.Close() }()
	return f.Readdirnames(-1)
}

// lock takes an exclusive, non-blocking lock on d (one run at a time, the
// D11 preflight item "no other run").
func (d *Dir) lock() error {
	if err := unix.Flock(d.fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("another update run holds %s: %w", d.path, err)
	}
	return nil
}
