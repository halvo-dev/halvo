//go:build linux

package cgroup

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/shared/backoff"
)

const (
	// maxNames bounds the names that a round reads ahead. It reads the next ones
	// when it is through with them.
	maxNames = 1 << 17
	// retryPause is the pause before another round: a process that was created
	// since the last look moves in the next one.
	retryPause = 5 * time.Millisecond
	// listBatch is the number of entries between two looks at the context.
	listBatch = 128

	dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
)

// Seal brings the cgroup of a container into the state that Sealed describes:
// the cgroup and every file in it belong to root, and all processes of the
// container are in it, with no cgroups below it and a limit of 0 for them. pid
// is a process of the container. A container that has ended is no error. ctx
// bounds the work; a call that it ends returns ErrOccupied, and what the call
// has moved and removed until then is done.
//
// Everything below the container's cgroup is opened relative to a directory
// that is open already.
func Seal(ctx context.Context, pid int, containerID string) error {
	return with(pid, containerID, func(c *container) error { return c.seal(ctx) })
}

// Own is Seal without the removal, which can take long. It returns ErrOccupied
// if there is something to remove.
func Own(ctx context.Context, pid int, containerID string) error {
	return with(pid, containerID, func(c *container) error { return c.own(ctx) })
}

func with(pid int, containerID string, do func(*container) error) error {
	c, err := open(pid, containerID)
	if err != nil || c == nil {
		return err
	}
	defer c.close()
	return ignoreGone(do(c)) // gone: the container ended in between
}

// Sealed reports whether the cgroup of a container is as Seal leaves it. It
// changes nothing. A container that has ended is sealed.
func Sealed(ctx context.Context, pid int, containerID string) (sealed bool, err error) {
	sealed = true
	err = with(pid, containerID, func(c *container) error {
		foreign, children, err := list(ctx, c.dir)
		if err != nil {
			return err
		}
		limit, err := read(c.dir, "cgroup.max.descendants")
		if err != nil {
			return err
		}
		handed, err := read(c.dir, "cgroup.subtree_control")
		if err != nil {
			return err
		}
		sealed = len(foreign) == 0 && !children && limit == "0" && handed == ""
		return nil
	})
	return sealed && err == nil, err
}

// container is the open cgroup of a container.
type container struct {
	id    string
	path  string
	dir   int
	names int // maxNames; tests set less
}

