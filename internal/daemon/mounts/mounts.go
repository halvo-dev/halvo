// Package mounts applies the admin-defined mounts of SPEC-0011 (D15–D19,
// D31–D35, D38, D47(5)) on the daemon side. The panel cannot override these
// rules (T-P04): every ServerSpec.mounts entry is re-validated at every
// start, its source is resolved beneath one --mount-root with openat2
// (RESOLVE_BENEATH|RESOLVE_NO_SYMLINKS) one component at a time from the
// root fd, every directory from the root down to the source's parent is
// checked for container-writability (owner, mode, POSIX ACL), and the
// opened source fd itself is cloned with open_tree, restricted with
// mount_setattr (nosuid, nodev, ro or noexec) and attached with move_mount
// to a daemon-owned staging point that Docker binds non-recursively. A
// mount that fails any rule is skipped and reported; the start continues
// without it (T-X02). Which targets a mount may have is the rule of
// internal/shared/mounttarget; one below the server's data directory also
// needs --allow-data-mount-targets (SPEC-0017 D6). Both hold for the place to
// which the symlinks of the image lead the target (resolve.go).
package mounts

import (
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/mounttarget"
)

// Skip reasons (contracts/errors.yaml, SkippedMount.reason).
const (
	ReasonInvalid        = "mount_invalid"
	ReasonSharesFS       = "mount_shares_filesystem"
	ReasonNotAllowed     = "mount_not_allowed"
	stagingDirectoryMode = 0o700
)

// systemRoots are refused as --mount-root, together with everything
// beneath them and every root containing them (D16, D33). "/" is refused
// exactly (everything lies beneath it).
var systemRoots = []string{"/etc", "/root", "/boot", "/usr", "/proc", "/sys", "/dev", "/run", "/var/run", "/var/lib/docker"}

// beneath reports whether p is below dir (both valid absolute paths).
func beneath(p, dir string) bool {
	return dir == "/" || strings.HasPrefix(p, dir+"/")
}

// ValidateRoots checks the --mount-root values at daemon start (D33): valid
// paths that are not /, not a system directory, not one of the daemon's
// own directories (forbidden: Docker's data root, --state-dir,
// --servers-dir, --backups-dir, the config and key directories), and
// neither beneath nor containing one of them.
func ValidateRoots(roots, forbidden []string) error {
	if len(roots) == 0 {
		return nil
	}
	refused := slices.Clone(systemRoots)
	for _, f := range forbidden {
		if f == "" {
			continue
		}
		abs, err := filepath.Abs(f)
		if err != nil {
			return errors.New("mounts: forbidden directory: " + err.Error())
		}
		refused = append(refused, abs)
	}
	for _, root := range roots {
		if root == "/" || !mounttarget.ValidPath(root) || filepath.Clean(root) != root {
			return errors.New("--mount-root must be a clean absolute path other than /")
		}
		for _, f := range refused {
			if f == "/" || root == f || beneath(root, f) || beneath(f, root) {
				return errors.New("--mount-root " + root + " is or overlaps a refused directory (" + f + "); choose a dedicated directory such as /srv/halvo/mounts")
			}
		}
	}
	// Review L3: no root may equal or lie beneath another; an inner root's
	// ancestors would escape the parent checks.
	for i, a := range roots {
		for _, b := range roots[i+1:] {
			if a == b || beneath(a, b) || beneath(b, a) {
				return errors.New("--mount-root " + a + " and " + b + " overlap; give only the outer one")
			}
		}
	}
	return nil
}

// Identity is the set of host IDs a container can act as (D16, D33): the
// container user and group, and with userns-remap every remapped ID.
type Identity struct {
	UIDs, GIDs []IDRange
}

// IDRange is the half-open host ID range [First, First+Size).
type IDRange struct{ First, Size uint64 }

func (r IDRange) has(id uint32) bool {
	return uint64(id) >= r.First && uint64(id)-r.First < r.Size
}

