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
	"google.golang.org/protobuf/proto"
)

func (a *actor) acceptBackup(req request, generation uint64) error {
	if a.manager.options.Backups == nil {
		return reject(req, runtime.Failure("not_implemented"))
	}
	if a.deleting {
		return reject(req, runtime.Failure("server_deleting"))
	}
	// A remotely delivered ID cannot create a backup actor on another node.
	if !a.record.VolumeReady || !a.record.DataDir {
		return reject(req, runtime.Failure("backup_wrong_node"))
	}
	if err := a.loadCommandSpec(generation); err != nil {
		return reject(req, err)
	}
	description, e := backup.Description(req.command.GetBackupServer().GetDescription())
	if e != nil {
		return reject(req, e)
	}
	for _, v := range description.Variables {
		for _, hidden := range a.spec.GetRedactedVariables() {
			if v.EnvName == hidden {
				return reject(req, runtime.Failure("validation_failed"))
			}
		}
	}
	if a.spec.GetSuspended() {
		return reject(req, runtime.Failure("server_suspended"))
	}
	if a.installing() || len(a.open("backup")) > 0 || len(a.open("restore")) > 0 {
		return reject(req, runtime.Failure("server_busy"))
	}
	if st := a.manager.options.Egg.Storage; st != nil {
		if code := st.Blocked(a.record.ID); code != "" {
			return reject(req, runtime.Failure(string(code)))
		}
	}
	root, err := a.root(req.ctx, resources.DiskLimit(a.spec))
	if err != nil {
		return reject(req, err)
	}
	usage, err := root.DiskUsage(req.ctx)
	if err != nil {
		_ = root.Close(context.Background())
		return reject(req, err)
	}
	window := min(48*time.Hour, max(6*time.Hour, time.Duration(max(usage, 0)/(10<<20))*time.Second))
	now := time.Now()
	b := req.command.GetBackupServer()
	deadline := now.Add(time.Duration(b.GetLease().GetDurationSeconds()) * time.Second)
	c := &store.Command{ID: req.command.GetCommandId(), ServerID: a.record.ID, Generation: generation, Action: "backup", ReceivedAt: now, ExecutionDeadline: now.Add(window), Backup: &store.BackupAttempt{ID: b.GetAttemptId(), RepositoryID: b.GetRepository().GetRepositoryId(), LeaseID: b.GetLease().GetLeaseId(), Epoch: a.manager.options.Store.Epoch(), Deadline: deadline}}
	c.ExecutionDeadline = minTime(c.ExecutionDeadline, deadline)
	c, fresh, err := a.manager.options.Store.Accept(a.ctx(), c, req.command.GetExpiresAt().AsTime())
	if err != nil {
		_ = root.Close(context.Background())
		return reject(req, err)
	}
	req.reply <- response{message: report(c)}
	if !fresh {
		_ = root.Close(context.Background())
		return nil
	}
	a.pending = append(a.pending, c)
	if err = a.phase(c, "running"); err != nil {
		_ = root.Close(context.Background())
		return err
	}
	copy := *c
	attempt := *c.Backup
	copy.Backup = &attempt
	a.async(c, c.ExecutionDeadline, func(ctx context.Context) (any, error) {
		defer func() { _ = root.Close(context.Background()) }()
		result, err := a.manager.options.Backups.Execute(ctx, &copy, b, root)
		if errors.Is(err, backup.ErrCrash) {
			err = ErrCrash
		}
		return result, err
	})
	return nil
}
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
func (a *actor) backupFinished(c *store.Command, r workResult) (err error) {
	defer func() {
		if c.Action != "restore" || err == nil || errors.Is(err, ErrCrash) || errors.Is(err, backup.ErrCrash) {
			return
		}
		a.restoreBlocked, a.record.ObservationFailed = true, true
		a.manager.options.Logger.Error("restore settlement blocked", "server_id", a.record.ID, "error_code", "backup_failed")
		if commitErr := a.commit(nil, a.event(daemonv1.ServerState_SERVER_STATE_OFFLINE, nil)); commitErr != nil {
			a.manager.options.Logger.Error("restore failure reporting deferred", "server_id", a.record.ID)
		}
		err = nil
	}()
	if r.err != nil {
		// A process which cannot be fenced must never yield a terminal claim.
		return journalError{r.err}
	}
	result, ok := r.value.(*daemonv1.CommandResult)
	if !ok || result == nil {
		return journalError{errors.New("backup: missing terminal receipt")}
	}
	persisted, err := a.manager.options.Store.Command(a.ctx(), c.ID)
	if err != nil {
		return journalError{err}
	}
	if persisted != nil && persisted.Backup != nil {
		c.Backup = persisted.Backup
	}
	b, err := proto.Marshal(result)
	if err != nil {
		return err
	}
	c.Backup.Result = b
	if c.Action == "restore" {
		j, e := a.manager.options.Store.RestoreFence(a.ctx(), a.record.ID)
		if e == nil {
			a.restoreBlocked = j != nil && j.Blocked
			// Settling the restore releases its own fence, but an unrelated
			// runtime observation failure still needs successful recovery.
			a.record.ObservationFailed = a.restoreBlocked || !a.retryAt.IsZero()
		}
	}
	done(c, result.GetErrorCode())
	c.CompletedAt = result.GetCompletedAt().AsTime()
	return a.commit([]*store.Command{c}, nil)
}
