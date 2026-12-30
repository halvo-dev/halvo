//go:build linux

package mounts

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/mounttarget"
	"golang.org/x/sys/unix"
)

// system holds the kernel side of a Stager.
type system struct {
	cfg Config
	// forbidden are the (dev, ino) pairs of the refused directories: a
	// root that is one of them under another name (a bind mount) is
	// refused as well.
	forbidden map[[2]uint64]bool
	// notStaging are the forbidden ones without the staging directory. That is
	// one of the daemon's own directories: no root may be it, but the staging
	// points go there, also when it is left from the last run of halvod.
	notStaging map[[2]uint64]bool
	// docker is the root directory of Docker's process, -1 if halvod is in its
	// mount namespace: there /etc, /run and the like of a container are not the
	// ones of the host.
	docker int
	// bound are the roots that are a mount point only for halvod, because the
	// container binds them, and a plain directory on the host.
	bound map[[2]uint64]bool
}

const (
	dirFlags      = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NOFOLLOW
	aclAccessName = "system.posix_acl_access"
	// statfs f_flags (ST_*), the read-back of the staging mount.
	stRdonly = 0x1
	stNosuid = 0x2
	stNodev  = 0x4
	stNoexec = 0x8
	// maxStacked bounds the unmount loop of one staging point.
	maxStacked = 8
)

// pseudoMounts are the system mount points whose filesystems (by st_dev)
// may not be crossed below a root, besides systemRoots (review L1).
var pseudoMounts = []string{"/dev/shm", "/dev/pts", "/dev/mqueue", "/dev/hugepages", "/sys/fs/cgroup", "/run/lock", "/run/user"}

func devIno(st *unix.Stat_t) [2]uint64 { return [2]uint64{st.Dev, st.Ino} }

func openSystem(cfg Config) (*system, error) {
	s := &system{cfg: cfg, forbidden: map[[2]uint64]bool{}, notStaging: map[[2]uint64]bool{}, bound: map[[2]uint64]bool{}, docker: -1}
	if cfg.DockerPID != 0 && len(cfg.Roots) > 0 {
		var err error
		if s.docker, err = openRootOf(cfg.DockerPID); err != nil {
			return nil, err
		}
	}
	for _, dir := range append(slices.Clone(systemRoots), cfg.Forbidden...) {
		for _, st := range s.identities(dir) {
			s.forbidden[devIno(&st)] = true
			if dir != cfg.StagingDir {
				s.notStaging[devIno(&st)] = true
			}
		}
	}
	for _, root := range cfg.Roots {
		if cfg.DockerPID != 0 {
			err := Receives(root, cfg.DockerPID)
			if err == nil {
				err = s.bindOfContainer(root)
			}
			if err != nil {
				return nil, fmt.Errorf("--mount-root %s: %w", root, err)
			}
		}
		fd, err := s.openRoot(root)
		if err == nil {
			err = s.inspect(fd)
			_ = unix.Close(fd)
		}
		if err != nil {
			return nil, fmt.Errorf("--mount-root %s: %w (it must be an existing directory without symlinks in its path)", root, err)
		}
	}
	if len(cfg.Roots) == 0 {
		// No mounts: no staging directory and no mount(2) at start (review
		// L5); leftovers of an earlier configuration are still reconciled.
		return s, nil
	}
	if err := os.MkdirAll(cfg.StagingDir, stagingDirectoryMode); err != nil {
		return nil, fmt.Errorf("mounts: staging directory: %w", err)
	}
	fi, err := os.Lstat(cfg.StagingDir)
	if err != nil || !fi.IsDir() {
		return nil, errors.New("mounts: staging directory is not a directory")
	}
	if err = os.Chmod(cfg.StagingDir, stagingDirectoryMode); err != nil {
		return nil, fmt.Errorf("mounts: staging directory: %w", err)
	}
	if cfg.DockerPID != 0 {
		if err = Shared(cfg.StagingDir, cfg.DockerPID); err != nil {
			err = fmt.Errorf("--mount-staging-dir %s: %w", cfg.StagingDir, err)
		}
	} else {
		err = s.privateStaging(cfg.StagingDir)
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

// bindOfContainer records root in s.bound if it is no mount point on the host.
// Without that every root on the disk of the state directory would look like a
// mount of a refused filesystem.
func (s *system) bindOfContainer(root string) error {
	fd, err := openIn(s.docker, root, unix.O_DIRECTORY|unix.O_NOFOLLOW, unix.RESOLVE_NO_SYMLINKS)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	mountPoint, err := isMountRoot(fd)
	if err != nil || mountPoint {
		return err
	}
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return err
	}
	s.bound[devIno(&st)] = true
	return nil
}

// isMountRoot reports whether the open directory is the root of its mount.
func isMountRoot(fd int) (bool, error) {
	var stx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, 0, &stx); err != nil {
		return false, err
	}
	if stx.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT == 0 {
		return false, errors.New("mounts: the kernel does not report mount roots")
	}
	return stx.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0, nil
}