// ContainerIdentity is the container user's host identity: the configured
// IDs themselves and, with userns-remap, the whole subordinate ranges (the
// container's root and every other ID map there).
func ContainerIdentity(container idmap.IDs, m idmap.Mapping) Identity {
	id := Identity{UIDs: []IDRange{{First: uint64(container.UID), Size: 1}}, GIDs: []IDRange{{First: uint64(container.GID), Size: 1}}} //nolint:gosec // config bounds the IDs to 32 bits
	if m.Remapped {
		id.UIDs = append(id.UIDs, IDRange{First: uint64(m.UIDBase), Size: uint64(m.UIDSize)}) //nolint:gosec // idmap bounds the range
		id.GIDs = append(id.GIDs, IDRange{First: uint64(m.GIDBase), Size: uint64(m.GIDSize)}) //nolint:gosec // idmap bounds the range
	}
	if m.Rootless {
		id.UIDs = append(id.UIDs, IDRange{First: uint64(max(m.RootUID, 0)), Size: 1})
		id.GIDs = append(id.GIDs, IDRange{First: uint64(max(m.RootGID, 0)), Size: 1})
	}
	return id
}

func (i Identity) uid(id uint32) bool {
	return slices.ContainsFunc(i.UIDs, func(r IDRange) bool { return r.has(id) })
}

func (i Identity) gid(id uint32) bool {
	return slices.ContainsFunc(i.GIDs, func(r IDRange) bool { return r.has(id) })
}

// Config configures a Stager.
type Config struct {
	// Roots are the --mount-root values (default none: no mounts, D16).
	Roots []string
	// StagingDir holds the staging points <server_id>/<mount_id> (D31); it
	// is created root 0700.
	StagingDir string
	// Forbidden are the daemon's own directories of D33 (see ValidateRoots).
	Forbidden []string
	// SharedFS are --servers-dir, --backups-dir and --state-dir: a writable
	// mount on one of their filesystems is refused (D34).
	SharedFS []string
	// Container is the container identity of the parent checks.
	Container Identity
	// Owners are the --mount-owner-uid values: besides root, the only
	// UIDs that may own a directory from a root to a source (D33).
	Owners []uint32
	// DataTargets is --allow-data-mount-targets: the operator accepts targets
	// below the data directory of a server (SPEC-0017 D6).
	DataTargets bool
	// DockerPID is set when halvod runs in its Docker image (SPEC-0017 D14)
	// and so in a mount namespace of its own: a process of dockerd's mount
	// namespace. The staging directory must be a mount shared with it (Shared)
	// and stays shared, or dockerd does not see the staging points, and every
	// root must receive the mounts of the host (Receives). 0: halvod is in the
	// host's mount namespace, and the staging directory is private.
	DockerPID int
	Logger    *slog.Logger
}

// Stager prepares and releases the staging mounts of server containers.
type Stager struct {
	cfg Config
	mu  sync.Mutex
	os  kernel
}

// kernel is the OS side of a Stager (the Linux system; a fake in tests).
type kernel interface {
	// stage resolves and checks root/rel and mounts it at the staging
	// point of (server, mount), returning that path.
	stage(serverID, mountID, root string, rel []string, readOnly bool) (string, error)
	release(serverID string) error
	servers() ([]string, error)
	// verifyIn returns the mount IDs whose target in rootDir is not the
	// staged source.
	verifyIn(serverID, rootDir string, binds []runtime.Mount) []string
}

// The refusals of Shared and Receives.
var (
	ErrNotShared   = errors.New("not shared with the host")
	ErrNotReceived = errors.New("the mounts of the host do not reach it")
)

// errShares marks the D34 refusal, errNotAllowed a target below the data
// directory without the operator's consent.
var (
	errShares     = errors.New("mounts: writable mount on a Halvo filesystem")
	errNotAllowed = errors.New("target below the data directory without --allow-data-mount-targets")
	errOverlap    = errors.New("target overlaps another mount")
)

