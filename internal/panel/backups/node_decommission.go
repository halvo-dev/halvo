package backups

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Node decommission (SPEC-0006 D114, TASK-0218, audit F-02): the backup
// side of a lost node. The panel can reach neither a node-local repository
// nor its sidecars on a dead host, so they are forgotten panel-side and
// counted as lost. Gateway repositories stay: they are the data recovery
// path (create from backup on another node, D45), and their credential was
// rotated by the decommission fence (RotateNodeCredentialsTx).

// ForgetNodeLocalRepositoriesTx deletes every node-local repository of node
// with its backups and node-bound records, inside the decommission
// transaction, and returns how many there were. The caller holds the node row:
// without it no repository gets to the node or leaves it.
func (s *Service) ForgetNodeLocalRepositoriesTx(ctx context.Context, tx pgx.Tx, node string) (int, error) {
	repos, err := nodeLocalRepositories(ctx, tx, node)
	if err != nil || len(repos) == 0 {
		return 0, err
	}
	return len(repos), forgetRepositoriesTx(ctx, tx, repos)
}

// NodeLocalRestoredServersTx returns the servers, in ID order, whose latest
// restore came from a node-local repository of node. Forgetting the repository
// writes them (forgetRepositoriesTx), and one that has moved since is on
// another node: a decommission locks them together with its own servers.
func (s *Service) NodeLocalRestoredServersTx(ctx context.Context, tx pgx.Tx, node string) ([]string, error) {
	repos, err := nodeLocalRepositories(ctx, tx, node)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, restoredServers+` ORDER BY s.id`, repos)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func nodeLocalRepositories(ctx context.Context, tx pgx.Tx, node string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT r.id FROM backups.repositories r JOIN backups.targets t ON t.id=r.target_id
 WHERE r.node_id=$1 AND t.kind='node_local' ORDER BY r.id`, node)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// restoredServers selects the servers whose latest restore came from the
// repositories $1.
const restoredServers = `SELECT s.id FROM servers.servers s WHERE s.latest_restore_id IN
 (SELECT r.id FROM backups.restores r JOIN backups.backups b ON b.id=r.backup_id WHERE b.repository_id=ANY($1))`

// forgetRepositoriesTx deletes the repositories' rows and every row that
// references them, children first. It locks the servers restored from them and
// then the repositories, each in ID order: the deletion of a restore clears
// the latest_restore_id of its server, in no order.
func forgetRepositoriesTx(ctx context.Context, tx pgx.Tx, repos []string) error {
	for _, stmt := range []string{
		restoredServers + ` ORDER BY s.id FOR NO KEY UPDATE`,
		`SELECT id FROM backups.repositories WHERE id = ANY($1) ORDER BY id FOR UPDATE`,
		`DELETE FROM backups.downloads WHERE backup_id IN (SELECT id FROM backups.backups WHERE repository_id = ANY($1))`,
		`DELETE FROM backups.restores WHERE backup_id IN (SELECT id FROM backups.backups WHERE repository_id = ANY($1))`,
		`DELETE FROM backups.management_commands WHERE repository_id = ANY($1)`,
		`DELETE FROM backups.operation_commands WHERE repository_id = ANY($1)`,
		`DELETE FROM backups.repository_lease_events WHERE lease_id IN (SELECT id FROM backups.repository_leases WHERE repository_id = ANY($1))`,
		`DELETE FROM backups.repository_leases WHERE repository_id = ANY($1)`,
		`DELETE FROM backups.backups WHERE repository_id = ANY($1)`,
		`DELETE FROM backups.recovery_rotations WHERE repository_id = ANY($1)`,
		`DELETE FROM backups.suspicious_snapshots WHERE repository_id = ANY($1)`,
		`DELETE FROM backups.suspicious_paths WHERE repository_id = ANY($1)`,
		`DELETE FROM backups.snapshot_cursors WHERE repository_id = ANY($1)`,
		`DELETE FROM backups.maintenance_results WHERE repository_id = ANY($1)`,
		`DELETE FROM backups.repositories WHERE id = ANY($1)`,
	} {
		if _, err := tx.Exec(ctx, stmt, repos); err != nil {
			return fmt.Errorf("backups: forget repositories: %w", err)
		}
	}
	return nil
}

// NodeRepositoryCountTx counts the repositories still bound to node (a
// gateway repository keeps the node it was last used on until a server
// adopts it, D45 with D114).
func (s *Service) NodeRepositoryCountTx(ctx context.Context, tx pgx.Tx, node string) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM backups.repositories WHERE node_id=$1`, node).Scan(&n)
	return n, err
}

// ForgetNodeTx deletes the node-bound backup records of a node that is
// being deleted (no repository is bound to it any more): its management
// and operation commands, its leases with their events and its operation
// event cursor. They are history of an epoch that can never report again.
func (s *Service) ForgetNodeTx(ctx context.Context, tx pgx.Tx, node string) error {
	for _, stmt := range []string{
		`DELETE FROM backups.management_commands WHERE node_id=$1 OR lease_id IN (SELECT id FROM backups.repository_leases WHERE node_id=$1)`,
		`DELETE FROM backups.operation_commands WHERE node_id=$1 OR lease_id IN (SELECT id FROM backups.repository_leases WHERE node_id=$1)`,
		`DELETE FROM backups.repository_lease_events WHERE lease_id IN (SELECT id FROM backups.repository_leases WHERE node_id=$1)`,
		`DELETE FROM backups.repository_leases WHERE node_id=$1`,
		`DELETE FROM nodelink.operation_event_cursors WHERE node_id=$1`,
	} {
		if _, err := tx.Exec(ctx, stmt, node); err != nil {
			return fmt.Errorf("backups: forget node records: %w", err)
		}
	}
	return nil
}

// adoptLostRepositoryTx lets a gateway repository whose node was
// decommissioned serve a restore on node (D114): it is rebound to node with
// a fresh pending credential, written and probed by the epoch rotation job,
// exactly like a transfer commit (D25). A node-local repository, a
// repository of a node that is not decommissioned, or one that still
// belongs to a server is the wrong node as before (D36).
func (s *Service) adoptLostRepositoryTx(ctx context.Context, tx pgx.Tx, repo, origin, node string) error {
	var lost, local, owned bool
	if err := tx.QueryRow(ctx, `SELECT n.decommissioned_at IS NOT NULL, t.kind='node_local', r.server_id IS NOT NULL
 FROM backups.repositories r JOIN backups.targets t ON t.id=r.target_id JOIN infra.nodes n ON n.id=r.node_id
 WHERE r.id=$1 AND r.node_id=$2`, repo, origin).Scan(&lost, &local, &owned); err != nil {
		return err
	}
	if !lost || local || owned {
		return problem.New(apierrors.BackupWrongNode, "Restore requires the repository's node.")
	}
	if err := s.pendingCredential(ctx, tx, repo, node); err != nil {
		return err
	}
	return s.enqueue(ctx, tx, JobArgs{Operation: "epoch_rotate", RepositoryID: repo})
}