// identities are the directory or file at path as halvod sees it and, in the
// Docker image, as the host does. What does not exist has none.
func (s *system) identities(path string) []unix.Stat_t {
	var out []unix.Stat_t
	if path == "" {
		return nil
	}
	var st unix.Stat_t
	if unix.Stat(path, &st) == nil {
		out = append(out, st)
	}
	if s.docker >= 0 {
		if fd, err := openIn(s.docker, path, 0, 0); err == nil {
			if unix.Fstat(fd, &st) == nil {
				out = append(out, st)
			}
			_ = unix.Close(fd)
		}
	}
	return out
}

// Shared checks that what halvod mounts below dir also appears below dir for the
// process pid in another mount namespace, and the other way round (SPEC-0017
// D14): both see the same directory there, on mounts of one peer group. It
// changes nothing.
func Shared(dir string, pid int) error {
	here, there, err := bothViews(dir, pid)
	if err != nil {
		return err
	}
	if here.Shared == "" || here.Shared != there.Shared {
		return ErrNotShared
	}
	return nil
}

// Receives checks only the one direction: what is mounted below dir for the
// process pid also appears below dir for halvod. The bind of a container has
// that with rslave and with rshared.
func Receives(dir string, pid int) error {
	here, there, err := bothViews(dir, pid)
	if errors.Is(err, ErrNotShared) {
		return ErrNotReceived
	}
	if err != nil {
		return err
	}
	if there.Shared == "" || (here.Shared != there.Shared && here.Master != there.Shared) {
		return ErrNotReceived
	}
	return nil
}

