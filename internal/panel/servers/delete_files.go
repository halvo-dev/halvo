package servers

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// ActionDeleteFiles is the outbox action of DeleteServerFiles (TASK-0622):
// the schedule task delete_files. No HTTP operation queues it.
const ActionDeleteFiles = "delete_files"

// MaxDeletePaths bounds the paths of one delete_files command (the contract's
// 1–20).
const MaxDeletePaths = 20

// maxDeletePathRunes is the contract's maxLength of one path; 512 runes are at
// most the 2048 bytes the node accepts.
const maxDeletePathRunes = 512

// ValidDeletePath reports whether p may be stored as a path of a delete_files
// command: relative to the server root and canonical, by the rules the node
// applies to a file deletion (internal/daemon/fs, which decides again and is
// the only one that knows the file system). The server root itself is no
// valid path.
func ValidDeletePath(p string) bool {
	if !utf8.ValidString(p) || utf8.RuneCountInString(p) > maxDeletePathRunes || strings.Contains(p, `\`) || strings.ContainsFunc(p, unicode.IsControl) {
		return false
	}
	parts := strings.Split(p, "/")
	if len(parts) > 64 || parts[0] == ".halvo-tmp" {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || len(part) > 255 {
			return false
		}
	}
	return true
}

func validDeletePaths(paths []string) bool {
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		if !ValidDeletePath(p) || seen[p] {
			return false
		}
		seen[p] = true
	}
	return len(paths) >= 1 && len(paths) <= MaxDeletePaths
}

// ScheduledDeleteFiles queues the deletion of paths with a durable intent, as
// ScheduledConsole does for a line: the step link and the outbox row commit
// together, and the node answers a replayed command ID from its journal. A
// node that does not speak the command gets nothing (feature_unavailable).
func (s *Service) ScheduledDeleteFiles(ctx context.Context, sub authz.Subject, server string, paths []string, effectID string, link func(pgx.Tx) error) error {
	if !ids.Valid(ids.Command, effectID) || link == nil || !validDeletePaths(paths) {
		return problem.Validation(problem.Field("/delete_files", apierrors.ValidationFailed))
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		srv, err := s.lockAndLoad(ctx, tx, server)
		if err != nil {
			return err
		}
		if err := link(tx); err != nil {
			return err
		}
		if err := s.recheckClient(ctx, tx, sub, srv, permissions.ServerFilesDelete); err != nil {
			return err
		}
		if err := restoreConflict(ctx, tx, server, false); err != nil {
			return err
		}
		if err := transferstate.Conflict(ctx, tx, server); err != nil {
			return err
		}
		if srv.InstallState == InstallPending || srv.InstallState == InstallRunning {
			return problem.New(apierrors.ServerInstalling, "")
		}
		if srv.Provisioning != ProvisioningReady {
			return problem.New(apierrors.ServerNotReady, "")
		}
		node, err := s.Infra.GetNode(ctx, tx, srv.NodeID)
		if err != nil {
			return err
		}
		now := s.Clock.Now()
		if !node.Online(now) {
			return problem.New(apierrors.NodeOffline, "")
		}
		if !node.SupportsDeleteFiles() {
			return problem.New(apierrors.FeatureUnavailable, "")
		}
		if err := s.insertCommand(ctx, tx, effectID, srv, ActionDeleteFiles, now.Add(PowerExpiry), now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE servers.commands SET delete_paths=$2 WHERE id=$1`, effectID, paths); err != nil {
			return dbErr("store paths to delete", err)
		}
		return nil
	})
}

// deleteFilesMessage builds the NodeLink command from its outbox row. The
// stream sends it only to a node that speaks it (nodelink.ForContract).
func (s *Service) deleteFilesMessage(ctx context.Context, cmd store.GetCommandRow) (*daemonv1.Command_DeleteServerFiles, error) {
	var paths []string
	if err := s.Pool.QueryRow(ctx, `SELECT delete_paths FROM servers.commands WHERE id=$1`, cmd.ID).Scan(&paths); err != nil {
		return nil, dbErr("load paths to delete", err)
	}
	return &daemonv1.Command_DeleteServerFiles{DeleteServerFiles: &daemonv1.DeleteServerFiles{ServerId: cmd.ServerID, Paths: paths}}, nil
}

