package platform

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
)

// imageStorage finds the filesystems that receive images and the layers of
// containers, for image pulls (SPEC-0002 D33) and for writable installers
// (D69). It asks every time: an upgrade of Docker can change the store while
// the daemon runs.
type imageStorage struct {
	docker interface {
		ImageStore(ctx context.Context) (docker.ImageStore, error)
	}
	// dataRoot is Docker's data-root, or the path that stands for it.
	dataRoot string
	// host is localHost, or that of a test.
	host docker.Host
	// logger gets a doubt about the directories; nil in the doctor, which shows
	// it.
	logger *slog.Logger

	mu sync.Mutex
	// doubt is the last one, which is logged once.
	doubt string
}

// socketListener is replaced in tests.
var socketListener = docker.SocketListener

// localHost is this host.
func localHost() docker.Host {
	return docker.Host{Proc: os.DirFS(procRoot), ContainerdConfig: docker.ContainerdConfig, Listener: socketListener}
}

// find returns the store and its directories.
func (s *imageStorage) find(ctx context.Context) (docker.ImageStore, docker.ImageDirs, error) {
	store, err := s.docker.ImageStore(ctx)
	if err != nil {
		return store, docker.ImageDirs{}, fmt.Errorf("cannot read where Docker stores images: %w", err)
	}
	dirs := store.Dirs(ctx, s.dataRoot, s.host)
	if err := ctx.Err(); err != nil {
		// Nobody waits any more, and a guess for lack of time is no news.
		return store, docker.ImageDirs{}, fmt.Errorf("cannot find where Docker stores images: %w", err)
	}
	doubt := ""
	if dirs.Doubt != nil {
		doubt = fmt.Sprint(dirs.Doubt, dirs.Pull)
	}
	s.mu.Lock()
	news := doubt != "" && doubt != s.doubt
	s.doubt = doubt
	s.mu.Unlock()
	if news && s.logger != nil {
		s.logger.Warn("Docker's image storage may be in another place than the one whose free space is checked", "paths", dirs.Pull, "reason", dirs.Doubt.Error())
	}
	return store, dirs, nil
}

// filesystems leaves out the directories on a filesystem that an earlier one is
// on already.
func filesystems(dirs []string) []string {
	var (
		seen []uint64
		out  []string
	)
	for _, dir := range dirs {
		dev, ok := device(dir)
		if ok && slices.Contains(seen, dev) || slices.Contains(out, dir) {
			continue
		}
		if ok {
			seen = append(seen, dev)
		}
		out = append(out, dir)
	}
	return out
}

// imageFacts are the directories for the check docker_data_root: Docker's
// data-root and the ones of its image store. A directory below another one is
// left out unless it has a filesystem of its own. root is hostRoot.
func imageFacts(root, dataRoot string, dirs docker.ImageDirs) (out []doctor.ImageDir, doubt string) {
	for _, dir := range slices.Concat([]string{dataRoot}, dirs.Pull, dirs.Layers) {
		if slices.ContainsFunc(out, func(d doctor.ImageDir) bool {
			parent, known := device(d.Path)
			dev, readable := device(dir)
			return d.Path == dir || strings.HasPrefix(dir, d.Path+"/") && known && (!readable || dev == parent)
		}) {
			continue
		}
		own := separate(root, dir)
		out = append(out, doctor.ImageDir{Path: dir, Separate: own != nil && *own, Unreadable: own == nil})
	}
	if dirs.Doubt != nil {
		doubt = dirs.Doubt.Error()
	}
	return out, doubt
}

// pullAdmission reserves the space of an image pull on the filesystems that
// receive the image, and on no other one: free space that the pull does not
// need is no reason to refuse it. All reservations of the daemon on such a
// filesystem count, whatever they are for.
//
// With two of them, one receives the download and one the unpacked image. How
// much that is each is not known before, so each has to have room for both.
type pullAdmission struct {
	storage *imageStorage
	disks   *diskAdmissions
	logger  *slog.Logger

	mu sync.Mutex
	// held are the Admissions with the reservation of a key: the store may have
	// changed when the pull ends.
	held map[string][]*runtime.Admission
}

func newPuller(c config.Config, set *image.Set, engine image.Engine, registry image.Checker, storage *imageStorage, disks *diskAdmissions, logger *slog.Logger) *image.Puller {
	return &image.Puller{Set: set, Engine: engine, Registry: registry, Disk: &pullAdmission{storage: storage, disks: disks, logger: logger}, MaxCompressed: int64(c.ImageMaxCompressed)} //nolint:gosec // config bounds it to 1 TiB
}

func (p *pullAdmission) Hold(ctx context.Context, key string, bytes uint64) error {
	_, dirs, err := p.storage.find(ctx)
	if err != nil {
		return err
	}
	var held []*runtime.Admission
	for _, dir := range filesystems(dirs.Pull) {
		a := p.disks.For(dir)
		if err := a.Hold(ctx, key, bytes); err != nil {
			for _, other := range held {
				other.Unhold(key)
			}
			// The panel shows only the code, so the operator finds the filesystem
			// in the log.
			p.logger.Warn("image pull refused: not enough free space", "server_id", strings.TrimPrefix(key, "pull:"), "path", dir, "needed_bytes", bytes, "reserve_bytes", p.disks.reserve, "error_code", runtime.Code(err))
			return fmt.Errorf("image pull: %d bytes on the filesystem of %s: %w", bytes, dir, err)
		}
		held = append(held, a)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, old := range p.held[key] {
		if !slices.Contains(held, old) {
			old.Unhold(key)
		}
	}
	if p.held == nil {
		p.held = map[string][]*runtime.Admission{}
	}
	p.held[key] = held
	return nil
}

func (p *pullAdmission) Unhold(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.held[key] {
		a.Unhold(key)
	}
	delete(p.held, key)
}

// imageStorageCheck names the filesystems whose free space decides about image
// pulls, as the running daemon finds them. It is ok only if they are certain.
func imageStorageCheck(store docker.ImageStore, dirs docker.ImageDirs, err error, containerdConfig string) doctor.Check {
	c := doctor.Check{ID: "image_storage", Status: doctor.Warning}
	if err != nil {
		c.Detail, c.Fix = err.Error(), "check that Docker answers: docker info"
		return c
	}
	kind := "storage driver " + store.Driver
	if store.Containerd {
		kind = "containerd image store"
	}
	c.Detail = "image pulls are checked against the free space of " + strings.Join(filesystems(dirs.Pull), " and ") + " (" + kind + ")"
	if dirs.Doubt == nil {
		c.Status = doctor.OK
		return c
	}
	c.Detail += ", but it is not certain that the images are there: " + dirs.Doubt.Error()
	c.Fix = "run halvod doctor as root on the host of Docker while Docker runs; if the warning stays, see whether Docker's images are on these filesystems. " +
		"If not, set root in " + containerdConfig + " to the directory of containerd: the warning stays, but the right filesystem is checked"
	return c
}
