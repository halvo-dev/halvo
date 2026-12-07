package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"sync"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/restic"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
)

// RestoreOptions shares the daemon's data admission lock, live quota policy,
// root opener and project-quota manager. No restore writes use host paths.
type RestoreOptions struct {
	Lock        *sync.Mutex
	OpenRoot    func(context.Context, string, int64) (*fs.Root, error)
	AccountPath func(string) string
	Identity    func(string, int64) datadir.Identity
	SetLimit    func(context.Context, string, int64) error
	TrackLimit  func(string, int64)
	// Drain closes current sessions and cancels/awaits file operations before
	// the exclusive fs owner is acquired. Installed before serving requests.
	Drain         func(context.Context, string) error
	CloseSessions func(string)
	ResumeWrites  func(string)
	// PublishBudget permits deterministic multi-step recovery tests.
	PublishBudget fs.Budget
}

type restoreHandle struct {
	journal             *store.RestoreJournal
	root                *fs.Root
	owner               *fs.FenceOwner
	hold                *fs.Reservation
	checkpointAt        time.Time
	checkpointRemaining int64
	fundingBound        bool
}

func (s *Service) restoreLock(id string) *sync.Mutex {
	s.restoreMu.Lock()
	defer s.restoreMu.Unlock()
	lock := s.restoreLocks[id]
	if lock == nil {
		lock = new(sync.Mutex)
		s.restoreLocks[id] = lock
	}
	return lock
}

// ConfigureRestore is called during startup, before the server manager and
// public endpoints exist. Its dependencies must not change during operation.
func (s *Service) ConfigureRestore(o RestoreOptions) { s.o.Restore = o }

// RestoreRefused settles an accepted attempt that never reached its fence.
func (s *Service) RestoreRefused(c *store.Command, cause error) (*daemonv1.CommandResult, error) {
	return s.restoreRefused(c, cause, daemonv1.RestorePhase_RESTORE_PHASE_ACCEPTED)
}

func (s *Service) restoreRefused(c *store.Command, cause error, phase daemonv1.RestorePhase) (*daemonv1.CommandResult, error) {
	outcome := &daemonv1.RestoreOutcome{PhaseReached: phase}
	if j, err := s.o.Store.RestoreFence(context.Background(), c.ServerID); err == nil && j != nil && j.CommandID == c.ID {
		outcome = restoreOutcome(j)
	}
	result := s.finish(c, &daemonv1.CommandResult{Restore: outcome}, cause)
	var err error
	c.Backup.Result, err = proto.Marshal(result)
	if err != nil {
		return nil, err
	}
	c.Phase = "reporting"
	if err = s.o.Store.CommitOperation(context.Background(), c, s.leaseEvent(c, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED, true)); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Service) SetRestoreDrain(drain func(context.Context, string) error, closeSessions, resume func(string)) {
	s.o.Restore.Drain, s.o.Restore.CloseSessions, s.o.Restore.ResumeWrites = drain, closeSessions, resume
}

func (s *Service) saveRestore(ctx context.Context, j *store.RestoreJournal, c *store.Command, step string) error {
	j.Step = step
	if err := s.o.Store.SaveRestore(ctx, j, c); err != nil {
		return err
	}
	return s.hook("restore:" + step)
}

func rootIdentity(ctx context.Context, root *fs.Root) (string, error) {
	st, err := root.Stat(ctx, ".")
	if err != nil {
		return "", err
	}
	raw, ok := st.Sys().(unix.Stat_t)
	if !ok {
		return "", fs.ErrIdentityUnproven
	}
	return fmt.Sprintf("%v:%v", raw.Dev, raw.Ino), nil
}