// open finds the cgroup of the container that pid belongs to; nil if the
// process is gone. A PID that belongs to another process by now is ErrPath:
// the directory carries the container's ID.
func open(pid int, containerID string) (*container, error) {
	path, err := Path(pid, containerID)
	if gone(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	fd, err := unix.Open(path, dirFlags, 0)
	if gone(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cgroup: open the cgroup of the container: %w", err)
	}
	var st unix.Statfs_t
	if err := unix.Fstatfs(fd, &st); err != nil || st.Type != unix.CGROUP2_SUPER_MAGIC {
		_ = unix.Close(fd)
		return nil, errors.Join(ErrUnsupported, err)
	}
	return &container{id: containerID, path: path, dir: fd, names: maxNames}, nil
}

func (c *container) close() { _ = unix.Close(c.dir) }

// own does what needs no removal.
func (c *container) own(ctx context.Context) error {
	// The limit comes before the look at the directory: after it the number of
	// cgroups below only falls, and a directory without any stays that way.
	if err := write(c.dir, "cgroup.max.descendants", "0"); err != nil {
		return err
	}
	// These do not wait for the look, which ctx can end.
	if err := chown(c.dir, controls); err != nil {
		return err
	}
	foreign, children, err := list(ctx, c.dir)
	if err != nil {
		return err
	}
	if err := chown(c.dir, foreign); err != nil {
		return err
	}
	if children {
		return ErrOccupied
	}
	return dropControllers(c.dir)
}

func (c *container) seal(ctx context.Context) error {
	err := c.own(ctx)
	for errors.Is(err, ErrOccupied) {
		if err := c.clear(ctx); ignoreGone(err) != nil && ctx.Err() == nil {
			return err
		}
		if err = c.own(ctx); errors.Is(err, ErrOccupied) && (ctx.Err() != nil || !backoff.Wait(ctx, retryPause)) {
			return errors.Join(err, ctx.Err())
		}
	}
	return err
}

// clear is one round over all cgroups below the container's, from the bottom
// up: their processes move to one cgroup that takes them, and a cgroup without
// processes goes as soon as there is none below it. One that stays does not
// hold up the others.
//
// A round that ctx ends leaves less for the next one if it got to the end of a
// branch: a cgroup goes after the ones below it, and every round begins at the
// top. The callers allow far more time than the way down takes.
//
// A cgroup that hands controllers to its children takes no processes, and it
// can only stop after its children have. If the container's own is one, the
// processes go to a cgroup for the time being: then only the container's has to
// stop, at the end, and the next round moves them there.
//
// The round has one directory of the branch open at a time. ".." is the one it
// came from: the kernel does not move a cgroup.
func (c *container) clear(ctx context.Context) error {
	r := round{c: c}
	defer func() { _ = r.target.Close() }() // nil is fine
	if err := r.gather(); err != nil {
		return err
	}
	dir, err := unix.Openat(c.dir, ".", dirFlags, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(dir) }()
	if err := r.enter(ctx, dir, ""); err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		name, err := r.next(ctx, dir)
		if err != nil {
			return err
		}
		if name != "" {
			child, err := unix.Openat(dir, name, dirFlags, 0)
			if errors.Is(err, unix.ENOENT) {
				continue // removed in between
			}
			if err != nil {
				return err
			}
			_ = unix.Close(dir)
			dir = child
			if err := r.enter(ctx, dir, name); err != nil {
				return err
			}
			continue
		}
		l := r.leave()
		if l.name == "" {
			return ignoreBusy(dropControllers(dir))
		}
		parent, err := unix.Openat(dir, "..", dirFlags, 0)
		if err != nil {
			return err
		}
		_ = unix.Close(dir)
		dir = parent
		removed, err := remove(dir, l.name)
		if err != nil {
			return err
		}
		if !removed {
			r.stays(l.name)
		}
	}
}

// round is the state of clear.
type round struct {
	c *container
	// way are the cgroups from the container's down to the open one.
	way   []level
	names int // read ahead in way
	// target is cgroup.procs of the cgroup that takes the processes.
	target *os.File
	// own is the name of the cgroup for the time being, "" without one.
	own string
}

type level struct {
	name string // "" for the container's own
	// left are cgroups below that the round has not been in; names is their
	// number when they were read, and more is set if there can be others.
	left  []string
	names int
	more  bool
	// stay are the cgroups below that the round leaves. Each of them has a
	// process, so their number is bounded.
	stay map[string]bool
}

// take makes a cgroup the target unless it hands controllers on.
func (r *round) take(dir int) error {
	handed, err := read(dir, "cgroup.subtree_control")
	if err != nil || handed != "" {
		return ignoreGone(err)
	}
	f, err := openFile(dir, "cgroup.procs", unix.O_WRONLY)
	if err != nil {
		return ignoreGone(err)
	}
	r.target = f
	return nil
}

// gather makes the cgroup for the time being if there has to be one. It is the
// only one that is added while the limit is up: own has run, and the depth of 1
// is set first. If the host has no room for it, the round takes the first
// cgroup it finds.
func (r *round) gather() error {
	dir := r.c.dir
	handed, err := read(dir, "cgroup.subtree_control")
	if err != nil || handed == "" {
		return err
	}
	if err := write(dir, "cgroup.max.depth", "1"); err != nil {
		return err
	}
	if err := write(dir, "cgroup.max.descendants", "max"); err != nil {
		return err
	}
	if name := "halvo-" + rand.Text(); unix.Mkdirat(dir, name, 0o755) == nil {
		r.own = name
		err = r.takeOwn()
	}
	return errors.Join(err, write(dir, "cgroup.max.descendants", "0"))
}

func (r *round) takeOwn() error {
	dir, err := unix.Openat(r.c.dir, r.own, dirFlags, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(dir) }()
	// Next to threaded cgroups it has to be one.
	if kind, err := read(dir, "cgroup.type"); err != nil {
		return err
	} else if kind == "domain invalid" {
		if err := write(dir, "cgroup.type", "threaded"); err != nil {
			return err
		}
	}
	return r.take(dir)
}

