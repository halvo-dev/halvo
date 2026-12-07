package backup

import (
	"context"
	"errors"
	"log/slog"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// RecoverRestores only re-establishes ownership and admission. Publication is
// explicitly started by the manager after the link and public API are running.
// A bad root or failed undo quarantines its server, never the node.
func (s *Service) RecoverRestores(ctx context.Context) error {
	rows, err := s.o.Store.RestoreFences(ctx)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	corrupt := map[string]bool{}
	for _, j := range rows {
		if j.Corrupt {
			corrupt[j.ServerID] = true
			s.blockRestore(ctx, j, nil, errors.New("restore: corrupt journal"))
			continue
		}
		seen[j.CommandID] = true
		c, e := s.o.Store.Command(ctx, j.CommandID)
		if e == nil {
			e = s.prepareRestore(ctx, j, c)
		}
		if e != nil {
			s.blockRestore(ctx, j, c, e)
		}
	}
	commands, err := s.o.Store.Commands(ctx, time.Time{}, 100000)
	if err != nil {
		return err
	}
	for _, c := range commands {
		if c.Action != "restore" || c.Phase == "done" || seen[c.ID] || corrupt[c.ServerID] {
			continue
		}
		if c.Backup == nil {
			s.blockRestore(ctx, nil, c, errors.New("restore: missing attempt"))
			continue
		}
		// A refusal receipt is immutable, including its ENDED lease event.
		if len(c.Backup.Result) == 0 {
			if e := s.fence(c.Backup.ID); e != nil {
				s.blockRestore(ctx, nil, c, e)
				continue
			}
			c.Backup.Fenced = true
			if _, e := s.RestoreRefused(c, runtime.Failure("backup_interrupted")); e != nil {
				s.blockRestore(ctx, nil, c, e)
				continue
			}
		}
		r := c.Result()
		c.Phase, c.CompletedAt, c.Outcome, c.ErrorCode = "done", r.GetCompletedAt().AsTime(), r.GetOutcome(), r.GetErrorCode()
		if e := s.o.Store.CommitOperation(ctx, c, nil); e != nil {
			s.blockRestore(ctx, nil, c, e)
		}
	}
	return nil
}

func (s *Service) prepareRestore(ctx context.Context, j *store.RestoreJournal, c *store.Command) error {
	if c == nil || c.Backup == nil || s.o.Restore.OpenRoot == nil {
		return errors.New("restore: missing recovery dependency")
	}
	if j.OriginalLimit != 0 && s.o.Restore.TrackLimit != nil {
		s.o.Restore.TrackLimit(j.ServerID, j.OriginalLimit)
	}
	if err := s.fence(c.Backup.ID); err != nil {
		return err
	}
	c.Backup.Fenced = true
	h, err := s.openRestore(ctx, j)
	if err != nil {
		return err
	}
	// Compatibility with pre-flag journals. QUOTA_RESTORED is completed work,
	// even if its receipt was not written before the process went away.
	if j.Phase >= int32(daemonv1.RestorePhase_RESTORE_PHASE_QUOTA_RESTORED) || j.Step == "released" || (j.Cleaned && j.Remaining == 0) {
		j.KernelRestored, j.PolicyRestored, j.Released = true, true, true
	}
	if len(c.Backup.Result) > 0 && !j.Failed {
		return s.releaseRestore(ctx, j, h)
	}
	if j.Budget > 0 && !j.Released {
		if err = s.recoverRestoreAdmission(ctx, j, h); err != nil {
			return err
		}
	}
	if len(c.Backup.Result) == 0 {
		j.Blocked = false
	}
	return s.o.Store.SaveRestore(ctx, j, c)
}

func (s *Service) recoverRestoreAdmission(ctx context.Context, j *store.RestoreJournal, h *restoreHandle) error {
	s.o.Restore.Lock.Lock()
	defer s.o.Restore.Lock.Unlock()
	if h.hold == nil {
		h.hold = s.o.Ledger.Restore(s.o.Restore.AccountPath(j.ServerID), j.Remaining)
	}
	if !j.PolicyRestored {
		s.o.Restore.Identity(j.ServerID, j.OriginalLimit).Policy.Set(j.Window, j.OriginalHost)
	}
	if !j.KernelRestored {
		if err := s.o.Restore.SetLimit(ctx, j.ServerID, j.Window); err != nil {
			return err
		}
	}
	if h.fundingBound {
		return nil
	}
	return s.bindRestoreFunding(ctx, h)
}

// ResumeRestore runs under the actor's asynchronous worker and cancellation.
func (s *Service) ResumeRestore(ctx context.Context, id string) (result *daemonv1.CommandResult, err error) {
	lock := s.restoreLock(id)
	lock.Lock()
	defer lock.Unlock()
	j, err := s.o.Store.RestoreFence(ctx, id)
	if err != nil || j == nil {
		return nil, err
	}
	c, err := s.o.Store.Command(ctx, j.CommandID)
	if err != nil || c == nil {
		return nil, err
	}
	defer func() { s.mu.Lock(); delete(s.progress, c.ID); s.mu.Unlock() }()
	s.restoreMu.Lock()
	h := s.restores[id]
	s.restoreMu.Unlock()
	defer func() {
		if err != nil && !errors.Is(err, ErrCrash) {
			s.blockRestore(context.WithoutCancel(ctx), j, c, err)
		}
	}()
	if h == nil || j.Blocked {
		return nil, errors.New("restore: recovery owner unavailable")
	}
	if len(c.Backup.Result) > 0 {
		return c.Result(), nil
	}
	var cause error
	switch {
	case j.Phase >= int32(daemonv1.RestorePhase_RESTORE_PHASE_QUOTA_RESTORED):
		// Already complete. Do not reapply a window or inspect the deadline.
	case j.Published:
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
		cause = s.cleanAndLower(cleanup, j, c, h)
		cancel()
	case j.Failed:
		code := j.FailureCode
		if code == "" {
			code = "backup_failed"
		}
		cause = runtime.Failure(code)
	case j.Phase < int32(daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING):
		cause = runtime.Failure("backup_interrupted")
	case !time.Now().Before(c.Backup.Deadline):
		cause = runtime.Failure("restore_timeout")
	default:
		cause = s.restorePublication(ctx, j, c, h)
	}
	if errors.Is(cause, ErrCrash) {
		return nil, cause
	}
	if err = s.settleRestore(context.WithoutCancel(ctx), j, c, h, cause); err != nil {
		return nil, err
	}
	return c.Result(), nil
}

// blockRestore preserves the fence and any uncertain effects. Only proven
// process termination permits an ended lease; diagnostics never include errors
// or repository values, which can contain paths and credentials.
func (s *Service) blockRestore(ctx context.Context, j *store.RestoreJournal, c *store.Command, cause error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	id := ""
	if c != nil {
		id = c.ServerID
	}
	if j == nil && c != nil && c.Backup != nil {
		// Fence a refused orphan too when its process cannot be proven dead.
		// Never replace an unreadable journal that may own staging or funding.
		if existing, readErr := s.o.Store.RestoreFence(ctx, id); readErr == nil {
			j = existing
			if j == nil {
				j = &store.RestoreJournal{ServerID: id, CommandID: c.ID, FenceID: c.Backup.ID}
			}
		}
	}
	if j != nil {
		id = j.ServerID
		j.Blocked, j.Failed = true, true
		j.FailureCode = errorCode(cause)
		if !j.Corrupt {
			_ = s.o.Store.SaveRestore(ctx, j, nil)
		}
	}
	if s.o.Restore.CloseSessions != nil {
		s.o.Restore.CloseSessions(id)
	}
	if c != nil && c.Backup != nil && len(c.Backup.Result) == 0 && c.Backup.Fenced {
		phase := daemonv1.RestorePhase_RESTORE_PHASE_ACCEPTED
		if j != nil {
			phase = daemonv1.RestorePhase(j.Phase)
		}
		_, _ = s.restoreRefused(c, cause, phase)
		if len(c.Backup.Result) > 0 {
			c.Phase = "done"
			_ = s.o.Store.CommitOperation(ctx, c, nil)
		}
	}
	servers, err := s.o.Store.Servers(ctx)
	if err == nil {
		for _, server := range servers {
			if server.ID == id {
				server.State, server.ObservationFailed = daemonv1.ServerState_SERVER_STATE_OFFLINE, true
				_ = s.o.Store.Commit(ctx, server, nil, &daemonv1.ServerStateChanged{ServerId: id, State: server.State, OccurredAt: timestamppb.Now()})
				break
			}
		}
	}
	slog.Error("restore server blocked", "server_id", id, "error_code", errorCode(cause))
}

// restorePublication holds no repository/global writer slot. The restic cgroup
// is already fenced, but lease renewal continues through local publication.
func (s *Service) restorePublication(ctx context.Context, j *store.RestoreJournal, c *store.Command, h *restoreHandle) error {
	if !c.Backup.Fenced {
		if err := s.fence(c.Backup.ID); err != nil {
			return err
		}
		c.Backup.Fenced = true
	}
	if c.Phase != "running" {
		c.Phase = "running"
		if err := s.o.Store.CommitOperation(ctx, c, s.leaseEvent(c, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_STARTED, false)); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.progress[c.ID] = &daemonv1.BackupProgress{ServerId: j.ServerID, OperationId: c.Backup.ID, AttemptId: c.Backup.ID, Kind: daemonv1.ProgressKind_PROGRESS_KIND_RESTORE, BytesDone: j.Bytes, BytesTotal: uint64(max(0, j.RestoreSize)), Permille: 1000, Epoch: s.o.Store.Epoch()}
	s.mu.Unlock()
	work, cancel := context.WithDeadline(ctx, c.Backup.Deadline)
	defer cancel()
	stop := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-work.Done():
				return
			case <-tick.C:
				if err := s.event(work, c, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_RENEWED, false); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	err := s.publishRestore(work, j, c, h)
	close(stop)
	<-finished
	return err
}