func (s *Service) openRestore(ctx context.Context, j *store.RestoreJournal) (*restoreHandle, error) {
	s.restoreMu.Lock()
	existing := s.restores[j.ServerID]
	s.restoreMu.Unlock()
	if h := existing; h != nil {
		return h, nil
	}
	r, err := s.o.Restore.OpenRoot(ctx, j.ServerID, j.OriginalLimit)
	if err != nil {
		return nil, err
	}
	id, err := rootIdentity(ctx, r)
	if j.Blocked && j.RootIdentity == "" && j.Budget == 0 && j.Stage.Name == "" {
		j.RootIdentity = id
	}
	if err == nil && id != j.RootIdentity {
		err = fs.ErrIdentityUnproven
	}
	if err != nil {
		_ = r.Close(context.Background())
		return nil, err
	}
	i := s.o.Restore.Identity(j.ServerID, j.OriginalLimit)
	owner, err := s.restoreOwner(ctx, j, i.Gate, r)
	if err != nil {
		_ = r.Close(context.Background())
		return nil, err
	}
	h := &restoreHandle{root: r, owner: owner, journal: j}
	s.restoreMu.Lock()
	s.restores[j.ServerID] = h
	s.restoreMu.Unlock()
	return h, nil
}

func (s *Service) restoreOwner(ctx context.Context, j *store.RestoreJournal, gate *fs.RepairGate, root *fs.Root) (*fs.FenceOwner, error) {
	if s.o.Restore.CloseSessions == nil {
		return gate.AcquireFence(ctx, j.FenceID, root)
	}
	type acquired struct {
		owner *fs.FenceOwner
		err   error
	}
	result := make(chan acquired, 1)
	go func() { o, e := gate.AcquireFence(ctx, j.FenceID, root); result <- acquired{o, e} }()
	// File operations were drained first so their public cleanup calls can
	// finish. Once the gate is pending, close sessions again: a reconnect in
	// the drain/acquire interval must not keep a fresh write handle alive.
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		release, err := gate.Enter(ctx, 0)
		if release != nil {
			release()
		}
		if errors.Is(err, fs.ErrFenced) {
			s.o.Restore.CloseSessions(j.ServerID)
			a := <-result
			return a.owner, a.err
		}
		select {
		case a := <-result:
			if a.err == nil {
				s.o.Restore.CloseSessions(j.ServerID)
			}
			return a.owner, a.err
		case <-tick.C:
		case <-ctx.Done():
			a := <-result
			return a.owner, a.err
		}
	}
}