// next is a cgroup below dir, the open one, that the round has not been in, ""
// if there is none.
func (r *round) next(ctx context.Context, dir int) (string, error) {
	l := &r.way[len(r.way)-1]
	if len(l.left) == 0 && l.more {
		r.names -= l.names
		left, more, err := prune(ctx, dir, l.stay, max(1, (r.c.names-r.names)/2))
		if ignoreGone(err) != nil {
			return "", err
		}
		l.left, l.names, l.more = left, len(left), more
		r.names += l.names
	}
	if len(l.left) == 0 {
		return "", nil
	}
	name := l.left[0]
	l.left = l.left[1:]
	return name, nil
}

// stays notes a cgroup below the open one that could not be removed.
func (r *round) stays(name string) {
	l := &r.way[len(r.way)-1]
	if l.stay == nil {
		l.stay = map[string]bool{}
	}
	l.stay[name] = true
}

// enter begins with a cgroup, before the ones below it.
func (r *round) enter(ctx context.Context, dir int, name string) error {
	if name != "" {
		if err := chown(dir, controls); err != nil {
			return err
		}
		if r.target != nil {
			if err := r.c.collect(ctx, dir, r.target); err != nil {
				return err
			}
		}
	}
	if r.target == nil {
		if err := r.take(dir); err != nil {
			return err
		}
	}
	r.way = append(r.way, level{name: name, more: true})
	if name == "" && r.own != "" {
		r.stays(r.own)
	}
	return nil
}

// leave ends with a cgroup, after the ones below it.
func (r *round) leave() level {
	l := r.way[len(r.way)-1]
	r.way = r.way[:len(r.way)-1]
	r.names -= l.names
	return l
}

// prune removes the cgroups in dir that nothing keeps, but not the ones in skip,
// until it has the names of limit others; more is set then.
func prune(ctx context.Context, dir int, skip map[string]bool, limit int) (left []string, more bool, err error) {
	f, err := openFile(dir, ".", unix.O_DIRECTORY)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	for {
		entries, err := f.ReadDir(listBatch)
		for _, e := range entries {
			if !e.IsDir() || skip[e.Name()] {
				continue
			}
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			if removed, err := remove(dir, e.Name()); err != nil {
				return nil, false, err
			} else if removed {
				continue
			}
			if left = append(left, e.Name()); len(left) == limit {
				return left, true, nil
			}
		}
		if errors.Is(err, io.EOF) {
			return left, false, nil
		}
		if err != nil {
			return nil, false, err
		}
	}
}

// remove removes a cgroup without processes and without others below it.
func remove(parent int, name string) (bool, error) {
	err := unix.Unlinkat(parent, name, unix.AT_REMOVEDIR)
	return err == nil || gone(err), ignoreBusy(err)
}

// collect moves the processes of dir to the cgroup of target. A threaded cgroup
// has threads instead; the process of a thread moves as a whole.
func (c *container) collect(ctx context.Context, dir int, target *os.File) error {
	threaded, err := c.move(ctx, dir, "cgroup.procs", target)
	if threaded && err == nil {
		_, err = c.move(ctx, dir, "cgroup.threads", target)
	}
	return ignoreGone(err)
}

func (c *container) move(ctx context.Context, dir int, list string, target *os.File) (threaded bool, err error) {
	f, err := openFile(dir, list, unix.O_RDONLY)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	s := bufio.NewScanner(f)
	for s.Scan() {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		id, err := strconv.Atoi(s.Text())
		if err != nil || id <= 0 {
			continue // 0 is a process outside this PID namespace, and would mean this one
		}
		// The number can be another process by now.
		if path, err := Path(id, c.id); err != nil || path != c.path {
			continue
		}
		if _, err := target.WriteString(strconv.Itoa(id)); ignoreBusy(err) != nil {
			return false, err
		}
	}
	if errors.Is(s.Err(), unix.EOPNOTSUPP) {
		return true, nil
	}
	return false, s.Err()
}

// controls are a cgroup and its core files, which belong to root on every level.
var controls = []string{".", "cgroup.procs", "cgroup.threads", "cgroup.subtree_control", "cgroup.type"}

