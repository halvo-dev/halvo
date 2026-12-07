// Package migrate is the automatic loop-volume migration of SPEC-0004
// § Behavior 4 (D47, D57, D58, D66, D75): one server at a time, after the
// startup order of § 1.1 and never inside a command, it stops the server,
// mounts the SPEC-0002 image read-only (internal/daemon/legacyvolume),
// copies it with fs.CopyTree into a quota.Stage directory, verifies the
// copy, exchanges it atomically with the empty data directory and removes
// the image only after the next successful start. Every phase is journaled
// with its absolute deadline before its effect and is idempotent; a crash
// resumes at the journaled phase. The image is never written.
package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"

	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/legacyvolume"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/store"
	"golang.org/x/sys/unix"
)

// Phases of § 4.
const (
	Detected      = "detected"
	Stopping      = "stopping"
	SourceMounted = "source_mounted"
	Sized         = "sized"
	Staged        = "staged"
	Copying       = "copying"
	Verifying     = "verifying"
	Quiescing     = "quiescing"
	Exchanging    = "exchanging"
	Finalizing    = "finalizing"
	Switched      = "switched"
	AwaitingStart = "awaiting_start"
	RemovingImage = "removing_image"
	Done          = "done"
	Failed        = "failed"
)

// Budgets of D66 and § Limits.
const (
	MaxEntries     = 10000000
	SizingDeadline = 30 * time.Minute
	MinCopy        = 30 * time.Minute
	MaxCopy        = 24 * time.Hour
	shortDeadline  = 5 * time.Minute
	exchangeLimit  = time.Minute
	fullHashLimit  = 16 << 30
	smallFile      = 64 << 10
)

// Failure codes.
const (
	codeStorage = "storage_failed"
	codeUsage   = "disk_usage_above_limit"
	codeTimeout = "storage_migration_timeout"
)

// Server is the server-manager side.
type Server interface {
	// Stop stops the server with its stop method (internal-stop:migration:).
	Stop(ctx context.Context, id string) error
	// Running reports whether a container of the server runs.
	Running(id string) bool
	// StopTimeout is the server's stop timeout.
	StopTimeout(id string) time.Duration
}

// Registry closes a server's root-registry entry (quiescing).
type Registry interface {
	Evict(id string)
}

// Dirs is the data-directory manager (internal/daemon/datadir).
type Dirs interface {
	Mountpoint(id string) string
	Stage(ctx context.Context, id string, limit int64) (string, error)
	Admit(ctx context.Context, id string, limit int64) error
	Prepare(ctx context.Context, id string, limit int64) error
	Applied(id string) int64
	Block(id string, code datadir.Failure)
	Unblock(id string)
}

// Job runs the migrations of one node.
type Job struct {
	DB         *store.Store
	Dirs       Dirs
	Server     Server
	Registry   Registry
	Host       legacyvolume.Host
	Ledger     *fs.Ledger
	VolumeDir  string
	ServersDir string
	StateDir   string
	Owner      idmap.IDs
	Reserve    int64
	Logger     *slog.Logger
	// Hook injects a crash after the journal write of each phase in tests.
	Hook func(phase string) error
	// Now is the clock.
	Now func() time.Time

	mu       sync.Mutex
	wake     chan struct{}
	reserved map[string]*fs.Reservation
	mounts   map[string]legacyvolume.Mounted
	// SPEC-0005 D47 (1): servers whose deletion stops their migration, and
	// the cancel and end signal of each running Migrate.
	deleting map[string]bool
	active   map[string]*activeMigration
}

func (j *Job) now() time.Time {
	if j.Now != nil {
		return j.Now()
	}
	return time.Now()
}

func (j *Job) logger() *slog.Logger {
	if j.Logger == nil {
		return slog.Default()
	}
	return j.Logger
}

// Wake schedules a pass (after an UpdateResources raised a quota, D66).
func (j *Job) Wake() {
	j.mu.Lock()
	if j.wake == nil {
		j.wake = make(chan struct{}, 1)
	}
	w := j.wake
	j.mu.Unlock()
	select {
	case w <- struct{}{}:
	default:
	}
}

// Restore re-registers the journaled copy reservations before any root opens
// (§ 1.1 startup order; only the remainder, D75).
func (j *Job) Restore(ctx context.Context) error {
	rows, err := j.DB.Migrations(ctx)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.reserved == nil {
		j.reserved = map[string]*fs.Reservation{}
	}
	for id, m := range rows {
		if m.Reservation > 0 && m.Phase != Done && j.Ledger != nil {
			j.reserved[id] = j.Ledger.Restore(j.ServersDir, m.Reservation)
		}
	}
	return nil
}