// ExecuteRestore runs inside the server actor's already accepted command.
// The caller has confirmed offline and has journaled its attempt deadline.
func (s *Service) ExecuteRestore(ctx context.Context, c *store.Command, b *daemonv1.RestoreBackup, limit int64) (result *daemonv1.CommandResult, err error) {
	s.workersMu.Lock()
	if s.closed {
		s.workersMu.Unlock()
		return s.RestoreRefused(c, context.Canceled)
	}
	s.wg.Add(1)
	s.workersMu.Unlock()
	defer s.wg.Done()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer func() { stop(); cancel() }()
	lock := s.restoreLock(c.ServerID)
	lock.Lock()
	defer lock.Unlock()
	defer func() { s.mu.Lock(); delete(s.progress, c.ID); s.mu.Unlock() }()
	var j *store.RestoreJournal
	defer func() {
		if err == nil || errors.Is(err, ErrCrash) {
			return
		}
		if !c.Backup.Fenced && s.fence(c.Backup.ID) == nil {
			c.Backup.Fenced = true
		}
		s.blockRestore(ctx, j, c, err)
		if len(c.Backup.Result) > 0 {
			result, err = c.Result(), nil
		}
	}()
	if limit == 0 || b.GetRestoreSize() == 0 {
		return s.RestoreRefused(c, invalid())
	}
	if s.o.Restore.OpenRoot == nil || s.o.Restore.Lock == nil || s.o.Restore.Identity == nil || s.o.Restore.SetLimit == nil || s.o.Restore.AccountPath == nil {
		return s.RestoreRefused(c, runtime.Failure("not_implemented"))
	}
	j, err = s.o.Store.RestoreFence(ctx, c.ServerID)
	if err != nil {
		return nil, err
	}
	if j != nil {
		if !j.Failed || j.Phase < int32(daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING) || j.BackupID != b.GetBackupId() || j.SnapshotID != b.GetSnapshotId() || j.Mode != int32(b.GetMode()) {
			return s.RestoreRefused(c, runtime.Failure("restore_incomplete"))
		}
		j.CommandID, j.Failed, j.Blocked, j.FailureCode = c.ID, false, false, ""
		if err = s.saveRestore(ctx, j, c, "retry"); err != nil {
			return nil, err
		}
	} else {
		r, e := s.o.Restore.OpenRoot(ctx, c.ServerID, limit)
		if e != nil {
			return s.RestoreRefused(c, e)
		}
		id, e := rootIdentity(ctx, r)
		_ = r.Close(context.Background())
		if e != nil {
			return s.RestoreRefused(c, e)
		}
		i := s.o.Restore.Identity(c.ServerID, limit)
		policy, host := i.Policy.Get()
		j = &store.RestoreJournal{ServerID: c.ServerID, CommandID: c.ID, FenceID: b.GetRestoreId(), BackupID: b.GetBackupId(), SnapshotID: b.GetSnapshotId(), RootIdentity: id, Mode: int32(b.GetMode()), OriginalLimit: limit, OriginalPolicy: policy, OriginalHost: host, Phase: int32(daemonv1.RestorePhase_RESTORE_PHASE_STOPPED)}
		if err = s.saveRestore(ctx, j, c, "fence-intent"); err != nil {
			return nil, err
		}
	}
	if s.o.Restore.Drain != nil {
		if err = s.o.Restore.Drain(ctx, c.ServerID); err != nil {
			return s.beforeRestoreOwnerFailed(c, j, err)
		}
	}
	h, err := s.openRestore(ctx, j)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return s.beforeRestoreOwnerFailed(c, j, err)
		}
		return nil, err
	}
	h.journal = j
	if j.Budget > 0 && !j.Released && !h.fundingBound {
		if err = s.recoverRestoreAdmission(ctx, j, h); err != nil {
			return nil, err
		}
	}
	if j.Phase < int32(daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING) {
		result, err = s.execute(ctx, c, b.GetRepository(), Mounts{DownloadLimitKiB: s.downloadLimit(ctx, b.GetDownloadLimitKib())}, func(ctx context.Context, r Runner, repo restic.Repo) (*daemonv1.CommandResult, error) {
			if j.Phase < int32(daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING) {
				if err := s.admitRestore(ctx, j, c, h, b.GetRestoreSize()); err != nil {
					return nil, err
				}
				if err := s.extractRestore(ctx, j, c, h, r, repo); err != nil {
					return nil, err
				}
			}
			return &daemonv1.CommandResult{Restore: restoreOutcome(j)}, nil
		})
		if err != nil {
			return result, err
		}
	} else {
		result = s.finish(c, &daemonv1.CommandResult{Restore: restoreOutcome(j)}, nil)
	}
	// execute has fenced the restic cgroup. Cleanup and quota restoration
	// precede the terminal lease and receipt; failures retain the write fence.
	var runErr error
	if result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		runErr = runtime.Failure(result.GetErrorCode())
	} else {
		runErr = s.restorePublication(ctx, j, c, h)
	}
	if err = s.settleRestore(context.WithoutCancel(ctx), j, c, h, runErr); err != nil {
		return nil, err
	}
	return c.Result(), nil
}

func (s *Service) beforeRestoreOwnerFailed(c *store.Command, j *store.RestoreJournal, cause error) (*daemonv1.CommandResult, error) {
	// No staging or limit effect exists yet. A normal drain/acquire deadline
	// can therefore abort its new fence without requiring daemon recovery.
	// A retained publishing attempt can never take this path.
	if j.Budget != 0 || j.Stage.Name != "" || j.Phase >= int32(daemonv1.RestorePhase_RESTORE_PHASE_ADMITTED) {
		return nil, cause
	}
	if err := s.fence(c.Backup.ID); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.o.Store.ClearRestore(ctx, j.ServerID, j.FenceID); err != nil {
		return nil, err
	}
	return s.restoreRefused(c, cause, daemonv1.RestorePhase(j.Phase))
}