// DeletedPath is the stored outcome of one path of a delete_files command
// (servers.commands.delete_results), in request order. Code is empty for a
// deleted path.
type DeletedPath struct {
	Code           string `json:"error_code"`
	Partial        bool   `json:"partial"`
	DeletedEntries uint64 `json:"deleted_entries"`
	KeptEntries    uint64 `json:"kept_entries"`
}

// DeleteFilesFailure returns the code a delete_files step fails with, or "" if
// it succeeded: the first error in request order. A path that does not exist
// counts as done; its stored outcome still says not_found.
func DeleteFilesFailure(results []DeletedPath) apierrors.Code {
	for _, r := range results {
		if r.Code != "" && r.Code != string(apierrors.NotFound) {
			return apierrors.Code(r.Code)
		}
	}
	return ""
}

// ValidateDeleteFilesOutcome checks a DeleteServerFilesOutcome without state
// (S-07): 1–20 entries, codes of at most 64 bytes, and counts that fit their
// code.
func ValidateDeleteFilesOutcome(o *daemonv1.DeleteServerFilesOutcome) error {
	if n := len(o.GetResults()); n < 1 || n > MaxDeletePaths {
		return ErrInvalidMessage
	}
	for _, r := range o.GetResults() {
		code := r.GetErrorCode()
		if r == nil || len(code) > 64 || r.GetDeletedEntries() > 1<<62 || r.GetKeptEntries() > 1<<62 {
			return ErrInvalidMessage
		}
		if code == "" {
			if r.GetPartial() || r.GetKeptEntries() > 0 {
				return ErrInvalidMessage
			}
			continue
		}
		if !ValidNodeCode(code) {
			return ErrInvalidMessage
		}
		if r.GetKeptEntries() > 0 && KnownCode(code) && code != string(apierrors.FileDenied) && code != string(apierrors.FileLimitExceeded) {
			return ErrInvalidMessage
		}
	}
	return nil
}

// validDeleteFilesResult reports whether res fits a command of action: an
// outcome belongs to a succeeded delete_files command only, which always has
// one.
func validDeleteFilesResult(action string, res *daemonv1.CommandResult) bool {
	succeeded := res.GetOutcome() == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED
	return (res.GetDeleteServerFiles() != nil) == (action == ActionDeleteFiles && succeeded)
}

// storeDeleteFilesOutcome stores the outcome per path of a succeeded command.
// An outcome with more or fewer entries than the command has paths is refused.
// No API field carries it yet, so it is logged, without the paths.
func (s *Service) storeDeleteFilesOutcome(ctx context.Context, tx pgx.Tx, cmd store.LockCommandRow, o *daemonv1.DeleteServerFilesOutcome) error {
	var paths int
	if err := tx.QueryRow(ctx, `SELECT coalesce(cardinality(delete_paths),0) FROM servers.commands WHERE id=$1`, cmd.ID).Scan(&paths); err != nil {
		return dbErr("load paths to delete", err)
	}
	if len(o.GetResults()) != paths {
		return &CommandResultRefusal{Action: cmd.Action}
	}
	results := make([]DeletedPath, 0, paths)
	codes := make([]string, 0, paths)
	var deleted, kept uint64
	for _, r := range o.GetResults() {
		code := r.GetErrorCode()
		if code != "" {
			code = NodeCode(code)
		}
		results = append(results, DeletedPath{Code: code, Partial: r.GetPartial(), DeletedEntries: r.GetDeletedEntries(), KeptEntries: r.GetKeptEntries()})
		codes = append(codes, code)
		deleted += r.GetDeletedEntries()
		kept += r.GetKeptEntries()
	}
	raw, err := json.Marshal(results)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.commands SET delete_results=$2 WHERE id=$1`, cmd.ID, raw); err != nil {
		return dbErr("store deletion outcome", err)
	}
	s.Logger.InfoContext(ctx, "scheduled file deletion finished", "server_id", cmd.ServerID, "command_id", cmd.ID,
		"paths", paths, "error_codes", codes, "deleted_entries", deleted, "kept_entries", kept)
	return nil
}
