package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"
)

const (
	// maxLayerDepth bounds the nesting of a layer, one open directory each. A
	// deeper one has no size.
	maxLayerDepth = 512
	// maxLayerLinks bounds the files with several names that a measurement
	// remembers; beyond it every name counts.
	maxLayerLinks = 1 << 20
	// minEntryBytes and maxEntryBytes are the limits of entryBytes.
	minEntryBytes = 512
	maxEntryBytes = 64 << 10
)

// LayerBytes is the disk space of what a container wrote outside its mounts:
// its own layer, and the three files that Docker keeps next to the layer and
// mounts over /etc, writable like the root filesystem. No quota covers those
// three, and Docker's own layer size leaves them out.
//
// What a container writes to a file that it has deleted and keeps open is
// missing, without any limit: such a file has no name to be found by. A file
// that is moved during the measurement can be missing, too.
func (r *Runtime) LayerBytes(ctx context.Context, id string) (uint64, error) {
	res, err := r.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return 0, err
	}
	total, err := r.layerSize(ctx, res.Container)
	if err != nil {
		return 0, err
	}
	for _, path := range []string{res.Container.HostnamePath, res.Container.HostsPath, res.Container.ResolvConfPath} {
		if path == "" {
			continue
		}
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err == nil {
			total += diskBytes(&st)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return 0, &os.PathError{Op: "lstat", Path: path, Err: err}
		}
	}
	return total, nil
}

// layerSize measures the layer of an overlay2 container itself. Docker does
// that by comparing file trees where the kernel redirects directories in
// overlays, and then has no answer for a layer that is full (it cannot create
// a mount point in it) or whose directories come and go. Every other storage
// has no directory to look at, or not one on this machine; there Docker adds
// up the blocks, and an empty file counts nothing.
func (r *Runtime) layerSize(ctx context.Context, c container.InspectResponse) (uint64, error) {
	if c.GraphDriver != nil && c.GraphDriver.Name == quotaDriver && c.GraphDriver.Data["UpperDir"] != "" {
		size, err := diskUsage(ctx, c.GraphDriver.Data["UpperDir"], maxLayerDepth, maxLayerLinks)
		if !errors.Is(err, fs.ErrNotExist) {
			return size, err
		}
	}
	res, err := r.client.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{Size: true})
	if err != nil {
		return 0, err
	}
	size := res.Container.SizeRw
	if size == nil || *size < 0 {
		return 0, fmt.Errorf("docker: no layer size for container %s", c.ID)
	}
	return uint64(*size), nil
}

func diskBytes(st *unix.Stat_t) uint64 {
	return uint64(max(st.Blocks, 0)) * 512
}

// entryBytes is what an entry counts at least on a filesystem with this many
// blocks and inodes. Even an empty file takes an inode, and ext4 has a fixed
// number of them, one for 16 KiB unless it was created with another ratio. So
// an entry counts at least the space per inode: a layer within its limit has no
// larger share of the inodes than of the space. The upper limit is for a
// filesystem with very few inodes, where a package has to fit all the same.
func entryBytes(blocks, blockSize, inodes uint64) uint64 {
	if inodes == 0 { // no fixed number
		return minEntryBytes
	}
	return min(max(blocks*blockSize/inodes, minEntryBytes), maxEntryBytes)
}

// diskUsage adds up the space that everything under dir takes. It only reads,
// follows no link, and passes over what disappears meanwhile: the container
// goes on writing. The error for a dir that does not exist is fs.ErrNotExist.
func diskUsage(ctx context.Context, dir string, depth, links int) (uint64, error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	d := os.NewFile(uintptr(fd), dir)
	var st unix.Statfs_t
	if err := unix.Fstatfs(fd, &st); err != nil {
		_ = d.Close()
		return 0, &os.PathError{Op: "statfs", Path: dir, Err: err}
	}
	u := usage{least: entryBytes(st.Blocks, uint64(max(st.Bsize, 0)), st.Files), links: links, seen: map[uint64]struct{}{}}
	err = u.add(ctx, d, depth)
	return u.bytes, err
}

type usage struct {
	bytes uint64
	least uint64 // of an entry
	links int
	seen  map[uint64]struct{} // inodes with several names, all on one filesystem
}

// add takes over dir and adds what is in it, down to depth levels.
func (u *usage) add(ctx context.Context, dir *os.File, depth int) error {
	defer func() { _ = dir.Close() }()
	if depth == 0 {
		return errors.New("docker: the layer is nested too deeply to be measured")
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		names, err := dir.Readdirnames(256)
		for _, name := range names {
			if err := u.entry(ctx, int(dir.Fd()), name, depth); err != nil {
				return err
			}
		}
		if err == io.EOF || errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (u *usage) entry(ctx context.Context, dir int, name string, depth int) error {
	var st unix.Stat_t
	if err := unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return gone(err)
	}
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		u.count(&st)
		fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return gone(err)
		}
		return u.add(ctx, os.NewFile(uintptr(fd), name), depth-1)
	}
	if st.Nlink > 1 {
		if _, ok := u.seen[st.Ino]; ok {
			return nil
		}
		if len(u.seen) < u.links {
			u.seen[st.Ino] = struct{}{}
		}
	}
	u.count(&st)
	return nil
}

func (u *usage) count(st *unix.Stat_t) { u.bytes += max(diskBytes(st), u.least) }

// gone drops the error for an entry that was removed or replaced since its
// name was read.
func gone(err error) error {
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		return nil
	}
	return err
}
