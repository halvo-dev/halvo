package backups

import (
	"context"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/shared/atomicfile"
	"github.com/halvo/halvo/internal/shared/recovery"
	"github.com/halvo/halvo/internal/shared/restic"
)

// UnknownPath is retained evidence discovered during a real backend measurement.
type UnknownPath struct {
	Path  string
	Bytes int64
}

// Backend owns full-access storage and sidecars outside the node-writable prefix.
// The S3 adapter additionally lists multipart parts and aborts stale uploads.
type Backend interface {
	Measure(context.Context, Target, Repository) (int64, []UnknownPath, error)
	WriteRecovery(context.Context, Target, Repository, string, []byte) error
	ReadRecovery(context.Context, Target, Repository, string) ([]byte, error)
	RemoveRecovery(context.Context, Target, Repository, string) error
	DeletePath(context.Context, Target, Repository, string) error
	// SnapshotDigest reads one snapshot file and returns restic.SnapshotDigest.
	SnapshotDigest(context.Context, Target, Repository, string) (string, error)
}

// DiskBackend never follows a repository symlink or deletes unknown content
// during measurement, pruning or forgetting. Paths are rooted by os.Root.
type DiskBackend struct{}

// MeasureTarget includes every regular or unknown file under the target root,
// so crash-leftover probe directories and operator-planted data count as well.
func (DiskBackend) MeasureTarget(ctx context.Context, t Target) (int64, error) {
	if t.View.Root == nil || t.View.Kind != openapi.GatewayDisk {
		return 0, unavailable()
	}
	root, err := os.OpenRoot(*t.View.Root)
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	var used int64
	err = fs.WalkDir(root.FS(), ".", func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() < 0 || used > math.MaxInt64-info.Size() {
			return unavailable()
		}
		used += info.Size()
		return nil
	})
	return used, err
}

func diskRoot(t Target, r Repository) (*os.Root, error) {
	if t.View.Kind != openapi.GatewayDisk || t.View.Root == nil {
		return nil, unavailable()
	}
	return os.OpenRoot(filepath.Join(*t.View.Root, r.ID))
}

// Measure counts every entry's on-disk size, including partial objects and
// unknown files. Traversal is bounded by the repository's actual directory.
func (DiskBackend) Measure(ctx context.Context, t Target, r Repository) (int64, []UnknownPath, error) {
	root, err := diskRoot(t, r)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = root.Close() }()
	var used int64
	unknown := []UnknownPath{}
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.IsDir() {
			parts := strings.Split(name, "/")
			known := len(parts) == 1 && (name == "data" || name == "keys" || name == "locks" || name == "index" || name == "snapshots")
			known = known || len(parts) == 2 && parts[0] == "data" && len(parts[1]) == 2 && strings.Trim(parts[1], "0123456789abcdef") == ""
			if !known {
				unknown = append(unknown, UnknownPath{Path: name})
			}
			return nil
		}
		if info.Size() < 0 || used > math.MaxInt64-info.Size() {
			return unavailable()
		}
		used += info.Size()
		known := gatewayproxy.StorageLayout(r.ID, name)
		if !known || !info.Mode().IsRegular() {
			unknown = append(unknown, UnknownPath{Path: name, Bytes: info.Size()})
		}
		return nil
	})
	return used, unknown, err
}

func sidecarPath(t Target, r Repository, fingerprint string) (string, error) {
	if t.View.Kind != openapi.GatewayDisk || t.View.Root == nil || len(fingerprint) != 32 || strings.Trim(fingerprint, "0123456789abcdef") != "" {
		return "", unavailable()
	}
	return filepath.Join(*t.View.Root, ".halvo-recovery", r.ID+"."+fingerprint+".json"), nil
}

// WriteRecovery publishes fingerprint-named files atomically outside the repo.
func (DiskBackend) WriteRecovery(_ context.Context, t Target, r Repository, f string, b []byte) error {
	p, err := sidecarPath(t, r, f)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(p, b, panelFile)
}

// ReadRecovery reads only a bounded, fingerprint-named sidecar.
func (DiskBackend) ReadRecovery(_ context.Context, t Target, r Repository, f string) ([]byte, error) {
	p, err := sidecarPath(t, r, f)
	if err != nil {
		return nil, err
	}
	handle, err := os.Open(p) //nolint:gosec // generated filename, validated fingerprint
	if err != nil {
		return nil, err
	}
	defer func() { _ = handle.Close() }()
	b, err := io.ReadAll(io.LimitReader(handle, 4097))
	if err != nil {
		return nil, err
	}
	if len(b) > 4096 {
		return nil, unavailable()
	}
	return b, nil
}

// RemoveRecovery removes only the explicitly named, verified old sidecar.
func (DiskBackend) RemoveRecovery(_ context.Context, t Target, r Repository, f string) error {
	p, err := sidecarPath(t, r, f)
	if err != nil {
		return err
	}
	err = os.Remove(p)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// DeletePath removes exactly the admin-reviewed entry through an anchored root.
func (DiskBackend) DeletePath(_ context.Context, t Target, r Repository, name string) error {
	root, err := diskRoot(t, r)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	err = root.Remove(name)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// SnapshotDigest hashes one snapshot file through an anchored root.
func (DiskBackend) SnapshotDigest(_ context.Context, t Target, r Repository, snapshot string) (string, error) {
	root, err := diskRoot(t, r)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(snapshotPath(snapshot))
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	return restic.SnapshotDigest(f)
}

// profilePath is SPEC-0006 D118's <root>/.halvo-profile/<name>; the name
// grammar admits no separator and no dot segment.
func profilePath(t Target, name string) (string, error) {
	if t.View.Kind != openapi.GatewayDisk || t.View.Root == nil {
		return "", unavailable()
	}
	if _, _, ok := recovery.ParseProfileName(name); !ok {
		return "", unavailable()
	}
	return filepath.Join(*t.View.Root, recovery.ProfileDir, name), nil
}

// WriteProfile publishes one panel profile atomically (temp file, rename).
func (DiskBackend) WriteProfile(_ context.Context, t Target, name string, data []byte) error {
	if len(data) > recovery.MaxProfileFileBytes {
		return unavailable()
	}
	p, err := profilePath(t, name)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(p, data, panelFile)
}

// RemoveProfile removes one recorded panel profile; a missing file is done.
func (DiskBackend) RemoveProfile(_ context.Context, t Target, name string) error {
	p, err := profilePath(t, name)
	if err != nil {
		return err
	}
	err = os.Remove(p)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
