package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SPEC-0011 D26, D47: a node-local repository moves with a transfer as the
// second section of the stream. The target provisions the repository
// directory against the node's repository budget, extracts into a private
// staging tree next to it (<backups-dir>/.halvo-transfer/<id>, the fs
// recovery area) under a reservation of the budget and the backups
// filesystem, publishes into the still unbound directory, binds it to the
// quota manager and runs restic check with the repository key before the
// transfer is verified.
//
// The quota manager's root is a self bind mount (and, with project quotas,
// its own project), so nothing can be renamed into it from the recovery
// area (EXDEV): the directory stays a plain directory of the backups
// filesystem until the publication is complete, and BindTransferRepository
// applies the bind mount and the project to the published tree.

const transferRecoveryDir = ".halvo-transfer"

// transferGate is the repair gate of a transferred repository's root
// identity; it lives until the repository is removed or the transfer ends.
func (s *Service) transferGate(id string) *fs.RepairGate {
	s.transferMu.Lock()
	defer s.transferMu.Unlock()
	if s.transferGates == nil {
		s.transferGates = map[string]*fs.RepairGate{}
	}
	g := s.transferGates[id]
	if g == nil {
		g = fs.NewRepairGate()
		s.transferGates[id] = g
	}
	return g
}

// ForgetTransferRepository drops the in-memory gate of a repository whose
// transfer ended (committed, failed or canceled).
func (s *Service) ForgetTransferRepository(id string) {
	s.transferMu.Lock()
	delete(s.transferGates, id)
	s.transferMu.Unlock()
}

// transferHoldWait is the longest wait of a transfer for the commands that
// already run on its repository. The stream token is checked when the stream
// starts and lives 10 minutes (tokens.DataPathLifetime), so the wait stays well
// below that.
const transferHoldWait = 2 * time.Minute

// HoldTransferRepository keeps every command of this daemon out of a
// node-local repository while a transfer measures and streams it: restic
// writes to the repository even for a listing (its lock file), and a tree that
// grew since the measurement fails the attempt.
//
// It is part of execute's repository slots, not a second lock. From the call
// on, a new command of the repository is refused with backup_repository_busy;
// the commands that already run are waited for, at most transferHoldWait
// (then backup_repository_busy) and only until ctx ends. A refused command does
// not wait for the end of the stream on purpose: it would then change the copy
// the transfer has just left behind, while the panel's retry goes to the node
// that has the repository.
//
// No deadlock: execute never waits for a repository slot, it refuses. A
// transfer is the only one that waits for it, takes no other slot of this
// service (neither localWriter nor admission) and gives up in the end. Other
// repositories are not affected.
//
// The hold is in memory only: release ends it (idempotent), and so does a
// restart of the daemon.
func (s *Service) HoldTransferRepository(ctx context.Context, id string) (release func(), err error) {
	if !ids.Valid(ids.BackupRepository, id) {
		return nil, invalid()
	}
	s.mu.Lock()
	if s.transferHolds[id] {
		s.mu.Unlock()
		return nil, runtime.Failure("backup_repository_busy")
	}
	s.transferHolds[id] = true
	s.mu.Unlock()
	release = sync.OnceFunc(func() {
		s.mu.Lock()
		delete(s.transferHolds, id)
		s.mu.Unlock()
	})
	limit := time.NewTimer(transferHoldWait)
	defer limit.Stop()
	for {
		s.mu.Lock()
		idle, freed := s.active[id] == "" && s.readers[id] == 0, s.slotFreed
		s.mu.Unlock()
		if idle {
			return release, nil
		}
		select {
		case <-freed:
			continue
		case <-limit.C:
			err = runtime.Failure("backup_repository_busy")
		case <-ctx.Done():
			err = ctx.Err()
		case <-s.ctx.Done():
			err = runtime.Failure("operation_canceled")
		}
		release()
		return nil, err
	}
}