// bothViews returns the mounts dir is on for halvod and for the process pid. It
// is ErrNotShared if they are not the same directory.
func bothViews(dir string, pid int) (here, there fsMount, err error) {
	own, err := unix.Openat2(unix.AT_FDCWD, dir, &unix.OpenHow{Flags: dirFlags, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
	if errors.Is(err, unix.ENOENT) {
		return here, there, ErrNotShared
	}
	if err != nil {
		return here, there, fmt.Errorf("mounts: open: %w", err)
	}
	defer func() { _ = unix.Close(own) }()
	root, err := openRootOf(pid)
	if err != nil {
		return here, there, err
	}
	defer func() { _ = unix.Close(root) }()
	docker, err := openIn(root, dir, unix.O_DIRECTORY|unix.O_NOFOLLOW, unix.RESOLVE_NO_SYMLINKS)
	if errors.Is(err, unix.ENOENT) {
		return here, there, ErrNotShared
	}
	if err != nil {
		return here, there, fmt.Errorf("mounts: open on the host: %w", err)
	}
	defer func() { _ = unix.Close(docker) }()
	var a, b unix.Stat_t
	if err = errors.Join(unix.Fstat(own, &a), unix.Fstat(docker, &b)); err != nil {
		return here, there, fmt.Errorf("mounts: %w", err)
	}
	if devIno(&a) != devIno(&b) {
		return here, there, ErrNotShared
	}
	if here, err = mountIn("/proc/self/mountinfo", own, ""); err != nil {
		return here, there, err
	}
	there, err = mountIn(fmt.Sprintf("/proc/%d/mountinfo", pid), docker, "")
	return here, there, err
}

// openRootOf opens the root directory of a process. A path opened below it is
// the one of the mount namespace of the process.
func openRootOf(pid int) (int, error) {
	fd, err := unix.Open(fmt.Sprintf("/proc/%d/root", pid), unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("mounts: the root directory of Docker's process: %w", err)
	}
	return fd, nil
}

// openIn opens an absolute path below root for its identity only.
func openIn(root int, path string, flags, resolve uint64) (int, error) {
	path = strings.TrimPrefix(path, "/")
	if path == "" {
		path = "."
	}
	return unix.Openat2(root, path, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC | flags, Resolve: unix.RESOLVE_IN_ROOT | unix.RESOLVE_NO_MAGICLINKS | resolve})
}

// privateStaging makes the staging directory a private mount (a bind of
// itself unless it already is a mount root): staging points attached
// beneath it never propagate into other mount namespaces, and their
// unmount needs no propagation either (D31: rprivate).
//
// Staging points that are there before the bind are of a halvod in the Docker
// image, whose staging directory is shared with the host. The bind would cover
// them: nobody could unmount them any more, and their directories stayed busy. A
// server that still runs has its own copy of the mount.
func (s *system) privateStaging(dir string) error {
	var stx unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, dir, unix.AT_SYMLINK_NOFOLLOW, 0, &stx); err != nil {
		return fmt.Errorf("mounts: staging directory: %w", err)
	}
	if stx.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT == 0 {
		return errors.New("mounts: the kernel does not report mount roots (Linux 5.12 or newer is required for mounts)")
	}
	if stx.Attributes&unix.STATX_ATTR_MOUNT_ROOT == 0 {
		left, err := s.servers()
		if err != nil {
			return err
		}
		for _, id := range left {
			if err = s.release(id); err != nil {
				s.cfg.Logger.Warn("stale staging mounts not released", "server_id", id, "error", err.Error())
			}
		}
		if err := unix.Mount(dir, dir, "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("mounts: staging bind: %w", err)
		}
	}
	if err := unix.Mount("", dir, "", unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("mounts: staging propagation: %w", err)
	}
	return nil
}

// openRoot opens a --mount-root and refuses a refused directory by identity.
func (s *system) openRoot(path string) (int, error) { return openDir(path, s.forbidden) }

// openStaging opens the staging directory.
func (s *system) openStaging() (int, error) { return openDir(s.cfg.StagingDir, s.notStaging) }

