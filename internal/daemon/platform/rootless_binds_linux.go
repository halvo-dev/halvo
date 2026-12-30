//go:build linux

package platform

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime/cgroup"
)

// rootlessBinds is the rootlessMounts of this machine. The directories of
// halvod are private to root, so a rootless Docker cannot pass them to what it
// mounts. Every source is therefore bound to the same path below dir, which the
// group of Docker's user may pass but nobody may list; the modes of the data
// stay as they are. The mount itself is called bindName, so that none lies in another one.
//
// Docker is asked for the mounts of a container before each start, and its user
// may be hostile. So only sources below roots get a path, and only one that has
// its mount point already is mounted again: nobody but halvod can create those,
// and it does so when it creates a container.
type rootlessBinds struct {
	dir   string
	roots []string
	// process finds the running Docker.
	process func(context.Context) (*rootlessProcess, error)

	mu sync.Mutex
	// held counts the uses of a path that no container shows yet.
	held map[string]int
}

var _ rootlessMounts = (*rootlessBinds)(nil)

// path is where Docker finds source.
func (b *rootlessBinds) path(source string) (string, error) {
	if !filepath.IsAbs(source) || filepath.Clean(source) != source || source == "/" || beneathDir(source, b.dir) || slices.Contains(strings.Split(source, "/"), bindName) {
		return "", fmt.Errorf("rootless: %q cannot be given to Docker", source)
	}
	if !slices.ContainsFunc(b.roots, func(root string) bool { return source != root && beneathDir(source, root) }) {
		return "", fmt.Errorf("rootless: %q is not one of the directories that halvod gives to containers", source)
	}
	return b.dir + source + "/" + bindName, nil
}

// bindRoots are the directories with everything that containers get: the data
// of the servers, the install scripts, the account files of internal/daemon/
// accounts and the staged admin mounts.
func bindRoots(c config.Config) []string {
	return []string{c.ServersDir, filepath.Join(c.StateDir, "install-scripts"), filepath.Join(c.StateDir, "etc"), filepath.Join(c.StateDir, "machine-id"), c.MountStagingDir}
}

func beneathDir(path, dir string) bool { return path == dir || strings.HasPrefix(path, dir+"/") }

func (b *rootlessBinds) Stage(sources []string) ([]string, func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(sources) == 0 {
		return nil, func() {}, nil
	}
	p, err := b.process(context.Background())
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = p.Close() }()
	paths := make([]string, 0, len(sources))
	for _, source := range sources {
		path, err := b.path(source)
		if err == nil {
			err = b.bind(source, path, int(p.gid))
		}
		if err != nil {
			b.release(paths)
			return nil, nil, err
		}
		paths = append(paths, path)
		b.held[path]++
	}
	if err := visible(p, paths); err != nil {
		b.release(paths)
		return nil, nil, err
	}
	var once sync.Once
	return paths, func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.release(paths)
		})
	}, nil
}

func (b *rootlessBinds) release(paths []string) {
	for _, path := range paths {
		if b.held[path]--; b.held[path] <= 0 {
			delete(b.held, path)
		}
	}
}

// Source is the inverse of path.
func (b *rootlessBinds) Source(path string) (string, error) {
	source, ok := strings.CutSuffix(strings.TrimPrefix(path, b.dir), "/"+bindName)
	if want, err := b.path(source); !ok || err != nil || want != path {
		return "", fmt.Errorf("rootless: a container mounts %q, which halvod did not prepare", path)
	}
	return source, nil
}

func (b *rootlessBinds) Restore(paths []string) (func(), error) {
	sources := make([]string, 0, len(paths))
	for _, path := range paths {
		source, err := b.Source(path)
		if err != nil {
			return nil, err
		}
		if err := b.prepared(path); err != nil {
			return nil, err
		}
		sources = append(sources, source)
	}
	_, done, err := b.Stage(sources)
	return done, err
}

// prepared makes sure that path has the mount point that bind created for it.
func (b *rootlessBinds) prepared(path string) error {
	name, err := filepath.Rel(b.dir, path)
	if err != nil {
		return fmt.Errorf("rootless: %w", err)
	}
	dir, err := unix.Open(b.dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("rootless: open %s: %w", b.dir, err)
	}
	defer func() { _ = unix.Close(dir) }()
	fd, err := unix.Openat2(dir, name, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
	if err != nil {
		return fmt.Errorf("rootless: a container mounts %q, which halvod did not prepare: %w", path, err)
	}
	return unix.Close(fd)
}

// visible makes sure that Docker sees the mounts and not the empty directories
// below them.
func visible(p *rootlessProcess, paths []string) error {
	for _, path := range paths {
		if err := p.sees(path); err != nil {
			return err
		}
	}
	return nil
}

// bind mounts source at path unless it is there already. Links are followed
// nowhere: the daemon resolved its directories at the start.
func (b *rootlessBinds) bind(source, path string, group int) error {
	fd, err := unix.Openat2(unix.AT_FDCWD, source, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
	if err != nil {
		return fmt.Errorf("rootless: open %s: %w", source, err)
	}
	defer func() { _ = unix.Close(fd) }()
	var want, got unix.Stat_t
	if err := unix.Fstat(fd, &want); err != nil {
		return err
	}
	if want.Mode&unix.S_IFMT != unix.S_IFDIR && want.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("rootless: %s is neither a directory nor a file", source)
	}
	if unix.Lstat(path, &got) == nil {
		if got.Dev == want.Dev && got.Ino == want.Ino {
			return nil
		}
		// The source was replaced, for example by a reinstall.
		if err := b.unbind(path); err != nil {
			return err
		}
	}
	if err := b.point(path, want.Mode&unix.S_IFMT == unix.S_IFDIR, group); err != nil {
		return err
	}
	tree, err := unix.OpenTree(fd, "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_EMPTY_PATH)
	if err != nil {
		return fmt.Errorf("rootless: open_tree %s: %w", source, err)
	}
	defer func() { _ = unix.Close(tree) }()
	if err := unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV}); err != nil {
		return fmt.Errorf("rootless: mount_setattr %s: %w", source, err)
	}
	if err := unix.MoveMount(tree, "", unix.AT_FDCWD, path, unix.MOVE_MOUNT_F_EMPTY_PATH); err != nil {
		return fmt.Errorf("rootless: mount %s: %w", path, err)
	}
	return nil
}

