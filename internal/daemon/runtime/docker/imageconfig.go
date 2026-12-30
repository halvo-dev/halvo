package docker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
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

// dockerFiles are the files that Docker itself mounts into every container.
var dockerFiles = []string{"/etc/hosts", "/etc/hostname", "/etc/resolv.conf"}

// restrictImage keeps the image from configuring its container (SPEC-0002
// D71), or refuses it. The container is then created from the ID of the image
// that was checked: its reference may name another image by then. server and
// command are those of the container, for a look at the image.
func (r *Runtime) restrictImage(ctx context.Context, image client.ImageInspectResult, config *container.Config, host *container.HostConfig, server, command string) error {
	volumes, refused := declaredVolumes(image)
	if refused == "" {
		volumes, refused = unmounted(volumes, host)
	}
	if refused == "" && len(volumes) > 0 {
		view, err := r.look(ctx, server, command, image)
		if err != nil {
			return err
		}
		defer view.Close(ctx)
		if refused, err = coverVolumes(ctx, view, volumes, host); err != nil {
			return fmt.Errorf("looking up the volume paths of the image: %w", err)
		}
	}
	if refused != "" {
		return refuseImage(ctx, config.Image, refused)
	}
	config.Image = image.ID
	return nil
}

func refuseImage(ctx context.Context, ref, reason string) error {
	slog.WarnContext(ctx, "image refused", "image", ref, "reason", reason)
	return runtime.Failure("image_not_allowed")
}

// declaredVolumes returns the volume paths of an image as Docker compares them
// with the mounts of a container: cleaned, and otherwise literally. Paths with
// fewer segments come first. Docker merges the labels of the image into those
// of the container, so an image with a label of Halvo is refused.
func declaredVolumes(image client.ImageInspectResult) (volumes []string, refused string) {
	if image.Config == nil {
		return nil, ""
	}
	for _, label := range slices.Sorted(maps.Keys(image.Config.Labels)) {
		if strings.HasPrefix(label, reservedLabel) {
			return nil, fmt.Sprintf("it has the reserved label %.100q", label)
		}
	}
	if n := len(image.Config.Volumes); n > maxImageVolumes {
		return nil, fmt.Sprintf("it has %d volume paths, more than %d", n, maxImageVolumes)
	}
	for _, volume := range slices.Sorted(maps.Keys(image.Config.Volumes)) {
		target := path.Clean(volume)
		if !path.IsAbs(target) || unusable(target) {
			return nil, fmt.Sprintf("it has the unusable volume path %.100q", volume)
		}
		volumes = append(volumes, target)
	}
	slices.SortFunc(volumes, parentsFirst)
	return slices.Compact(volumes), ""
}

// unmounted returns the volume paths that have no mount in host yet, or why the
// image is refused.
func unmounted(volumes []string, host *container.HostConfig) (open []string, refused string) {
	for _, volume := range volumes {
		_, mounted := host.Tmpfs[volume]
		for _, m := range host.Mounts {
			// Files there would be in memory only and in no backup, although
			// the directory around them is kept.
			if below(volume, m.Target) {
				return nil, fmt.Sprintf("its volume path %.100q is inside %s", volume, m.Target)
			}
			mounted = mounted || m.Target == volume
		}
		if !mounted {
			open = append(open, volume)
		}
	}
	return open, ""
}

// ownMount is a mount that the container has without the image: a bind mount, a
// tmpfs, or one of dockerFiles.
type ownMount struct {
	target, place string
	bind          *mount.Mount
	tmpfs         string
}

