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
	var change daemonChange
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockNode(ctx, tx, nodeID); err != nil {
			return err
		}
		var err error
		if change, err = s.changeDaemonSettings(ctx, tx, subj, nodeID, update); err != nil || len(change.fields) == 0 {
			return err
		}
		return s.runBeforeCommit(ctx, tx)
	})
	if err != nil {
		return nodesettings.DaemonView{}, err
	}
	if change.moved {
		s.Infra.NodeAddressChanged()
	}
	if s.PushNodeSettings != nil && len(change.fields) > 0 {
		s.PushNodeSettings(ctx, nodeID)
	}
	return s.NodeDaemonSettings(ctx, nodeID)
}

// daemonChange is what a change of the daemon settings did.
type daemonChange struct {
	fields []string
	moved  bool // the public address of the node
}

// changeDaemonSettings changes the daemon settings of a node in the caller's
// transaction, which holds the node row, and records it.
func (s *Service) changeDaemonSettings(ctx context.Context, tx pgx.Tx, subj authz.Subject, nodeID string, update nodesettings.DaemonUpdate) (daemonChange, error) {
	node, err := s.Infra.GetNode(ctx, tx, nodeID)
	if err != nil {
		return daemonChange{}, err
	}
	r, err := s.Infra.NodeResources(ctx, tx, nodeID)
	if err != nil {
		return daemonChange{}, err
	}
	unsupported, _ := s.Infra.UnsupportedNodeSettings(node)
	var out daemonChange
	out.fields, out.moved, err = nodesettings.SetDaemonTx(ctx, tx, nodeID, update, nodesettings.DaemonNode{
		Supported: node.SupportsDaemonSettings(), Unsupported: unsupported, MemoryMiB: r.MemoryMiB(),
	}, s.Clock.Now())
	if err != nil || len(out.fields) == 0 {
		return daemonChange{}, err
	}
	// The names only, never a value.
	p, err := activity.Properties(genactivity.AdminNodeDaemonSettingsUpdateProperties{Changed: out.fields})
	if err != nil {
		return daemonChange{}, err
	}
	return out, s.recordAdmin(ctx, tx, subj, "", genactivity.AdminNodeDaemonSettingsUpdate, p, subject("node", nodeID))
}
