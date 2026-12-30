package client

import (
	"context"
	"strconv"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/linktokens"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The native modes of a restore: truncate of a client empties the server
// first.
const (
	restoreReplace = "replace"
	restoreMerge   = "merge"
)

// ListBackups is C60, GET /api/client/servers/{server}/backups: newest first,
// as the native list.
func (h *Handler) ListBackups(ctx context.Context, call *core.Call) (core.Reply, error) {
	out := compat.BackupPage{Data: []compat.BackupItem{}}
	first := (call.Query.Page - 1) * call.Query.PerPage
	var shown []openapi.Backup // with the patterns of those on the page
	var texts int              // the size of the patterns
	err := h.Backups.List(ctx, call.Subject, call.Server.ID, func(b openapi.Backup) error {
		if deleting(b) {
			return nil
		}
		if b.State != openapi.BackupStateFailed { // the others take a place of the limit
			out.Meta.BackupCount++
		}
		if n := len(shown); n >= first && n-first < call.Query.PerPage {
			size := 0
			for _, pattern := range b.Ignored {
				size += len(pattern)
			}
			if texts += size; texts > maxTexts {
				return core.Fail(problem.New(apierrors.BadRequest, ""), compat.ConditionListTooLarge, compat.ErrorValues{})
			}
			if err := call.Count(size); err != nil {
				return err
			}
		} else {
			b.Ignored = nil
		}
		shown = append(shown, b)
		return nil
	})
	if err != nil {
		return core.Reply{}, err
	}
	order := make([]int, len(shown))
	for i := range order {
		order[i] = i
	}
	page, meta, err := core.Paginate(ctx, call, order, func(i int) int64 { return int64(i) }, nil)
	if err != nil {
		return core.Reply{}, err
	}
	out.Meta.Pagination = meta.Pagination
	for _, i := range page {
		item, err := backupItem(shown[i])
		if err != nil {
			return core.Reply{}, err
		}
		out.Data = append(out.Data, item)
	}
	return core.Reply{Body: out}, nil
}

// CreateBackup is C61, POST /api/client/servers/{server}/backups. The native
// service asks for server.backups.delete when the backup is to be locked. The
// description of the server is in every backup, whatever include_config says.
func (h *Handler) CreateBackup(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode[compat.BackupRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	ignored := []string{}
	for _, line := range lines(in.Ignored.Value) {
		ignored = append(ignored, line.(string))
	}
	created, err := h.Backups.Create(ctx, call.Subject, call.Server.ID, backups.CreateInput{Name: in.Name.Value, Ignored: ignored, Locked: in.IsLocked.Value}, backups.CreateOptions{})
	switch problem.CodeOf(err) {
	case apierrors.BackupLimitReached:
		err = core.Fail(err, "", compat.ErrorValues{Limit: strconv.FormatInt(call.Server.BackupLimit, 10)})
	case apierrors.RateLimited:
		limit, period, throttleErr := h.Backups.Throttle(ctx, call.Subject, call.Server.ID)
		if throttleErr != nil {
			return core.Reply{}, throttleErr
		}
		err = core.Fail(err, compat.ConditionBackupThrottled, compat.ErrorValues{Limit: strconv.Itoa(limit), Seconds: strconv.FormatInt(int64(period.Seconds()), 10)})
	}
	return backupReply(created, err)
}

// GetBackup is C62, GET /api/client/servers/{server}/backups/{backup}.
func (h *Handler) GetBackup(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := backupOf(call)
	if err != nil {
		return core.Reply{}, err
	}
	b, err := h.Backups.Get(ctx, call.Subject, call.Server.ID, id)
	if err == nil && deleting(b) {
		err = problem.New(apierrors.NotFound, "")
	}
	return backupReply(b, err)
}

// CreateBackupDownload is C63, GET /api/client/servers/{server}/backups/{backup}/download:
// a link that opens this backup once (SPEC-0016 D27).
func (h *Handler) CreateBackupDownload(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := backupOf(call)
	if err != nil {
		return core.Reply{}, err
	}
	return h.link(ctx, call, linktokens.Target{Operation: linktokens.BackupDownload, BackupID: id})
}

// link is the answer with a link to t on the node of the server. The service
// checks the permission of the native request behind it.
func (h *Handler) link(ctx context.Context, call *core.Call, t linktokens.Target) (core.Reply, error) {
	link, err := h.LinkTokens.Mint(ctx, call.Subject, call.Server.ID, t)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: compat.SignedURLItem{Attributes: compat.SignedURL{URL: compat.NewSecret(link.URL.Reveal())}}}, nil
}

// RenameBackup is C64, PUT /api/client/servers/{server}/backups/{backup}/rename,
// which only Pelican has.
func (h *Handler) RenameBackup(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode[compat.BackupRenameRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	id, err := backupOf(call)
	if err != nil {
		return core.Reply{}, err
	}
	changed, err := h.Backups.Update(ctx, call.Subject, call.Server.ID, id, &in.Name.Value, nil, false)
	return backupReply(changed, err)
}

// ToggleBackupLock is C65, POST /api/client/servers/{server}/backups/{backup}/lock.
func (h *Handler) ToggleBackupLock(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := backupOf(call)
	if err != nil {
		return core.Reply{}, err
	}
	changed, err := h.Backups.ToggleLock(ctx, call.Subject, call.Server.ID, id)
	return backupReply(changed, err)
}

// RestoreBackup is C66, POST /api/client/servers/{server}/backups/{backup}/restore.
// The answer comes when the restore is accepted.
func (h *Handler) RestoreBackup(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode[compat.BackupRestoreRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	id, err := backupOf(call)
	if err != nil {
		return core.Reply{}, err
	}
	mode := restoreMerge
	if in.Truncate.Value {
		mode = restoreReplace
	}
	_, err = h.Backups.Restore(ctx, call.Subject, call.Server.ID, id, mode, false)
	return core.Reply{}, err
}

// DeleteBackup is C67, DELETE /api/client/servers/{server}/backups/{backup}.
// The answer comes when the deletion is accepted.
func (h *Handler) DeleteBackup(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := backupOf(call)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{}, h.Backups.Delete(ctx, call.Subject, call.Server.ID, id, false)
}

// backupOf is the native ID of the backup that the path names. The native
// service decides whether it is one of the server.
func backupOf(call *core.Call) (string, error) {
	id, ok := identity.Native(ids.Backup, call.Params["backup"])
	if !ok {
		return "", problem.New(apierrors.NotFound, "")
	}
	return id, nil
}

// deleting reports a backup whose deletion was accepted: for the clients it is
// gone. One whose deletion failed is there again.
func deleting(b openapi.Backup) bool {
	return b.DeletionState != nil && *b.DeletionState != openapi.BackupDeletionStateFailed
}

// backupReply is the answer with one backup, or err.
func backupReply(b openapi.Backup, err error) (core.Reply, error) {
	if err != nil {
		return core.Reply{}, core.RefuseField(err, map[string]string{"/locked": "is_locked"})
	}
	item, err := backupItem(b)
	return core.Reply{Body: item}, err
}

// backupItem is a backup as the clients show it. The checksum is that of the
// archive once the node has built it, and before that the digest of the
// content; each names its method.
func backupItem(b openapi.Backup) (compat.BackupItem, error) {
	uuid, err := identity.UUID(b.Id)
	if err != nil {
		return compat.BackupItem{}, err
	}
	out := compat.Backup{
		UUID: uuid, IsSuccessful: b.State == openapi.BackupStateSucceeded, IsLocked: b.Locked, IsScheduled: b.Scheduled, Name: b.Name,
		IgnoredFiles: append([]string{}, b.Ignored...), Checksum: b.ContentDigest, CreatedAt: b.CreatedAt, CompletedAt: b.FinishedAt,
	}
	if b.ArchiveSha256 != nil {
		out.Checksum = new("sha256:" + *b.ArchiveSha256)
	}
	if b.TotalBytes != nil {
		out.Bytes = *b.TotalBytes
	}
	return compat.BackupItem{Attributes: out}, nil
}
