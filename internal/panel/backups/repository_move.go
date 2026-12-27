package backups

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Moving a gateway repository off a lost node (SPEC-0006 D115, TASK-0222,
// audit J-09). A gateway repository lives on the gateway, not on its node;
// the node binding only decides which node gets its credential (D36, D42).
// Once that node is gone the binding protects nothing, so a root admin may
// rebind an orphaned gateway repository to another node with a fresh
// credential, exactly like a transfer commit (D25); afterwards its backups
// serve a create from backup (D45) or an admin restore (D36) there.

// LostNodeAfter is how long a node that is not decommissioned must have
// been unseen before its orphaned gateway repositories may be moved away
// (D115). A day is far beyond every reconnect, update and reboot, and the
// rotated credential locks a node that comes back out of the repository.
const LostNodeAfter = 24 * time.Hour

// MoveResult is one repository move.
type MoveResult struct {
	RepositoryID, TargetID, NodeID, PreviousNodeID string
}

func moveRefused(detail string) error { return problem.New(apierrors.Conflict, detail) }

// MoveRepository binds the orphaned gateway repository repo of a lost node
// to the node dest (moveBackupRepository; the route admits only a human
// root admin in sudo mode, the service checks admin.backups.manage on both
// nodes, S-01). In one transaction, node rows locked in ID order before the
// repository: the eligibility checks, a pending credential for dest (the
// gateway rewrite, reload and probe of the queued rotation revoke the old
// node's credential, D7) and admin:backup-repository.move.
func (s *Service) MoveRepository(ctx context.Context, subj authz.Subject, repo, dest string) (MoveResult, error) {
	if err := s.check(ctx, subj, permissions.AdminBackupsManage); err != nil {
		return MoveResult{}, err
	}
	if !ids.Valid(ids.BackupRepository, repo) {
		return MoveResult{}, missing()
	}
	if !ids.Valid(ids.Node, dest) {
		return MoveResult{}, validation("/node_id")
	}
	var origin string
	if err := s.Pool.QueryRow(ctx, `SELECT node_id FROM backups.repositories WHERE id=$1`, repo).Scan(&origin); err != nil {
		return MoveResult{}, domainError(err)
	}
	if err := s.checkNode(ctx, subj, permissions.AdminBackupsManage, origin); err != nil {
		return MoveResult{}, err
	}
	if err := s.checkNode(ctx, subj, permissions.AdminBackupsManage, dest); err != nil {
		return MoveResult{}, err
	}
	if dest == origin {
		return MoveResult{}, moveRefused("The repository is already bound to this node.")
	}
	res := MoveResult{RepositoryID: repo, NodeID: dest, PreviousNodeID: origin}
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		type nodeRow struct {
			decommissioned bool
			lastSeen       *time.Time
		}
		nodes := map[string]nodeRow{}
		locks := []string{origin, dest}
		slices.Sort(locks)
		for _, id := range locks {
			var n nodeRow
			err := tx.QueryRow(ctx, `SELECT decommissioned_at IS NOT NULL, last_seen_at FROM infra.nodes WHERE id=$1 FOR NO KEY UPDATE`, id).Scan(&n.decommissioned, &n.lastSeen)
			if db.IsNoRows(err) {
				return missing()
			}
			if err != nil {
				return err
			}
			nodes[id] = n
		}
		var node, kind, target string
		var server *string
		var deleting bool
		if err := tx.QueryRow(ctx, `SELECT r.node_id, t.kind, r.target_id, r.server_id, r.delete_requested
 FROM backups.repositories r JOIN backups.targets t ON t.id=r.target_id WHERE r.id=$1 FOR UPDATE OF r`, repo).Scan(&node, &kind, &target, &server, &deleting); err != nil {
			return domainError(err)
		}
		if node != origin {
			return moveRefused("The repository was moved meanwhile; reload and retry.")
		}
		res.TargetID = target
		if kind == "node_local" {
			return moveRefused("A node-local repository lives on its node and cannot be moved.")
		}
		if server != nil {
			return moveRefused("The repository belongs to a server; it moves with the server's transfer. Delete the server with its backups kept, or decommission its node, first.")
		}
		if nodes[dest].decommissioned {
			return moveRefused("The destination node is decommissioned.")
		}
		from := nodes[origin]
		lost := from.decommissioned || from.lastSeen == nil || s.Clock.Now().Sub(*from.lastSeen) >= LostNodeAfter
		if !lost {
			return moveRefused("The repository's node was seen within the last 24 hours; restore its backups there, or decommission the node first.")
		}
		if deleting {
			return busy()
		}
		// A decommissioned node is fenced and its credential already rotated
		// (D114), so only exclusive and management leases still block, as
		// for an adoption; a node that is merely unseen may still hold a
		// shared lease that the rotation would cut off.
		if !from.decommissioned {
			if err := s.lockIdle(ctx, tx, repo); err != nil {
				return err
			}
		}
		if err := s.checkSharedAdmissionTx(ctx, tx, repo); err != nil {
			return err
		}
		if err := s.pendingCredential(ctx, tx, repo, dest); err != nil {
			return err
		}
		if err := s.enqueue(ctx, tx, JobArgs{Operation: "epoch_rotate", RepositoryID: repo}); err != nil {
			return err
		}
		p, err := activity.Properties(genactivity.AdminBackupRepositoryMoveProperties{RepositoryId: repo, SourceNodeId: origin})
		if err != nil {
			return err
		}
		return s.recordAdmin(ctx, tx, subj, "", genactivity.AdminBackupRepositoryMove, p, subject("backup_target", target), subject("node", dest))
	})
	if err != nil {
		return MoveResult{}, err
	}
	return res, nil
}