// Run migrates every pending server, one at a time, and waits for wakes.
// Failed rows are retried at every start and after a wake.
func (j *Job) Run(ctx context.Context) {
	j.Wake()
	for {
		j.mu.Lock()
		w := j.wake
		j.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-w:
		}
		if err := j.Pass(ctx, true); err != nil && ctx.Err() == nil {
			j.logger().Warn("loop volume migrations not read", "error", err.Error())
		}
	}
}

// Pass runs every unfinished migration once (retry also restarts failed
// ones); it returns the first error of the journal.
func (j *Job) Pass(ctx context.Context, retry bool) error {
	rows, err := j.DB.Migrations(ctx)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(rows))
	for id := range rows {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		m := rows[id]
		if m.Phase == Done || m.Phase == AwaitingStart || m.Phase == CanceledForDelete {
			continue
		}
		if m.Phase == Failed {
			if !retry {
				continue
			}
			m.Phase, m.ErrorCode, m.PhaseDeadline = Detected, "", time.Time{}
		}
		if err = j.Migrate(ctx, id, m); err != nil {
			if ctx.Err() != nil {
				return err
			}
			j.logger().Warn("loop volume migration interrupted", "server_id", id, "error", err.Error())
		}
	}
	return nil
}

// errCrash marks an injected crash (tests): the phase stays journaled.
var errCrash = errors.New("migrate: injected crash")

// ErrCrash is returned by Migrate when the hook injected a crash.
var ErrCrash = errCrash

// set journals the next phase with its absolute deadline before its effect.
func (j *Job) set(ctx context.Context, id string, m *store.Migration, phase string, budget time.Duration) error {
	m.Phase = phase
	m.PhaseDeadline = time.Time{}
	if budget > 0 {
		m.PhaseDeadline = j.now().Add(budget)
	}
	if err := j.DB.SetMigration(ctx, id, m); err != nil {
		return err
	}
	if j.Hook != nil {
		if err := j.Hook(phase); err != nil {
			return err
		}
	}
	return nil
}

func (j *Job) fail(ctx context.Context, id string, m *store.Migration, code string, cause error) error {
	if cause != nil {
		j.logger().Error("loop volume migration failed; the loop volume is kept", "server_id", id, "error_code", code, "error", cause.Error())
	}
	m.Phase, m.ErrorCode = Failed, code
	j.unmount(ctx, id)
	j.Dirs.Block(id, datadir.ErrMigrationRequired)
	return j.DB.SetMigration(ctx, id, m)
}

func (j *Job) expired(m *store.Migration) bool {
	return !m.PhaseDeadline.IsZero() && !j.now().Before(m.PhaseDeadline)
}

func (j *Job) source(id string) string { return filepath.Join(j.StateDir, "migration", id, "src") }

// image is the server's legacy image path under --volume-dir.
func (j *Job) image(id string) string { return filepath.Join(j.VolumeDir, id+".img") }

// imageOf is the row's image, or the default path for a row without one.
func (j *Job) imageOf(id string, m *store.Migration) string {
	if m != nil && m.Image != "" {
		return m.Image
	}
	return j.image(id)
}

func copyDeadline(bytes int64) time.Duration {
	d := time.Duration(2*bytes/(50<<20)) * time.Second
	return min(max(d, MinCopy), MaxCopy)
}