func chown(dir int, names []string) error {
	for _, name := range names {
		if err := unix.Fchownat(dir, name, 0, 0, unix.AT_SYMLINK_NOFOLLOW); ignoreGone(err) != nil {
			return err
		}
	}
	return nil
}

// list returns the names in a cgroup, "." and files, that do not belong to
// root, and whether there are cgroups below it. If ctx ends, it stops at the
// latest a batch after it has seen one of those; only they make a directory
// long.
func list(ctx context.Context, dir int) (foreign []string, children bool, err error) {
	var st unix.Stat_t
	if err := unix.Fstat(dir, &st); err != nil {
		return nil, false, err
	}
	if st.Uid != 0 || st.Gid != 0 {
		foreign = append(foreign, ".")
	}
	f, err := openFile(dir, ".", unix.O_DIRECTORY)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	for {
		entries, err := f.ReadDir(listBatch)
		for _, e := range entries {
			if e.IsDir() {
				children = true
				continue
			}
			if err := unix.Fstatat(dir, e.Name(), &st, unix.AT_SYMLINK_NOFOLLOW); errors.Is(err, unix.ENOENT) {
				continue
			} else if err != nil {
				return nil, false, err
			}
			if st.Uid != 0 || st.Gid != 0 {
				foreign = append(foreign, e.Name())
			}
		}
		if errors.Is(err, io.EOF) || err == nil && children && ctx.Err() != nil {
			return foreign, children, nil
		}
		if err != nil {
			return nil, false, err
		}
	}
}

// dropControllers stops a cgroup from handing controllers to its children.
func dropControllers(dir int) error {
	enabled, err := read(dir, "cgroup.subtree_control")
	if err != nil {
		return ignoreGone(err)
	}
	if enabled == "" {
		return nil
	}
	// All in one write: the kernel waits for its last change every time.
	return write(dir, "cgroup.subtree_control", "-"+strings.Join(strings.Fields(enabled), " -"))
}

func openFile(dir int, name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(dir, name, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("cgroup: open %s: %w", name, err)
	}
	return os.NewFile(uintptr(fd), name), nil
}

func read(dir int, name string) (string, error) {
	f, err := openFile(dir, name, unix.O_RDONLY)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	return strings.TrimSpace(string(b)), err
}

func write(dir int, name, value string) error {
	f, err := openFile(dir, name, unix.O_WRONLY)
	if err != nil {
		return err
	}
	_, err = f.WriteString(value)
	return errors.Join(err, f.Close())
}

// gone reports a process or a cgroup that does not exist any more.
func gone(err error) bool {
	return errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ESRCH) || errors.Is(err, unix.ENODEV)
}

func ignoreGone(err error) error {
	if gone(err) {
		return nil
	}
	return err
}

// ignoreBusy drops what another round can bring to an end: EOPNOTSUPP is a
// cgroup that takes no processes, because of its place among threaded ones.
func ignoreBusy(err error) error {
	if errors.Is(err, unix.EBUSY) || errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EOPNOTSUPP) {
		return nil
	}
	return ignoreGone(err)
}

// limits are the files that a change of the resources of a container writes.
var limits = []string{
	"cpu.idle", "cpu.max", "cpu.max.burst", "cpu.weight", "cpuset.cpus", "cpuset.mems",
	"io.bfq.weight", "io.max", "io.weight", "memory.high", "memory.low", "memory.max", "memory.swap.max", "pids.max",
}

// Lend gives the limits of a container's cgroup to uid while fn runs. A
// rootless Docker can change them only then. The cgroup itself and its core
// files stay with root.
func Lend(ctx context.Context, pid int, containerID string, uid int, fn func() error) (err error) {
	c, err := open(pid, containerID)
	if err != nil {
		return err
	}
	if c == nil {
		return fn() // the container has ended; Docker says so
	}
	defer c.close()
	defer func() { err = errors.Join(err, ignoreGone(chown(c.dir, limits))) }()
	for _, name := range limits {
		if err := unix.Fchownat(c.dir, name, uid, -1, unix.AT_SYMLINK_NOFOLLOW); ignoreGone(err) != nil {
			return fmt.Errorf("cgroup: lend %s: %w", name, err)
		}
	}
	return errors.Join(fn(), ctx.Err())
}