// coverVolumes gives host a mount for each of the volume paths, or says why the
// image is refused. Docker creates an anonymous volume for every volume path of
// the image without one: outside every quota, and left behind on removal. So
// each of them gets a small tmpfs, which counts as memory of the container.
//
// Docker compares the paths literally, but runc follows the symlinks of the
// image, so a mount on a volume path can end up anywhere. The rules hold for
// the first mount of Halvo that the path comes to, or else for the place where
// it ends up. The place must not be inside such a mount: runc would create
// directories of root there, and would follow the links of the server's users in
// the data directory. At the place of such a mount the volume path gets the same
// mount once more, which changes nothing.
//
// Docker mounts the paths with fewer segments first and leaves the order of
// the others open. So a mount above another one needs fewer segments: it would
// cover it otherwise. Among the volume paths this does not matter, they are all
// empty.
func coverVolumes(ctx context.Context, view runtime.ImageView, volumes []string, host *container.HostConfig) (refused string, err error) {
	own := make([]ownMount, 0, len(host.Mounts)+len(host.Tmpfs)+len(dockerFiles))
	for _, m := range host.Mounts {
		own = append(own, ownMount{target: m.Target, bind: &m})
	}
	for target, options := range host.Tmpfs {
		own = append(own, ownMount{target: target, tmpfs: options})
	}
	for _, file := range dockerFiles {
		own = append(own, ownMount{target: file})
	}
	slices.SortFunc(own, func(a, b ownMount) int { return parentsFirst(a.target, b.target) })
	walk := &runtime.ImageWalk{View: view}
	for i, m := range own {
		own[i].place, _, err = walk.Follow(ctx, m.target)
		if err == nil && unusable(own[i].place) {
			err = fmt.Errorf("%w: it leads to %s", runtime.ErrUnresolved, own[i].place)
		}
		if errors.Is(err, runtime.ErrUnresolved) {
			return fmt.Sprintf("its path %s, where Halvo has a mount, is unusable: %v", m.target, err), nil
		}
		if err != nil {
			return "", err
		}
		walk.Covered = append(walk.Covered, own[i].place)
	}
	if refused, err = apart(ctx, view, own); refused != "" || err != nil {
		return refused, err
	}
	tmpfs, again := maps.Clone(host.Tmpfs), []mount.Mount(nil)
	if tmpfs == nil {
		tmpfs = map[string]string{}
	}
	var sure, places []string // mounted for sure before the next volume path, and those with as many segments
	for i, volume := range volumes {
		if i > 0 && segments(volumes[i-1]) < segments(volume) {
			sure, places = append(sure, places...), nil
		}
		walk.Covered = append(walk.Covered[:len(own):len(own)], sure...)
		place, dir, err := walk.Follow(ctx, volume)
		if errors.Is(err, runtime.ErrUnresolved) {
			return fmt.Sprintf("its volume path %.100q leads nowhere usable: %v", volume, err), nil
		}
		if err != nil {
			return "", err
		}
		leads := fmt.Sprintf("its volume path %.100q leads to %.100q", volume, place)
		if unusable(place) {
			return leads + ", which is no place for a volume", nil
		}
		if !dir {
			return leads + ", which is no directory", nil
		}
		tmpfs[volume] = imageVolumeOptions
		for _, m := range own {
			switch {
			case place == m.place && m.bind != nil:
				delete(tmpfs, volume)
				same := *m.bind
				same.Target = volume
				again = append(again, same)
			case place == m.place && m.tmpfs != "":
				tmpfs[volume] = m.tmpfs
			case place == m.place, below(place, m.place) && (m.bind != nil || segments(volume) <= segments(m.target)):
				return leads + ", inside the mount at " + m.target, nil
			case below(m.place, place) && segments(volume) >= segments(m.target):
				return leads + ", where it would cover the mount at " + m.target, nil
			}
		}
		places = append(places, place)
	}
	host.Tmpfs, host.Mounts = tmpfs, append(host.Mounts, again...)
	return "", nil
}

// apart says why the image is refused when it leads a mount of Halvo into a
// directory of another one that is there first, or can be: runc would create
// the mount point as root in the files of the server or of the admin. A mount
// whose target is below that of the other one belongs there.
func apart(ctx context.Context, view runtime.ImageView, own []ownMount) (refused string, err error) {
	for i, m := range own {
		walk := &runtime.ImageWalk{View: view}
		var there []ownMount
		for j, other := range own {
			if j != i && segments(other.target) <= segments(m.target) {
				there, walk.Covered = append(there, other), append(walk.Covered, other.place)
			}
		}
		place, _, err := walk.Follow(ctx, m.target)
		if errors.Is(err, runtime.ErrUnresolved) {
			return fmt.Sprintf("its path %s, where Halvo has a mount, is unusable: %v", m.target, err), nil
		}
		if err != nil {
			return "", err
		}
		for _, other := range there {
			if other.bind != nil && below(place, other.place) && !below(m.target, other.target) {
				return fmt.Sprintf("its path %s, where Halvo has a mount, leads to %s, inside the mount at %s", m.target, place, other.target), nil
			}
		}
	}
	return "", nil
}

// unusable reports the paths where no volume can be: the root directory and the
// file systems of the kernel.
func unusable(p string) bool {
	return p == "/" || slices.ContainsFunc([]string{"/dev", "/proc", "/sys"}, func(dir string) bool { return p == dir || below(p, dir) })
}

func segments(p string) int { return strings.Count(p, "/") }

// parentsFirst orders clean paths by the number of their segments, as Docker
// orders the mounts of a container.
func parentsFirst(a, b string) int {
	return cmp.Or(cmp.Compare(segments(a), segments(b)), strings.Compare(a, b))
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
