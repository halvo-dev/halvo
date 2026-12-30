package server

import (
	"context"
	"errors"
	"time"

	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

func (a *actor) acceptComparison(req request) error {
	if err := a.downloadReady(); err != nil {
		return reject(req, err)
	}
	if a.installing() {
		return reject(req, runtime.Failure("server_installing"))
	}
	if len(a.open("compare-backup")) > 0 {
		return reject(req, runtime.Failure("rate_limited"))
	}
	root, err := a.root(req.ctx, resources.DiskLimit(a.spec))
	if err != nil {
		return reject(req, err)
	}
	b := req.command.GetCompareBackup()
	now := time.Now()
	// The received expiry can only shorten the independent local deadline.
	deadline := minTime(now.Add(time.Minute), req.command.GetExpiresAt().AsTime())
	deadline = minTime(deadline, now.Add(time.Duration(b.GetLease().GetDurationSeconds())*time.Second))
	// cmd_ remains fenceable by the previous daemon during rollback; bcm_
	// identifies the public comparison, not its process/journal attempt.
	c := &store.Command{ID: req.command.GetCommandId(), ServerID: a.record.ID, Action: "compare-backup", ReceivedAt: now, ExecutionDeadline: deadline, Backup: &store.BackupAttempt{ID: req.command.GetCommandId(), RepositoryID: b.GetRepository().GetRepositoryId(), LeaseID: b.GetLease().GetLeaseId(), Epoch: a.manager.options.Store.Epoch(), Deadline: deadline}}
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
	a.async(c, deadline, func(ctx context.Context) (any, error) {
		defer func() { _ = root.Close(context.Background()) }()
		result, err := a.manager.options.Backups.CompareBackup(ctx, &copy, b, root)
		if errors.Is(err, backup.ErrCrash) {
			err = ErrCrash
		}
		return result, err
	})
	return nil
}

// Metadata readers must not turn into a restore lock (SPEC-0015 D38).
// Every other worker retains the existing restore exclusion.
func (a *actor) comparisonWorkers() int {
	count := 0
	for _, c := range a.open("compare-backup") {
		if a.work[c.ID] != nil {
			count++
		}
	}
	return count
}

func (a *actor) cancelComparisons() {
	for _, c := range a.open("compare-backup") {
		a.cancelWork(c.ID)
	}
}