// Migrate drives one server from its journaled phase (§ 4 table).
func (j *Job) Migrate(ctx context.Context, id string, m *store.Migration) error {
	ctx, end, err := j.begin(ctx, id)
	if err != nil {
		return err
	}
	defer end()
	switch m.Phase {
	case Switched, AwaitingStart, RemovingImage, Done:
		j.Dirs.Unblock(id) // the server may start from switched on
	default:
		j.Dirs.Block(id, datadir.ErrMigrationRequired)
	}
	limit := j.Dirs.Applied(id)
	if m.DiskBytes != 0 {
		limit = m.DiskBytes
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if j.deletingServer(id) {
			// SPEC-0005 D47 (1): stopped at the phase boundary; the
			// deletion journals canceled_for_delete.
			return ErrCanceledForDelete
		}
		if m.Phase != Detected && m.Phase != Switched && m.Phase != AwaitingStart && m.Phase != Done && m.Phase != Failed && j.expired(m) {
			return j.fail(ctx, id, m, codeTimeout, errors.New("phase deadline passed: "+m.Phase))
		}
		var err error
		switch m.Phase {
		case Detected:
			err = j.set(ctx, id, m, Stopping, j.Server.StopTimeout(id)+30*time.Second)
		case Stopping:
			if err = j.stop(ctx, id, m); err == nil {
				err = j.set(ctx, id, m, SourceMounted, shortDeadline)
			}
		case SourceMounted:
			if err = j.mount(ctx, id, m); err == nil {
				err = j.set(ctx, id, m, Sized, SizingDeadline)
			}
		case Sized:
			if err = j.size(ctx, id, m, limit); err == nil {
				err = j.set(ctx, id, m, Staged, shortDeadline)
			}
		case Staged:
			if err = j.stage(ctx, id, m, limit); err == nil {
				err = j.set(ctx, id, m, Copying, copyDeadline(m.BytesTotal))
			}
		case Copying:
			if err = j.copy(ctx, id, m); err == nil {
				err = j.set(ctx, id, m, Verifying, copyDeadline(m.BytesTotal))
			}
		case Verifying:
			if err = j.verify(ctx, id, m); err == nil {
				err = j.set(ctx, id, m, Quiescing, shortDeadline)
			}
		case Quiescing:
			if err = j.quiesce(ctx, id, m); err == nil {
				err = j.set(ctx, id, m, Exchanging, exchangeLimit)
			}
		case Exchanging:
			if err = j.exchange(ctx, id, m); err == nil {
				err = j.set(ctx, id, m, Finalizing, shortDeadline)
			}
		case Finalizing:
			if err = j.finalize(ctx, id, m, limit); err == nil {
				err = j.set(ctx, id, m, Switched, 0)
			}
		case Switched:
			j.Dirs.Unblock(id)
			return j.set(ctx, id, m, AwaitingStart, 0)
		case RemovingImage:
			if err = j.removeImage(ctx, id, m); err == nil {
				return j.set(ctx, id, m, Done, 0)
			}
		case AwaitingStart, Done, Failed, CanceledForDelete:
			return nil
		default:
			return j.fail(ctx, id, m, codeStorage, errors.New("unknown phase "+m.Phase))
		}
		if err != nil {
			var f failure
			if errors.As(err, &f) {
				return j.fail(ctx, id, m, f.code, f.cause)
			}
			return err
		}
	}
}

// failure ends a migration as failed with a catalog code.
type failure struct {
	code  string
	cause error
}

func (f failure) Error() string { return f.code + ": " + fmt.Sprint(f.cause) }
func (f failure) Unwrap() error { return f.cause }

func fails(code string, cause error) error { return failure{code, cause} }

// Started moves an awaiting_start migration to removing_image after the
// next successful start (§ Command journal) and runs it.
func (j *Job) Started(ctx context.Context, id string) {
	m, err := j.DB.Migration(ctx, id)
	if err != nil || m == nil || m.Phase != AwaitingStart || j.deletingServer(id) {
		return
	}
	if err = j.set(ctx, id, m, RemovingImage, shortDeadline); err == nil {
		_ = j.Migrate(ctx, id, m)
	}
}

func (j *Job) stop(ctx context.Context, id string, m *store.Migration) error {
	if !j.Server.Running(id) {
		return nil
	}
	if err := j.Server.Stop(ctx, id); err != nil {
		return err
	}
	for j.Server.Running(id) {
		if j.expired(m) {
			return fails(codeTimeout, errors.New("server did not stop"))
		}
		if !backoff.Wait(ctx, 200*time.Millisecond) {
			return ctx.Err()
		}
	}
	return nil
}

func (j *Job) mount(ctx context.Context, id string, m *store.Migration) error {
	if m.Image == "" {
		m.Image = j.image(id)
	}
	if st, err := os.Lstat(m.Image); err != nil || !st.Mode().IsRegular() {
		return fails(codeStorage, errors.New("legacy image missing"))
	}
	// Open File API or SFTP roots hold the old loop mount busy: close the
	// registry entry before the detach (new acquisitions are blocked).
	if j.Registry != nil {
		j.Registry.Evict(id)
	}
	if err := legacyvolume.DetachFromDataDir(ctx, j.Host, j.Dirs.Mountpoint(id), m.Image); err != nil {
		return fails(codeStorage, err)
	}
	mounted, err := legacyvolume.MountReadOnly(ctx, j.Host, m.Image, j.source(id))
	if errors.Is(err, legacyvolume.ErrNeedsRecovery) || errors.Is(err, legacyvolume.ErrNotImage) {
		return fails(codeStorage, err)
	}
	if err != nil {
		return err
	}
	j.mu.Lock()
	if j.mounts == nil {
		j.mounts = map[string]legacyvolume.Mounted{}
	}
	j.mounts[id] = mounted
	j.mu.Unlock()
	m.Source = j.source(id)
	return nil
}

