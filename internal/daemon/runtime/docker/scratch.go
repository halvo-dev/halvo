package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/pelletier/go-toml/v2"
)

// The writable layer of a package-mode installer (SPEC-0002 D69). Docker
// bounds it itself only on a storage backend with quotas.

const (
	scratchProbeName    = "halvo-scratch-probe"
	scratchProbeImage   = "halvo/scratch-probe:empty"
	scratchProbeTimeout = 30 * time.Second
	// The driver whose --storage-opt size is a kernel quota, on xfs mounted
	// with pquota. Containerd's snapshotter accepts the option and ignores it,
	// so a successful create alone proves nothing.
	quotaDriver = "overlay2"
)

// ScratchSupport is what Docker offers for the layers of containers.
type ScratchSupport struct {
	// Quota: Docker enforces the size that a container was created with.
	Quota bool
	// Containerd: layers are kept by the containerd image store, in
	// containerd's own directory instead of Docker's data-root.
	Containerd bool
	// Reason says why there is no quota.
	Reason string
}

// ProbeScratch asks Docker once whether it can bound a container's layer: it
// creates a container with a size from an empty image, never starts it and
// removes both. Every doubt means no quota.
func (r *Runtime) ProbeScratch(ctx context.Context, size uint64) (ScratchSupport, error) {
	ctx, cancel := context.WithTimeout(ctx, scratchProbeTimeout)
	defer cancel()
	res, err := r.client.Info(ctx, client.InfoOptions{})
	if err != nil {
		return ScratchSupport{}, err
	}
	s := ScratchSupport{Containerd: slices.Contains(res.Info.DriverStatus, [2]string{"driver-type", "io.containerd.snapshotter.v1"})}
	if s.Containerd || res.Info.Driver != quotaDriver {
		s.Reason = "the storage driver " + res.Info.Driver + " has no size limit for containers"
		return s, nil
	}
	if err = r.createScratchProbe(ctx, size); err != nil {
		s.Reason = err.Error()
	}
	s.Quota = err == nil
	return s, nil
}

// ContainerdConfig is the configuration of the system's containerd.
const ContainerdConfig = "/etc/containerd/config.toml"

// ContainerdRoot is where containerd keeps the layers of its image store: root
// in its configuration, or its default. Docker does not report the directory,
// and its data-root does not move it. A root given as a flag or in an imported
// file is not seen.
func ContainerdRoot(config string) string {
	const fallback = "/var/lib/containerd"
	f, err := os.Open(config) //nolint:gosec // ContainerdConfig, or a test's file
	if err != nil {
		return fallback
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return fallback
	}
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return fallback
	}
	var parsed struct {
		Root string `toml:"root"`
	}
	if err = toml.Unmarshal(b, &parsed); err != nil || !filepath.IsAbs(parsed.Root) {
		return fallback
	}
	return filepath.Clean(parsed.Root)
}

func (r *Runtime) createScratchProbe(ctx context.Context, size uint64) error {
	remove := func(ctx context.Context) error {
		_, err := r.client.ContainerRemove(ctx, scratchProbeName, client.ContainerRemoveOptions{Force: true})
		if isNotFound(err) {
			return nil
		}
		return err
	}
	// A daemon that died during its probe leaves the container behind.
	if err := remove(ctx); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), scratchProbeTimeout)
		defer cancel()
		_ = remove(cleanup)
		_, _ = r.client.ImageRemove(cleanup, scratchProbeImage, client.ImageRemoveOptions{})
	}()
	// Two empty blocks are the end of a tar archive, here of an empty one.
	image, err := r.client.ImageImport(ctx, client.ImageImportSource{Source: bytes.NewReader(make([]byte, 1024)), SourceName: "-"}, scratchProbeImage, client.ImageImportOptions{})
	if err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, io.LimitReader(image, 1<<20))
	if err = errors.Join(err, image.Close()); err != nil {
		return err
	}
	_, err = r.client.ContainerCreate(ctx, client.ContainerCreateOptions{Name: scratchProbeName,
		Config:     &container.Config{Image: scratchProbeImage, Entrypoint: []string{"/never-started"}},
		HostConfig: &container.HostConfig{NetworkMode: "none", StorageOpt: scratchOption(size)},
	})
	return err
}

func scratchOption(size uint64) map[string]string {
	return map[string]string{"size": strconv.FormatUint(size, 10)}
}

// scratchBytes is the size in a container's storage options; 0 is none, or one
// that this daemon did not write, which it then measures.
func scratchBytes(options map[string]string) uint64 {
	n, err := strconv.ParseUint(options["size"], 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// LayerBytes is the size of a container's own layer. Docker adds up the files
// in it, so files that are deleted but still open are not in the sum.
func (r *Runtime) LayerBytes(ctx context.Context, id string) (uint64, error) {
	res, err := r.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{Size: true})
	if err != nil {
		return 0, err
	}
	size := res.Container.SizeRw
	if size == nil || *size < 0 {
		return 0, fmt.Errorf("docker: no layer size for container %s", id)
	}
	return uint64(*size), nil
}