func (s *Service) admitRestore(ctx context.Context, j *store.RestoreJournal, c *store.Command, h *restoreHandle, size uint64) error {
	s.o.Restore.Lock.Lock()
	defer s.o.Restore.Lock.Unlock()
	usage, err := h.root.DiskUsage(ctx)
	if err != nil {
		return err
	}
	if size > math.MaxInt64 || (j.OriginalLimit > 0 && size > uint64(j.OriginalLimit)) {
		return runtime.Failure("backup_too_large")
	}
	if j.Mode == int32(daemonv1.RestoreMode_RESTORE_MODE_MERGE) && j.OriginalLimit > 0 && int64(size) > j.OriginalLimit-usage {
		return runtime.Failure("restore_space_insufficient")
	}
	amount := int64(size)
	j.RestoreSize = amount
	slack := amount/100 + 64<<20
	// TASK-0173's seal has a 2-KiB header and 64 bytes per indexed inode.
	// Budget the full memory-limited entry ceiling, plus rounding and two
	// metadata blocks at fs's supported maximum allocation block (1 MiB).
	j.SealAllowance = 2048 + 64*fs.MaxRestorableEntries + 3*(1<<20)
	if amount > math.MaxInt64-slack-j.SealAllowance || usage > math.MaxInt64-amount-slack-j.SealAllowance {
		return invalid()
	}
	j.Budget, j.Remaining, j.Window = amount+slack+j.SealAllowance, amount+slack+j.SealAllowance, usage+amount+slack+j.SealAllowance
	if err = s.saveRestore(ctx, j, c, "ledger-intent"); err != nil {
		return err
	}
	h.hold, err = s.o.Ledger.Reserve(ctx, s.o.Restore.AccountPath(j.ServerID), s.o.Reserve, j.Budget)
	if err != nil {
		j.Budget, j.Remaining = 0, 0
		if errors.Is(err, fs.ErrNoSpace) {
			return runtime.Failure("restore_space_insufficient")
		}
		return err
	}
	if err = s.saveRestore(ctx, j, c, "ledger-done"); err != nil {
		return err
	}
	if err = s.saveRestore(ctx, j, c, "policy-intent"); err != nil {
		return err
	}
	s.o.Restore.Identity(j.ServerID, j.OriginalLimit).Policy.Set(j.Window, j.OriginalHost)
	if err = s.saveRestore(ctx, j, c, "policy-done"); err != nil {
		return err
	}
	if err = s.saveRestore(ctx, j, c, "kernel-intent"); err != nil {
		return err
	}
	if err = s.o.Restore.SetLimit(ctx, j.ServerID, j.Window); err != nil {
		return err
	}
	j.Phase = int32(daemonv1.RestorePhase_RESTORE_PHASE_ADMITTED)
	if err = s.saveRestore(ctx, j, c, "kernel-done"); err != nil {
		return err
	}
	return s.bindRestoreFunding(ctx, h)
}

func (s *Service) bindRestoreFunding(ctx context.Context, h *restoreHandle) error {
	h.checkpointAt, h.checkpointRemaining = time.Now(), h.journal.Remaining
	err := h.root.BindRestoreFunding(ctx, h.owner, fs.RestoreFundingOptions{Reservation: h.hold, DurableRemainingBytes: h.journal.Remaining, Progress: func(p fs.RestoreFundingProgress) error {
		return s.checkpointRestoreFunding(h, p)
	}})
	if err == nil {
		h.fundingBound = true
	}
	return err
}

func (s *Service) checkpointRestoreFunding(h *restoreHandle, p fs.RestoreFundingProgress) error {
	h.journal.Remaining = p.DurableRemainingBytes
	if err := s.hook("restore:funding-checkpoint"); err != nil {
		return restoreCheckpointError{err}
	}
	// A stale durable remainder over-reserves after a crash. Checkpoint at
	// most once per second or every 8 MiB; phase transitions always flush.
	if h.checkpointRemaining-p.DurableRemainingBytes < 8<<20 && time.Since(h.checkpointAt) < time.Second {
		return nil
	}
	// The callback belongs to the retained fence, not one attempt's
	// canceled execution context. A later attempt updates journal above.
	write, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.o.Store.SaveRestore(write, h.journal, nil); err != nil {
		return restoreCheckpointError{err}
	}
	h.checkpointAt, h.checkpointRemaining = time.Now(), p.DurableRemainingBytes
	return nil
}

