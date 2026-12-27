package docker

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/moby/moby/client"
)

// Image is one local image for the image prune (SPEC-0014 D24, TASK-0581).
type Image struct {
	ID   string
	Tags []string // repository:tag
	// Digests are the references by digest (repository@sha256:…): a pulled
	// image has one per repository it was pulled from, with or without a tag.
	Digests []string
	Size    int64
	// InUse is set for an image that a container uses, Halvo's or not,
	// running or not, or that a pull may be about to use.
	InUse bool
}

// RemovableByID reports whether Docker removes the unused image by its ID
// without force: it refuses one with more names than a tag and a digest.
func (i Image) RemovableByID() bool { return len(i.Tags) <= 1 && len(i.Digests) <= 1 }

// newImage describes an image Docker lists. With the containerd image store the
// tags of an image also hold its references by digest.
func newImage(id string, tags, digests []string, size int64) Image {
	img := Image{ID: id, Size: size, Digests: slices.Clone(digests)}
	for _, t := range tags {
		if !strings.Contains(t, "@") {
			img.Tags = append(img.Tags, t)
		} else if !slices.Contains(img.Digests, t) {
			img.Digests = append(img.Digests, t)
		}
	}
	return img
}

// Images lists the local images (top-level only).
func (r *Runtime) Images(ctx context.Context) ([]Image, error) {
	res, err := r.client.ImageList(ctx, client.ImageListOptions{})
	if err != nil {
		return nil, err
	}
	used, err := r.usedImages(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Image, 0, len(res.Items))
	for _, i := range res.Items {
		img := newImage(i.ID, i.RepoTags, i.RepoDigests, i.Size)
		img.InUse = used[i.ID] || r.images.holds(img)
		out = append(out, img)
	}
	return out, nil
}

// usedImages returns the image IDs of every container on the host, Halvo's
// or not.
func (r *Runtime) usedImages(ctx context.Context) (map[string]bool, error) {
	res, err := r.client.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	used := make(map[string]bool, len(res.Items))
	for _, c := range res.Items {
		used[c.ImageID] = true
	}
	return used, nil
}

// removeImageTimeout bounds one removal, and with it how long the start of a
// server waits for it.
const removeImageTimeout = 2 * time.Minute

// RemoveImage removes the image with this ID if unused still says so. It
// asks with the image as Docker knows it at that moment and keeps lookups
// and pulls of images out from before the question until the removal is done
// (imageGate). false without an error means that the image stays or is gone
// already. It removes without force: Docker refuses an image that a
// container started to use meanwhile.
func (r *Runtime) RemoveImage(ctx context.Context, id string, unused func(context.Context, Image) (bool, error)) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, removeImageTimeout)
	defer cancel()
	release, err := r.images.claim(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	res, err := r.client.ImageInspect(ctx, id)
	if isNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	used, err := r.usedImages(ctx)
	if err != nil {
		return false, err
	}
	img := newImage(res.ID, res.RepoTags, res.RepoDigests, res.Size)
	img.InUse = used[res.ID] || r.images.holds(img)
	if ok, err := unused(ctx, img); err != nil || !ok {
		return false, err
	}
	if _, err = r.client.ImageRemove(ctx, res.ID, client.ImageRemoveOptions{}); isNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// DiskUsage is what Docker uses on the host, counted like docker system df.
type DiskUsage struct {
	Containers                int64 // the writable layers of all containers
	Images                    int64 // shared layers count once
	BuildCache                int64
	ImagesTotal, ImagesActive int64 // active: used by a container
}

// DiskUsage asks Docker for its disk usage. Docker walks every layer and
// container for it, so it can take a while.
func (r *Runtime) DiskUsage(ctx context.Context) (DiskUsage, error) {
	res, err := r.client.DiskUsage(ctx, client.DiskUsageOptions{Containers: true, Images: true, BuildCache: true})
	if err != nil {
		return DiskUsage{}, fmt.Errorf("docker: disk usage: %w", err)
	}
	return DiskUsage{
		Containers: res.Containers.TotalSize, Images: res.Images.TotalSize, BuildCache: res.BuildCache.TotalSize,
		ImagesTotal: res.Images.TotalCount, ImagesActive: res.Images.ActiveCount,
	}, nil
}

// ContainerSummary is a container of Halvo as docker ps shows it: a server, an
// installer or the holder of a macvlan address.
type ContainerSummary struct {
	ID, Name, Image, State string
	Created                time.Time
}

// Containers lists the containers that carry a label of Halvo, by name, and
// counts the others. Of the labels it returns nothing.
func (r *Runtime) Containers(ctx context.Context) (halvo []ContainerSummary, others int, err error) {
	res, err := r.client.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, 0, fmt.Errorf("docker: containers: %w", err)
	}
	for _, c := range res.Items {
		own := false
		for key := range c.Labels {
			own = own || strings.HasPrefix(key, "halvo.")
		}
		if !own {
			others++
			continue
		}
		s := ContainerSummary{ID: c.ID, Image: c.Image, State: string(c.State), Created: time.Unix(c.Created, 0)}
		if len(c.Names) > 0 {
			s.Name = strings.TrimPrefix(c.Names[0], "/")
		}
		halvo = append(halvo, s)
	}
	slices.SortFunc(halvo, func(a, b ContainerSummary) int { return strings.Compare(a.Name, b.Name) })
	return halvo, others, nil
}
