package docker

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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
		return ImageStore{}, err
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

// Dirs finds the directories of the store. Docker does not report the ones of
// containerd, and its configuration does not tell for sure: flags and imported
// files change them, and an old directory stays behind. So the files count that
// the containerd on Docker's socket has open. proc is /proc.
//
// If that cannot be seen, the directories are a guess from containerdConfig, or
// else the data-root, and Doubt is set.
func (s ImageStore) Dirs(dataRoot string, proc fs.FS, containerdConfig string) ImageDirs {
	if !s.Containerd {
		return ImageDirs{Pull: []string{dataRoot}, Layers: []string{dataRoot}}
	}
	own := snapshotterPlugin + "." + s.Driver
	root, open, err := openContainerd(proc, s.Socket)
	if err != nil {
		root = ContainerdRoot(containerdConfig)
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
		// directory does not say which one it is, so all of them count.
		for _, file := range open {
			if dir, ok := strings.CutSuffix(file, snapshotterDB); ok && filepath.Dir(dir) != root {
				d.Layers = append(d.Layers, dir)
			}
		}
		moved := len(d.Layers) != 0
		if exists(usual) {
			d.Layers = append(d.Layers, usual)
		}
		switch {
		case len(d.Layers) == 0:
			d.Layers, d.Doubt = []string{root}, fmt.Errorf("containerd has no directory for the snapshotter %s", s.Driver)
		case !moved && exists(usual+snapshotterDB):
			// Containerd opens it with the first use after its start. Until then
			// it can be one that is left from before a root_path.
			d.Doubt = fmt.Errorf("containerd has not used %s since it started", usual)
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
// the files that it has open.
func openContainerd(proc fs.FS, socket string) (root string, files []string, err error) {
	if socket == "" {
		return "", nil, errors.New("no answer from Docker about which containerd it uses")
	}
	inode, err := listeningInode(proc, socket)
	if err != nil {
		return "", nil, err
	}
	if files, err = openFiles(proc, "socket:["+inode+"]"); err != nil {
		return "", nil, fmt.Errorf("containerd on %s: %w", socket, err)
	}
	for _, file := range files {
		if root, ok := strings.CutSuffix(file, containerdMetadata); ok {
			return root, files, nil
		}
	}
	return "", nil, fmt.Errorf("containerd on %s has no directory that can be seen here", socket)
}

// listeningInode is the inode of the unix socket on which a process listens.
func listeningInode(proc fs.FS, socket string) (string, error) {
	f, err := proc.Open("net/unix")
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	s := bufio.NewScanner(f)
	for s.Scan() {
		// "ffff00002340b600: 00000002 00000000 00010000 0001 01 29452 /run/containerd/containerd.sock"
		// The flags of a socket that listens are __SO_ACCEPTCON.
		if v := strings.Fields(s.Text()); len(v) == 8 && v[3] == "00010000" && socketPath(v[7]) == socketPath(socket) {
			return v[6], nil
		}
	}
	return "", cmp.Or(s.Err(), fmt.Errorf("nothing listens on %s here", socket))
}

// socketPath is the same for the ways in which Docker and containerd write the
// address of one socket.
func socketPath(address string) string {
	path := filepath.Clean(strings.TrimPrefix(address, "unix://"))
	if rest, ok := strings.CutPrefix(path, "/var/run/"); ok {
		return "/run/" + rest
	}
	return path
}

// openFiles lists the files of the containerd that has socket open. A file that
// is another one, or none, under its path here is left out: containerd sees
// other mounts then.
func openFiles(proc fs.FS, socket string) ([]string, error) {
	processes, err := fs.Glob(proc, "[0-9]*/comm")
	if err != nil {
		return nil, err
	}
	var denied error
	for _, comm := range processes {
		if name, err := fs.ReadFile(proc, comm); err != nil || !strings.Contains(string(name), "containerd") {
			continue
		}
		dir := strings.TrimSuffix(comm, "comm") + "fd"
		entries, err := fs.ReadDir(proc, dir)
		if errors.Is(err, fs.ErrPermission) {
			denied = err
		}
		var files []string
		found := false
		for _, e := range entries {
			link := dir + "/" + e.Name()
			target, err := fs.ReadLink(proc, link)
			if err != nil {
				continue // closed meanwhile
			}
			found = found || target == socket
			if !filepath.IsAbs(target) {
				continue
			}
			open, err := fs.Stat(proc, link)
			if err != nil {
				continue
			}
			if here, err := os.Stat(target); err == nil && os.SameFile(open, here) {
				files = append(files, target)
			}
		}
		if found {
			return files, nil
		}
	}
	return nil, cmp.Or(denied, errors.New("its process cannot be seen here"))
}
