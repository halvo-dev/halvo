package fileops

import (
	"context"
	"errors"
	"fmt"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// DeleteDeadline bounds one DeleteFiles over all its paths, as the File API
// bounds one delete request.
const DeleteDeadline = 30 * time.Second

// maxDeletePathBytes bounds one path of DeleteServerFiles (contract).
const maxDeletePathBytes = 2048

// DeletedPath is what DeleteFiles did with one path. Code is empty when the
// path is gone; Partial means that something was deleted before the error or
// that denied descendants were kept.
type DeletedPath struct {
	Code          apierrors.Code
	Partial       bool
	Deleted, Kept int64
}

// DeleteFiles deletes paths of serverID one after another and answers one
// entry per path in the same order; a path that is refused or fails does not
// stop the others (TASK-0622). It runs on the registry's root with the egg's
// file denylist: a denied path is refused, a denied descendant is kept with
// its ancestor directories (SPEC-0014 D77). It holds the server like every
// file operation, so a restore, a transfer and the server's deletion wait for
// it, and is refused while one of them has fenced the server.
//
// An error means that no path was touched or that ctx was canceled.
func (m *Manager) DeleteFiles(ctx context.Context, serverID string, paths []string) ([]DeletedPath, error) {
	if !m.hold(serverID) {
		if m.deletingServer(serverID) {
			return nil, ErrDeleting
		}
		return nil, runtime.Failure("server_restoring")
	}
	defer m.unhold(serverID)
	root, release, err := m.Roots.Acquire(ctx, serverID)
	if err != nil {
		return nil, err
	}
	defer release()
	work, cancel := context.WithTimeout(fs.EnforceDenylist(ctx), DeleteDeadline)
	defer cancel()
	out := make([]DeletedPath, 0, len(paths))
	for _, p := range paths {
		out = append(out, m.deletePath(work, root, serverID, p))
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
	}
	return out, nil
}

func (m *Manager) deletePath(ctx context.Context, root *fs.Root, serverID, p string) DeletedPath {
	// The server root, an absolute path, "..", NUL and a name that is not
	// UTF-8 are no valid paths.
	if len(p) > maxDeletePathBytes || fs.ValidatePath(p) != nil {
		return DeletedPath{Code: apierrors.ValidationFailed}
	}
	count, err := root.RemoveTree(ctx, p, fs.RemoveOptions{KeepDenied: true})
	d := DeletedPath{Deleted: count.Deleted}
	switch {
	case err == nil:
		return d
	case ctx.Err() != nil:
		d.Code = apierrors.FileLimitExceeded
	case errors.Is(err, fs.ErrOutsideRoot):
		// FileCode says not_found, which would count as done.
		d.Code = apierrors.ValidationFailed
	case errors.Is(err, fs.ErrFenced):
		d.Code = apierrors.ServerBusy
	default:
		d.Code, _ = FileCode(err)
	}
	if d.Code == apierrors.Internal {
		m.logger().Error("file deletion failed", "server_id", serverID, "error", errorCause(err))
	}
	if d.Code == apierrors.FileDenied || d.Code == apierrors.FileLimitExceeded {
		d.Kept = count.Kept
	}
	d.Partial = d.Deleted > 0 || d.Kept > 0
	return d
}

// errorCause says why err happened without the path it names: the server's
// owner chooses that, and the node's log is not theirs. The fs package renders
// its causes without a path; of any other error only the type is safe.
func errorCause(err error) string {
	var e *fs.Error
	if errors.As(err, &e) {
		return e.Op + ": " + e.Cause.Error()
	}
	return fmt.Sprintf("%T", err)
}
