package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/moby/moby/client"
)

// The names that containerd gives its directories and files. Every snapshotter
// has a directory of its own, called after the plugin and the snapshotter.
const (
	snapshotterPlugin  = "io.containerd.snapshotter.v1"
	contentDir         = "io.containerd.content.v1.content"
	containerdMetadata = "/io.containerd.metadata.v1.bolt/meta.db"
	snapshotterDB      = "/metadata.db"
)

// ImageStore is where Docker keeps images and the layers of containers.
type ImageStore struct {
	// Driver is Docker's storage driver, or the snapshotter of containerd.
	Driver string
	// Containerd: images and layers are in the containerd image store, in
	// containerd's own directory instead of Docker's data-root.
	Containerd bool
	// Socket is the address of that containerd, if Docker says it.
	Socket string
}

// ImageStore asks Docker which store it uses now. The store of a node can
// change with an upgrade of Docker.
func (r *Runtime) ImageStore(ctx context.Context) (ImageStore, error) {
	res, err := r.client.Info(ctx, client.InfoOptions{})
	if err != nil {
		return ImageStore{}, unanswered(err)
	}
	s := ImageStore{Driver: res.Info.Driver, Containerd: slices.Contains(res.Info.DriverStatus, [2]string{"driver-type", snapshotterPlugin})}
	if s.Containerd && res.Info.Containerd != nil {
		s.Socket = res.Info.Containerd.Address
	}
	return s, nil
}

// ImageDirs are the directories of an ImageStore. They can be on more than one
// filesystem: a snapshotter for zfs or btrfs has a mount of its own.
type ImageDirs struct {
	// Pull are the directories that receive a pulled image.
	Pull []string
	// Layers are the directories with the writable layers of containers.
	Layers []string
	// Doubt says why the store may be somewhere else, nil if it is certain.
	Doubt error
}

// Host is where Dirs looks for the directories of containerd.
type Host struct {
	// Proc is /proc.
	Proc fs.FS
	// ContainerdConfig is the path of containerd's configuration.
	ContainerdConfig string
	// Listener finds the process that listens on a unix socket: SocketListener.
	Listener func(ctx context.Context, socket string) (pid int, err error)
}

// Dirs finds the directories of the store. Docker does not report the ones of
// containerd, and its configuration does not tell for sure: flags and imported
// files change them, and an old directory stays behind. So the files count that
// the process behind Docker's containerd socket has open. That is containerd, or
// dockerd with a containerd of its own. No other process is looked at: any one
// on the host, also in a container, can call itself containerd (S-07).
//
// If that cannot be seen, the directories are a guess from containerd's
// configuration, or else the data-root, and Doubt is set. That is also the
// answer when ctx ends.
func (s ImageStore) Dirs(ctx context.Context, dataRoot string, host Host) ImageDirs {
	if !s.Containerd {
		return ImageDirs{Pull: []string{dataRoot}, Layers: []string{dataRoot}}
	}
	own := snapshotterPlugin + "." + s.Driver
	root, open, err := openContainerd(ctx, host, s.Socket)
	if err != nil {
		root = ContainerdRoot(host.ContainerdConfig)
		layers := filepath.Join(root, own)
		// Only root may look into containerd's directory.
		if _, statErr := os.Stat(layers); statErr != nil && !errors.Is(statErr, fs.ErrPermission) {
			return ImageDirs{Pull: []string{dataRoot}, Layers: []string{dataRoot}, Doubt: err}
		}
		return ImageDirs{Pull: pullDirs(root, layers), Layers: []string{layers}, Doubt: err}
	}

	d := ImageDirs{}
	usual := filepath.Join(root, own)
	if slices.Contains(open, usual+snapshotterDB) {
		d.Layers = []string{usual}
	} else {
		// A snapshotter with a root_path in containerd's configuration. Its
		// directory does not say which one it is, so all of them count. Dockerd
		// has a database of its volumes with the same name.
		for _, file := range open {
			if dir, ok := strings.CutSuffix(file, snapshotterDB); ok && filepath.Dir(dir) != root && dir != filepath.Join(dataRoot, "volumes") {
				d.Layers = append(d.Layers, dir)
			}
		}
		// Containerd opens the database with the first use after its start. Until
		// then the usual directory is the right one, unless it is left from before
		// a root_path; the first use shows that.
		if exists(usual) {
			d.Layers = append(d.Layers, usual)
		}
		if len(d.Layers) == 0 {
			d.Layers, d.Doubt = []string{root}, fmt.Errorf("containerd has no directory for the snapshotter %s", s.Driver)
		}
	}
	d.Pull = pullDirs(root, d.Layers...)
	return d
}

// pullDirs: containerd downloads the layers of an image below its root and
// unpacks them in the directory of the snapshotter.
func pullDirs(root string, layers ...string) []string {
	dirs := []string{root}
	if content := filepath.Join(root, contentDir); exists(content) {
		dirs = append(dirs, content)
	}
	return append(dirs, layers...)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// openContainerd returns the root of the containerd that listens on socket, and
// the databases that its process has open.
func openContainerd(ctx context.Context, host Host, socket string) (root string, open []string, err error) {
	if socket == "" {
		return "", nil, errors.New("no answer from Docker about which containerd it uses")
	}
	pid, err := host.Listener(ctx, socket)
	if err != nil {
		return "", nil, fmt.Errorf("containerd on %s: %w", socket, err)
	}
	if open, err = openDatabases(ctx, host.Proc, pid); err != nil {
		return "", nil, fmt.Errorf("containerd on %s, process %d: %w", socket, pid, err)
	}
	for _, file := range open {
		if root, ok := strings.CutSuffix(file, containerdMetadata); ok {
			return root, open, nil
		}
	}
	return "", nil, fmt.Errorf("containerd on %s has no directory that can be seen here", socket)
}

// maxOpenFiles bounds the files of a containerd that are looked at (S-07). It has
// a few for each container.
const maxOpenFiles = 1 << 16

// openDatabases lists the databases that a process has open, for containerd and
// its snapshotters. One that is another file, or none, under its path here is
// left out: the process sees other mounts then.
func openDatabases(ctx context.Context, proc fs.FS, pid int) ([]string, error) {
	dir := strconv.Itoa(pid) + "/fd"
	f, err := proc.Open(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	list, ok := f.(fs.ReadDirFile)
	if !ok {
		return nil, fmt.Errorf("%s is no directory", dir)
	}
	var out []string
	for seen := 0; ; {
		entries, err := list.ReadDir(256)
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if seen++; seen > maxOpenFiles {
				return nil, fmt.Errorf("more than %d open files", maxOpenFiles)
			}
			link := dir + "/" + e.Name()
			target, err := fs.ReadLink(proc, link)
			if err != nil || !filepath.IsAbs(target) || !strings.HasSuffix(target, containerdMetadata) && !strings.HasSuffix(target, snapshotterDB) {
				continue // closed meanwhile, or of no interest
			}
			open, err := fs.Stat(proc, link)
			if err != nil {
				continue
			}
			if here, err := os.Stat(target); err == nil && os.SameFile(open, here) {
				out = append(out, target)
			}
		}
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
	}
}
