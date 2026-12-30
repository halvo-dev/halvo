package docker

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/containerd/errdefs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/mounttarget"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// OpenImage looks at an image through a container of it that never starts
// (runtime.ImageFiles). The container of the server itself is no option: Docker
// mounts everything a container has before it answers, and creates the missing
// mount points in the server's files. This one has no mounts and no server
// label; its name says whose it is, and a killed daemon leaves it to the next
// attempt of the start, to RemoveFinishedTasks or to the deletion.

const (
	lookInfix = "-look-"
	// lookRemoveTimeout bounds the removal of the container.
	lookRemoveTimeout = 10 * time.Second
	// maxLinkArchive bounds what is read of the archive of a symlink: its header
	// and, before it, a target or a name that is too long for the header.
	maxLinkArchive = 64 << 10
)

// lookName reports the name halvo-<server>-look-<command>.
func lookName(name string) bool {
	rest, ok := strings.CutPrefix(name, "halvo-")
	server, command, found := strings.Cut(rest, lookInfix)
	return ok && found && ids.Valid(ids.Server, server) && ids.Valid(ids.Command, command)
}

func (r *Runtime) OpenImage(ctx context.Context, serverID, command, ref string) (runtime.ImageView, error) {
	if !r.config.Policy.Images.Allowed(ref) {
		return nil, runtime.Failure("image_not_allowed")
	}
	image, err := r.client.ImageInspect(ctx, ref)
	if err != nil {
		if isNotFound(err) {
			return nil, runtime.Failure("image_unavailable")
		}
		return nil, err
	}
	if _, refused := declaredVolumes(image); refused != "" {
		return nil, refuseImage(ctx, ref, refused)
	}
	return r.look(ctx, serverID, command, image)
}

// LookAhead looks up what the creation of a container needs to know about the
// image (coverVolumes). The creation has little time, and the other servers of
// the node wait for it.
func (r *Runtime) LookAhead(ctx context.Context, serverID, command, ref string) error {
	image, err := r.client.ImageInspect(ctx, ref)
	if err != nil {
		return err
	}
	volumes, refused := declaredVolumes(image)
	if refused != "" || len(volumes) == 0 {
		return nil // the creation refuses it
	}
	view, err := r.look(ctx, serverID, command, image)
	if err != nil {
		return err
	}
	defer view.Close(ctx)
	walk := &runtime.ImageWalk{View: view}
	for _, target := range slices.Concat(mounttarget.Reserved(), []string{"/mnt/server", "/mnt/install"}, volumes) {
		if _, _, err = walk.Follow(ctx, target); err != nil && !errors.Is(err, runtime.ErrUnresolved) {
			return err
		}
	}
	return nil
}

// look returns a view of the image. It creates a container only for a path that
// was not looked up before. Every other container of an image lookup of the
// server is removed first: a daemon can be killed during a look, and Docker can
// complete a canceled creation after the removal found nothing.
func (r *Runtime) look(ctx context.Context, serverID, command string, image client.ImageInspectResult) (runtime.ImageView, error) {
	name := "halvo-" + serverID + lookInfix + command
	if !lookName(name) {
		return nil, runtime.Failure("validation_failed")
	}
	res, err := r.client.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", "halvo.role="+runtime.RoleLook)})
	if err != nil {
		return nil, err
	}
	for _, c := range res.Items {
		if slices.ContainsFunc(c.Names, func(n string) bool {
			return lookName(strings.TrimPrefix(n, "/")) && strings.HasPrefix(n, "/halvo-"+serverID+lookInfix)
		}) {
			// One that stays is in nobody's way. If it has the name of this
			// look, Docker refuses the new container.
			if err = r.removeLook(ctx, c.ID); err != nil {
				slog.WarnContext(ctx, "removing the container of an earlier image lookup failed", "container_id", c.ID, "server_id", serverID, "error", err.Error())
			}
			if err = ctx.Err(); err != nil {
				return nil, err
			}
		}
	}
	return &imageView{runtime: r, image: image, name: name, command: command}, nil
}

// removeLook removes the container also after ctx ended.
func (r *Runtime) removeLook(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lookRemoveTimeout)
	defer cancel()
	_, err := r.client.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	if isNotFound(err) {
		return nil
	}
	return err
}

// imageView looks into image through the container with this name.
type imageView struct {
	runtime       *Runtime
	image         client.ImageInspectResult
	name, command string
	container     string // "" until a path is looked up that is not known yet
}

func (v *imageView) ID() string { return v.image.ID }

