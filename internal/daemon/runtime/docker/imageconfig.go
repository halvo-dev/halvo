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
// Its mode is that of /tmp: the image's directory belongs to a user that the
// container does not have.
const imageVolumeOptions = "noexec,nosuid,nodev,mode=1777,size=64m"

// maxImageVolumes bounds the volume paths of an image, and so the mounts of its
// container. Real images have a handful.
const maxImageVolumes = 64

// reservedLabel is the prefix of the labels by which the daemon finds its
// containers.
const reservedLabel = "halvo."

// noHealthcheck switches off the health check of an image: it would run
// commands in the container that Halvo never chose.
func noHealthcheck() *container.HealthConfig {
	return &container.HealthConfig{Test: []string{"NONE"}}
}

// restrictImage keeps the image from configuring its container (SPEC-0002
// D71), or refuses it. The container is then created from the ID of the image
// that was checked: its reference may name another image by then.
func restrictImage(ctx context.Context, image client.ImageInspectResult, config *container.Config, host *container.HostConfig) error {
	if image.Config != nil {
		tmpfs, refused := imageTmpfs(image.Config.Labels, image.Config.Volumes, host)
		if refused != "" {
			slog.WarnContext(ctx, "image refused", "image", config.Image, "reason", refused)
			return runtime.Failure("image_not_allowed")
		}
		host.Tmpfs = tmpfs
	}
	config.Image = image.ID
	return nil
}

// imageTmpfs returns the tmpfs mounts for a container of an image with these
// labels and volume paths, or why the image is refused. Docker creates an
// anonymous volume for every volume path of the image that has no mount:
// outside every quota, and left behind on removal. So each of them gets a small
// tmpfs, which counts as memory of the container. Docker also merges the
// image's labels into the container's, so an image with a label of Halvo is
// refused.
func imageTmpfs(labels map[string]string, volumes map[string]struct{}, host *container.HostConfig) (tmpfs map[string]string, refused string) {
	for _, label := range slices.Sorted(maps.Keys(labels)) {
		if strings.HasPrefix(label, reservedLabel) {
			return nil, fmt.Sprintf("it has the reserved label %.100q", label)
		}
	}
	if len(volumes) > maxImageVolumes {
		return nil, fmt.Sprintf("it has %d volume paths, more than %d", len(volumes), maxImageVolumes)
	}
	tmpfs = map[string]string{}
	maps.Copy(tmpfs, host.Tmpfs)
	for _, volume := range slices.Sorted(maps.Keys(volumes)) {
		// Docker compares the cleaned path with the mounts, literally.
		target := path.Clean(volume)
		unusable := !path.IsAbs(target) || target == "/"
		for _, dir := range []string{"/dev", "/proc", "/sys"} {
			unusable = unusable || target == dir || below(target, dir)
		}
		if unusable {
			return nil, fmt.Sprintf("it has the unusable volume path %.100q", volume)
		}
		mounted := false
		for _, m := range host.Mounts {
			// Files there would be in memory only and in no backup, although
			// the directory around them is kept.
			if below(target, m.Target) {
				return nil, fmt.Sprintf("its volume path %.100q is inside %s", volume, m.Target)
			}
			mounted = mounted || m.Target == target
		}
		if _, exists := tmpfs[target]; !exists && !mounted {
			tmpfs[target] = imageVolumeOptions
		}
	}
	return tmpfs, ""
}

// below reports whether the clean path target is inside the directory dir.
func below(target, dir string) bool { return strings.HasPrefix(target, dir+"/") }

// isServer reports a container that Halvo created for a server. The labels
// alone do not make one: docker commit copies them into an image, and with it
// into other containers.
func isServer(c container.Summary) bool {
	server := c.Labels["halvo.server_id"]
	return ids.Valid(ids.Server, server) && hasName(c, "halvo-"+server)
}

func hasName(c container.Summary, name string) bool { return slices.Contains(c.Names, "/"+name) }