func (j *Job) unmount(ctx context.Context, id string) {
	j.mu.Lock()
	mounted, ok := j.mounts[id]
	delete(j.mounts, id)
	j.mu.Unlock()
	if ok {
		_ = mounted.Unmount(ctx)
	} else {
		_ = legacyvolume.DetachFromDataDir(ctx, j.Host, j.source(id), j.image(id))
	}
}

// ensureMounted remounts the source after a restart (idempotent).
func (j *Job) ensureMounted(ctx context.Context, id string, m *store.Migration) error {
	j.mu.Lock()
	_, ok := j.mounts[id]
	j.mu.Unlock()
	if ok {
		return nil
	}
	return j.mount(ctx, id, m)
}

// sourceTree is the tree to copy: data/ when the SPEC-0003 layout was
// applied on the volume (its recovery area and lost+found stay behind),
// else the volume root (the layout migration follows at the next start).
func (j *Job) sourceTree(ctx context.Context, id string) (string, bool, error) {
	state, _, err := j.DB.Layout(ctx, id)
	if err != nil {
		return "", false, err
	}
	if state == store.LayoutDone {
		// data/ must be a real directory on the image itself: a symlink (for
		// example data -> /) is never followed (defense in depth, S-12).
		var root, data unix.Stat_t
		dir := filepath.Join(j.source(id), "data")
		if err = unix.Lstat(j.source(id), &root); err != nil {
			return "", false, fails(codeStorage, err)
		}
		if err = unix.Lstat(dir, &data); err != nil || data.Mode&unix.S_IFMT != unix.S_IFDIR || data.Dev != root.Dev {
			return "", false, fails(codeStorage, errors.New("the image's data entry is not a directory on the image"))
		}
		return dir, true, nil
	}
	return j.source(id), false, nil
}

// layoutState reports whether the D50 layout was applied for id.
func (j *Job) layoutState(ctx context.Context, id string) (string, bool, error) {
	state, _, err := j.DB.Layout(ctx, id)
	return state, state == store.LayoutDone, err
}

// lostFound is ext4 metadata at a volume root; it is never copied into the
// tenant's directory (root-owned, unusable and unremovable there).
const lostFound = "lost+found"

func (j *Job) open(ctx context.Context, dir string, budget time.Duration) (*fs.Root, error) {
	return fs.New(ctx, dir, fs.Config{QuotaBytes: math.MaxInt64, Options: fs.Options{Owner: fs.Owner{UID: j.Owner.UID, GID: j.Owner.GID}, MinFreeBytes: 1}, Ledger: j.Ledger, ScanBudget: fs.ScanBudget{MaxEntries: MaxEntries, MaxDuration: budget}})
}

func (j *Job) size(ctx context.Context, id string, m *store.Migration, limit int64) error {
	if err := j.ensureMounted(ctx, id, m); err != nil {
		return err
	}
	src, _, err := j.sourceTree(ctx, id)
	if err != nil {
		return err
	}
	root, err := j.open(ctx, src, time.Until(m.PhaseDeadline))
	if err != nil {
		return fs2storage(err)
	}
	defer func() { _ = root.Close(context.WithoutCancel(ctx)) }()
	bytes, err := root.DiskUsage(ctx)
	if err != nil {
		return fs2storage(err)
	}
	m.BytesTotal = bytes
	if limit != datadir.Unlimited && bytes > limit {
		return fails(codeUsage, fmt.Errorf("data %d B above the quota %d B", bytes, limit))
	}
	// The copy reserves its source size on (dev, 0), journaled for Restore
	// (D58, D75); a resumed sizing keeps the journaled reservation.
	return j.reserve(ctx, id, m, bytes)
}

func fs2storage(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fails(codeTimeout, err)
	}
	return fails(codeStorage, err)
}

func (j *Job) reserve(ctx context.Context, id string, m *store.Migration, bytes int64) error {
	if j.Ledger == nil {
		m.Reservation = bytes
		return nil
	}
	j.mu.Lock()
	if j.reserved == nil {
		j.reserved = map[string]*fs.Reservation{}
	}
	r := j.reserved[id]
	j.mu.Unlock()
	var err error
	if r == nil {
		r, err = j.Ledger.Reserve(ctx, j.ServersDir, j.Reserve, bytes)
	} else {
		err = r.Resize(ctx, bytes)
	}
	if err != nil {
		return fails("disk_reserve_exceeded", err)
	}
	j.mu.Lock()
	j.reserved[id] = r
	j.mu.Unlock()
	m.Reservation = bytes
	return nil
}

func (j *Job) release(id string, m *store.Migration) {
	j.mu.Lock()
	r := j.reserved[id]
	delete(j.reserved, id)
	j.mu.Unlock()
	if r != nil {
		r.Release()
	}
	m.Reservation = 0
}

