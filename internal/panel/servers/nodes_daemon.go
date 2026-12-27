package servers

import (
	"context"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// NodeDaemonSettings reads the daemon settings of a node (SPEC-0017 D9). The
// caller checked admin.nodes.read.
func (s *Service) NodeDaemonSettings(ctx context.Context, nodeID string) (nodesettings.DaemonView, error) {
	node, err := s.Infra.GetNode(ctx, nil, nodeID)
	if err != nil {
		return nodesettings.DaemonView{}, err
	}
	unsupported, _ := s.Infra.UnsupportedNodeSettings(node)
	return nodesettings.ReadDaemon(ctx, s.Pool, nodeID, node.SupportsDaemonSettings(), unsupported, s.Clock.Now())
}

// UpdateNodeDaemonSettings changes the daemon settings of a node under its row
// lock, together with its public address when a listener moves, and pushes them
// to the node (SPEC-0017 D9 to D11). The caller checked that a root admin in
// sudo mode changes the root-only ones.
func (s *Service) UpdateNodeDaemonSettings(ctx context.Context, subj authz.Subject, nodeID string, update nodesettings.DaemonUpdate) (nodesettings.DaemonView, error) {
	if err := s.adminNodeCheck(ctx, subj, permissions.AdminNodesManage, nodeID); err != nil {
		return nodesettings.DaemonView{}, err
	}
	var changed []string
	moved := false
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockNode(ctx, tx, nodeID); err != nil {
			return err
		}
		node, err := s.Infra.GetNode(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		r, err := s.Infra.NodeResources(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		unsupported, _ := s.Infra.UnsupportedNodeSettings(node)
		changed, moved, err = nodesettings.SetDaemonTx(ctx, tx, nodeID, update, nodesettings.DaemonNode{
			Supported: node.SupportsDaemonSettings(), Unsupported: unsupported, MemoryMiB: r.MemoryMiB(),
		}, s.Clock.Now())
		if err != nil || len(changed) == 0 {
			return err
		}
		// The names only, never a value.
		p, err := activity.Properties(genactivity.AdminNodeDaemonSettingsUpdateProperties{Changed: changed})
		if err != nil {
			return err
		}
		if err := s.recordAdmin(ctx, tx, subj, "", genactivity.AdminNodeDaemonSettingsUpdate, p, subject("node", nodeID)); err != nil {
			return err
		}
		if fn := s.beforeCommit.Load(); fn != nil && *fn != nil {
			return (*fn)(ctx, tx)
		}
		return nil
	})
	if err != nil {
		return nodesettings.DaemonView{}, err
	}
	if moved {
		s.Infra.NodeAddressChanged()
	}
	if s.PushNodeSettings != nil && len(changed) > 0 {
		s.PushNodeSettings(ctx, nodeID)
	}
	return s.NodeDaemonSettings(ctx, nodeID)
}