func (s *Service) extractRestore(ctx context.Context, j *store.RestoreJournal, c *store.Command, h *restoreHandle, r Runner, repo restic.Repo) error {
	lim := fs.RestoreLimits{MaxTotalBytes: j.RestoreSize + j.RestoreSize/100 + (64 << 20), MaxEntries: fs.MaxRestorableEntries}
	if j.OriginalLimit > 0 {
		lim.MaxTotalBytes = min(j.OriginalLimit, lim.MaxTotalBytes)
	}
	ctx = store.WithTempOwner(ctx, j.FenceID)
	stage, err := h.root.OpenRestoreStaging(ctx, h.owner, lim)
	if err != nil {
		return err
	}
	j.Stage = stage.Record()
	j.Phase = int32(daemonv1.RestorePhase_RESTORE_PHASE_EXTRACTING)
	if err = s.saveRestore(ctx, j, c, "extracting"); err != nil {
		return err
	}
	dump, ok := r.(interface {
		Dump(context.Context, restic.Repo, string, string, io.Writer) error
	})
	if !ok {
		return runtime.Failure("host_requirement_failed")
	}
	dumpCtx, cancelDump := context.WithCancel(ctx)
	defer cancelDump()
	reader, writer := io.Pipe()
	type extracted struct {
		result         archive.Result
		err, sourceErr error
	}
	extractedDone := make(chan extracted, 1)
	go func() {
		source := &restoreSource{Reader: reader}
		extractedResult, extractErr := archive.ExtractStream(ctx, stage, source, archive.RestoreLimits{RestoreLimits: lim, RootPrefix: "data"}, func(p archive.Progress) {
			done, total := uint64(max(0, p.ProcessedBytes)), uint64(max(0, j.RestoreSize))
			var permille uint32
			if total > 0 {
				permille = 1000
				if done < total {
					permille = uint32(min(uint64(1000), done*1000/total))
				}
			}
			s.mu.Lock()
			s.progress[c.ID] = &daemonv1.BackupProgress{ServerId: j.ServerID, OperationId: c.Backup.ID, AttemptId: c.Backup.ID, Kind: daemonv1.ProgressKind_PROGRESS_KIND_RESTORE, BytesDone: done, BytesTotal: total, Permille: permille, Epoch: s.o.Store.Epoch()}
			s.mu.Unlock()
		})
		if extractErr == nil {
			// Tar readers stop at the end marker. Consume bounded zero padding
			// before waiting for restic, rather than turning a valid dump into EPIPE.
			trailer, e := io.ReadAll(io.LimitReader(source, (1<<20)+1))
			if e != nil {
				extractErr = e
			}
			if len(trailer) > 1<<20 {
				extractErr = fs.ErrLimitExceeded
			}
			for _, b := range trailer {
				if b != 0 {
					extractErr = fs.ErrInvalidArgument
					break
				}
			}
		}
		if extractErr != nil {
			cancelDump()
		}
		// Close unblocks a producer when extraction stops before reading EOF.
		_ = reader.CloseWithError(extractErr)
		extractedDone <- extracted{extractedResult, extractErr, source.err}
	}()
	// Dump starts restic on execute's pinned thread. Extraction alone runs on
	// a helper, keeping PR_SET_PDEATHSIG tied to the live spawning thread.
	dumpErr := dump.Dump(dumpCtx, repo, j.SnapshotID, "/data", writer)
	_ = writer.CloseWithError(dumpErr)
	extractedResult := <-extractedDone
	if dumpErr != nil && errors.Is(extractedResult.sourceErr, dumpErr) {
		return dumpErr
	}
	if extractedResult.err != nil {
		return restoreFailure(j.ServerID, "extract", extractedResult.err)
	}
	if dumpErr != nil {
		return dumpErr
	}
	count := extractedResult.result.SkippedAbsoluteSymlinks
	if count < 0 || count > 10000000 {
		return restoreVerificationFailure(j.ServerID, "extract", fmt.Errorf("skipped absolute symlink count %d out of range", count))
	}
	s.recordRestoreSkips(j, uint32(count), extractedResult.result.SkippedAbsoluteSymlinkNames)
	stats, err := h.root.VerifyTree(ctx, j.Stage, lim)
	if errors.Is(err, fs.ErrPublishStarted) {
		// This fresh staging has never been published. Another staging's
		// marker cannot authorize it to skip verification or purge.
		return restoreVerificationFailure(j.ServerID, "verify", err)
	}
	if err != nil {
		return restoreFailure(j.ServerID, "verify", err)
	}
	if stats.Bytes < 0 || stats.Files < 0 {
		return fs.ErrInvalidArgument
	}
	j.Bytes, j.Files = uint64(stats.Bytes), uint64(stats.Files)
	j.Phase = int32(daemonv1.RestorePhase_RESTORE_PHASE_VERIFIED)
	return s.saveRestore(ctx, j, c, "verified")
}

