package servers

import (
	"context"
	"errors"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
)

// The nodes for a caller without a handler that decided the permission before
// (the compatible API, SPEC-0016 D8; TASK-0529): each function decides it
// itself, on the nodes that it returns.

// NodeFilter is a page of the node list.
type NodeFilter struct {
	Tags  []string // every one of which a listed node carries
	After string
	Limit int
}

// AdminNodes lists the nodes that subj may read (admin.nodes.read), by ID.
func (s *Service) AdminNodes(ctx context.Context, subj authz.Subject, f NodeFilter) ([]infra.Node, error) {
	scope, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminNodesRead)
	if err != nil {
		return nil, adminDecision(err)
	}
	return s.Infra.ListNodesTagged(ctx, scope, f.Tags, f.After, f.Limit)
}

// AdminNode reads a node (admin.nodes.read; 404 for a node outside the grant).
func (s *Service) AdminNode(ctx context.Context, subj authz.Subject, nodeID string) (infra.Node, error) {
	if err := s.nodeRead(ctx, subj, nodeID); err != nil {
		return infra.Node{}, err
	}
	return s.Infra.GetNode(ctx, nil, nodeID)
}

// AdminNodeView is NodeView with the check of admin.nodes.read.
func (s *Service) AdminNodeView(ctx context.Context, subj authz.Subject, nodeID string) (NodeView, error) {
	if err := s.nodeRead(ctx, subj, nodeID); err != nil {
		return NodeView{}, err
	}
	return s.NodeView(ctx, nodeID)
}

// AdminNodeDaemonSettings is NodeDaemonSettings with the check of
// admin.nodes.read.
func (s *Service) AdminNodeDaemonSettings(ctx context.Context, subj authz.Subject, nodeID string) (nodesettings.DaemonView, error) {
	if err := s.nodeRead(ctx, subj, nodeID); err != nil {
		return nodesettings.DaemonView{}, err
	}
	return s.NodeDaemonSettings(ctx, nodeID)
}

// AdminDeployableNodes is DeployableNodes on the nodes that subj may read
// (admin.nodes.read).
func (s *Service) AdminDeployableNodes(ctx context.Context, subj authz.Subject, f DeployableFilter) ([]infra.Node, error) {
	scope, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminNodesRead)
	if err != nil {
		return nil, adminDecision(err)
	}
	return s.DeployableNodes(ctx, scope, f)
}

// AdminAllocations reads allocations by ID on the nodes that subj may read
// (admin.nodes.read). One that does not exist and one of another node are left
// out.
func (s *Service) AdminAllocations(ctx context.Context, subj authz.Subject, allocIDs []string) (map[string]infra.Allocation, error) {
	scope, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminNodesRead)
	if err != nil {
		return nil, adminDecision(err)
	}
	list, err := s.Infra.GetAllocations(ctx, allocIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]infra.Allocation, len(list))
	for _, a := range list {
		if scope.Covers(a.NodeID) {
			out[a.ID] = a
		}
	}
	return out, nil
}

// CreateNode creates a node. It belongs to no grant for single nodes, so subj
// needs admin.nodes.manage on every node.
func (s *Service) CreateNode(ctx context.Context, subj authz.Subject, name, publicURL string, profile infra.NodeProfileUpdate) (infra.Node, infra.Enrollment, error) {
	if err := s.MayCreateNode(ctx, subj); err != nil {
		return infra.Node{}, infra.Enrollment{}, err
	}
	return s.Infra.CreateNodeWith(authz.WithSubject(ctx, subj), name, publicURL, profile)
}

// MayCreateNode decides whether subj may create a node, for a caller that
// first reads what a refusal would tell about.
func (s *Service) MayCreateNode(ctx context.Context, subj authz.Subject) error {
	return adminDecision(nodescope.Independent(ctx, s.Authz, subj, permissions.AdminNodesManage))
}

// MayManageNode decides admin.nodes.manage on a node, for a caller that reads
// a request before it changes the node. A node outside the grant is the 404 of
// one that does not exist.
func (s *Service) MayManageNode(ctx context.Context, subj authz.Subject, nodeID string) error {
	err := nodescope.CheckNode(ctx, s.Authz, subj, permissions.AdminNodesManage, nodeID)
	if errors.Is(err, nodescope.ErrOtherNode) {
		return infra.ErrNodeNotFound
	}
	if err == nil {
		_, err = s.Infra.GetNode(ctx, nil, nodeID)
		return err
	}
	return adminDecision(err)
}

// nodeRead decides admin.nodes.read on a node; another node is the 404 of a
// node that does not exist.
func (s *Service) nodeRead(ctx context.Context, subj authz.Subject, nodeID string) error {
	err := nodescope.CheckNode(ctx, s.Authz, subj, permissions.AdminNodesRead, nodeID)
	if errors.Is(err, nodescope.ErrOtherNode) {
		return infra.ErrNodeNotFound
	}
	return adminDecision(err)
}
