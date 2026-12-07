// Package legacyvolume is the only remaining loop-device code of the daemon
// (SPEC-0004 D10, D47): it detects SPEC-0002 loop volumes left on a node and
// attaches an image read-only for the automatic migration. It never formats,
// writes, discards or deletes an image, never writes /etc/projid, and never
// mounts anything writable: images are attached with `losetup --read-only`
// and mounted ro,nosuid,nodev,noexec. Programs get daemon values only, with
// every option before "--" (S-12).
package legacyvolume

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"

	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Errors of the read-only attach.
var (
	// ErrNeedsRecovery: the ext4 image needs journal recovery; a read-only
	// mount cannot replay it ("run e2fsck", storage_failed).
	ErrNeedsRecovery = errors.New("legacyvolume: image needs journal recovery; run e2fsck")
	ErrNotImage      = errors.New("legacyvolume: not an ext4 image")
	ErrUnsupported   = errors.New("legacyvolume: loop devices are Linux-only")
)

// Legacy is one detected legacy volume (§ Behavior 4, detections a–c).
type Legacy struct {
	ServerID string
	// Image is <volume-dir>/<server_id>.img when it exists as a regular file.
	Image string
	// LoopMounted is the whole filesystem of a loop device mounted on
	// <servers-dir>/<server_id> (see loopVolume).
	LoopMounted bool
	// Record is a SPEC-0002 volume record in the store.
	Record bool
	// ImageUnknown: the image path could not be checked (an I/O error
	// other than ENOENT/ENOTDIR, logged). It is evidence for keeping an
	// existing migration row (fail closed), never a reason to start one.
	ImageUnknown bool
}

// Uncertain reports a server listed only because its image could not be
// checked.
func (l Legacy) Uncertain() bool {
	return l.ImageUnknown && l.Image == "" && !l.LoopMounted && !l.Record
}

// Runner runs a host program with an argv (no shell); tests record calls.
type Runner interface {
	Run(ctx context.Context, argv []string) ([]byte, error)
}

// Host is the system side; tests use fakes.
type Host struct {
	Runner Runner
	// Mountinfo opens /proc/self/mountinfo.
	Mountinfo func() (io.ReadCloser, error)
	// SysfsRoot is /sys.
	SysfsRoot string
	// Mount and Unmount wrap mount(2) and umount(2).
	Mount   func(source, target, fstype string, flags uintptr) error
	Unmount func(target string) error
	// Logger gets refused detaches; nil is slog.Default().
	Logger *slog.Logger
}

// Detect lists the servers among known with a legacy image, a loop mount on
// their data directory, or a SPEC-0002 volume record (records). It is
// read-only: nothing is mounted, attached or changed.
func Detect(ctx context.Context, h Host, volumeDir, serversDir string, known []string, records map[string]bool) ([]Legacy, error) {
	var mounts []resources.Mount
	if h.Mountinfo != nil {
		f, err := h.Mountinfo()
		if err != nil {
			return nil, err
		}
		mounts, err = resources.ParseMountinfo(f)
		_ = f.Close()
		if err != nil {
			return nil, err
		}
	}
	var out []Legacy
	ordered := slices.Clone(known)
	slices.Sort(ordered)
	for _, id := range ordered {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !ids.Valid(ids.Server, id) {
			continue
		}
		l := Legacy{ServerID: id, Record: records[id]}
		img := filepath.Join(volumeDir, id+".img")
		switch st, err := os.Lstat(img); {
		case err == nil:
			if st.Mode().IsRegular() {
				l.Image = img
			}
		case errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTDIR):
			// No image.
		default:
			// Only a definite "does not exist" means no image (review R1).
			l.ImageUnknown = true
			h.logger().Warn("legacy image state unknown; the server's migration row is kept", "server_id", id, "image", img, "error", err.Error())
		}
		if m, ok := resources.Top(mounts, filepath.Join(serversDir, id)); ok && loopVolume(m) {
			l.LoopMounted = true
		}
		if l.Image != "" || l.LoopMounted || l.Record || l.ImageUnknown {
			out = append(out, l)
		}
	}
	return out, nil
}

// ext4 superblock layout (offset 1024 in the image).
const (
	superOffset    = 1024
	magicOffset    = 0x38
	incompatOffset = 0x60
	ext4Magic      = 0xEF53
	// incompatRecover is EXT4_FEATURE_INCOMPAT_RECOVER (needs_recovery).
	incompatRecover = 0x0004
)

// CheckImage reads the ext4 superblock of an image (read-only) and refuses
// one that needs journal recovery.
func CheckImage(image string) error {
	f, err := os.Open(image) //nolint:gosec // <volume-dir>/<validated id>.img, daemon value
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var sb [1024]byte
	if _, err = f.ReadAt(sb[:], superOffset); err != nil {
		return ErrNotImage
	}
	if binary.LittleEndian.Uint16(sb[magicOffset:]) != ext4Magic {
		return ErrNotImage
	}
	if binary.LittleEndian.Uint32(sb[incompatOffset:])&incompatRecover != 0 {
		return ErrNeedsRecovery
	}
	return nil
}

