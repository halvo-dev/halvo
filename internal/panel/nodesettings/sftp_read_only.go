package nodesettings

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/platform/db"
)

// The node SFTP read-only setting (SPEC-0010 D46, D29; TASK-0093 panel
// part, TASK-0094 daemon part): NodeSettings.sftp_read_only = 11 of the
// complete, revisioned snapshot (SPEC-0007 D67).

// SftpReadOnly states of Node.sftp_read_only_state.
const (
	SftpReadOnlyOff     = "off"
	SftpReadOnlyPending = "pending"
	SftpReadOnlyApplied = "applied"
)

// SetSftpReadOnlyTx stores the desired setting of node in tx, which holds
// the node's row lock: a change bumps settings_revision (the revision
// trigger raises it to its floor) and remembers that revision as the one
// carrying the change; the caller pushes ApplyNodeSettings after commit.
// It reports whether the value changed.
func SetSftpReadOnlyTx(ctx context.Context, tx pgx.Tx, node string, v bool) (bool, error) {
	var cur bool
	if err := tx.QueryRow(ctx, `SELECT sftp_read_only FROM infra.nodes WHERE id=$1 FOR NO KEY UPDATE`, node).Scan(&cur); err != nil {
		return false, fmt.Errorf("node settings: sftp read-only: %w", err)
	}
	if cur == v {
		return false, nil
	}
	var rev int64
	if err := tx.QueryRow(ctx, `UPDATE infra.nodes SET sftp_read_only=$2, settings_revision=settings_revision+1 WHERE id=$1 RETURNING settings_revision`, node, v).Scan(&rev); err != nil {
		return false, fmt.Errorf("node settings: sftp read-only: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE infra.nodes SET sftp_read_only_revision=$2 WHERE id=$1`, node, rev); err != nil {
		return false, fmt.Errorf("node settings: sftp read-only: %w", err)
	}
	return true, nil
}

// SftpReadOnlyState returns the desired setting of node and its state
// (D46, TASK-0090 N6): pending from a change in either direction until the
// node acknowledged, in its current enrollment, a revision at least the
// one carrying the change; then applied for true and off for false.
func SftpReadOnlyState(ctx context.Context, q db.DBTX, node string) (bool, string, error) {
	var desired bool
	var changed, ackedRev, ackedEpoch *int64
	var epoch int64
	err := q.QueryRow(ctx, `SELECT n.sftp_read_only, n.sftp_read_only_revision, n.enrollment_epoch, d.acked_revision, d.acked_epoch
		FROM infra.nodes n LEFT JOIN infra.node_settings_delivery d ON d.node_id = n.id WHERE n.id = $1`, node).Scan(&desired, &changed, &epoch, &ackedRev, &ackedEpoch)
	if err != nil {
		return false, "", fmt.Errorf("node settings: sftp read-only state: %w", err)
	}
	switch {
	case changed == nil && !desired:
		return false, SftpReadOnlyOff, nil
	case changed == nil || ackedRev == nil || ackedEpoch == nil || *ackedEpoch != epoch || *ackedRev < *changed:
		return desired, SftpReadOnlyPending, nil
	case desired:
		return true, SftpReadOnlyApplied, nil
	}
	return false, SftpReadOnlyOff, nil
}
