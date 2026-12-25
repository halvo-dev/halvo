package server

import (
	"context"
	"errors"
	"time"

	"google.golang.org/protobuf/proto"

	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

// MaxDeletePaths bounds the paths of one DeleteServerFiles (contract).
const MaxDeletePaths = 20

// deleteFilesExecution is the execution window of a DeleteServerFiles: the
// deletion's own deadline and the time to open the root.
const deleteFilesExecution = fileops.DeleteDeadline + 30*time.Second

// FileDeleter deletes files of a server (fileops.Manager).
type FileDeleter interface {
	DeleteFiles(ctx context.Context, serverID string, paths []string) ([]fileops.DeletedPath, error)
}

// EnableDeleteFiles installs the file operations, which exist only after the
// manager. Until then a DeleteServerFiles is refused.
func (m *Manager) EnableDeleteFiles(d FileDeleter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.options.DeleteFiles = d
}

func (m *Manager) fileDeleter() FileDeleter {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.options.DeleteFiles
}

// acceptDeleteFiles journals a DeleteServerFiles and deletes its paths once
// (TASK-0622). The caller has answered a known command ID from the journal and
// refused a server in transfer or restore. The paths are not journaled: after
// a restart the command fails with operation_interrupted.
func (a *actor) acceptDeleteFiles(req request) error {
	deleter := a.manager.fileDeleter()
	switch {
	case deleter == nil:
		return reject(req, runtime.Failure("not_implemented"))
	case a.deleting:
		return reject(req, runtime.Failure("server_deleting"))
	case len(a.record.Spec) == 0 || (a.manager.options.Egg.Storage != nil && (!a.record.VolumeReady || !a.record.DataDir)):
		// S-04: a server this node does not have.
		return reject(req, runtime.Failure("not_found"))
	case a.installing():
		return reject(req, runtime.Failure("server_installing"))
	}
	if st := a.manager.options.Egg.Storage; st != nil {
		if code := st.Blocked(a.record.ID); code != "" {
			return reject(req, runtime.Failure(string(code)))
		}
	}
	// The panel may have suspended the server since it queued the command.
	// Its current spec is read but not adopted: the running container keeps
	// the generation it reports.
	ctx, cancel := context.WithTimeout(a.ctx(), 2*time.Second)
	spec, err := a.manager.options.GetSpec(ctx, a.record.ID)
	cancel()
	if err != nil {
		return reject(req, err)
	}
	if spec.GetSuspended() {
		return reject(req, runtime.Failure("server_suspended"))
	}
	// The sender has given up and reported a failure: nothing starts now.
	if req.ctx != nil && req.ctx.Err() != nil {
		return reject(req, req.ctx.Err())
	}
	now := time.Now()
	c := &store.Command{ID: req.command.GetCommandId(), ServerID: a.record.ID, Action: store.ActionDeleteFiles, ReceivedAt: now, ExecutionDeadline: now.Add(deleteFilesExecution)}
	c, fresh, err := a.manager.options.Store.Accept(a.ctx(), c, req.command.GetExpiresAt().AsTime())
	if err != nil {
		return reject(req, err)
	}
	req.reply <- response{message: report(c)}
	if !fresh {
		return nil
	}
	a.pending = append(a.pending, c)
	if err = a.hook("after:accepted", c); err != nil {
		return err
	}
	id, paths := a.record.ID, req.command.GetDeleteServerFiles().GetPaths()
	a.async(c, c.ExecutionDeadline, func(ctx context.Context) (any, error) {
		results, err := deleter.DeleteFiles(ctx, id, paths)
		return deletedFiles{paths: paths, results: results}, err
	})
	return nil
}

type deletedFiles struct {
	paths   []string
	results []fileops.DeletedPath
}

// deleteFilesFinished journals the outcome per path and records the paths of
// which something was deleted.
func (a *actor) deleteFilesFinished(c *store.Command, r workResult) error {
	if r.err != nil {
		if errors.Is(r.err, context.DeadlineExceeded) {
			return a.finish(c, "file_operation_timeout")
		}
		return a.fail(c, r.err)
	}
	value := r.value.(deletedFiles)
	outcome := &daemonv1.DeleteServerFilesOutcome{Results: make([]*daemonv1.DeletedServerPath, 0, len(value.results))}
	var removed []string
	for i, d := range value.results {
		outcome.Results = append(outcome.Results, &daemonv1.DeletedServerPath{
			ErrorCode: string(d.Code), Partial: d.Partial,
			DeletedEntries: uint64(max(d.Deleted, 0)), KeptEntries: uint64(max(d.Kept, 0)),
		})
		if d.Code == "" || d.Deleted > 0 {
			removed = append(removed, value.paths[i])
		}
	}
	b, err := proto.Marshal(outcome)
	if err != nil {
		return err
	}
	c.DeleteFiles = &store.DeleteFiles{Outcome: b}
	if err = a.finish(c, ""); err != nil {
		return err
	}
	// The events have no user: a schedule runs them, its run is recorded by
	// the panel.
	a.manager.options.Activity.Files(a.ctx(), gen.ServerFileDelete, a.record.ID, "", "", removed)
	return nil
}
