package servers

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
)

// Auto-deployment (SPEC-0014 D21, D65; P-SRV-02; TASK-0136).

// DeployInput is ServerCreateRequest.deploy: the node must carry every tag
// (AND); the server gets one free allocation, on an address no other server
// uses when DedicatedIP, inside PortStart–PortEnd when given.
type DeployInput struct {
	Tags        []string `json:"tags"`
	DedicatedIP bool     `json:"dedicated_ip"`
	PortStart   *int32   `json:"port_start"`
	PortEnd     *int32   `json:"port_end"`
}

// deployScope is the caller's candidate scope (D65): the nodes on which it
// holds admin.servers.create, and admin.servers.unlimited as well for an
// unlimited flag (S-01, D40); ErrDenied without any.
func (s *Service) deployScope(ctx context.Context, subj authz.Subject, unlimited bool) (authz.NodeScope, error) {
	scope, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminServersCreate)
	if err != nil {
		return authz.NodeScope{}, denied(nodeScopeDenied(err))
	}
	if !unlimited {
		return scope, nil
	}
	extra, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminServersUnlimited)
	if err != nil {
		return authz.NodeScope{}, denied(nodeScopeDenied(err))
	}
	switch {
	case extra.All:
		return scope, nil
	case scope.All:
		return extra, nil
	}
	var both []string
	for _, id := range scope.NodeIDs {
		if extra.Covers(id) {
			both = append(both, id)
		}
	}
	if len(both) == 0 {
		return authz.NodeScope{}, denied(authz.ErrDenied)
	}
	return authz.OnNodes(both...), nil
}

func nodeScopeDenied(err error) error {
	if errors.Is(err, nodescope.ErrDenied) {
		return authz.ErrDenied
	}
	return err
}

// deployCandidate is a node that passed every check.
type deployCandidate struct {
	nodeID  string
	freeMiB int64
}

