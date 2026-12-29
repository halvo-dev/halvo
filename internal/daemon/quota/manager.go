//go:build linux || darwin

package quota

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

type attributes struct {
	ID      uint32
	Inherit bool
}
type kernelQuota struct {
	Used, Limit int64
	Occupied    bool
}
type kernel interface {
	attr(*os.File) (attributes, error)
	assign(*os.File, uint32) error
	get(uint32) (kernelQuota, error)
	set(uint32, int64) error
	mounted(string) (mountState, error)
	bind(*os.File) error
	remount(*os.File) error
	probe(context.Context, Config, uint32, string) error
	// unmount removes the top mount at target (the self bind mount) without
	// following a link at its last component.
	unmount(target string) error
}

// mountState is the top mount at a data directory: none, a bind without
// nosuid,nodev (a crash between bind and remount), or the complete self mount.
type mountState int

const (
	mountNone mountState = iota
	mountBound
	mountOK
)

// Manager serializes its allocator and every mutation. The daemon additionally
// holds its node admission lock around admissions and resource updates.
type Manager struct {
	mu   sync.Mutex
	cfg  Config
	mode Mode
	dir  *os.File
	k    kernel
}

func Detect(ctx context.Context, c Config) (*Manager, Report, error) {
	if c.FirstID == 0 && c.LastID == 0 {
		c.FirstID = 1000000
		c.LastID = 1999999
	}
	if c.ProjidPath == "" {
		c.ProjidPath = "/etc/projid"
	}
	if c.Store == nil || c.FirstID == 0 || c.FirstID >= c.LastID || (!c.BackupRepositories && (c.Owner.UID < 1 || c.Owner.GID < 1)) || c.Owner.UID < 0 || c.Owner.GID < 0 || uint64(c.Owner.UID) > math.MaxUint32-1 || uint64(c.Owner.GID) > math.MaxUint32-1 || c.MinFreeBytes < 0 {
		return nil, Report{}, ErrInvalidConfig
	}
	if c.MinFreeBytes == 0 {
		c.MinFreeBytes = 1 << 30
	}
	if err := ctx.Err(); err != nil {
		return nil, Report{}, err
	}
	dir, k, report, err := platform(c)
	if err != nil {
		return nil, report, err
	}
	m := &Manager{cfg: c, mode: ModeMeasured, dir: dir, k: k}
	probeConfig := c
	// Repository roots belong to root; the enforcement probe must still
	// execute as an unprivileged identity without quota-bypass capabilities.
	if c.BackupRepositories {
		probeConfig.Owner.UID, probeConfig.Owner.GID = 65534, 65534
	}
	// Durably reserve the probe key even on fallback filesystems.
	key := ""
	rows, err := c.Store.Projects(ctx)
	if err != nil {
		_ = dir.Close()
		return nil, report, err
	}
	for server, id := range rows {
		if id == c.LastID {
			if !validProbeKey(server) || key != "" {
				report.ProbeError = ErrProbeIDConflict.Error()
				return m, report, nil
			}
			key = server
		}
	}
	exists := key != ""
	if !exists {
		key = newProbeKey()
		err = c.Store.Insert(ctx, key, c.LastID)
	}
	if err != nil {
		_ = dir.Close()
		return nil, report, err
	}
	used, err := m.projid()
	if err == nil && used[c.LastID] {
		err = ErrProbeIDConflict
	}
	if err == nil && exists {
		if cleaner, ok := k.(interface {
			cleanupProbe(context.Context, Config, uint32, string) error
		}); ok {
			err = cleaner.cleanupProbe(ctx, probeConfig, c.LastID, key)
		}
	}
	if err == nil {
		q, e := k.get(c.LastID)
		err = e
		if err == nil && q.Occupied {
			err = ErrProbeIDConflict
		}
	}
	if err == nil {

		err = k.probe(ctx, probeConfig, c.LastID, key)
	}
	if err != nil {
		report.ProbeError = err.Error()
	} else if c.UsernsRemap {
		m.mode = ModeProjectQuota
	} else {
		m.mode = ModeProjectQuotaWithoutUserns
	}
	report.Mode = m.mode
	return m, report, nil
}

func (m *Manager) Mode() Mode { return m.mode }

