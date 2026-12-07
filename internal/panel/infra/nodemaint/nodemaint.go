// Package nodemaint is the one check of a node's maintenance mode (SPEC-0014
// D70, TASK-0183). While infra.nodes.maintenance_mode is on, every client
// operation of the node's servers that reaches the node (the operations that
// list node_maintenance, gen/permissions NodeMaintenance; SFTP grants and
// renewals; schedule runs) answers 409 node_maintenance for every caller,
// root included, before it creates any state or command; the application
// API and the local CLI are not refused, and automatic placement skips the
// node (PlacementFilterSQL). The flag is read from the database on every
// call (no cache), so turning it off restores access with the next request.
// It depends on nothing but the database, so the servers, backups, schedules
// and nodelink modules can import it without an import cycle.
package nodemaint

import (
	"context"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// ErrMaintenance is the 409 of D70. The message names no node and carries
// no other node state.
var ErrMaintenance = problem.New(apierrors.NodeMaintenance, "The server's node is in maintenance mode.")

// ServerOn reports whether the node of serverID is in maintenance mode; an
// unknown server is false (its caller answers not found on its own).
func ServerOn(ctx context.Context, q db.DBTX, serverID string) (bool, error) {
	var on bool
	err := q.QueryRow(ctx, `SELECT n.maintenance_mode FROM servers.servers s JOIN infra.nodes n ON n.id = s.node_id WHERE s.id = $1`, serverID).Scan(&on)
	if db.IsNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("nodemaint: server node: %w", err)
	}
	return on, nil
}

// ServersOn is ServerOn for several servers in one statement: the IDs
// whose node is in maintenance mode (TASK-0228, PANEL-05); unknown servers
// are absent.
func ServersOn(ctx context.Context, q db.DBTX, serverIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(serverIDs) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT s.id FROM servers.servers s JOIN infra.nodes n ON n.id = s.node_id WHERE s.id = ANY($1::text[]) AND n.maintenance_mode`, serverIDs)
	if err != nil {
		return nil, fmt.Errorf("nodemaint: server nodes: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("nodemaint: server nodes: %w", err)
	}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// Check returns ErrMaintenance while the node of serverID is in maintenance
// mode.
func Check(ctx context.Context, q db.DBTX, serverID string) error {
	on, err := ServerOn(ctx, q, serverID)
	if err != nil {
		return err
	}
	if on {
		return ErrMaintenance
	}
	return nil
}

// NodeOn reports whether nodeID is in maintenance mode; an unknown node is
// false.
func NodeOn(ctx context.Context, q db.DBTX, nodeID string) (bool, error) {
	var on bool
	err := q.QueryRow(ctx, `SELECT maintenance_mode FROM infra.nodes WHERE id = $1`, nodeID).Scan(&on)
	if db.IsNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("nodemaint: node: %w", err)
	}
	return on, nil
}

// Set switches the maintenance mode of nodeID inside tx (the caller holds
// the node row lock) and reports whether it changed.
func Set(ctx context.Context, tx pgx.Tx, nodeID string, on bool) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE infra.nodes SET maintenance_mode = $2 WHERE id = $1 AND maintenance_mode <> $2`, nodeID, on)
	if err != nil {
		return false, fmt.Errorf("nodemaint: set: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// PlacementFilterSQL is the SQL condition that keeps a node of the
// infra.nodes row alias out of automatic placement while it is in
// maintenance mode (D70: no new server is placed on it; the auto-deploy
// candidates of SPEC-0014 D21, D65 add it to their WHERE clause). An
// admin's explicit node_id is not placement and is not refused. alias is
// a constant SQL identifier of the caller, never user input (S-12); any
// other string panics.
func PlacementFilterSQL(alias string) string {
	if !aliasPattern.MatchString(alias) {
		panic(fmt.Sprintf("nodemaint: %q is not a SQL table alias", alias))
	}
	return "NOT " + alias + ".maintenance_mode"
}

var aliasPattern = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
