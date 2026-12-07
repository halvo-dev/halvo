package infra

import (
	"context"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SetNodeMaintenance switches a node's maintenance mode (SPEC-0014 D70) for
// `halvo node update --maintenance on|off`: under the node row lock, and on a
// change admin:node.update with changed [maintenance_mode] in the same
// transaction with the context's actor (the system for the CLI). It reports
// whether the mode changed; an unchanged mode records nothing. The HTTP path
// is updateNodeSettings (servers.UpdateNodeSettings), which uses the same
// nodemaint.Set.
func (s *Service) SetNodeMaintenance(ctx context.Context, nodeID string, on bool) (bool, error) {
	if !ids.Valid(ids.Node, nodeID) {
		return false, ErrNodeNotFound
	}
	var changed bool
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := s.LockNode(ctx, tx, nodeID); err != nil {
			return err
		}
		var err error
		if changed, err = nodemaint.Set(ctx, tx, nodeID, on); err != nil || !changed {
			return err
		}
		p, err := activity.Properties(genactivity.AdminNodeUpdateProperties{Changed: []string{"maintenance_mode"}})
		if err != nil {
			return err
		}
		return s.record(ctx, tx, activity.With(activity.Origin(ctx, authz.SubjectFrom(ctx)), genactivity.AdminNodeUpdate, p,
			genactivity.Subject{Type: "node", ID: nodeID}))
	})
	return changed, err
}