// openDir opens a directory without following any symlink, if it is none of
// the refused ones under another name.
func openDir(path string, refused map[[2]uint64]bool) (int, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{Flags: dirFlags, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
	if err != nil {
		return -1, err
	}
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil || refused[devIno(&st)] {
		_ = unix.Close(fd)
		if err == nil {
			err = errors.New("refused directory")
		}
		return -1, err
	}
	return fd, nil
}

// openBeneath opens one directory component beneath dirfd (D16: no
// symlink, no "..", no magic link; the fd chain is the only resolution).
func openBeneath(dirfd int, name string) (int, error) {
	return unix.Openat2(dirfd, name, &unix.OpenHow{Flags: dirFlags, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
}

// inspect is the filesystem rule for every directory of the walk (the
// root, each parent and the source): not a refused directory under another
// name (a bind of /etc below a root), not on a pseudo filesystem (/proc,
// /sys, cgroup, devpts, debugfs, ...), and not a mount point of a refused
// filesystem (a bind or mount of /dev, /dev/shm, /run, /proc, /sys, the
// servers, backups or state directory or Docker's data root placed below a
// root, review L1).
func (s *system) inspect(fd int) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if s.forbidden[devIno(&st)] {
		return errors.New("mounts: path crosses a refused directory")
	}
	var sf unix.Statfs_t
	if err := unix.Fstatfs(fd, &sf); err != nil {
		return err
	}
	if pseudoFilesystem(int64(sf.Type)) { //nolint:gosec,unconvert,nolintlint // f_type is a magic number
		return fmt.Errorf("mounts: path crosses a pseudo filesystem (0x%x)", sf.Type)
	}
	mountPoint, err := isMountRoot(fd)
	if err != nil {
		return err
	}
	if mountPoint && !s.bound[devIno(&st)] && s.refusedDevs()[st.Dev] {
		return errors.New("mounts: path crosses a mount of a refused filesystem")
	}
	return nil
}

// refusedDevs are the st_dev values of the system and Halvo filesystems a
// mount point below a root must not belong to.
func (s *system) refusedDevs() map[uint64]bool {
	out := map[uint64]bool{}
	for _, dir := range slices.Concat(systemRoots, pseudoMounts, s.cfg.Forbidden, s.cfg.SharedFS) {
		for _, st := range s.identities(dir) {
			out[st.Dev] = true
		}
	}
	return out
}

// check is the parent rule of D16 and D33 for one opened directory:
// inspect, an allowed owner (root or an --mount-owner-uid) and not
// container-writable.
func (s *system) check(fd int) error {
	if err := s.inspect(fd); err != nil {
		return err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if !ownerAllowed(st.Uid, s.cfg.Owners) {
		return errors.New("mounts: directory owned by neither root nor an --mount-owner-uid")
	}
	f := Facts{UID: st.Uid, GID: st.Gid, Mode: fs.FileMode(st.Mode & 0o7777)}
	buf := make([]byte, maxACLBytes)
	n, err := unix.Fgetxattr(fd, aclAccessName, buf)
	switch {
	case err == nil:
		f.ACL = buf[:n]
	case errors.Is(err, unix.ENODATA), errors.Is(err, unix.EOPNOTSUPP):
	default:
		return fmt.Errorf("mounts: read ACL: %w", err)
	}
	return containerWritable(f, s.cfg.Container)
}

// shares reports whether the source fd is on the filesystem of
// --servers-dir, --backups-dir, --state-dir or Docker's data root (D34).
// Besides st_dev it compares the superblock (mountinfo major:minor, which
// btrfs shares across subvolumes), the backing device and the ZFS pool
// (review L4). Anything that cannot be determined counts as shared.
func (s *system) shares(fd int, dev uint64) bool {
	source, err := mountOf(fd, "")
	if err != nil {
		return true
	}
	for _, dir := range s.cfg.SharedFS {
		if dir == "" {
			continue
		}
		if slices.ContainsFunc(s.identities(dir), func(st unix.Stat_t) bool { return st.Dev == dev }) {
			return true
		}
		shared, err := mountOf(unix.AT_FDCWD, dir)
		if err != nil || sameFilesystem(source, shared) {
			return true
		}
	}
	return false
}

// mountOf returns the mountinfo entry of the mount holding dirfd/path.
func mountOf(dirfd int, path string) (fsMount, error) {
	return mountIn("/proc/self/mountinfo", dirfd, path)
}

// mountIn is mountOf with the mount table of the namespace the mount is in.
func mountIn(table string, dirfd int, path string) (fsMount, error) {
	flags := 0
	if path == "" {
		flags = unix.AT_EMPTY_PATH
	}
	var stx unix.Statx_t
	if err := unix.Statx(dirfd, path, flags, unix.STATX_MNT_ID, &stx); err != nil {
		return fsMount{}, err
	}
	if stx.Mask&unix.STATX_MNT_ID == 0 {
		return fsMount{}, errors.New("mounts: the kernel does not report mount IDs")
	}
	f, err := os.Open(table) //nolint:gosec // a mountinfo file of /proc
	if err != nil {
		return fsMount{}, err
	}
	defer func() { _ = f.Close() }()
	return findMount(f, stx.Mnt_id)
}

// stage resolves root/rel (one openat2 per component from the root fd),
// checks every directory from the root to the source's parent, and mounts
// the opened source fd itself at <staging>/<server>/<mount> (D31): no
// second path resolution happens between the checks and the mount.
func (s *system) stage(serverID, mountID, root string, rel []string, readOnly bool) (string, error) {
	if !ids.Valid(ids.Server, serverID) || !ids.Valid(ids.Mount, mountID) {
		return "", errors.New("mounts: invalid ID")
	}
	cur, err := s.openRoot(root)
	if err != nil {
		return "", fmt.Errorf("mounts: open root: %w", err)
	}
	defer func() { _ = unix.Close(cur) }()
	if err = s.inspect(cur); err != nil {
		return "", err
	}
	for _, segment := range rel {
		if err = s.check(cur); err != nil {
			return "", err
		}
		next, err := openBeneath(cur, segment)
		if err != nil {
			return "", fmt.Errorf("mounts: resolve source: %w", err)
		}
		_ = unix.Close(cur)
		cur = next
	}
	var source unix.Stat_t
	if err = unix.Fstat(cur, &source); err != nil {
		return "", err
	}
	if s.forbidden[devIno(&source)] {
		return "", errors.New("mounts: source is a refused directory")
	}
	if err = s.inspect(cur); err != nil {
		return "", err
	}
	if !readOnly && s.shares(cur, source.Dev) {
		return "", errShares
	}
	tree, err := unix.OpenTree(cur, "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_EMPTY_PATH)
	if err != nil {
		return "", fmt.Errorf("mounts: open_tree: %w", err)
	}
	defer func() { _ = unix.Close(tree) }()
	attr, want := uint64(unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NODEV), int64(stNosuid|stNodev)
	if readOnly {
		attr, want = attr|unix.MOUNT_ATTR_RDONLY, want|stRdonly
	} else {
		attr, want = attr|unix.MOUNT_ATTR_NOEXEC, want|stNoexec
	}
	if err = unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH, &unix.MountAttr{Attr_set: attr, Propagation: unix.MS_PRIVATE}); err != nil {
		return "", fmt.Errorf("mounts: mount_setattr: %w", err)
	}
	staging, err := s.openStaging()
	if err != nil {
		return "", fmt.Errorf("mounts: staging directory: %w", err)
	}
	defer func() { _ = unix.Close(staging) }()
	if err = unix.Mkdirat(staging, serverID, stagingDirectoryMode); err != nil && !errors.Is(err, unix.EEXIST) {
		return "", fmt.Errorf("mounts: staging directory: %w", err)
	}
	server, err := openBeneath(staging, serverID)
	if err != nil {
		return "", fmt.Errorf("mounts: staging directory: %w", err)
	}
	defer func() { _ = unix.Close(server) }()
	if err = unix.Mkdirat(server, mountID, stagingDirectoryMode); err != nil {
		return "", fmt.Errorf("mounts: staging point: %w", err)
	}
	if err = unix.MoveMount(tree, "", server, mountID, unix.MOVE_MOUNT_F_EMPTY_PATH); err != nil {
		_ = unix.Unlinkat(server, mountID, unix.AT_REMOVEDIR)
		return "", fmt.Errorf("mounts: move_mount: %w", err)
	}
	path := filepath.Join(s.cfg.StagingDir, serverID, mountID)
	if err = verify(server, mountID, &source, want); err != nil {
		_ = unix.Unmount(path, unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW)
		_ = unix.Unlinkat(server, mountID, unix.AT_REMOVEDIR)
		return "", err
	}
	return path, nil
}

// verify reads the staging point back: it is the source directory and
// carries the flags (statfs f_flags).
func verify(server int, mountID string, source *unix.Stat_t, want int64) error {
	fd, err := openBeneath(server, mountID)
	if err != nil {
		return fmt.Errorf("mounts: staging read-back: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	var sf unix.Statfs_t
	if err = unix.Fstat(fd, &st); err != nil {
		return err
	}
	if err = unix.Fstatfs(fd, &sf); err != nil {
		return err
	}
	if st.Dev != source.Dev || st.Ino != source.Ino || sf.Flags&want != want {
		return errors.New("mounts: staging point does not match the source or its flags")
	}
	return nil
}

// release unmounts and removes <staging>/<server> (paths are fine here:
// the staging tree is root 0700 and holds only daemon-made entries).
func (s *system) release(serverID string) error {
	dir := filepath.Join(s.cfg.StagingDir, serverID)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("mounts: release: %w", err)
	}
	var errs []error
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		for range maxStacked {
			if err := unix.Unmount(p, unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW); err != nil {
				if !errors.Is(err, unix.EINVAL) {
					errs = append(errs, fmt.Errorf("mounts: unmount staging point: %w", err))
				}
				break
			}
		}
		if err := os.Remove(p); err != nil {
			errs = append(errs, fmt.Errorf("mounts: remove staging point: %w", err))
		}
	}
	if err := os.Remove(dir); err != nil && len(errs) == 0 {
		errs = append(errs, fmt.Errorf("mounts: remove staging directory: %w", err))
	}
	return errors.Join(errs...)
}

// verifyIn returns the mount IDs whose target in the container's root (rootDir =
// /proc/<pid>/root) is not the staged source (dev/ino): dockerd in another
// mount namespace binds the empty staging directory instead of the staging
// mount (review L6).
func (s *system) verifyIn(serverID, rootDir string, binds []runtime.Mount) []string {
	root, err := unix.Open(rootDir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err == nil {
		defer func() { _ = unix.Close(root) }()
	}
	var bad []string
	for _, b := range binds {
		mountID := filepath.Base(b.Source)
		if err != nil || b.Source != filepath.Join(s.cfg.StagingDir, serverID, mountID) || !mounttarget.Valid(b.Target) || !s.sameInode(root, serverID, mountID, b.Target) {
			bad = append(bad, mountID)
		}
	}
	return bad
}

func (s *system) sameInode(root int, serverID, mountID, target string) bool {
	staged, err := s.openStaged(serverID, mountID)
	if err != nil {
		return false
	}
	defer func() { _ = unix.Close(staged) }()
	// The symlinks of the image are already resolved in the target. One that is
	// here now is somebody else's.
	seen, err := unix.Openat2(root, target[1:], &unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_IN_ROOT | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
	if err != nil {
		return false
	}
	defer func() { _ = unix.Close(seen) }()
	var a, b unix.Stat_t
	return unix.Fstat(staged, &a) == nil && unix.Fstat(seen, &b) == nil && a.Dev == b.Dev && a.Ino == b.Ino
}

// openStaged opens <staging>/<server>/<mount> without following links.
func (s *system) openStaged(serverID, mountID string) (int, error) {
	if !ids.Valid(ids.Server, serverID) || !ids.Valid(ids.Mount, mountID) {
		return -1, errors.New("mounts: invalid ID")
	}
	staging, err := s.openStaging()
	if err != nil {
		return -1, err
	}
	defer func() { _ = unix.Close(staging) }()
	server, err := openBeneath(staging, serverID)
	if err != nil {
		return -1, err
	}
	defer func() { _ = unix.Close(server) }()
	return openBeneath(server, mountID)
}

// servers lists the server IDs that have a staging directory.
func (s *system) servers() ([]string, error) {
	entries, err := os.ReadDir(s.cfg.StagingDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("mounts: staging directory: %w", err)
	}
	var out []string
	for _, e := range entries {
		if ids.Valid(ids.Server, e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// SameMountNamespace reports whether halvod runs in PID 1's mount
// namespace, so dockerd sees the staging mounts (D38).
func SameMountNamespace() (bool, error) {
	self, err := os.Readlink("/proc/self/ns/mnt")
	if err != nil {
		return false, err
	}
	pid1, err := os.Readlink("/proc/1/ns/mnt")
	if err != nil {
		return false, err
	}
	return self == pid1, nil
}
