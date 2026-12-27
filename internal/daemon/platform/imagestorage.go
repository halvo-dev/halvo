package platform

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
)

// imageStorage finds the filesystem that receives images and the layers of
// containers, for image pulls (SPEC-0002 D33) and for writable installers
// (D69). It asks Docker every time: an upgrade of Docker can change the store
// while the daemon runs.
type imageStorage struct {
	docker interface {
		ImageStore(ctx context.Context) (docker.ImageStore, error)
	}
	// dataRoot is Docker's data-root, or the path that stands for it.
	dataRoot string
	// containerdConfig is docker.ContainerdConfig, or a test's file.
	containerdConfig string
}

// find returns the store and the directory on its filesystem. known is false
// if the store is not in the data-root and nobody knows where it is; then dir
// is the data-root.
func (s imageStorage) find(ctx context.Context) (store docker.ImageStore, dir string, known bool, err error) {
	if store, err = s.docker.ImageStore(ctx); err != nil {
		return store, "", false, fmt.Errorf("cannot read where Docker stores images: %w", err)
	}
	dir, known = store.Dir(s.dataRoot, s.containerdConfig)
	return store, dir, known, nil
}

// pullAdmission reserves the space of an image pull on the filesystem that
// receives the image, and on no other one: free space that the pull does not
// need is no reason to refuse it. All reservations of the daemon on that
// filesystem count, whatever they are for.
type pullAdmission struct {
	storage imageStorage
	disks   *diskAdmissions
	logger  *slog.Logger

	mu sync.Mutex
	// held is the Admission with the reservation of a key: the store may have
	// changed when the pull ends.
	held map[string]*runtime.Admission
}

func newPuller(c config.Config, set *image.Set, engine image.Engine, registry image.Checker, storage imageStorage, disks *diskAdmissions, logger *slog.Logger) *image.Puller {
	return &image.Puller{Set: set, Engine: engine, Registry: registry, Disk: &pullAdmission{storage: storage, disks: disks, logger: logger}, MaxCompressed: int64(c.ImageMaxCompressed)} //nolint:gosec // config bounds it to 1 TiB
}

func (p *pullAdmission) Hold(ctx context.Context, key string, bytes uint64) error {
	_, dir, _, err := p.storage.find(ctx)
	if err != nil {
		return err
	}
	a := p.disks.For(dir)
	if err := a.Hold(ctx, key, bytes); err != nil {
		// The panel shows only the code, so the operator finds the filesystem
		// in the log.
		p.logger.Warn("image pull refused: not enough free space", "server_id", strings.TrimPrefix(key, "pull:"), "path", dir, "needed_bytes", bytes, "reserve_bytes", p.disks.reserve, "error_code", runtime.Code(err))
		return fmt.Errorf("image pull: %d bytes on the filesystem of %s: %w", bytes, dir, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if old := p.held[key]; old != nil && old != a {
		old.Unhold(key)
	}
	if p.held == nil {
		p.held = map[string]*runtime.Admission{}
	}
	p.held[key] = a
	return nil
}

func (p *pullAdmission) Unhold(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if a := p.held[key]; a != nil {
		a.Unhold(key)
		delete(p.held, key)
	}
}

// imageStorageCheck names the filesystem whose free space decides about image
// pulls, as the running daemon finds it.
func imageStorageCheck(ctx context.Context, s imageStorage) doctor.Check {
	c := doctor.Check{ID: "image_storage", Status: doctor.Warning}
	store, dir, known, err := s.find(ctx)
	switch {
	case err != nil:
		c.Detail, c.Fix = err.Error(), "check that Docker answers: docker info"
	case !known:
		c.Detail = "Docker uses the containerd image store, but containerd's directory was not found; image pulls are checked against the free space of " + dir + " instead"
		c.Fix = "set root in " + s.containerdConfig + " to the directory in which containerd keeps its data"
	case store.Containerd:
		c.Status, c.Detail = doctor.OK, "image pulls are checked against the free space of "+dir+" (containerd image store)"
	default:
		c.Status, c.Detail = doctor.OK, "image pulls are checked against the free space of "+dir+" (storage driver "+store.Driver+")"
	}
	return c
}