// Close releases the pinned data filesystem descriptor after daemon shutdown.
func (m *Manager) Close() error {
	if k, ok := m.k.(io.Closer); ok {
		_ = k.Close()
	}
	return m.dir.Close()
}
func (m *Manager) Dir(id string) string {
	if !m.validRootID(id) {
		return ""
	}
	return filepath.Join(m.cfg.ServersDir, id)
}
func (m *Manager) hook(step string) error {
	if m.cfg.Hook != nil {
		return m.cfg.Hook(step)
	}
	return nil
}
func (m *Manager) projid() (map[uint32]bool, error) {
	fd, err := unix.Open(m.cfg.ProjidPath, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return map[uint32]bool{}, nil
	}
	if err != nil {
		return nil, ErrInvalidConfig
	}
	f := os.NewFile(uintptr(fd), "projid")
	defer func() { _ = f.Close() }()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size > 1<<20 {
		return nil, ErrInvalidConfig
	}
	return readProjid(f)
}
func (m *Manager) allocate(ctx context.Context, server string) (uint32, error) {
	if id, ok, err := m.cfg.Store.Project(ctx, server); err != nil || ok {
		if err == nil && (id < m.cfg.FirstID || id >= m.cfg.LastID) {
			return 0, ErrForeignProject
		}
		return id, err
	}
	rows, err := m.cfg.Store.Projects(ctx)
	if err != nil {
		return 0, err
	}
	used, err := m.projid()
	if err != nil {
		return 0, err
	}
	for _, id := range rows {
		used[id] = true
	}
	for id := m.cfg.FirstID; id < m.cfg.LastID; id++ {
		if err = ctx.Err(); err != nil {
			return 0, err
		}
		if used[id] {
			continue
		}
		q, err := m.k.get(id)
		if err != nil {
			return 0, err
		}
		if q.Occupied {
			continue
		}
		if err = m.cfg.Store.Insert(ctx, server, id); err != nil {
			return 0, err
		}
		if err = m.hook("row"); err != nil {
			return 0, err
		}
		return id, nil
	}
	return 0, ErrNoID
}
func validLimit(n int64) bool { return n == Unlimited || (n > 0 && n <= math.MaxInt64-1023) }
func (m *Manager) open(name string) (*os.File, error) {
	fd, err := unix.Openat(int(m.dir.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "data")
	var a, b unix.Stat_t
	if err = unix.Fstat(fd, &a); err == nil {
		err = unix.Fstat(int(m.dir.Fd()), &b)
	}
	if err == nil && a.Dev != b.Dev {
		err = ErrForeignProject
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
func (m *Manager) check(id string, limit int64) error {
	if !m.validRootID(id) || !validLimit(limit) {
		return ErrInvalidArgument
	}
	return nil
}

func (m *Manager) Provision(ctx context.Context, id string, limit int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(id, limit); err != nil {
		return err
	}
	return m.ensure(ctx, id, limit, false, nil, fs.ScanBudget{})
}

func (m *Manager) Verify(ctx context.Context, id string, limit int64) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.verify(ctx, id, limit)
}
func (m *Manager) verify(ctx context.Context, id string, limit int64) (Status, error) {
	s := Status{}
	if err := m.check(id, limit); err != nil {
		return s, err
	}
	if err := ctx.Err(); err != nil {
		return s, err
	}
	f, err := m.open(id)
	if errors.Is(err, unix.ENOENT) {
		s.Deviations = []string{"missing"}
		return s, nil
	}
	if err != nil {
		return s, err
	}
	defer func() { _ = f.Close() }()
	mounted, err := m.k.mounted(m.Dir(id))
	if err != nil {
		return s, err
	}
	if mounted != mountOK {
		s.Deviations = append(s.Deviations, "mount_missing")
	}
	if m.mode != ModeMeasured {
		a, err := m.k.attr(f)
		if err != nil {
			return s, err
		}
		project, ok, err := m.cfg.Store.Project(ctx, id)
		if err != nil {
			return s, err
		}
		switch {
		case !ok && a.ID != 0:
			s.Deviations = append(s.Deviations, "foreign_project")
		case !ok || a.ID == 0 || !a.Inherit:
			s.Deviations = append(s.Deviations, "attribute_missing")
		case a.ID != project:
			s.Deviations = append(s.Deviations, "attribute_differs")
		}
		if ok {
			q, err := m.k.get(project)
			if err != nil {
				return s, err
			}
			if q.Limit != kernelLimit(limit) {
				s.Deviations = append(s.Deviations, "limit_differs")
			}
		}
	}
	s.OK = len(s.Deviations) == 0
	return s, nil
}

func (m *Manager) Repair(ctx context.Context, id string, limit int64, gate *fs.RepairGate, budget fs.ScanBudget) error {
	if gate == nil {
		return ErrInvalidArgument
	}
	release, err := gate.Acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err = m.check(id, limit); err != nil {
		return err
	}
	return m.ensure(ctx, id, limit, true, gate, budget)
}

func (m *Manager) ensure(ctx context.Context, id string, limit int64, repair bool, gate *fs.RepairGate, budget fs.ScanBudget) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	project, hasRow, err := m.cfg.Store.Project(ctx, id)
	if err != nil {
		return err
	}
	f, err := m.open(id)
	if errors.Is(err, unix.ENOENT) {
		if err = unix.Mkdirat(int(m.dir.Fd()), id, 0750); err != nil {
			return err
		}
		f, err = m.open(id)
		if err != nil {
			return err
		}
		if err = unix.Fchown(int(f.Fd()), m.cfg.Owner.UID, m.cfg.Owner.GID); err == nil {
			err = unix.Fchmod(int(f.Fd()), 0750)
		}
		if err == nil {
			err = m.dir.Sync()
		}
		if err == nil {
			err = m.hook("directory")
		}
	}
	if err != nil {
		if f != nil {
			_ = f.Close()
		}
		return err
	}
	defer func() { _ = f.Close() }()
	var a attributes
	if m.mode != ModeMeasured {
		a, err = m.k.attr(f)
		if err != nil {
			return err
		}
		if !hasRow && a.ID != 0 {
			return ErrForeignProject
		}
		if !repair && !hasRow {
			entries, e := f.ReadDir(1)
			if e != nil && !errors.Is(e, io.EOF) {
				return e
			}
			if len(entries) != 0 {
				return ErrForeignProject
			}
		}
	}
	mounted, err := m.k.mounted(m.Dir(id))
	if err != nil {
		return err
	}
	if mounted == mountNone {
		if err = m.k.bind(f); err != nil {
			return err
		}
		if err = m.hook("bind"); err != nil {
			return err
		}
	}
	if mounted != mountOK {
		if err = m.k.remount(f); err != nil {
			return err
		}
		if err = m.hook("mount"); err != nil {
			return err
		}
	}
	if m.mode == ModeMeasured {
		return nil
	}
	if !hasRow {
		project, err = m.allocate(ctx, id)
		if err != nil {
			return err
		}
	}
	tree := repair // A prior crash may have set the root attribute before finishing the tree.
	if a.ID != project || !a.Inherit {
		if err = m.k.assign(f, project); err != nil {
			return err
		}
		if err = m.hook("attribute"); err != nil {
			return err
		}
	}
	if tree {
		owner := fs.Owner{UID: m.cfg.Owner.UID, GID: m.cfg.Owner.GID}
		if m.cfg.BackupRepositories {
			// Repository roots belong to root, which fs never takes as the
			// owner; the walk only sets project attributes and creates
			// nothing, so the unprivileged probe identity stands in.
			owner = fs.Owner{UID: 65534, GID: 65534}
		}
		root, err := fs.New(ctx, m.Dir(id), fs.Config{QuotaBytes: math.MaxInt64, Options: fs.Options{Owner: owner, MinFreeBytes: 1}, Gate: gate, ScanBudget: budget})
		if err != nil {
			return err
		}
		// The gate is already held exclusively by Repair; SetProjectTree uses
		// only the metadata gate, so it cannot recursively enter the RW gate.
		err = root.SetProjectTree(ctx, project)
		_ = root.Close(context.WithoutCancel(ctx))
		if errors.Is(err, fs.ErrLimitExceeded) || errors.Is(err, context.DeadlineExceeded) {
			return ErrRepairLimit
		}
		if err != nil {
			return err
		}
		if err = m.hook("tree"); err != nil {
			return err
		}
	}
	if err = m.setLimit(ctx, id, limit); err != nil {
		return err
	}
	if err = m.hook("limit"); err != nil {
		return err
	}
	s, err := m.verify(ctx, id, limit)
	if err != nil {
		return err
	}
	if !s.OK {
		return fmt.Errorf("quota verification failed: %s", s.Deviations)
	}
	return nil
}

func kernelLimit(limit int64) int64 {
	if limit == Unlimited {
		return 0
	}
	return (limit + 1023) / 1024 * 1024
}
func (m *Manager) SetLimit(ctx context.Context, id string, limit int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(id, limit); err != nil {
		return err
	}
	return m.setLimit(ctx, id, limit)
}
func (m *Manager) setLimit(ctx context.Context, id string, limit int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.mode == ModeMeasured {
		return ErrNoProject
	}
	project, ok, err := m.cfg.Store.Project(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNoProject
	}
	old, err := m.k.get(project)
	if err != nil {
		return err
	}
	next := kernelLimit(limit)
	if limit != Unlimited && old.Used > limit {
		return ErrUsageAboveLimit
	}
	if old.Limit == next {
		return nil
	}
	if next != 0 && old.Used > next {
		return ErrUsageAboveLimit
	}
	if err = m.k.set(project, next); err != nil {
		return err
	}
	if next != 0 && (old.Limit == 0 || next < old.Limit) {
		q, e := m.k.get(project)
		if e != nil || q.Used > limit {
			rollback := m.k.set(project, old.Limit)
			if e != nil {
				return errors.Join(e, rollback)
			}
			return errors.Join(ErrUsageAboveLimit, rollback)
		}
	}
	return nil
}
func (m *Manager) Usage(ctx context.Context, id string) (int64, int64, error) {
	// Read paths must not acquire the mutation mutex: a ledger provider can
	// call Committed while Repair holds it and enters fs accounting (D7).
	return m.usage(ctx, id)
}
func (m *Manager) usage(ctx context.Context, id string) (int64, int64, error) {
	if !m.validRootID(id) {
		return 0, 0, ErrInvalidArgument
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	if m.mode == ModeMeasured {
		return 0, 0, ErrNoProject
	}
	project, ok, err := m.cfg.Store.Project(ctx, id)
	if err != nil {
		return 0, 0, err
	}
	if !ok {
		return 0, 0, ErrNoProject
	}
	q, err := m.k.get(project)
	return q.Used, q.Limit, err
}
func (m *Manager) Committed(ctx context.Context, quotas map[string]int64, exclude string) (int64, error) {
	var total int64
	keys := make([]string, 0, len(quotas))
	for id := range quotas {
		keys = append(keys, id)
	}
	slices.Sort(keys)
	for _, id := range keys {
		limit := quotas[id]
		if id == exclude || limit == Unlimited {
			continue
		}
		if !validLimit(limit) {
			return 0, ErrInvalidArgument
		}
		used, _, err := m.usage(ctx, id)
		if err != nil {
			return 0, err
		}
		headroom := max(int64(0), limit-used)
		if headroom > math.MaxInt64-total {
			return 0, ErrInvalidArgument
		}
		total += headroom
	}
	return total, nil
}

func (m *Manager) Stage(ctx context.Context, id string, limit int64) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(id, limit); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	name := ".migrating-" + id
	// An existing entry has no proven migration identity here. The journal
	// owner must verify and clean it; Stage never adopts or removes it.
	if err := unix.Mkdirat(int(m.dir.Fd()), name, 0700); err != nil {
		return "", err
	}
	f, err := m.open(name)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	if err = unix.Fchown(int(f.Fd()), 0, 0); err == nil {
		err = unix.Fchmod(int(f.Fd()), 0700)
	}
	if err != nil {
		return "", err
	}
	if m.mode != ModeMeasured {
		project, err := m.allocate(ctx, id)
		if err != nil {
			return "", err
		}
		if err = m.k.assign(f, project); err != nil {
			return "", err
		}
		if err = m.setLimit(ctx, id, limit); err != nil {
			return "", err
		}
	}
	if err = m.dir.Sync(); err != nil {
		return "", err
	}
	return filepath.Join(m.cfg.ServersDir, name), nil
}

func (m *Manager) validRootID(id string) bool {
	if m.cfg.BackupRepositories {
		return ids.Valid(ids.BackupRepository, id)
	}
	return ids.Valid(ids.Server, id)
}
