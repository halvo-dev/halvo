package docker

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// imageVolumeOptions are those of the tmpfs over a volume path of an image.
const imageVolumeOptions = "noexec,nosuid,nodev,size=64m"

// reservedLabel is the prefix of the labels by which the daemon finds its
// containers.
const reservedLabel = "halvo."

// noHealthcheck switches off the health check of an image: it would run
// commands in the container that Halvo never chose.
func noHealthcheck() *container.HealthConfig {
	return &container.HealthConfig{Test: []string{"NONE"}}
}

// restrictImage keeps the image from configuring its container (SPEC-0002
// D71). Docker creates an anonymous volume for every volume path of the image
// that has no mount: outside every quota, and left behind on removal. So each
// of them gets a small tmpfs, which counts as memory of the container. Docker
// also merges the image's labels into the container's, so an image with a
// label of Halvo is refused.
func restrictImage(ctx context.Context, ref string, image client.ImageInspectResult, host *container.HostConfig) error {
	if image.Config == nil {
		return nil
	}
	refuse := func(what, value string) error {
		slog.WarnContext(ctx, "image refused", "image", ref, "reason", fmt.Sprintf("%s %.100q", what, value))
		return runtime.Failure("image_not_allowed")
	}
	for _, label := range slices.Sorted(maps.Keys(image.Config.Labels)) {
		if strings.HasPrefix(label, reservedLabel) {
			return refuse("it has the reserved label", label)
		}
	}
	tmpfs := maps.Clone(host.Tmpfs)
	if tmpfs == nil {
		tmpfs = map[string]string{}
	}
	for _, volume := range slices.Sorted(maps.Keys(image.Config.Volumes)) {
		// Docker compares the cleaned path with the mounts, literally.
		target := path.Clean(volume)
		if !path.IsAbs(target) || target == "/" {
			return refuse("it has the unusable volume path", volume)
		}
		mounted := false
		for _, m := range host.Mounts {
			mounted = mounted || m.Target == target
		}
		if _, exists := tmpfs[target]; !exists && !mounted {
			tmpfs[target] = imageVolumeOptions
		}
	}
	host.Tmpfs = tmpfs
	return nil
}

// isTask reports an installer or fixup container. A server's container can
// have the label halvo.task from its image, if an earlier version created it,
// but never another name than its own.
func isTask(c container.Summary) bool {
	if c.Labels["halvo.task"] != "true" {
		return false
	}
	server := c.Labels["halvo.server_id"]
	return !ids.Valid(ids.Server, server) || !hasName(c, "halvo-"+server)
}

func hasName(c container.Summary, name string) bool { return slices.Contains(c.Names, "/"+name) }