// ownEmptyStaging reports an empty directory owned by the daemon's own
// user with mode 0700 (what Stage creates), checked without following a
// link at path.
func ownEmptyStaging(path string) bool {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&0o7777 != 0o700 || int(st.Uid) != os.Geteuid() {
		return false
	}
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) == 0
}

func identity(path string) (string, error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return "", err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return "", errors.New("not a directory")
	}
	return strconv.FormatUint(uint64(st.Dev), 10) + "-" + strconv.FormatUint(st.Ino, 10), nil //nolint:gosec,unconvert,nolintlint // Dev differs by platform
}

func (j *Job) staging(id string) string { return filepath.Join(j.ServersDir, ".migrating-"+id) }

// stage creates the staging directory with quota.Stage (D57); an existing
// one whose identity is journaled is emptied and reused, anything else with
// that name fails storage_failed.
func (j *Job) stage(ctx context.Context, id string, m *store.Migration, limit int64) error {
	path := j.staging(id)
	if got, err := identity(path); err == nil {
		switch {
		case m.StagingIdentity != "" && got == m.StagingIdentity:
			return j.empty(ctx, path)
		case m.StagingIdentity == "" && m.StagingIntent && ownEmptyStaging(path):
			// Audit follow-up of TASK-0032 (F05): a crash after Stage's
			// mkdir and before the identity was journaled. The empty,
			// daemon-owned 0700 directory is removed (its project and
			// limit may be missing) and staged again; anything else at the
			// name stays foreign.
			if err := unix.Rmdir(path); err != nil {
				return fails(codeStorage, err)
			}
		default:
			return fails(codeStorage, errors.New("a foreign entry holds the staging name"))
		}
	} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, unix.ENOENT) {
		return fails(codeStorage, err)
	}
	if !m.StagingIntent {
		m.StagingIntent = true
		if err := j.DB.SetMigration(ctx, id, m); err != nil {
			return err
		}
	}
	if j.Hook != nil {
		if err := j.Hook("stage:intent"); err != nil {
			return err
		}
	}
	if _, err := j.Dirs.Stage(ctx, id, limit); err != nil {
		return fails(codeStorage, err)
	}
	got, err := identity(path)
	if err != nil {
		return fails(codeStorage, err)
	}
	m.Staging, m.StagingIdentity = path, got
	return nil
}

// empty removes every entry below dir through fs (bounded RemoveAll steps).
func (j *Job) empty(ctx context.Context, dir string) error {
	root, err := j.open(ctx, dir, shortDeadline)
	if err != nil {
		return fails(codeStorage, err)
	}
	defer func() { _ = root.Close(context.WithoutCancel(ctx)) }()
	for {
		entries, err := root.ReadDir(ctx, ".", 0, 256)
		if err != nil {
			return fails(codeStorage, err)
		}
		if len(entries) == 0 {
			return nil
		}
		for _, e := range entries {
			if err = root.RemoveAll(ctx, e.Name); err != nil {
				return fails(codeStorage, err)
			}
		}
	}
}

// copy runs fs.CopyTree from the read-only source into staging (data/ and
// a fresh recovery area when the layout was applied); a resumed copy
// empties the staging directory and raises the reservation back first.
func (j *Job) copy(ctx context.Context, id string, m *store.Migration) error {
	if err := j.ensureMounted(ctx, id, m); err != nil {
		return err
	}
	if err := j.empty(ctx, m.Staging); err != nil {
		return err
	}
	if err := j.reserve(ctx, id, m, m.BytesTotal); err != nil {
		return err
	}
	srcDir, layout, err := j.sourceTree(ctx, id)
	if err != nil {
		return err
	}
	dstDir := m.Staging
	if layout {
		dstDir = filepath.Join(m.Staging, "data")
		if err = os.Mkdir(dstDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return fails(codeStorage, err)
		}
		if err = os.Mkdir(filepath.Join(m.Staging, "recovery"), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return fails(codeStorage, err)
		}
	}
	src, err := j.open(ctx, srcDir, time.Until(m.PhaseDeadline))
	if err != nil {
		return fs2storage(err)
	}
	defer func() { _ = src.Close(context.WithoutCancel(ctx)) }()
	dst, err := j.open(ctx, dstDir, time.Until(m.PhaseDeadline))
	if err != nil {
		return fs2storage(err)
	}
	defer func() { _ = dst.Close(context.WithoutCancel(ctx)) }()
	// Audit follow-up of TASK-0032 (F06, D75): every 256 MiB copied the
	// remaining reservation is journaled first, then the reservation shrinks
	// to it, so a crash restores at most what is still to copy.
	progress := j.copyProgress(ctx, id, m)
	// Final review X4: the copy reservation funds the destination's content
	// windows while each file streams (no double count in measured mode).
	j.mu.Lock()
	funding := j.reserved[id]
	j.mu.Unlock()
	stats, err := fs.CopyTree(ctx, src, dst, fs.CopyOptions{Budget: fs.ScanBudget{MaxEntries: MaxEntries, MaxDuration: time.Until(m.PhaseDeadline)}, Progress: progress, Funding: funding})
	if err != nil {
		return fs2storage(err)
	}
	if layout {
		// CopyTree copies the children, not the root's own metadata: data/
		// gets the source's owner, the data mode and its mtime (M1).
		if err = j.ownDataDir(dstDir, srcDir); err != nil {
			return fails(codeStorage, err)
		}
	} else if err = dst.RemoveAll(ctx, lostFound); err != nil && !errors.Is(err, fs.ErrNotFound) {
		return fs2storage(err)
	}
	m.Entries = stats.Files + stats.Dirs + stats.Symlinks + stats.Hardlinks
	m.Skipped = stats.Skipped
	m.BytesDone = stats.Bytes
	// D75: the reservation shrinks to the remainder at the end of the step
	// (the staging project's usage already counts the copied bytes); it
	// never grows back after the windows drew on it.
	return j.checkpoint(ctx, id, m, stats.Bytes)
}

