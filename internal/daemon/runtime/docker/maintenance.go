package docker

import (
	"context"

	"github.com/moby/moby/client"
)

// Image is one local image for halvod maintenance image-prune (SPEC-0014
// D24).
type Image struct {
	ID   string
	Tags []string
	// Digests are the references by digest (repo@sha256:…) of the image.
	Digests []string
	Size    int64
}

// Images lists the local images (top-level only).
func (r *Runtime) Images(ctx context.Context) ([]Image, error) {
	res, err := r.client.ImageList(ctx, client.ImageListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]Image, 0, len(res.Items))
	for _, i := range res.Items {
		out = append(out, Image{ID: i.ID, Tags: append([]string{}, i.RepoTags...), Digests: append([]string{}, i.RepoDigests...), Size: i.Size})
	}
	return out, nil
}

// UsedImages returns the image IDs of every container on the host, Halvo's
// or not: an image a container uses is never removed.
func (r *Runtime) UsedImages(ctx context.Context) (map[string]bool, error) {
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

// RemoveImage removes an image by ID without force, so Docker refuses an
// image a container started using meanwhile.
func (r *Runtime) RemoveImage(ctx context.Context, id string) error {
	_, err := r.client.ImageRemove(ctx, id, client.ImageRemoveOptions{})
	if isNotFound(err) {
		return nil
	}
	return err
}
