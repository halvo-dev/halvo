package servers

import (
	"context"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// BackupLifecycle is the narrow transaction-only bridge to the backup module.
type BackupLifecycle interface {
	ValidateSourceTx(context.Context, pgx.Tx, string, string) error
	ProvisionedTx(context.Context, pgx.Tx, string, string) error
	DeleteServerBackupsTx(context.Context, pgx.Tx, string, bool) error
	RefreshBoundsTx(context.Context, pgx.Tx, string) error
	// UpdateFeatureLimitsTx sets the backup limit and, unless nil, the database
	// limit, which it returns. The caller has checked admin.servers.resources.
	UpdateFeatureLimitsTx(ctx context.Context, tx pgx.Tx, subj authz.Subject, serverID string, backups int, databases *int) (int, error)
}

// DatabaseLifecycle is the transaction-only bridge to the databases module
// (SPEC-0007 D23, D55). Neither method performs external SQL: the deletion
// transaction queues pinned drops (outbox), and the transaction that removes
// the server row detaches every database not yet verified dropped as an
// orphan whose cleanup continues, so the deletion always completes.
type DatabaseLifecycle interface {
	QueueServerDropsTx(context.Context, pgx.Tx, string) error
	OrphanServerDatabasesTx(context.Context, pgx.Tx, string) error
}

// QueueBackupStopTx queues StopServer without a second permission surface; the
// caller holds the server lock and already authorized the restore operation.
func (s *Service) QueueBackupStopTx(ctx context.Context, tx pgx.Tx, server string) error {
	srv, err := s.load(ctx, tx, server)
	if err != nil {
		return err
	}
	now := s.Clock.Now()
	return s.insertCommand(ctx, tx, ids.New(ids.Command), srv, ActionStop, now.Add(PowerExpiry), now)
}

// restoreConflict refuses an operation while the server restores.
// SPEC-0011 D29: a non-terminal transfer of the server comes first (409
// server_transferring); every caller is an operation of the transfer
// conflict state.
func restoreConflict(ctx context.Context, q db.DBTX, server string, start bool) error {
	if err := transferstate.Conflict(ctx, q, server); err != nil {
		return err
	}
	var state *string
	err := q.QueryRow(ctx, `SELECT restore_state FROM servers.servers WHERE id=$1`, server).Scan(&state)
	if err != nil {
		return err
	}
	if state == nil {
		return nil
	}
	if start && *state == "failed" {
		return problem.New(apierrors.RestoreIncomplete, "Complete a restore before starting the server.")
	}
	return problem.New(apierrors.ServerRestoring, "The server is restoring.")
}
