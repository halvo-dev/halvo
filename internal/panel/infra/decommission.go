package infra

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Decommission and deletion of a node (SPEC-0006 D114, TASK-0218, audit
// F-02). The servers module drives both (it owns the servers, commands and
// transfers of the node); this file holds the node row's part.

// ErrNodeOnline refuses a decommission, or the deletion of a node that is
// not decommissioned, while the node is connected.
var ErrNodeOnline = problem.New(apierrors.Conflict, "The node is online. Stop its daemon first; a node that still answers is not lost.")

// FenceNodeTx is the first step of a decommission, inside the caller's
// transaction: it locks the node row, refuses an online node and fences
// it: the enrollment epoch moves on, the key is removed, unused enrollment
// tokens are invalidated and decommissioned_at is set. A daemon that comes
// back is refused (no key, another epoch) and must re-enroll with a new
// token, which clears decommissioned_at (EnrollNode). The gateway
// credentials of the node's repositories are rotated for the new epoch, so
// the lost host's copy stops working. After the commit the caller runs
// AfterFence. Repeating it on a decommissioned node fences again.
func (s *Service) FenceNodeTx(ctx context.Context, tx pgx.Tx, nodeID string) (Node, error) {
	if err := s.LockNode(ctx, tx, nodeID); err != nil {
		return Node{}, err
	}
	node, err := s.GetNode(ctx, tx, nodeID)
	if err != nil {
		return Node{}, err
	}
	now := s.clock.Now()
	if node.connected(now) {
		return Node{}, ErrNodeOnline
	}
	q := store.New(tx)
	epoch, err := q.FenceNode(ctx, store.FenceNodeParams{ID: nodeID, Now: now})
	if err != nil {
		return Node{}, fmt.Errorf("infra: fence node: %w", err)
	}
	if _, err := q.InvalidateUnusedTokens(ctx, store.InvalidateUnusedTokensParams{Now: &now, NodeID: nodeID}); err != nil {
		return Node{}, err
	}
	if epoch > 0 && s.enrollmentObserver != nil {
		if err := s.enrollmentObserver.RotateNodeCredentialsTx(ctx, tx, nodeID, epoch); err != nil {
			return Node{}, err
		}
	}
	return s.GetNode(ctx, tx, nodeID)
}

// AfterFence closes the node's NodeLink streams and forgets its samples
// once the fence (or the deletion) committed.
func (s *Service) AfterFence(nodeID string) {
	if s.closer != nil {
		s.closer.CloseNode(nodeID)
	}
	s.stats.Forget(nodeID)
}

// connected reports a Hello or heartbeat within OnlineWindow, whatever
// contract the node spoke.
func (n Node) connected(now time.Time) bool {
	return n.LastSeenAt != nil && now.Sub(*n.LastSeenAt) < OnlineWindow
}

// Decommissioned reports whether the node is decommissioned, read through
// q (a cleanup record of such a node is done at once, SPEC-0011 D50).
func (s *Service) Decommissioned(ctx context.Context, q db.DBTX, nodeID string) (bool, error) {
	var d bool
	err := q.QueryRow(ctx, `SELECT decommissioned_at IS NOT NULL FROM infra.nodes WHERE id=$1`, nodeID).Scan(&d)
	if db.IsNoRows(err) {
		return false, nil
	}
	return d, err
}

// LockNodeForDeleteTx locks the node row for its deletion (exclusively, so
// that no row referencing the node appears after the caller's checks) and
// refuses a node that is online and not decommissioned.
func (s *Service) LockNodeForDeleteTx(ctx context.Context, tx pgx.Tx, nodeID string) (Node, error) {
	if !ids.Valid(ids.Node, nodeID) {
		return Node{}, ErrNodeNotFound
	}
	if err := s.LockNodeExclusive(ctx, tx, nodeID); err != nil {
		return Node{}, err
	}
	node, err := s.GetNode(ctx, tx, nodeID)
	if err != nil {
		return Node{}, err
	}
	if node.DecommissionedAt == nil && node.connected(s.clock.Now()) {
		return Node{}, ErrNodeOnline
	}
	return node, nil
}

// LockNodeMountsTx locks the mounts that are restricted to the node, in ID
// order. The deletion of the node takes the node out of their lists and
// deletes those that have no other one. Without the lock another node could
// leave the list at the same time, by a change of the mount or by a deletion
// of its own, and the empty list would allow the mount on every node. The
// caller holds the node row, so no mount is newly restricted to the node, and
// has no server locked yet: a change of a mount holds the mount and then
// waits for its servers. FOR NO KEY UPDATE, the mode of such a change, lets a
// transaction that holds a server insert a row for the mount.
func (s *Service) LockNodeMountsTx(ctx context.Context, tx pgx.Tx, nodeID string) error {
	if _, err := tx.Exec(ctx, `SELECT m.id FROM infra.mounts m
 WHERE EXISTS (SELECT 1 FROM infra.mount_nodes n WHERE n.mount_id=m.id AND n.node_id=$1)
 ORDER BY m.id FOR NO KEY UPDATE`, nodeID); err != nil {
		return mountErr("lock of a node", err)
	}
	return nil
}

// DeleteNodeTx removes the node's own rows and the node, inside the
// deletion transaction of the servers module (the caller holds the node
// row and its mounts (LockNodeMountsTx), and has removed every server,
// command and transfer of it): its
// allocations, its mount bindings (a mount restricted to this node alone is
// deleted with it, because an empty node list would widen it to every
// node), its database-host bindings (refused while a host is restricted to
// this node alone, for the same reason; such a host has credentials and
// databases, so the admin changes its nodes first) and the node row, whose
// tokens, settings, tags, backup-target binding and cleanup records
// cascade. Records admin:node.delete.
func (s *Service) DeleteNodeTx(ctx context.Context, tx pgx.Tx, subj authz.Subject, node Node) error {
	var host string
	err := tx.QueryRow(ctx, `SELECT h.name FROM databases.host_nodes n JOIN databases.hosts h ON h.id=n.host_id
 WHERE n.node_id=$1 AND NOT EXISTS (SELECT 1 FROM databases.host_nodes o WHERE o.host_id=n.host_id AND o.node_id<>$1)
 ORDER BY h.id LIMIT 1`, node.ID).Scan(&host)
	switch {
	case err == nil:
		return problem.New(apierrors.Conflict, fmt.Sprintf("The database host %q is restricted to this node only; change its nodes before deleting the node.", host))
	case !db.IsNoRows(err):
		return err
	}
	for _, stmt := range []string{
		`DELETE FROM databases.host_nodes WHERE node_id=$1`,
		`DELETE FROM infra.mounts m WHERE EXISTS (SELECT 1 FROM infra.mount_nodes n WHERE n.mount_id=m.id AND n.node_id=$1)
 AND NOT EXISTS (SELECT 1 FROM infra.mount_nodes o WHERE o.mount_id=m.id AND o.node_id<>$1)`,
		`DELETE FROM infra.mount_nodes WHERE node_id=$1`,
		`DELETE FROM infra.allocations WHERE node_id=$1`,
		`DELETE FROM infra.nodes WHERE id=$1`,
	} {
		if _, err := tx.Exec(ctx, stmt, node.ID); err != nil {
			return fmt.Errorf("infra: delete node: %w", err)
		}
	}
	p, err := activity.Properties(genactivity.AdminNodeDeleteProperties{Name: node.Name})
	if err != nil {
		return err
	}
	return s.record(ctx, tx, activity.With(activity.Origin(ctx, subj), genactivity.AdminNodeDelete, p,
		genactivity.Subject{Type: "node", ID: node.ID}))
}
