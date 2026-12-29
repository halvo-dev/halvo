package backups

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
)

// The backup side of a server transfer (SPEC-0011 D7, D25, D26, D41(4),
// D47(1); TASK-0105). Every Tx method runs in the transfer engine's
// transaction (node rows, allocations and the server row are already held)
// and performs no network I/O (D25): gateway writes, reloads and probes run
// in the credential rotation job.

// serverRepositories reads the server's repositories with their target
// kind, locked FOR UPDATE in ID order.
func (s *Service) serverRepositories(ctx context.Context, tx pgx.Tx, serverID string) ([]transferRepo, error) {
	rows, err := tx.Query(ctx, `SELECT r.id, t.kind, r.node_id, r.bound_bytes, r.exclusive_op IS NOT NULL FROM backups.repositories r
 JOIN backups.targets t ON t.id=r.target_id WHERE r.server_id=$1 ORDER BY r.id FOR UPDATE OF r`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []transferRepo
	for rows.Next() {
		var r transferRepo
		if err := rows.Scan(&r.id, &r.kind, &r.node, &r.bound, &r.exclusive); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// lockTransferTargetsTx locks the targets of the repositories, whose credentials
// a commit or a revert replaces.
func lockTransferTargetsTx(ctx context.Context, tx pgx.Tx, repos []transferRepo) error {
	list := make([]string, len(repos))
	for i, r := range repos {
		list[i] = r.id
	}
	return lockTargetsTx(ctx, tx, list)
}

type transferRepo struct {
	id, kind, node string
	bound          int64
	exclusive      bool
}

// TransferRepository is the node-local repository of the server on node that
// a transfer takes along, with its size bound; empty without one. A server
// has one repository per backup target it used, and a transfer carries one:
// the one with backups. Without any backup it is the newest. An attempt that
// failed left no backup; every other record that is not deleted counts. With
// backups in several repositories the error says how to proceed (TASK-0654).
//
// The answer is the same from the start of a transfer to its commit, because
// both keep every backup operation of the server away (BackupConflict).
func (s *Service) TransferRepository(ctx context.Context, q db.DBTX, serverID, node string) (string, int64, error) {
	rows, err := q.Query(ctx, `SELECT r.id, r.bound_bytes, EXISTS(SELECT 1 FROM backups.backups b WHERE b.repository_id=r.id
 AND b.deleted_at IS NULL AND (b.state<>'failed' OR b.snapshot_id IS NOT NULL)) AS filled
 FROM backups.repositories r JOIN backups.targets t ON t.id=r.target_id
 WHERE r.server_id=$1 AND r.node_id=$2 AND t.kind='node_local' ORDER BY filled DESC, r.id DESC LIMIT 2`, serverID, node)
	if err != nil {
		return "", 0, err
	}
	type repository struct {
		ID     string
		Bound  int64
		Filled bool
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[repository])
	if err != nil || len(list) == 0 {
		return "", 0, err
	}
	if len(list) == 2 && list[1].Filled {
		p := problem.Validation(problem.Field("/take_node_local_repository", apierrors.ValidationFailed))
		p.Detail = "Server " + serverID + " has backups in more than one node-local backup target, and a transfer can take only one along. " +
			"Delete the backups in all but one of them, after downloading what you want to keep, or start the transfer without the node-local repository, which deletes all of these backups."
		return "", 0, p
	}
	return list[0].ID, list[0].Bound, nil
}

// TransferAdmissionTx refuses a transfer while a lease of one of the
// server's repositories runs or an admitted operation waits for one (409
// server_busy) or an exclusive repository operation runs (409
// backup_repository_busy). With takeLocal it returns the repository to take
// along from node (TransferRepository; D26, D41(4)). An operation that is
// admitted later sees the transfer (BackupConflict). The caller hands a refusal
// to StopDigestBuild after its transaction.
func (s *Service) TransferAdmissionTx(ctx context.Context, tx pgx.Tx, serverID, node string, takeLocal bool) (string, int64, error) {
	repos, err := s.serverRepositories(ctx, tx, serverID)
	if err != nil {
		return "", 0, err
	}
	for _, r := range repos {
		if r.exclusive {
			return "", 0, busy()
		}
		var active bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.repository_leases WHERE repository_id=$1 AND ended_at IS NULL
 AND $2 <= coalesce(confirmed_deadline,command_expires_at+make_interval(secs=>max_duration_seconds::double precision))+interval '2 minutes')`,
			r.id, s.Clock.Now()).Scan(&active); err != nil {
			return "", 0, err
		}
		if !active {
			if active, err = s.admittedTx(ctx, tx, r.id); err != nil {
				return "", 0, err
			}
		}
		if active {
			return "", 0, s.digestHeldTx(ctx, tx, r.id, problem.New(apierrors.ServerBusy, "A backup, restore, prune or download of the server is running."))
		}
	}
	if !takeLocal {
		return "", 0, nil
	}
	return s.TransferRepository(ctx, tx, serverID, node)
}

// TransferPrepareAccess is PrepareTransferIn.repository (D47(1)): the
// node-local repository's server key, decrypted only into the command.
func (s *Service) TransferPrepareAccess(ctx context.Context, repositoryID string) (*daemonv1.RepositoryAccess, error) {
	r, err := s.Repository(ctx, nil, repositoryID)
	if err != nil {
		return nil, err
	}
	return s.nodeAccess(ctx, r)
}

// TransferCommitTx rebinds the server's repositories in the commit
// transaction (D25, D26): every gateway repository gets a fresh pending
// credential for the target (the source's stays the previous one until the
// rotation job wrote and probed the new one, then it is revoked), the taken
// node-local repository moves from the source to the target; one left behind
// stays on the source until its cleanup.
func (s *Service) TransferCommitTx(ctx context.Context, tx pgx.Tx, serverID, targetNode string, takeLocal bool) error {
	repos, err := s.serverRepositories(ctx, tx, serverID)
	if err != nil {
		return err
	}
	if err := lockTransferTargetsTx(ctx, tx, repos); err != nil {
		return err
	}
	var taken string
	if takeLocal {
		// The server is on the target already; its transfer names the source.
		var source string
		if err := tx.QueryRow(ctx, `SELECT source_node_id FROM servers.transfers WHERE server_id=$1 AND state NOT IN `+transferstate.Settled, serverID).Scan(&source); err != nil {
			return err
		}
		if taken, _, err = s.TransferRepository(ctx, tx, serverID, source); err != nil {
			return err
		}
	}
	for _, r := range repos {
		if r.kind == "node_local" {
			if r.id == taken {
				if _, err := tx.Exec(ctx, `UPDATE backups.repositories SET node_id=$2 WHERE id=$1`, r.id, targetNode); err != nil {
					return err
				}
			}
			continue
		}
		if err := s.pendingCredential(ctx, tx, r.id, targetNode); err != nil {
			return err
		}
	}
	return nil
}

// pendingCredential binds a gateway repository to node with a new sealed
// credential that is not ready until the gateway probe (D25). A previous
// credential that is still the gateway's stays as credential_previous.
func (s *Service) pendingCredential(ctx context.Context, tx pgx.Tx, repo, node string) error {
	pass, err := password()
	if err != nil {
		return err
	}
	sealed, err := s.seal("repository/"+repo+"/credential", pass)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE backups.repositories SET node_id=$2,
 credential_previous=coalesce(credential_previous, credential_password), credential_password=$3, credential_ready=false,
 credential_epoch=(SELECT enrollment_epoch FROM infra.nodes WHERE id=$2) WHERE id=$1`, repo, node, sealed); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE backups.targets SET gateway_config_version=gateway_config_version+1 WHERE id=(SELECT target_id FROM backups.repositories WHERE id=$1)`, repo)
	return err
}

// TransferCommitCredentials is CommitTransferIn.repository_credentials
// (D25): the gateway repositories with the credential assigned to the
// target (secrets, S-13); the contract bounds the list to 16 (a server has
// one repository per backup target it used). The rest still get their
// credential through the gateway write after committed; the target receives
// it per command like every node (RepositoryAccess).
func (s *Service) TransferCommitCredentials(ctx context.Context, serverID string) ([]*daemonv1.RepositoryAccess, error) {
	rows, err := s.Pool.Query(ctx, `SELECT r.id FROM backups.repositories r JOIN backups.targets t ON t.id=r.target_id
 WHERE r.server_id=$1 AND t.kind<>'node_local' ORDER BY r.id LIMIT 16`, serverID)
	if err != nil {
		return nil, err
	}
	var list []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]*daemonv1.RepositoryAccess, 0, len(list))
	for _, id := range list {
		r, err := s.Repository(ctx, nil, id)
		if err != nil {
			return nil, err
		}
		t, err := s.Target(ctx, nil, r.TargetID)
		if err != nil {
			return nil, err
		}
		if t.View.GatewayUrl == nil {
			continue
		}
		key, err := s.open("repository/"+r.ID+"/server", r.ServerKey)
		if err != nil {
			return nil, err
		}
		pass, err := s.open("repository/"+r.ID+"/credential", r.Credential)
		if err != nil {
			return nil, err
		}
		out = append(out, &daemonv1.RepositoryAccess{RepositoryId: r.ID, Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_GATEWAY,
			Url: strings.TrimRight(*t.View.GatewayUrl, "/") + "/" + r.ID + "/", User: r.ID, Credential: pass.Reveal(), Password: key.Reveal(), CaPem: []byte(t.CA)})
	}
	return out, nil
}

// TransferCommittedTx queues the gateway write, reload and probe of every
// pending credential of the server (D25); the probe revokes the source's
// previous credential.
func (s *Service) TransferCommittedTx(ctx context.Context, tx pgx.Tx, serverID string) error {
	repos, err := s.serverRepositories(ctx, tx, serverID)
	if err != nil {
		return err
	}
	for _, r := range repos {
		if r.kind == "node_local" {
			continue
		}
		if err := s.enqueue(ctx, tx, JobArgs{Operation: "epoch_rotate", RepositoryID: r.id}); err != nil {
			return err
		}
	}
	return nil
}

// TransferCredentialsReady reports whether every gateway repository of the
// server has a probed credential (D25: backups on the target wait for it).
func (s *Service) TransferCredentialsReady(ctx context.Context, q db.DBTX, serverID string) (bool, error) {
	var pending bool
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.repositories r JOIN backups.targets t ON t.id=r.target_id
 WHERE r.server_id=$1 AND t.kind<>'node_local' AND NOT r.credential_ready)`, serverID).Scan(&pending)
	return !pending, err
}

// TransferRevertTx binds the server's repositories back to the source
// (D24): a fresh credential for every gateway repository, rotated the same
// way, and the node-local repository that moved to the target back.
func (s *Service) TransferRevertTx(ctx context.Context, tx pgx.Tx, serverID, sourceNode, targetNode string) error {
	repos, err := s.serverRepositories(ctx, tx, serverID)
	if err != nil {
		return err
	}
	if err := lockTransferTargetsTx(ctx, tx, repos); err != nil {
		return err
	}
	for _, r := range repos {
		if r.kind == "node_local" {
			if r.node != targetNode {
				continue // it never left
			}
			if _, err := tx.Exec(ctx, `UPDATE backups.repositories SET node_id=$2 WHERE id=$1`, r.id, sourceNode); err != nil {
				return err
			}
			continue
		}
		if err := s.pendingCredential(ctx, tx, r.id, sourceNode); err != nil {
			return err
		}
		if err := s.enqueue(ctx, tx, JobArgs{Operation: "epoch_rotate", RepositoryID: r.id}); err != nil {
			return err
		}
	}
	return nil
}

// TransferSourceCleanedTx detaches every node-local repository that stayed on
// the source and requests its deletion (D7, D26: the start dialog warns): all
// of them without takeLocal, else the empty ones next to the taken one.
func (s *Service) TransferSourceCleanedTx(ctx context.Context, tx pgx.Tx, serverID, sourceNode string) error {
	if _, err := s.serverRepositories(ctx, tx, serverID); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `UPDATE backups.repositories r SET server_id=NULL, delete_requested=true FROM backups.targets t
 WHERE t.id=r.target_id AND t.kind='node_local' AND r.server_id=$1 AND r.node_id=$2 RETURNING r.id`, serverID, sourceNode)
	if err != nil {
		return err
	}
	var repos []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		repos = append(repos, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range repos {
		if _, err := tx.Exec(ctx, `UPDATE backups.backups SET server_id=NULL WHERE repository_id=$1`, id); err != nil {
			return err
		}
		if err := s.enqueue(ctx, tx, JobArgs{Operation: "delete_repository", RepositoryID: id}); err != nil {
			return err
		}
	}
	return nil
}