// TransferRepositoryExists reports whether the repository directory exists.
func (s *Service) TransferRepositoryExists(id string) (bool, error) {
	if !ids.Valid(ids.BackupRepository, id) {
		return false, invalid()
	}
	_, err := s.root.Lstat(id)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// TransferRepositoryBudget is what the node's repository budget
// (backup_local_max_bytes) still admits.
func (s *Service) TransferRepositoryBudget(ctx context.Context) (int64, error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	u, err := s.Measure(ctx)
	if err != nil {
		return 0, err
	}
	if u.UsedBytes >= u.MaxBytes || s.reserved > u.MaxBytes-u.UsedBytes {
		return 0, nil
	}
	return int64(min(u.MaxBytes-u.UsedBytes-s.reserved, math.MaxInt64)), nil
}

// ProvisionTransferRepository creates the repository directory, admitted
// against the repository budget, and its private recovery area; an
// existing directory is refused (transfer_target_conflict). The directory
// is bound to the quota manager only once the transfer published into it
// (BindTransferRepository).
func (s *Service) ProvisionTransferRepository(ctx context.Context, id string, limit int64) error {
	if !ids.Valid(ids.BackupRepository, id) || limit < 0 {
		return invalid()
	}
	budget, err := s.TransferRepositoryBudget(ctx)
	if err != nil {
		return err
	}
	if limit > budget {
		return runtime.Failure("backup_storage_limit")
	}
	if exists, e := s.TransferRepositoryExists(id); e != nil || exists {
		if e == nil {
			e = runtime.Failure("transfer_target_conflict")
		}
		return e
	}
	if err = s.root.Mkdir(id, 0700); err != nil {
		return err
	}
	dir, err := s.root.Open(id)
	if err != nil {
		return err
	}
	err = dir.Chown(s.o.Owner.UID, s.o.Owner.GID)
	_ = dir.Close()
	if err != nil {
		return err
	}
	if err = s.root.Mkdir(transferRecoveryDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err = s.root.Mkdir(filepath.Join(transferRecoveryDir, id), 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

// ReserveTransferRepository admits bytes of a repository section against
// the node's repository budget and reserves them on the backups filesystem
// above the disk reserve (SPEC-0011 D47(3), S-06); the reservation funds
// the section's staging writes. release returns both; it is idempotent.
func (s *Service) ReserveTransferRepository(ctx context.Context, bytes int64) (hold *fs.Reservation, release func(), err error) {
	if bytes < 0 {
		return nil, nil, invalid()
	}
	s.admission.Lock()
	defer s.admission.Unlock()
	u, err := s.Measure(ctx)
	if err != nil {
		return nil, nil, err
	}
	if u.UsedBytes >= u.MaxBytes || s.reserved > u.MaxBytes-u.UsedBytes || uint64(bytes) > u.MaxBytes-u.UsedBytes-s.reserved {
		return nil, nil, runtime.Failure("backup_storage_limit")
	}
	hold, err = s.o.Ledger.Reserve(ctx, s.o.BackupsDir, s.o.Reserve, bytes)
	if err != nil {
		return nil, nil, runtime.Failure("disk_reserve_exceeded")
	}
	s.reserved += uint64(bytes)
	return hold, sync.OnceFunc(func() {
		s.admission.Lock()
		s.reserved -= uint64(bytes) //nolint:gosec // bytes ≥ 0
		s.admission.Unlock()
		hold.Release()
	}), nil
}

// BindTransferRepository binds a published transferred repository to the
// quota manager: its self bind mount (nosuid, nodev) and, with project
// quotas, its project over the whole tree with the limit (at least 1 MiB,
// as for every repository). The caller holds no fence of the repository's
// gate (the repair takes it). Without a quota manager it does nothing.
func (s *Service) BindTransferRepository(ctx context.Context, id string, limit int64) error {
	if !ids.Valid(ids.BackupRepository, id) || limit < 0 {
		return invalid()
	}
	if s.o.Quota == nil {
		return nil
	}
	// XFS keeps project limits in filesystem blocks: a limit off the 4 KiB
	// grid would read back rounded and fail the manager's verification.
	limit = (max(limit, 1<<20) + 4095) &^ 4095
	return s.o.Quota.Repair(ctx, id, limit, s.transferGate(id), fs.ScanBudget{})
}

// OpenTransferRepository opens the repository directory as an fs root. With
// a positive limit it is the target's staging root with the private
// recovery area; with limit 0 it is the source's read-only walk root (no
// quota, no recovery area: StreamTree only reads).
func (s *Service) OpenTransferRepository(ctx context.Context, id string, limit int64, manifest fs.TempManifest) (*fs.Root, *fs.RepairGate, error) {
	if !ids.Valid(ids.BackupRepository, id) {
		return nil, nil, invalid()
	}
	gate := s.transferGate(id)
	cfg := fs.Config{Gate: gate, Ledger: s.o.Ledger, HostReserveBytes: max(s.o.Reserve, 1), Options: fs.Options{Owner: s.o.Owner}}
	if limit > 0 {
		cfg.QuotaBytes = limit
		cfg.RecoveryDir, cfg.TempManifest, cfg.RootID = filepath.Join(s.o.BackupsDir, transferRecoveryDir, id), manifest, id
	} else {
		cfg.QuotaBytes, cfg.HostAccount = fs.NoQuota, true
	}
	root, err := fs.New(ctx, filepath.Join(s.o.BackupsDir, id), cfg)
	if err != nil {
		return nil, nil, err
	}
	return root, gate, nil
}

// CheckTransferRepository runs restic check on the received repository with
// its key in the restic sandbox (D26, D47(1)); attemptID names the cgroup.
func (s *Service) CheckTransferRepository(ctx context.Context, attemptID, id string, password secret.Secret) (err error) {
	if !ids.Valid(ids.BackupRepository, id) || password.Reveal() == "" {
		return invalid()
	}
	group, err := s.o.Groups.Open(ctx, attemptID)
	if err != nil {
		return err
	}
	defer func() { _ = group.Close() }()
	defer func() {
		if e := s.fence(attemptID); e != nil && err == nil {
			err = e
		}
	}()
	dir, err := s.root.Open(id)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	unlockThread := lockExecutionThread()
	defer unlockThread()
	r, cleanup, err := s.o.Factory(Mounts{Repository: dir, UID: s.o.Owner.UID, GID: s.o.Owner.GID}, group)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return err
	}
	checker, ok := r.(interface {
		Check(context.Context, restic.Repo, string) error
	})
	if !ok {
		return runtime.Failure("host_requirement_failed")
	}
	// The runner admits exactly the 1/32 data subset: restic check of the
	// whole structure plus a sample of the pack data (an empty subset was
	// refused as input, so no transferred repository ever passed).
	if err = checker.Check(ctx, restic.Repo{Location: "/repo", Password: password}, "1/32"); err != nil {
		return fmt.Errorf("%w: %w", runtime.Failure("transfer_verification_failed"), err)
	}
	return nil
}

// CheckTransferLayout refuses a received repository that holds anything
// but the frozen restic layout (deleteRepository's rules: config, keys/,
// index/, snapshots/, locks/ with hex-named files, data/<2 hex>/<hex>; no
// link, no special file, at most 1 000 000 entries per directory), so the
// repository can always be deleted later without review (SPEC-0011 T-X01).
func (s *Service) CheckTransferLayout(ctx context.Context, id string) error {
	if !ids.Valid(ids.BackupRepository, id) {
		return invalid()
	}
	r, err := s.root.OpenRoot(id)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	var walk func(string, int) error
	walk = func(name string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > 2 {
			return runtime.Failure("transfer_verification_failed")
		}
		f, e := r.Open(name)
		if e != nil {
			return e
		}
		entries, e := f.ReadDir(1000001)
		_ = f.Close()
		if e != nil && !errors.Is(e, io.EOF) {
			return e
		}
		if len(entries) > 1000000 {
			return runtime.Failure("transfer_verification_failed")
		}
		for _, entry := range entries {
			p := path.Join(name, entry.Name())
			parts := strings.Split(p, "/")
			var allowed bool
			switch {
			case name == ".":
				allowed = entry.Name() == "config" && !entry.IsDir() || slices.Contains([]string{"data", "index", "keys", "locks", "snapshots"}, entry.Name()) && entry.IsDir()
			case parts[0] == "data" && len(parts) == 2:
				allowed = len(entry.Name()) == 2 && strings.Trim(entry.Name(), "0123456789abcdef") == "" && entry.IsDir()
			default:
				allowed = hexID.MatchString(entry.Name()) && !entry.IsDir()
			}
			st, e := r.Lstat(p)
			if e != nil {
				return e
			}
			if !allowed || st.Mode()&os.ModeSymlink != 0 || !st.IsDir() && !st.Mode().IsRegular() {
				return runtime.Failure("transfer_verification_failed")
			}
			if entry.IsDir() {
				if e = walk(p, depth+1); e != nil {
					return e
				}
			}
		}
		return nil
	}
	return walk(".", 0)
}

// RemoveTransferRepository removes a repository a failed, canceled or
// reverted transfer brought, whatever it contains: it was never bound to a
// server of this node, so it holds no evidence to keep (unlike
// deleteRepository). The directory goes through the trusted no-follow purge
// (fs.Purge, through the quota manager when quotas are on), then its
// recovery area and its gate.
func (s *Service) RemoveTransferRepository(ctx context.Context, id string) error {
	if !ids.Valid(ids.BackupRepository, id) {
		return invalid()
	}
	var cursor fs.PurgeCursor
	for done := false; !done; {
		var err error
		if s.o.Quota != nil {
			cursor, done, err = s.o.Quota.Purge(ctx, id, cursor, fs.PurgeBudget{})
		} else {
			cursor, done, err = s.purgeDir(ctx, id, cursor)
		}
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return err
		}
	}
	if s.o.Quota != nil {
		if err := s.o.Quota.Deprovision(ctx, id); err != nil {
			return err
		}
	}
	err := s.root.RemoveAll(filepath.Join(transferRecoveryDir, id))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.ForgetTransferRepository(id)
	return nil
}

// purgeDir is one fs.Purge step of <backups-dir>/<id> without quotas (the
// root itself is removed).
func (s *Service) purgeDir(ctx context.Context, id string, cursor fs.PurgeCursor) (fs.PurgeCursor, bool, error) {
	if _, err := s.root.Lstat(id); errors.Is(err, os.ErrNotExist) {
		return cursor, true, nil
	}
	dir, err := s.root.Open(".")
	if err != nil {
		return cursor, false, err
	}
	defer func() { _ = dir.Close() }()
	return fs.Purge(ctx, dir, id, cursor, fs.PurgeBudget{}, fs.PurgeOptions{})
}