func (v *imageView) open(ctx context.Context) error {
	r := v.runtime
	config := &container.Config{
		// The program does not exist, should somebody start the container.
		Image: v.image.ID, Entrypoint: []string{"/halvo-never-started"}, Cmd: []string{}, User: fmt.Sprintf("%d:%d", r.config.UID, r.config.GID), Healthcheck: noHealthcheck(),
		Labels: map[string]string{"halvo.task": "true", "halvo.role": runtime.RoleLook, "halvo.command_id": v.command},
	}
	host := &container.HostConfig{NetworkMode: "none", ReadonlyRootfs: true, CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges:true"}, LogConfig: container.LogConfig{Type: "none"}, Tmpfs: map[string]string{}}
	volumes, refused := declaredVolumes(v.image)
	if refused != "" {
		return refuseImage(ctx, v.image.ID, refused)
	}
	for _, volume := range volumes {
		// Docker creates a volume for the path otherwise. Nothing is mounted
		// there, because the container never starts.
		host.Tmpfs[volume] = imageVolumeOptions
	}
	res, err := r.client.ContainerCreate(ctx, client.ContainerCreateOptions{Name: v.name, Config: config, HostConfig: host})
	if err = unanswered(err); err != nil {
		if runtime.Unanswered(err) || ctx.Err() != nil {
			_ = r.removeLook(ctx, v.name) // Docker may have created it all the same
		}
		return err
	}
	v.container = res.ID
	return nil
}

func (v *imageView) Lstat(ctx context.Context, path string) (runtime.ImageEntry, error) {
	entry, known, err := v.runtime.looked.entry(v.image.ID, path)
	if known {
		return entry, err
	}
	if v.container == "" {
		if err = v.open(ctx); err != nil {
			return runtime.ImageEntry{}, err
		}
	}
	entry, err = v.stat(ctx, path)
	if err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, runtime.ErrImagePath) {
		v.runtime.looked.add(v.image.ID, path, entry, err)
	}
	return entry, err
}

func (v *imageView) stat(ctx context.Context, path string) (runtime.ImageEntry, error) {
	res, err := v.runtime.client.ContainerStatPath(ctx, v.container, client.ContainerStatPathOptions{Path: path})
	if err == nil {
		if res.Stat.Mode&os.ModeSymlink == 0 {
			return runtime.ImageEntry{Dir: res.Stat.Mode.IsDir()}, nil
		}
		link, err := v.link(ctx, path)
		return runtime.ImageEntry{Link: link}, err
	}
	// Docker answers alike for a path and for a container that it does not
	// have. A path counts as missing only while the container is there.
	if _, gone := v.runtime.client.ContainerStatPath(ctx, v.container, client.ContainerStatPathOptions{Path: "/"}); gone != nil {
		return runtime.ImageEntry{}, errors.Join(err, gone)
	}
	switch {
	case isNotFound(err):
		return runtime.ImageEntry{}, fs.ErrNotExist
	case errdefs.IsInternal(err): // a symlink that leads to itself
		return runtime.ImageEntry{}, fmt.Errorf("%w: %w", runtime.ErrImagePath, err)
	}
	return runtime.ImageEntry{}, err
}

// link returns the target of the symlink at path. The answer about the path
// names only the end of the whole chain of symlinks (LinkTarget), and a mount
// can be in the middle of it. The archive of the symlink has the target as it
// is.
func (v *imageView) link(ctx context.Context, path string) (string, error) {
	res, err := v.runtime.client.CopyFromContainer(ctx, v.container, client.CopyFromContainerOptions{SourcePath: path})
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Content.Close() }()
	header, err := tar.NewReader(io.LimitReader(res.Content, maxLinkArchive)).Next()
	if err != nil {
		return "", fmt.Errorf("reading the symlink %.100q: %w", path, err)
	}
	if header.Typeflag != tar.TypeSymlink || header.Linkname == "" {
		return "", fmt.Errorf("%w: symlink without a target", runtime.ErrImagePath)
	}
	return header.Linkname, nil
}

func (v *imageView) Close(ctx context.Context) {
	if v.container == "" {
		return
	}
	if err := v.runtime.removeLook(ctx, v.container); err != nil {
		slog.WarnContext(ctx, "removing the container of an image lookup failed", "container_id", v.container, "error", err.Error())
	}
}

const (
	// maxLookedImages and maxLookedPaths bound what is kept about images. An
	// image with every volume path that is allowed needs a few hundred paths.
	maxLookedImages = 64
	maxLookedPaths  = 4096
)

// lookedUp keeps what was found in images, by the ID of the image. The files
// of an image never change without its ID, so the next start needs no
// container for them. An error that is no answer about the path is not kept.
type lookedUp struct {
	mu     sync.Mutex
	images map[string]map[string]lookedPath
}

type lookedPath struct {
	entry runtime.ImageEntry
	err   error // nil, fs.ErrNotExist or runtime.ErrImagePath
}

func (l *lookedUp) entry(image, path string) (entry runtime.ImageEntry, known bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	found, known := l.images[image][path]
	return found.entry, known, found.err
}

func (l *lookedUp) add(image, path string, entry runtime.ImageEntry, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, known := l.images[image]; !known && len(l.images) >= maxLookedImages || l.images == nil {
		l.images = map[string]map[string]lookedPath{}
	}
	if paths := l.images[image]; paths == nil || len(paths) >= maxLookedPaths {
		l.images[image] = map[string]lookedPath{}
	}
	l.images[image][path] = lookedPath{entry: entry, err: err}
}