// CopyCheckpoint is the reservation checkpoint of the copy (D75).
const CopyCheckpoint = 256 << 20

// copyProgress is CopyTree's Progress: it checkpoints every CopyCheckpoint
// of materialized bytes, also within one large file (re-review Y2: fs
// reports the written bytes before every further chunk read).
func (j *Job) copyProgress(ctx context.Context, id string, m *store.Migration) func(int64) error {
	next := int64(CopyCheckpoint)
	return func(copied int64) error {
		if copied < next {
			return nil
		}
		next = (copied/CopyCheckpoint + 1) * CopyCheckpoint
		return j.checkpoint(ctx, id, m, copied)
	}
}

// checkpoint journals the copied bytes and the remaining reservation, then
// shrinks the held reservation to it (journal before effect: a crash in
// between restores the larger, journaled amount).
func (j *Job) checkpoint(ctx context.Context, id string, m *store.Migration, copied int64) error {
	// Re-review Z1: the journal holds the durable remainder (everything not
	// yet materialized, including the unwritten rest of a funded window that
	// lives only in the writer's volatile token), which a restart must
	// reserve; the live funding is shrunk to at most that and never grows
	// back (X4).
	durable := max(0, m.BytesTotal-copied)
	m.BytesDone, m.Reservation = copied, durable
	if err := j.DB.SetMigration(ctx, id, m); err != nil {
		return err
	}
	if j.Hook != nil {
		if err := j.Hook("copy:checkpoint"); err != nil {
			return err
		}
	}
	j.mu.Lock()
	r := j.reserved[id]
	j.mu.Unlock()
	if r != nil {
		if err := r.Resize(ctx, min(durable, r.Bytes())); err != nil {
			return fails("disk_reserve_exceeded", err)
		}
	}
	return nil
}

// dataMode is the mode of the tenant tree root (layout.DataMode).
const dataMode = 0o750

// ownDataDir gives the copied data/ the container owner (the effective host
// IDs) and the data mode, and the source's mtime; never following a link.
func (j *Job) ownDataDir(dst, src string) error {
	var st unix.Stat_t
	if err := unix.Lstat(dst, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errors.New("data is not a directory")
	}
	if err := unix.Lchown(dst, j.Owner.UID, j.Owner.GID); err != nil {
		return err
	}
	if err := unix.Chmod(dst, dataMode); err != nil {
		return err
	}
	var s unix.Stat_t
	if src == "" {
		return nil
	}
	if err := unix.Lstat(src, &s); err != nil {
		return err
	}
	mtime := time.Unix(s.Mtim.Sec, s.Mtim.Nsec)
	return os.Chtimes(dst, mtime, mtime)
}

// treeEntry is one entry of a verified tree.
type treeEntry struct {
	mode     uint32
	size     int64
	links    uint64
	identity fs.Identity
}