// Mounted is a read-only attached and mounted image.
type Mounted struct {
	h      Host
	Device string
	Target string
	// image, when set, is the only backing file Unmount detaches.
	image string
}

// MountReadOnly attaches image with losetup --read-only and mounts it
// ro,nosuid,nodev,noexec at target (created 0700 if missing). An ext4 that
// needs journal recovery returns ErrNeedsRecovery before any attach.
// Idempotent: an image already attached and mounted at target is reused.
func MountReadOnly(ctx context.Context, h Host, image, target string) (Mounted, error) {
	if err := CheckImage(image); err != nil {
		return Mounted{}, err
	}
	if err := os.MkdirAll(target, 0o700); err != nil {
		return Mounted{}, err
	}
	device, err := h.attached(image)
	if err != nil {
		return Mounted{}, err
	}
	// Only a read-only attachment is reused (resume after a restart); a
	// read-write one (the old daemon's) is never mounted: a new
	// --read-only device is attached instead.
	if device != "" && !h.readOnly(device) {
		device = ""
	}
	if device == "" {
		out, err := h.Runner.Run(ctx, []string{"losetup", "--read-only", "--find", "--show", "--", image})
		if err != nil {
			return Mounted{}, err
		}
		device = strings.TrimSpace(string(out))
		if !loopDevice(device) {
			return Mounted{}, errors.New("legacyvolume: unexpected losetup output")
		}
	}
	m := Mounted{h: h, Device: device, Target: target, image: image}
	mounted, err := h.mountedAt(target)
	if err != nil {
		return m, err
	}
	if !mounted {
		// A loop device whose previous binding is still being torn down can
		// answer the first mount with EIO; retry briefly.
		for attempt := 0; ; attempt++ {
			if err = h.Mount(device, target, "ext4", mountFlags); err == nil || !errors.Is(err, syscall.EIO) || attempt == 4 {
				break
			}
			if !backoff.Wait(ctx, 200*time.Millisecond) {
				return m, ctx.Err()
			}
		}
		if err != nil {
			return m, err
		}
	}
	return m, nil
}

// Unmount unmounts the target and detaches the device; idempotent.
func (m Mounted) Unmount(ctx context.Context) error {
	if m.Target != "" {
		if mounted, err := m.h.mountedAt(m.Target); err != nil {
			return err
		} else if mounted {
			if err = m.h.Unmount(m.Target); err != nil {
				return err
			}
		}
	}
	if m.Device != "" && loopDevice(m.Device) {
		if attachedTo, _ := m.h.backing(m.Device); attachedTo != "" {
			// Review R2: re-read the binding right before the detach. A
			// device freed (autoclear) and taken by another attach since the
			// caller's check has another backing file and is left alone.
			// losetup detaches by name, so a window from this read to its
			// LOOP_CLR_FD remains; only the daemon attaches loop devices,
			// and only read-only for a migration source, so a detach in that
			// window costs the other migration a retried mount, not data.
			if m.image != "" && !sameFile(attachedTo, m.image) {
				m.h.logger().Warn("loop device not detached; its backing file changed", "device", m.Device, "backing_file", attachedTo)
				return nil
			}
			// --detach takes the device as its option argument; it is a
			// daemon value validated as /dev/loopN (S-12).
			if _, err := m.h.Runner.Run(ctx, []string{"losetup", "--detach", m.Device}); err != nil {
				return err
			}
			// The detach completes asynchronously; wait (≤ 5 s) until the
			// device has no backing file, so a new attach gets a clean one.
			for i := 0; i < 25; i++ {
				if b, _ := m.h.backing(m.Device); b == "" {
					break
				}
				if !backoff.Wait(ctx, 200*time.Millisecond) {
					return ctx.Err()
				}
			}
		}
	}
	return nil
}

// maxStacked bounds the mounts DetachFromDataDir removes from one path.
const maxStacked = 16

// DetachFromDataDir unmounts every loop volume mounted on dataDir (the
// migration's source_mounted phase, quiesce and the delete leftovers);
// idempotent. A loop device is detached only when it is the server's own
// image (backing_file is image) and no other mount of the device is left
// (review F2); otherwise it is only unmounted from dataDir and the refusal
// is logged, so a loop device the daemon does not own (one backing the
// servers filesystem, an operator's) is never detached.
func DetachFromDataDir(ctx context.Context, h Host, dataDir, image string) error {
	for range maxStacked {
		mounts, err := h.mounts()
		if err != nil {
			return err
		}
		m, ok := resources.Top(mounts, dataDir)
		if !ok || !loopVolume(m) {
			return nil
		}
		if err = h.Unmount(dataDir); err != nil {
			return err
		}
		if mounts, err = h.mounts(); err != nil {
			return err
		}
		device, refused := h.detachable(m, image, mounts)
		if refused != "" {
			h.logger().Warn("loop device unmounted from the data directory but not detached", "path", dataDir, "device", fmt.Sprintf("%d:%d", m.Major, m.Minor), "reason", refused)
			continue
		}
		if err = (Mounted{h: h, Device: device, image: image}).Unmount(ctx); err != nil {
			return err
		}
	}
	return errors.New("legacyvolume: too many mounts stacked on the data directory")
}

