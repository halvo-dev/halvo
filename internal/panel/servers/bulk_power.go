package servers

import (
	"context"
	"errors"
	"fmt"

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

// MaxNodePowerTargets bounds one node power action (sendNodePowerAction).
const MaxNodePowerTargets = 1000

// NodePower queues one power command per server of a node (TASK-0537,
// sendNodePowerAction): admin.nodes.power plus the action's server grant on
// every target. Servers in a deletion state are no targets; a node without
// targets queues nothing and records nothing. One transaction decides and
// writes, so a single refused server (a missing grant, suspended,
// installing, in a transfer, ...) refuses the whole action. The commands
// reach the node through the outbox. Application routes are exempt from the
// client maintenance gate (SPEC-0014 D70).
//
// An application API key holds no server grants. It needs admin.nodes.power
// itself, and its creator the server grant on every target; the commands and
// events carry the key.
func (s *Service) NodePower(ctx context.Context, subj authz.Subject, nodeID, action string) (int, error) {
	perm, ok := PowerPermission(action)
	if !ok {
		return 0, problem.Validation(problem.Field("/action", apierrors.ValidationFailed))
	}
	if err := s.adminNodeCheck(ctx, subj, permissions.AdminNodesPower, nodeID); err != nil {
		return 0, err
	}
	var queued int
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// SPEC-0005 D37 lock order: the node, every allocation of the targets
		// by ID, then the servers by ID. The node row (FOR SHARE) keeps
		// placements and allocation sets still.
		if err := s.Infra.LockNodeShare(ctx, tx, nodeID); err != nil {
			return err
		}
		targets, err := s.lockPowerTargets(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		// Decided after the last wait for a lock, so a permission removed
		// meanwhile refuses the action.
		check := s.lockedCheck(ctx, tx)
		if err := adminDecision(check.adminOnNode(subj, permissions.AdminNodesPower, nodeID)); err != nil {
			return err
		}
		if len(targets) > MaxNodePowerTargets {
			return problem.New(apierrors.Conflict, fmt.Sprintf("The node has more than %d servers.", MaxNodePowerTargets))
		}
		node, err := s.Infra.GetNode(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		if !node.Online(s.Clock.Now()) {
			return problem.New(apierrors.NodeOffline, "The node is offline.")
		}
		if len(targets) == 0 {
			return nil
		}
		// The creator's grants say nothing about what the key may see: it
		// learns a server's ID only with admin.servers.read.
		var grants *authz.Subject
		named := true
		if creator, ok := subj.Creator(); ok {
			grants = &creator
			switch err := check.adminOnNode(subj, permissions.AdminServersRead, nodeID); {
			case errors.Is(err, authz.ErrDenied), errors.Is(err, authz.ErrOtherNode):
				named = false
			case err != nil:
				return err
			}
		}
		for _, id := range targets {
			// D76: a root admin's stop and kill reach suspended servers.
			c := powerCall{serverID: id, nodeID: nodeID, action: action, cmdID: ids.New(ids.Command), perm: perm, application: true, grants: grants,
				suspendedStop: (action == ActionStop || action == ActionKill) && subj.RootAdmin}
			if err := s.powerTx(ctx, tx, subj, c); err != nil {
				return refusedTarget(id, named, err)
			}
		}
		queued = len(targets)
		p, err := activity.Properties(genactivity.AdminNodePowerProperties{Action: action, Count: int64(queued)})
		if err != nil {
			return err
		}
		return s.recordAdmin(ctx, tx, subj, "", genactivity.AdminNodePower, p, subject("node", nodeID))
	})
	if err != nil {
		return 0, err
	}
	return queued, nil
}

// lockPowerTargets locks the node's servers that are in no deletion state
// and, before them, their allocations; it returns the server IDs in order.
func (s *Service) lockPowerTargets(ctx context.Context, tx pgx.Tx, nodeID string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT a.id FROM infra.allocations a
 WHERE a.server_id IN (SELECT id FROM servers.servers WHERE node_id = $1)
 ORDER BY a.id FOR UPDATE`, nodeID)
	if err != nil {
		return nil, dbErr("lock power allocations", err)
	}
	if _, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, dbErr("lock power allocations", err)
	}
	rows, err = tx.Query(ctx, `SELECT id FROM servers.servers
 WHERE node_id = $1 AND deletion_state IS NULL ORDER BY id FOR UPDATE`, nodeID)
	if err != nil {
		return nil, dbErr("lock power targets", err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, dbErr("lock power targets", err)
	}
	return list, nil
}

// refusedTarget names the server that refused a node power action if the
// caller may see it (named). A missing grant never names one.
func refusedTarget(serverID string, named bool, err error) error {
	if errors.Is(err, errNotFound) || problem.CodeOf(err) == apierrors.Forbidden {
		return problem.New(apierrors.Forbidden, "You lack the power permission for at least one server of the node.")
	}
	var pe *problem.Error
	if !errors.As(err, &pe) || pe.Code == apierrors.Internal {
		return err
	}
	if !named {
		serverID = "A server of the node"
	}
	out := *pe
	out.Detail = serverID + ": " + pe.Detail
	return &out
}