// placeDeploy picks the node of a deploy create in tx (D21, S-11): every
// node in scope that carries every tag is locked FOR UPDATE in node-ID
// order, then each is checked under its lock (online, server count, memory,
// disk and CPU admission with the new server, a matching free allocation)
// in a savepoint that is rolled back; the candidate with the most free
// memory wins, ties by node ID. It sets in.NodeID and the allocation
// selection; no candidate is 422 no_deployable_node with the per-node
// reasons, which name only nodes of the caller's scope (P-PERM-04).
func (s *Service) placeDeploy(ctx context.Context, tx pgx.Tx, subj authz.Subject, scope authz.NodeScope, in *CreateInput, srv Server) error {
	d := in.Deploy
	tagged, err := s.Infra.NodesWithTags(ctx, tx, scope, d.Tags)
	if err != nil {
		return err
	}
	s.Hooks.Run(ctx, HookDeployCandidates)
	// Node-ID order: the multi-node lockers (deploy here, the transfer
	// engine) take node rows sorted by ID, every other create, update and
	// transfer start locks one node (internal/panel/doc.go: node before
	// server).
	for _, id := range tagged {
		if err := s.Infra.LockNode(ctx, tx, id); err != nil {
			return err
		}
	}
	// Decided under the node locks (fix of the TASK-0136 re-check, N1): the
	// tags and the maintenance mode change only under the node row lock
	// (updateNodeSettings, halvo node update), so a toggle that committed
	// after the first read is seen here; a node that lost a tag meanwhile
	// is no candidate either.
	nodes, err := s.lockedCandidates(ctx, tx, scope, d.Tags, tagged)
	if err != nil {
		return err
	}
	auto := AutoSelection{PortStart: d.PortStart, PortEnd: d.PortEnd, Dedicated: d.DedicatedIP, Count: 1}
	var best *deployCandidate
	rejections := []problem.DeployRejection{}
	var outdated error
	for _, id := range nodes {
		// A node that cannot run the server's container settings is no
		// candidate; the contract has no rejection reason for it.
		node, err := s.Infra.GetNode(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := requireContainerSupport(node, srv); err != nil && node.Online(s.Clock.Now()) {
			outdated = err
			continue
		}
		free, reason, err := s.probeNode(ctx, tx, subj, id, in, srv, auto)
		if err != nil {
			return err
		}
		if reason != "" {
			rejections = append(rejections, problem.DeployRejection{NodeID: id, Reason: reason})
			continue
		}
		if best == nil || free > best.freeMiB {
			best = &deployCandidate{nodeID: id, freeMiB: free}
		}
	}
	if best == nil && len(rejections) == 0 && outdated != nil {
		return outdated
	}
	if best == nil {
		return &problem.Error{Code: apierrors.NoDeployableNode, Detail: "No node carries every tag and has room for the server.", DeployRejections: rejections}
	}
	in.NodeID = best.nodeID
	in.Allocations = &AllocationSelection{Auto: &auto}
	return nil
}

// HookDeployCandidates runs after auto-deploy read its tagged candidates
// and before it locks them (the race tests of the maintenance re-check).
const HookDeployCandidates = "servers.deploy.candidates"

// lockedCandidates re-reads, under the candidates' node locks, which of the
// locked nodes still carry every tag and may receive a new server.
func (s *Service) lockedCandidates(ctx context.Context, tx pgx.Tx, scope authz.NodeScope, tags, locked []string) ([]string, error) {
	now, err := s.Infra.NodesWithTags(ctx, tx, scope, tags)
	if err != nil {
		return nil, err
	}
	still := make([]string, 0, len(locked))
	for _, id := range locked {
		if slices.Contains(now, id) {
			still = append(still, id)
		}
	}
	return s.placementNodes(ctx, tx, still)
}

// placementNodes drops the nodes that automatic placement skips: a node in
// maintenance mode gets no new server (SPEC-0014 D70). It is no candidate
// and no rejection either, like a node without the tags.
func (s *Service) placementNodes(ctx context.Context, tx pgx.Tx, nodes []string) ([]string, error) {
	if len(nodes) == 0 {
		return nodes, nil
	}
	rows, err := tx.Query(ctx, `SELECT n.id FROM infra.nodes n WHERE n.id = ANY($1::text[]) AND `+nodemaint.PlacementFilterSQL("n")+` ORDER BY n.id`, nodes)
	if err != nil {
		return nil, fmt.Errorf("servers: placement nodes: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// probeNode checks one locked candidate. reason is the catalog code that
// rules it out ("" for a candidate); free is its free memory before the new
// server (MiB).
func (s *Service) probeNode(ctx context.Context, tx pgx.Tx, subj authz.Subject, nodeID string, in *CreateInput, srv Server, auto AutoSelection) (int64, apierrors.Code, error) {
	node, err := s.Infra.GetNode(ctx, tx, nodeID)
	if err != nil {
		return 0, "", err
	}
	if !node.Online(s.Clock.Now()) {
		return 0, apierrors.NodeOffline, nil
	}
	if n, err := store.New(tx).CountServersOnNode(ctx, nodeID); err != nil {
		return 0, "", err
	} else if n >= MaxServersPerNode {
		return 0, apierrors.NodeCapacityExceeded, nil
	}
	r, err := s.Infra.NodeResources(ctx, tx, nodeID)
	if err != nil {
		return 0, "", err
	}
	claims, err := nodeClaims(ctx, tx, nodeID, "")
	if err != nil {
		return 0, "", err
	}
	allowed, _ := allowedMemoryMiB(r)
	free := allowed - sumMemory(claims)
	// The real admission and allocation choice in a savepoint: the core
	// rows admit writes and the allocation rows pickAuto reads are those of
	// the create; the savepoint is rolled back either way.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	probe := srv
	probe.NodeID = nodeID
	if err := s.admit(ctx, sp, subj, r, Server{ID: srv.ID, NodeID: nodeID}, probe, in.Confirm, nil); err != nil {
		return rejection(err, apierrors.NodeCapacityExceeded)
	}
	if _, err := s.pickAuto(ctx, sp, nodeID, r, auto); err != nil {
		return rejection(err, apierrors.AllocationUnavailable)
	}
	return free, "", nil
}

// rejection maps an admission or allocation refusal to a DeployRejection
// reason (TASK-0128 decision 10: node_capacity_exceeded,
// disk_allocation_exceeded, cpu_cores_unavailable, allocation_unavailable);
// an error without a public code fails the create.
func rejection(err error, fallback apierrors.Code) (int64, apierrors.Code, error) {
	switch c := problem.CodeOf(err); c {
	case apierrors.Internal:
		return 0, "", err
	case apierrors.NodeCapacityExceeded, apierrors.DiskAllocationExceeded, apierrors.CpuCoresUnavailable:
		return 0, c, nil
	default:
		return 0, fallback, nil
	}
}