// walk lists every entry of root (relative paths), never following links.
func walk(ctx context.Context, root *fs.Root) (map[string]treeEntry, error) {
	out := map[string]treeEntry{}
	queue := []string{"."}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		for offset := 0; ; {
			entries, err := root.ReadDir(ctx, dir, offset, 256)
			if err != nil {
				return nil, err
			}
			for _, e := range entries {
				p := path.Join(dir, e.Name)
				out[p] = treeEntry{mode: e.Mode, size: e.Size, links: e.Links, identity: e.Identity}
				if e.Mode&syscall.S_IFMT == syscall.S_IFDIR {
					queue = append(queue, p)
				}
				if len(out) > MaxEntries {
					return nil, errors.New("tree above the entry budget")
				}
			}
			offset += len(entries)
			if len(entries) < 256 {
				break
			}
		}
	}
	return out, nil
}

// verify compares entry count, types and sizes; SHA-256 of every regular
// file when the total is ≤ 16 GiB, else every file ≤ 64 KiB plus a
// deterministic 1 % sample (≥ 100) seeded by the server ID. Special files
// are skipped by the copy and therefore not compared.
func (j *Job) verify(ctx context.Context, id string, m *store.Migration) error {
	if err := j.ensureMounted(ctx, id, m); err != nil {
		return err
	}
	srcDir, layout, err := j.sourceTree(ctx, id)
	if err != nil {
		return err
	}
	dstDir := m.Staging
	if layout {
		dstDir = filepath.Join(m.Staging, "data")
	}
	src, err := j.open(ctx, srcDir, time.Until(m.PhaseDeadline))
	if err != nil {
		return fs2storage(err)
	}
	defer func() { _ = src.Close(context.WithoutCancel(ctx)) }()
	dst, err := j.open(ctx, dstDir, time.Until(m.PhaseDeadline))
	if err != nil {
		return fs2storage(err)
	}
	defer func() { _ = dst.Close(context.WithoutCancel(ctx)) }()
	a, err := walk(ctx, src)
	if err != nil {
		return fs2storage(err)
	}
	b, err := walk(ctx, dst)
	if err != nil {
		return fs2storage(err)
	}
	var files []string
	expected := 0
	for p, e := range a {
		if !layout && (p == lostFound || strings.HasPrefix(p, lostFound+"/")) {
			continue // never copied
		}
		switch e.mode & syscall.S_IFMT {
		case syscall.S_IFREG, syscall.S_IFDIR, syscall.S_IFLNK:
		default:
			continue // FIFOs, sockets, devices: skipped and counted
		}
		expected++
		got, ok := b[p]
		if !ok || got.mode&syscall.S_IFMT != e.mode&syscall.S_IFMT || (e.mode&syscall.S_IFMT == syscall.S_IFREG && got.size != e.size) {
			return fails(codeStorage, fmt.Errorf("verify mismatch at an entry"))
		}
		if e.mode&syscall.S_IFMT == syscall.S_IFREG {
			files = append(files, p)
		}
	}
	// Entries only in the copy are a mismatch too.
	if len(b) != expected {
		return fails(codeStorage, errors.New("verify mismatch: the copy has other entries"))
	}
	sort.Strings(files)
	sizes := make([]int64, len(files))
	for i, p := range files {
		sizes[i] = a[p].size
	}
	hashed := selectHashed(id, sizes, m.BytesTotal <= fullHashLimit)
	summary := sha256.New()
	// Files with several links are hashed once per source inode. Every
	// hash uses fs.HashFile (audit follow-up of TASK-0032, F09): checked
	// no-follow descriptors, the walked size as byte bound and the phase
	// context checked per chunk; no second file-access path.
	linked := map[fs.Identity]string{}
	for i, p := range files {
		e := a[p]
		if !hashed[i] {
			continue
		}
		var ha, hb string
		bound := max(e.size, 1)
		if h, seen := linked[e.identity]; seen && e.links > 1 {
			ha = h
		} else if ha, err = src.HashFile(ctx, p, bound); err != nil {
			return fs2storage(err)
		}
		if e.links > 1 {
			linked[e.identity] = ha
		}
		if hb, err = dst.HashFile(ctx, p, bound); err != nil {
			return fs2storage(err)
		}
		if ha != hb {
			return fails(codeStorage, errors.New("verify mismatch in a file's content"))
		}
		summary.Write([]byte(ha))
	}
	m.HashSummary = hex.EncodeToString(summary.Sum(nil))
	return nil
}

// selectHashed is the D66 selection over the sorted regular files: all of
// them up to fullHashLimit; above it every small file and a deterministic
// sample of the large ones of max(⌈N/100⌉, 100) files, capped at N (audit
// follow-up of TASK-0032, F08: the sample is taken among the large files
// only, so it never shrinks to about 100 files of the whole tree).
func selectHashed(id string, sizes []int64, full bool) []bool {
	out := make([]bool, len(sizes))
	var large []int
	for i, s := range sizes {
		if full || s <= smallFile {
			out[i] = true
		} else {
			large = append(large, i)
		}
	}
	n := len(large)
	if n == 0 {
		return out
	}
	k := min(n, max((n+99)/100, 100))
	stride := n / k // ≥ 1; picking every stride-th selects ≥ k files
	seed := fnv.New64a()
	_, _ = seed.Write([]byte(id))
	offset := int(seed.Sum64() % uint64(stride)) //nolint:gosec // < stride, an int
	for j, i := range large {
		if (j+offset)%stride == 0 {
			out[i] = true
		}
	}
	return out
}

