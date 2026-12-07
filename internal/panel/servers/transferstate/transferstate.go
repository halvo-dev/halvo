// Package transferstate is the one check of the transfer conflict state
// (SPEC-0011 D1, D29): while a server has a non-terminal transfer, every
// operation annotated x-halvo-transfer: conflict answers 409
// server_transferring before it creates any state or command. Modules that
// own such operations (servers, backups, databases, schedules) call
// Conflict inside their transaction after they locked the server row; the
// transfer start takes the same row lock, so the check and a starting
// transfer are serialized. It depends on nothing but the database, so every
// module can import it without an import cycle.
package transferstate

import (
	"context"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Terminal is the SQL list of the terminal transfer states (D1).
const Terminal = `('done', 'failed', 'canceled', 'reverted')`

// Settled is Terminal plus the states after committed (D49): the server is
// live on the target, the conflict state has ended, only the source cleanup
// and the repository probe are left.
const Settled = `('done', 'failed', 'canceled', 'reverted', 'committed', 'source_cleaned')`

// ErrTransferring is the 409 of D29.
var ErrTransferring = problem.New(apierrors.ServerTransferring, "The server is being transferred to another node.")

// Active reports whether the server is in the transfer conflict state: a
// transfer that is not terminal and not yet committed (D29, D49).
func Active(ctx context.Context, q db.DBTX, serverID string) (bool, error) {
	var active bool
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM servers.transfers WHERE server_id=$1 AND state NOT IN `+Settled+`)`, serverID).Scan(&active)
	return active, err
}

// ActiveSet is Active for several servers in one statement: the IDs in the
// transfer conflict state (TASK-0228, PANEL-05).
func ActiveSet(ctx context.Context, q db.DBTX, serverIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(serverIDs) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT DISTINCT server_id FROM servers.transfers WHERE server_id = ANY($1::text[]) AND state NOT IN `+Settled, serverIDs)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// BackupConflict is Conflict for the backup operations, which stay refused
// after committed until every gateway repository of the server passed the
// probe of its new credential (D25, D49).
func BackupConflict(ctx context.Context, q db.DBTX, serverID string) error {
	if err := Conflict(ctx, q, serverID); err != nil {
		return err
	}
	var pending bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM servers.transfers t WHERE t.server_id=$1 AND t.state IN ('committed', 'source_cleaned'))
 AND EXISTS(SELECT 1 FROM backups.repositories r JOIN backups.targets g ON g.id=r.target_id
            WHERE r.server_id=$1 AND g.kind<>'node_local' AND NOT r.credential_ready)`, serverID).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return ErrTransferring
	}
	return nil
}

// Conflict returns ErrTransferring while the server has a non-terminal
// transfer.
func Conflict(ctx context.Context, q db.DBTX, serverID string) error {
	active, err := Active(ctx, q, serverID)
	if err != nil {
		return err
	}
	if active {
		return ErrTransferring
	}
	return nil
}