func (s *Service) publishRestore(ctx context.Context, j *store.RestoreJournal, c *store.Command, h *restoreHandle) error {
	prePublish := j.Phase < int32(daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING)
	if j.Phase < int32(daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING) {
		j.Phase = int32(daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING)
		if err := s.saveRestore(ctx, j, c, "publishing"); err != nil {
			return err
		}
	}
	budget := s.o.Restore.PublishBudget
	if budget.Entries == 0 {
		budget = fs.Budget{Entries: 10000, Duration: time.Second}
	}
	if j.Mode == int32(daemonv1.RestoreMode_RESTORE_MODE_REPLACE) && !j.PurgeDone {
		var cursor fs.PurgeCursor
		if len(j.PurgeCursor) > 0 {
			if err := cursor.UnmarshalBinary(j.PurgeCursor); err != nil {
				return err
			}
		}
		for !j.PurgeDone {
			var err error
			cursor, j.PurgeDone, err = h.root.PurgeFenced(ctx, h.owner, cursor, budget)
			if errors.Is(err, fs.ErrPublishStarted) {
				// Our marker is created only after PurgeDone is durable. A
				// foreign marker before the first purge has touched no live data.
				if prePublish && len(j.PurgeCursor) == 0 {
					j.Phase = int32(daemonv1.RestorePhase_RESTORE_PHASE_VERIFIED)
					// Persist the proven absence of purge effects before cleanup.
					// A crash must not replay the earlier publishing intent.
					persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
					err = s.saveRestore(persist, j, c, "foreign-publish-marker")
					cancel()
					if err != nil {
						return err
					}
					return restoreVerificationFailure(j.ServerID, "purge", fs.ErrPublishStarted)
				}
				return runtime.Failure("restore_incomplete")
			}
			if err != nil {
				return restoreFailure(j.ServerID, "purge", err)
			}
			j.PurgeCursor, err = cursor.MarshalBinary()
			if err != nil {
				return err
			}
			if err = s.saveRestore(ctx, j, c, "purge-step"); err != nil {
				return err
			}
		}
	}
	if !j.Published {
		var cursor fs.PublishCursor
		if len(j.PublishCursor) > 0 {
			if err := cursor.UnmarshalBinary(j.PublishCursor); err != nil {
				return err
			}
		}
		mode := fs.PublishOverwrite
		if j.Mode == int32(daemonv1.RestoreMode_RESTORE_MODE_REPLACE) {
			mode = fs.PublishReplace
		}
		for !j.Published {
			var err error
			cursor, j.Published, err = h.root.PublishTree(ctx, h.owner, j.Stage, mode, cursor, budget)
			callErr := err
			if err != nil && !restoreEffectCompleted(err) {
				return restoreFailure(j.ServerID, "publish", err)
			}
			j.PublishCursor, err = cursor.MarshalBinary()
			if err != nil {
				return err
			}
			persist := ctx
			cancel := func() {}
			if callErr != nil {
				persist, cancel = context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			}
			err = s.saveRestore(persist, j, c, "publish-step")
			cancel()
			if err != nil {
				return err
			}
			if callErr != nil {
				return restoreFailure(j.ServerID, "publish", callErr)
			}
		}
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	return s.cleanAndLower(cleanup, j, c, h)
}

func (s *Service) cleanAndLower(ctx context.Context, j *store.RestoreJournal, c *store.Command, h *restoreHandle) error {
	if j.Cleaned && j.Released {
		if j.Published {
			j.Phase = int32(daemonv1.RestorePhase_RESTORE_PHASE_QUOTA_RESTORED)
		}
		return s.saveRestore(ctx, j, c, "quota-restored")
	}
	if !j.Cleaned {
		// Include a staging creation whose manifest commit preceded Stage's
		// journal commit. Only this restore's manifest-owned records qualify.
		records, err := s.o.Store.Manifest().Owned(ctx, j.ServerID, j.FenceID)
		if err != nil {
			return err
		}
		var checkpointErr error
		for _, rec := range records {
			if rec.Kind != fs.TempStaging {
				continue
			}
			if err = h.root.DiscardRestoreStaging(ctx, h.owner, rec); err != nil {
				if !restoreEffectCompleted(err) {
					return err
				}
				checkpointErr = err
			}
		}
		j.Cleaned = true
		if err = s.saveRestore(ctx, j, c, "cleanup-done"); err != nil {
			return err
		}
		if checkpointErr != nil {
			return restoreFailure(j.ServerID, "cleanup", checkpointErr)
		}
	}
	s.o.Restore.Lock.Lock()
	defer s.o.Restore.Lock.Unlock()
	if err := s.saveRestore(ctx, j, c, "kernel-undo-intent"); err != nil {
		return err
	}
	if j.Budget > 0 && !j.KernelRestored {
		if err := s.o.Restore.SetLimit(ctx, j.ServerID, j.OriginalLimit); err != nil {
			return err
		}
	}
	j.KernelRestored = true
	if err := s.saveRestore(ctx, j, c, "kernel-undo-done"); err != nil {
		return err
	}
	if err := s.saveRestore(ctx, j, c, "policy-undo-intent"); err != nil {
		return err
	}
	if j.Budget > 0 && !j.PolicyRestored {
		s.o.Restore.Identity(j.ServerID, j.OriginalLimit).Policy.Set(j.OriginalPolicy, j.OriginalHost)
		if s.o.Restore.TrackLimit != nil {
			s.o.Restore.TrackLimit(j.ServerID, j.OriginalLimit)
		}
	}
	j.PolicyRestored = true
	if err := s.saveRestore(ctx, j, c, "policy-undo-done"); err != nil {
		return err
	}
	if h.hold != nil {
		h.hold.Release()
		h.hold = nil
	}
	j.Remaining = 0
	j.Released = true
	if err := s.saveRestore(ctx, j, c, "released"); err != nil {
		return err
	}
	if j.Published {
		j.Phase = int32(daemonv1.RestorePhase_RESTORE_PHASE_QUOTA_RESTORED)
	}
	return s.saveRestore(ctx, j, c, "quota-restored")
}

func restoreOutcome(j *store.RestoreJournal) *daemonv1.RestoreOutcome {
	return &daemonv1.RestoreOutcome{PhaseReached: daemonv1.RestorePhase(j.Phase), Bytes: j.Bytes, Files: j.Files, SkippedAbsoluteSymlinks: j.SkippedAbsoluteSymlinks, SkippedSample: append([]string(nil), j.SkippedSample...)}
}

func (s *Service) settleRestore(ctx context.Context, j *store.RestoreJournal, c *store.Command, h *restoreHandle, runErr error) error {
	if errors.Is(runErr, ErrCrash) {
		return runErr
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	retain := runErr != nil && j.Phase >= int32(daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING)
	if runErr != nil && !retain {
		if err := s.cleanAndLower(ctx, j, c, h); err != nil {
			return err
		}
	}
	j.Failed = retain
	if runErr != nil {
		j.FailureCode = errorCode(runErr)
	}
	if err := s.o.Store.SaveRestore(ctx, j, c); err != nil {
		return err
	}
	if j.Failed {
		if err := s.hook("restore:failure-journaled"); err != nil {
			return err
		}
	}
	result := s.finish(c, &daemonv1.CommandResult{Restore: restoreOutcome(j)}, runErr)
	result.Restore = restoreOutcome(j)
	if runErr == nil {
		result.Restore.PhaseReached = daemonv1.RestorePhase_RESTORE_PHASE_DONE
	}
	var err error
	c.Backup.Result, err = proto.Marshal(result)
	if err != nil {
		return err
	}
	c.Phase, c.CompletedAt, c.Outcome, c.ErrorCode = "done", result.GetCompletedAt().AsTime(), result.GetOutcome(), result.GetErrorCode()
	kind := daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED
	if runErr != nil && (errorCode(runErr) == "backup_timeout" || errorCode(runErr) == "restore_timeout") {
		kind = daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE
	}
	if err = s.o.Store.CommitOperation(ctx, c, s.leaseEvent(c, kind, true)); err != nil {
		return err
	}
	if err = s.hook("restore:receipt"); err != nil {
		return err
	}
	if !retain {
		return s.releaseRestore(ctx, j, h)
	}
	return nil
}

func (s *Service) releaseRestore(ctx context.Context, j *store.RestoreJournal, h *restoreHandle) error {
	if err := s.o.Store.ClearRestore(ctx, j.ServerID, j.FenceID); err != nil {
		return err
	}
	h.owner.Release()
	if h.hold != nil {
		h.hold.Release()
	}
	_ = h.root.Close(ctx)
	s.restoreMu.Lock()
	delete(s.restores, j.ServerID)
	s.restoreMu.Unlock()
	if s.o.Restore.ResumeWrites != nil {
		s.o.Restore.ResumeWrites(j.ServerID)
	}
	return nil
}

// DeleteRestore requires the deletion journal to have stopped workers and
// retired all public roots. Staging is removed through its owner before the
// reservation is released. Deletion keeps the temporary kernel limit until
// its normal whole-root purge and project release; a partial live tree must
// not make deletion wait for a shrink to the old limit (D43).
func (s *Service) DeleteRestore(ctx context.Context, id string) error {
	lock := s.restoreLock(id)
	lock.Lock()
	defer lock.Unlock()
	j, err := s.o.Store.RestoreFence(ctx, id)
	if err != nil && !errors.Is(err, store.ErrCorruptRestoreFence) {
		return err
	}
	if j == nil && err == nil {
		return nil
	}
	s.restoreMu.Lock()
	h := s.restores[id]
	s.restoreMu.Unlock()
	cleanup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err == nil {
		if h == nil {
			h, err = s.openRestore(cleanup, j)
		}
		if err == nil {
			var records []fs.TempRecord
			records, err = s.o.Store.Manifest().Owned(cleanup, j.ServerID, j.FenceID)
			for _, rec := range records {
				if err != nil {
					break
				}
				if rec.Kind == fs.TempStaging {
					err = h.root.DiscardRestoreStaging(cleanup, h.owner, rec)
				}
			}
		}
	}
	if err != nil {
		// Public roots are retired and workers joined. Whole-root deletion
		// also removes the recovery area; do not trust corrupt path evidence.
		slog.Warn("restore cleanup deferred to server deletion", "server_id", id, "error_code", "restore_verification_failed", "error", err.Error())
	}
	if err = s.o.Store.ClearRestoreForDelete(ctx, id); err != nil {
		return err
	}
	if h != nil {
		h.owner.Release()
		if h.hold != nil {
			h.hold.Release()
		}
		_ = h.root.Close(ctx)
		s.restoreMu.Lock()
		delete(s.restores, id)
		s.restoreMu.Unlock()
	}
	return nil
}
