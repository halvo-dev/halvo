package docker

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/moby/moby/client"
)

const (
	// snapshotterPlugin is the type of containerd's snapshotters. Docker's
	// containerd image store reports it, and containerd names the directory of
	// a snapshotter after it.
	snapshotterPlugin = "io.containerd.snapshotter.v1"
	// embeddedSocket ends the address of a containerd that dockerd started
	// itself, below its own --exec-root.
	embeddedSocket = "/docker/containerd/containerd.sock"
)

// ImageStore is where Docker keeps images and the layers of containers.
type ImageStore struct {
	// Driver is Docker's storage driver, or the snapshotter of containerd.
	Driver string
	// Containerd: images and layers are in the containerd image store, in
	// containerd's own directory instead of Docker's data-root.
	Containerd bool
	// Embedded: dockerd started this containerd itself and keeps its directory
	// in the data-root.
	Embedded bool
}

// ImageStore asks Docker which store it uses now. The store of a node can
// change with an upgrade of Docker.
func (r *Runtime) ImageStore(ctx context.Context) (ImageStore, error) {
	res, err := r.client.Info(ctx, client.InfoOptions{})
	if err != nil {
		return ImageStore{}, err
	}
	s := ImageStore{Driver: res.Info.Driver, Containerd: slices.Contains(res.Info.DriverStatus, [2]string{"driver-type", snapshotterPlugin})}
	s.Embedded = s.Containerd && res.Info.Containerd != nil && strings.HasSuffix(res.Info.Containerd.Address, embeddedSocket)
	return s, nil
}

// Dir is the directory whose filesystem receives images and layers. Docker
// does not report the one of containerd, so it is read from containerd's
// configuration and counts only if the snapshotter has its directory there.
// Otherwise known is false and dir is the data-root.
func (s ImageStore) Dir(dataRoot, containerdConfig string) (dir string, known bool) {
	if !s.Containerd || s.Embedded {
		return dataRoot, true
	}
	root := ContainerdRoot(containerdConfig)
	// Only root may look into the directory; for halvod doctor without root it
	// is enough that containerd's directory is there.
	if _, err := os.Stat(filepath.Join(root, snapshotterPlugin+"."+s.Driver)); err != nil && !errors.Is(err, fs.ErrPermission) {
		return dataRoot, false
	}
	return root, true
}