// point creates the mount point and the directories above it, which group may
// pass.
func (b *rootlessBinds) point(path string, dir bool, group int) error {
	root, err := os.OpenRoot(b.dir)
	if err != nil {
		return fmt.Errorf("rootless: %w", err)
	}
	defer func() { _ = root.Close() }()
	name, err := filepath.Rel(b.dir, path)
	if err != nil {
		return fmt.Errorf("rootless: %w", err)
	}
	parent := name
	if !dir {
		parent = filepath.Dir(name)
	}
	if err := root.MkdirAll(parent, 0o710); err != nil {
		return fmt.Errorf("rootless: %w", err)
	}
	for ; ; parent = filepath.Dir(parent) {
		if err := root.Lchown(parent, 0, group); err != nil {
			return fmt.Errorf("rootless: %w", err)
		}
		if parent == "." {
			break
		}
	}
	if dir {
		return nil
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_RDONLY, 0o400)
	if err != nil {
		return fmt.Errorf("rootless: %w", err)
	}
	return f.Close()
}

// unbind removes a mount and its mount point. The mount point is removed only
// when it is empty, so nothing of the source can go with it.
func (b *rootlessBinds) unbind(path string) error {
	for {
		err := unix.Unmount(path, unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW)
		if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOENT) {
			break // no mount any more
		}
		if err != nil {
			return fmt.Errorf("rootless: unmount %s: %w", path, err)
		}
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() && info.Size() != 0 {
		return fmt.Errorf("rootless: %s is not a mount point of halvod", path)
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	// Up to the first directory that has another mount point in it.
	for dir := filepath.Dir(path); dir != b.dir && beneathDir(dir, b.dir) && os.Remove(dir) == nil; {
		dir = filepath.Dir(dir)
	}
	return nil
}

func (b *rootlessBinds) Sweep(inUse func() ([]string, error)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	used, err := inUse()
	if err != nil {
		return err
	}
	mounted, err := b.mounted()
	if err != nil {
		return err
	}
	points, err := b.points()
	if err != nil {
		return err
	}
	for _, path := range points {
		if !slices.Contains(mounted, path) {
			mounted = append(mounted, path)
		}
	}
	var errs []error
	for _, path := range mounted {
		if b.held[path] == 0 && !slices.Contains(used, path) {
			errs = append(errs, b.unbind(path))
		}
	}
	return errors.Join(errs...)
}

// mounted lists the mounts below dir, the innermost first.
func (b *rootlessBinds) mounted() ([]string, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	mounts, err := resources.ParseMountinfo(f)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range mounts {
		if strings.HasPrefix(m.MountPoint, b.dir+"/") {
			out = append(out, m.MountPoint)
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	slices.Reverse(out)
	return out, nil
}

// points lists the mount points below dir. After a restart of the machine they
// are there without a mount. What is mounted on one is not looked at.
func (b *rootlessBinds) points() ([]string, error) {
	var out []string
	err := filepath.WalkDir(b.dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() != bindName {
			return nil
		}
		out = append(out, path)
		if entry.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	return out, err
}

func (b *rootlessBinds) Lend(ctx context.Context, pid int, containerID string, fn func() error) error {
	p, err := b.process(ctx)
	if err != nil {
		return err
	}
	uid := p.uid
	_ = p.Close()
	return cgroup.Lend(ctx, pid, containerID, int(uid), fn)
}

// newRootlessBinds prepares dir, which only root may write to.
func newRootlessBinds(dir string, roots []string, process func(context.Context) (*rootlessProcess, error)) (*rootlessBinds, error) {
	if err := os.MkdirAll(dir, 0o710); err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err := unix.Lstat(dir, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Uid != 0 || st.Mode&0o7022 != 0 {
		return nil, fmt.Errorf("%s must be a directory that belongs to root and that no one else can write to", dir)
	}
	return &rootlessBinds{dir: dir, roots: roots, process: process, held: map[string]int{}}, nil
}
