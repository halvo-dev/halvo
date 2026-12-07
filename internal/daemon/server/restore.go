package server

import (
	"context"
	"errors"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

func (a *actor) acceptRestore(req request) error {
	if a.manager.options.Backups == nil {
		return reject(req, runtime.Failure("not_implemented"))
	}
	if a.deleting {
		return reject(req, runtime.Failure("server_deleting"))
	}
	if !a.record.VolumeReady || !a.record.DataDir {
		return reject(req, runtime.Failure("backup_wrong_node"))
	}
	// A retained restore must evaluate current suspension and limits. Resource
	// updates remain fenced so they cannot overwrite the active quota window.
	previous := a.spec
	a.spec = nil
	if err := a.loadSpec(0); err != nil {
		a.spec = previous
		return reject(req, err)
	}
	if a.spec.GetSuspended() {
		return reject(req, runtime.Failure("server_suspended"))
	}
	limit := a.record.RestoredDiskLimit(resources.DiskLimit(a.spec))
	if limit == 0 {
		return reject(req, runtime.Failure("validation_failed"))
	}
	// An open start counts as busy even before it has work: a crash start
	// waiting in accepted (SPEC-0014 D1, review M1), like acceptTransferOut.
	if a.installing() || len(a.open("backup")) > 0 || len(a.open("restore")) > 0 || len(a.open("start")) > 0 || len(a.work) > a.comparisonWorkers() {
		return reject(req, runtime.Failure("server_busy"))
	}
	if a.record.State != daemonv1.ServerState_SERVER_STATE_OFFLINE && len(a.open("stop")) == 0 {
		return reject(req, runtime.Failure("server_busy"))
	}
	if st := a.manager.options.Egg.Storage; st != nil {
		if code := st.Blocked(a.record.ID); code != "" {
			return reject(req, runtime.Failure(string(code)))
		}
	}
	b := req.command.GetRestoreBackup()
	now := time.Now()
	deadline := now.Add(time.Duration(b.GetLease().GetDurationSeconds()) * time.Second)
	c := &store.Command{ID: req.command.GetCommandId(), ServerID: a.record.ID, Action: "restore", Generation: a.spec.GetGeneration(), ReceivedAt: now, ExecutionDeadline: deadline, Backup: &store.BackupAttempt{ID: b.GetRestoreId(), RepositoryID: b.GetRepository().GetRepositoryId(), LeaseID: b.GetLease().GetLeaseId(), Epoch: a.manager.options.Store.Epoch(), Deadline: deadline}}
	c, fresh, err := a.manager.options.Store.Accept(a.ctx(), c, req.command.GetExpiresAt().AsTime())
	if err != nil {
		return reject(req, err)
	}
	req.reply <- response{message: report(c)}
	if !fresh {
		return nil
	}
	a.pending = append(a.pending, c)
	if err = a.phase(c, "running"); err != nil {
		return err
	}
	// An accepted restore supersedes the current-tree estimate. Cancellation
	// also releases its root reference and ends its repository read lease.
	a.cancelComparisons()
	copy := *c
	attempt := *c.Backup
	copy.Backup = &attempt
	a.async(c, deadline, func(ctx context.Context) (any, error) {
		if err := a.waitRestoreOffline(ctx); err != nil {
			return a.manager.options.Backups.RestoreRefused(&copy, err)
		}
		result, err := a.manager.options.Backups.ExecuteRestore(ctx, &copy, b, limit)
		if errors.Is(err, backup.ErrCrash) {
			err = ErrCrash
		}
		return result, err
	})
	return nil
}

func (a *actor) waitRestoreOffline(ctx context.Context) error {
	for {
		offline := false
		if err := a.call(ctx, func() error { offline = a.record.State == daemonv1.ServerState_SERVER_STATE_OFFLINE; return nil }); err != nil {
			return err
		}
		if offline {
			return nil
		}
		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// restoreRefusal reads the durable fence, including failed publishing attempts.
func (a *actor) restoreRefusal(action string) error {
	if action == "delete" {
		return nil
	}
	j, err := a.manager.options.Store.RestoreFence(a.ctx(), a.record.ID)
	if err != nil {
		return journalError{err}
	}
	if j == nil {
		return nil
	}
	if action == "delete" || action == "restore" {
		return nil
	}
	if j.Failed && (action == "start" || action == "restart") {
		return runtime.Failure("restore_incomplete")
	}
	return runtime.Failure("server_restoring")
}

// ResumeRestores starts only after platform serving/link startup. Recovered
// commands use ordinary actor workers, so delete still cancels and joins them.
func (m *Manager) ResumeRestores(ctx context.Context) {
	m.mu.Lock()
	actors := make([]*actor, 0, len(m.actors))
	for _, a := range m.actors {
		actors = append(actors, a)
	}
	m.mu.Unlock()
	for _, a := range actors {
		_ = a.call(ctx, func() error {
			if m.options.Backups == nil {
				return nil
			}
			for _, c := range a.open("restore") {
				j, err := m.options.Store.RestoreFence(ctx, a.record.ID)
				if err != nil || j == nil || j.Blocked {
					continue
				}
				deadline := c.ExecutionDeadline
				if j.Published || j.Phase >= int32(daemonv1.RestorePhase_RESTORE_PHASE_QUOTA_RESTORED) {
					deadline = time.Now().Add(10 * time.Minute)
				}
				a.async(c, maxTime(deadline, time.Now().Add(time.Second)), func(work context.Context) (any, error) { return m.options.Backups.ResumeRestore(work, a.record.ID) })
			}
			return nil
		})
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