// New validates the roots (D33) and opens the staging directory.
func New(cfg Config) (*Stager, error) {
	if !filepath.IsAbs(cfg.StagingDir) || filepath.Clean(cfg.StagingDir) != cfg.StagingDir {
		return nil, errors.New("mounts: staging directory must be a clean absolute path")
	}
	if err := ValidateRoots(cfg.Roots, cfg.Forbidden); err != nil {
		return nil, err
	}
	if cfg.DockerPID < 0 {
		return nil, errors.New("mounts: invalid Docker process")
	}
	for _, uid := range cfg.Owners {
		if cfg.Container.uid(uid) {
			return nil, errors.New("--mount-owner-uid must not be a container or remapped ID")
		}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	s := &Stager{cfg: cfg}
	system, err := openSystem(cfg)
	if err != nil {
		return nil, err
	}
	s.os = system
	return s, nil
}

// refusals applies the rules that need no look at the host: IDs, paths, the
// target rule, the operator's consent and overlapping targets. An entry is nil
// for a mount that passes.
func (s *Stager) refusals(specs []*daemonv1.Mount) []error {
	reasons := make([]error, len(specs))
	seen := map[string]bool{}
	for i, m := range specs {
		switch {
		case m == nil || !ids.Valid(ids.Mount, m.GetMountId()) || seen[m.GetMountId()]:
			reasons[i] = errors.New("invalid or duplicate mount ID")
		case !mounttarget.ValidPath(m.GetSourcePath()) || !mounttarget.Valid(m.GetTargetPath()):
			reasons[i] = errors.New("source or target path refused")
		case mounttarget.InDataDir(m.GetTargetPath()) && !s.cfg.DataTargets:
			reasons[i] = errNotAllowed
		case len(s.cfg.Roots) == 0:
			reasons[i] = errors.New("no --mount-root configured")
		}
		if m != nil {
			seen[m.GetMountId()] = true
		}
	}
	// D17: no target may equal, contain or lie beneath another target of
	// the same server; every overlapping entry is skipped (order-free).
	for i, a := range specs {
		for j, b := range specs {
			if i != j && reasons[i] == nil && b != nil && mounttarget.Valid(b.GetTargetPath()) && mounttarget.Overlap(a.GetTargetPath(), b.GetTargetPath()) {
				reasons[i] = errOverlap
			}
		}
	}
	return reasons
}

// placed are the refusals with the same rules applied again to the places of
// the targets in the container. at is the result of Resolve; a mount that is
// missing there is refused.
func (s *Stager) placed(specs []*daemonv1.Mount, at map[string]string) []error {
	reasons := s.refusals(specs)
	for i, m := range specs {
		if reasons[i] != nil {
			continue
		}
		place, ok := at[m.GetMountId()]
		switch {
		case !ok:
			reasons[i] = runtime.ErrUnresolved
		case !mounttarget.Valid(place):
			reasons[i] = errors.New("the image leads the target to a refused path")
		case mounttarget.InDataDir(place) && !s.cfg.DataTargets:
			reasons[i] = errNotAllowed
		default:
			for id, other := range at {
				if id != m.GetMountId() && mounttarget.Valid(other) && mounttarget.Overlap(place, other) {
					reasons[i] = errOverlap
				}
			}
		}
	}
	return reasons
}

// DataTargets returns the places below the data directory that Prepare will ask
// its ready function for: none without the operator's consent.
func (s *Stager) DataTargets(specs []*daemonv1.Mount, at map[string]string) []string {
	if s == nil {
		return nil
	}
	var out []string
	reasons := s.placed(specs, at)
	for i, m := range specs {
		if place := at[m.GetMountId()]; reasons[i] == nil && mounttarget.InDataDir(place) {
			out = append(out, place)
		}
	}
	return out
}

// Prepare stages the mounts of one server start (called before the
// container create). It first releases any staging mounts left from an
// earlier start; every refused mount is returned as skipped, in spec order.
// It never fails the start. at is where the targets are in the container
// (Resolve); the binds go there. ready says of a place below the data directory
// that it is a plain directory that nobody can replace until the container has
// started; without ready there is no such mount.
func (s *Stager) Prepare(serverID string, specs []*daemonv1.Mount, at map[string]string, ready func(place string) bool) ([]runtime.Mount, []*daemonv1.SkippedMount) {
	if len(specs) == 0 && s == nil {
		return nil, nil
	}
	skip := func(m *daemonv1.Mount, reason string, detail error) *daemonv1.SkippedMount {
		if s != nil {
			s.cfg.Logger.Warn("mount skipped", "server_id", serverID, "mount_id", m.GetMountId(), "reason", reason, "detail", detail.Error())
		}
		return &daemonv1.SkippedMount{MountId: m.GetMountId(), Reason: reason}
	}
	var skipped []*daemonv1.SkippedMount
	if s == nil || !ids.Valid(ids.Server, serverID) {
		for _, m := range specs {
			skipped = append(skipped, skip(m, ReasonInvalid, errors.New("mounts unavailable")))
		}
		return nil, skipped
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.os.release(serverID); err != nil {
		for _, m := range specs {
			skipped = append(skipped, skip(m, ReasonInvalid, err))
		}
		return nil, skipped
	}
	reasons := s.placed(specs, at)
	for i, m := range specs {
		if place := at[m.GetMountId()]; reasons[i] == nil && mounttarget.InDataDir(place) && (ready == nil || !ready(place)) {
			reasons[i] = errors.New("the mount point in the data directory is no plain directory")
		}
	}
	var binds []runtime.Mount
	for i, m := range specs {
		if reasons[i] == nil {
			root, rel, ok := s.root(m.GetSourcePath())
			if !ok {
				reasons[i] = errors.New("source outside every --mount-root")
			} else if source, err := s.os.stage(serverID, m.GetMountId(), root, rel, m.GetReadOnly()); err != nil {
				reasons[i] = err
			} else {
				binds = append(binds, runtime.Mount{Source: source, Target: at[m.GetMountId()], ReadOnly: m.GetReadOnly()})
			}
		}
		if reasons[i] != nil {
			reason := ReasonInvalid
			switch {
			case errors.Is(reasons[i], errShares):
				reason = ReasonSharesFS
			case errors.Is(reasons[i], errNotAllowed):
				reason = ReasonNotAllowed
			}
			skipped = append(skipped, skip(m, reason, reasons[i]))
		}
	}
	return binds, skipped
}

// root returns the longest --mount-root containing source and the
// relative segments beneath it.
func (s *Stager) root(source string) (string, []string, bool) {
	best := ""
	for _, r := range s.cfg.Roots {
		if (source == r || beneath(source, r)) && len(r) > len(best) {
			best = r
		}
	}
	if best == "" {
		return "", nil, false
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(source, best), "/")
	if rest == "" {
		return best, nil, true
	}
	return best, strings.Split(rest, "/"), true
}

// Verify checks a started container (pid) after its start: the target of every
// bind of a staging point must be the staged source (dev/ino), without a
// symlink on the way to it. Other binds are not looked at. A mismatch usually
// means that dockerd does not see the staging mounts (it runs in another mount
// namespace, review L6); the mount is reported as skipped with mount_invalid.
// The container then sees the empty, root-0700 staging directory, never other
// data. staged are the mounts that the container was created with: one whose
// staging point is not among binds is reported as well.
func (s *Stager) Verify(serverID string, pid int, staged []string, binds []runtime.Mount) []*daemonv1.SkippedMount {
	if s == nil || pid <= 0 {
		return nil
	}
	var out []*daemonv1.SkippedMount
	for _, id := range staged {
		point := filepath.Join(s.cfg.StagingDir, serverID, id)
		if !slices.ContainsFunc(binds, func(b runtime.Mount) bool { return b.Source == point }) {
			s.cfg.Logger.Error("Docker does not name the mount among those of the container; run halvod doctor", "server_id", serverID, "mount_id", id)
			out = append(out, &daemonv1.SkippedMount{MountId: id, Reason: ReasonInvalid})
		}
	}
	binds = slices.DeleteFunc(slices.Clone(binds), func(b runtime.Mount) bool { return !beneath(b.Source, s.cfg.StagingDir) })
	if len(binds) == 0 {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.os.verifyIn(serverID, "/proc/"+strconv.Itoa(pid)+"/root", binds) {
		s.cfg.Logger.Error("mount not at its target in the container: dockerd does not run in halvod's mount namespace, or the target changed during the start; run halvod doctor", "server_id", serverID, "mount_id", id)
		out = append(out, &daemonv1.SkippedMount{MountId: id, Reason: ReasonInvalid})
	}
	return out
}

// Release unmounts and removes every staging point of a server (the
// container stopped or was removed, D31). A missing directory is no error.
func (s *Stager) Release(serverID string) error {
	if s == nil || !ids.Valid(ids.Server, serverID) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.os.release(serverID)
}

// Reconcile releases the staging points of every server keep rejects (at
// daemon start: servers without a running container).
func (s *Stager) Reconcile(keep func(serverID string) bool) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	names, err := s.os.servers()
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range names {
		if !keep(id) {
			errs = append(errs, s.os.release(id))
		}
	}
	return errors.Join(errs...)
}