// quiesce closes the registry entry, unmounts the source and checks that
// neither path is a mount point (an exchange on a mounted path fails with
// EBUSY), then journals both identities; journaled ones are compared,
// never overwritten.
func (j *Job) quiesce(ctx context.Context, id string, m *store.Migration) error {
	if j.Registry != nil {
		j.Registry.Evict(id)
	}
	j.unmount(ctx, id)
	data := j.Dirs.Mountpoint(id)
	if err := legacyvolume.DetachFromDataDir(ctx, j.Host, data, j.imageOf(id, m)); err != nil {
		return fails(codeStorage, err)
	}
	if err := os.MkdirAll(data, 0o700); err != nil {
		return fails(codeStorage, err)
	}
	for _, p := range []string{data, m.Staging} {
		mounted, err := j.mountPoint(p)
		if err != nil || mounted {
			return fails(codeStorage, fmt.Errorf("a migration path is a mount point"))
		}
	}
	dataID, err1 := identity(data)
	stagingID, err2 := identity(m.Staging)
	if err1 != nil || err2 != nil {
		return fails(codeStorage, errors.Join(err1, err2))
	}
	if (m.DataIdentity != "" && m.DataIdentity != dataID) || stagingID != m.StagingIdentity {
		return fails(codeStorage, errors.New("a migration identity changed"))
	}
	m.DataIdentity = dataID
	return nil
}

func (j *Job) mountPoint(p string) (bool, error) {
	f, err := j.Host.Mountinfo()
	if err != nil {
		return false, err
	}
	mounts, err := resources.ParseMountinfo(f)
	_ = f.Close()
	if err != nil {
		return false, err
	}
	_, ok := resources.Top(mounts, p)
	return ok, nil
}

// exchange swaps the staging and the empty data directory atomically.
func (j *Job) exchange(ctx context.Context, id string, m *store.Migration) error {
	data := j.Dirs.Mountpoint(id)
	got, err := identity(data)
	if err != nil {
		return fails(codeStorage, err)
	}
	if got != m.StagingIdentity {
		if got != m.DataIdentity {
			return fails(codeStorage, errors.New("data directory identity changed"))
		}
		if err = renameExchange(m.Staging, data); err != nil {
			return fails(codeStorage, err)
		}
		if err = syncDir(j.ServersDir); err != nil {
			return fails(codeStorage, err)
		}
	}
	// The old (empty) directory is now at the staging path.
	if old, err := identity(m.Staging); err == nil && old == m.DataIdentity {
		if err = os.Remove(m.Staging); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fails(codeStorage, err)
		}
		_ = syncDir(j.ServersDir)
	}
	_ = ctx
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // --servers-dir
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// finalize sets owner and mode, the nosuid,nodev self bind mount and the
// project through the data-directory repair (Verify must be ok), then the
// registry may reopen.
func (j *Job) finalize(ctx context.Context, id string, m *store.Migration, limit int64) error {
	data := j.Dirs.Mountpoint(id)
	if err := os.Lchown(data, j.Owner.UID, j.Owner.GID); err != nil {
		return fails(codeStorage, err)
	}
	if err := os.Chmod(data, 0o750); err != nil { //nolint:gosec // § 1.7 data directory mode
		return fails(codeStorage, err)
	}
	if _, layout, err := j.layoutState(ctx, id); err == nil && layout {
		if err = j.ownDataDir(filepath.Join(data, "data"), ""); err != nil {
			return fails(codeStorage, err)
		}
	}
	j.Dirs.Unblock(id)
	err := j.Dirs.Prepare(ctx, id, limit)
	if err != nil {
		j.Dirs.Block(id, datadir.ErrMigrationRequired)
		return fails(codeStorage, err)
	}
	return nil
}

// removeImage deletes the image after the next successful start and
// releases the copy reservation.
func (j *Job) removeImage(ctx context.Context, id string, m *store.Migration) error {
	if m.Image != "" {
		if err := os.Remove(m.Image); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		_ = syncDir(filepath.Dir(m.Image))
	}
	j.release(id, m)
	_ = os.RemoveAll(filepath.Join(j.StateDir, "migration", id))
	_ = ctx
	return nil
}