// detachable returns the loop device of m when DetachFromDataDir may detach
// it, or the reason it may not.
func (h Host) detachable(m resources.Mount, image string, mounts []resources.Mount) (device, refused string) {
	device, err := h.loopByNumber(m.Major, m.Minor)
	if err != nil {
		return "", "the loop device is not in sysfs"
	}
	backing, _ := h.backing(device)
	if image == "" || backing == "" || !sameFile(backing, image) {
		return "", "the backing file is not the server's legacy image"
	}
	for _, o := range mounts {
		if o.Major == m.Major && o.Minor == m.Minor {
			return "", "the loop device is still mounted at " + o.MountPoint
		}
	}
	return device, ""
}

// sameFile reports backing (the kernel's canonical path) as image, also
// when image is reached through a symlinked --volume-dir.
func sameFile(backing, image string) bool {
	if backing == image {
		return true
	}
	resolved, err := filepath.EvalSymlinks(image)
	return err == nil && backing == resolved
}

// loopByNumber resolves a device number to /dev/loopN through
// <sysfs>/dev/block/<maj:min> (review F3: the mount source is the string
// the mounter passed, the device number is the kernel's).
func (h Host) loopByNumber(major, minor uint32) (string, error) {
	if major != loopMajor {
		return "", errors.New("legacyvolume: not a loop device")
	}
	link, err := os.Readlink(filepath.Join(h.SysfsRoot, "dev", "block", fmt.Sprintf("%d:%d", major, minor)))
	if err != nil {
		return "", err
	}
	device := "/dev/" + filepath.Base(link)
	if !loopDevice(device) {
		return "", errors.New("legacyvolume: not a loop device")
	}
	return device, nil
}

func (h Host) mounts() ([]resources.Mount, error) {
	f, err := h.Mountinfo()
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return resources.ParseMountinfo(f)
}

func (h Host) logger() *slog.Logger {
	if h.Logger != nil {
		return h.Logger
	}
	return slog.Default()
}

func (h Host) mountedAt(target string) (bool, error) {
	mounts, err := h.mounts()
	if err != nil {
		return false, err
	}
	_, ok := resources.Top(mounts, target)
	return ok, nil
}

// attached returns the loop device backing image (sysfs), or "".
func (h Host) attached(image string) (string, error) {
	devices, err := filepath.Glob(filepath.Join(h.SysfsRoot, "block", "loop*", "loop", "backing_file"))
	if err != nil {
		return "", err
	}
	for _, d := range devices {
		b, err := readBounded(d)
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(b)) == image {
			return "/dev/" + filepath.Base(filepath.Dir(filepath.Dir(d))), nil
		}
	}
	return "", nil
}

// readOnly reports /sys/block/<loopN>/ro = 1.
func (h Host) readOnly(device string) bool {
	b, err := readBounded(filepath.Join(h.SysfsRoot, "block", filepath.Base(device), "ro"))
	return err == nil && strings.TrimSpace(string(b)) == "1"
}

// backing returns the backing file of a loop device, or "" when detached.
func (h Host) backing(device string) (string, error) {
	b, err := readBounded(filepath.Join(h.SysfsRoot, "block", filepath.Base(device), "loop", "backing_file"))
	if err != nil {
		return "", nil //nolint:nilerr // no backing_file: not attached
	}
	return strings.TrimSpace(string(b)), nil
}

func readBounded(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // sysfs attribute of a loop device
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, resources.MaxFileBytes))
}

// loopMajor is LOOP_MAJOR (include/uapi/linux/major.h).
const loopMajor = 7

// loopVolume reports a loop volume: the whole filesystem of a loop device
// mounted (root "/"), as SPEC-0002 mounted an image on the data directory.
// A bind mount of a directory on a loop-backed filesystem (the quota self
// bind on a servers dir that lives on a loop device) has the same device,
// but its root is that directory, not "/": it is no legacy volume and is
// never unmounted or detached here. The device is identified by its
// kernel device number, not by the mount source string (review F3).
func loopVolume(m resources.Mount) bool {
	return m.Root == "/" && m.Major == loopMajor
}

func loopDevice(device string) bool {
	n, ok := strings.CutPrefix(device, "/dev/loop")
	if !ok || n == "" || len(n) > 6 {
		return false
	}
	for _, c := range n {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
