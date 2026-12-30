package servers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Auto-deployment (SPEC-0014 D21, D65; P-SRV-02; TASK-0136).

// DeployInput is ServerCreateRequest.deploy: the node must carry every tag
// (AND), with AnyTag at least one of them; the server gets one free allocation,
// on an address no other server uses when DedicatedIP, inside PortStart–PortEnd
// or, never both, in one of PortRanges when given.
type DeployInput struct {
	Tags []string `json:"tags"`
	// AnyTag is for the compatible API (SPEC-0016 D32).
	AnyTag      bool        `json:"any_tag,omitempty"`
	DedicatedIP bool        `json:"dedicated_ip"`
	PortStart   *int32      `json:"port_start"`
	PortEnd     *int32      `json:"port_end"`
	PortRanges  []PortRange `json:"port_ranges,omitempty"`
}

// PortRange is DeployPortRange: Start ≤ End.
type PortRange struct {
	Start int32 `json:"start"`
	End   int32 `json:"end"`
}

// MaxPortRanges bounds ServerDeploy.port_ranges (SPEC-0017 D8, S-11). A range
// has no limit of its own: it only selects among the allocations of a node.
const MaxPortRanges = 16

// mergePortRanges returns the ranges in ascending order; overlapping and
// adjacent ones are one range.
func mergePortRanges(ranges []PortRange) []PortRange {
	sorted := slices.Clone(ranges)
	slices.SortFunc(sorted, func(a, b PortRange) int { return cmp.Compare(a.Start, b.Start) })
	var out []PortRange
	for _, r := range sorted {
		if n := len(out); n > 0 && r.Start <= out[n-1].End+1 {
			out[n-1].End = max(out[n-1].End, r.End)
			continue
		}
		out = append(out, r)
	}
	return out
}

// createPermissions are the admin permissions a create needs on the server's
// node: an unlimited flag, the server's own startup line or image and the
// network modes host and custom have their own (S-01, D40). A mode that comes from the
// default network of the node is only known under its lock (networkForCreate).
func createPermissions(in CreateInput) []permissions.Permission {
	need := []permissions.Permission{permissions.AdminServersCreate}
	if in.Limits.UnlimitedDisk || in.Limits.UnlimitedCPU {
		need = append(need, permissions.AdminServersUnlimited)
	}
	if in.StartupCommand != nil || in.CustomImage != nil {
		need = append(need, permissions.AdminServersStartup)
	}
	if needsNetworkConsent(in.NetworkMode) {
		need = append(need, permissions.AdminServersAllocations)
	}
	return need
}

// deployScope is the caller's candidate scope (D65): the nodes on which it
// holds every permission of need (S-01); ErrDenied without any.
func (s *Service) deployScope(ctx context.Context, subj authz.Subject, need ...permissions.Permission) (authz.NodeScope, error) {
	scope := authz.AllNodes()
	for _, p := range need {
		held, err := nodescope.Scope(ctx, s.Authz, subj, p)
		if err != nil {
			return authz.NodeScope{}, denied(nodeScopeDenied(err))
		}
		if scope = intersect(scope, held); scope.Empty() {
			return authz.NodeScope{}, denied(authz.ErrDenied)
		}
	}
	return scope, nil
}

// intersect returns the nodes both scopes cover.
func intersect(a, b authz.NodeScope) authz.NodeScope {
	switch {
	case a.All:
		return b
	case b.All:
		return a
	}
	var both []string
	for _, id := range a.NodeIDs {
		if b.Covers(id) {
			both = append(both, id)
		}
	}
	return authz.OnNodes(both...)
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

// networkCandidates drops the nodes whose default network would give the server
// a mode that the caller may not use there: such a node is outside the caller's
// scope for this request and is not named, and without another one the request
// is forbidden (S-01, P-PERM-04). The caller holds the node rows.
func (s *Service) networkCandidates(ctx context.Context, tx pgx.Tx, subj authz.Subject, in *CreateInput, nodes []string) ([]string, error) {
	allowed := make([]string, 0, len(nodes))
	for _, id := range nodes {
		d, err := s.requestedNetwork(ctx, tx, *in, id)
		if err != nil {
			return nil, err
		}
		err = s.checkNetworkPermission(ctx, tx, subj, id, d.Mode)
		if err != nil && problem.CodeOf(err) != apierrors.Forbidden {
			return nil, err
		}
		if err == nil {
			allowed = append(allowed, id)
		}
	}
	if len(allowed) == 0 && len(nodes) > 0 {
		return nil, denied(authz.ErrDenied)
	}
	return allowed, nil
}

// placeDeploy picks the node of a deploy create in tx (D21, S-11): every
// node in scope that carries every tag is locked (LockNode) in node-ID
// order, then each is checked under its lock (online, server count, memory,
// disk and CPU admission with the new server, a matching free allocation)
// in a savepoint that is rolled back; the candidate with the most free
// memory wins, ties by node ID. It sets in.NodeID and the allocation
// selection; no candidate is 422 no_deployable_node with the per-node
// reasons, which name only nodes of the caller's scope (P-PERM-04).
func (s *Service) placeDeploy(ctx context.Context, tx pgx.Tx, subj authz.Subject, scope authz.NodeScope, in *CreateInput, srv Server) error {
	d := in.Deploy
	tagged, err := s.taggedNodes(ctx, tx, scope, d)
	if err != nil {
		return err
	}
	s.Hooks.Run(ctx, HookDeployCandidates)
	// Node-ID order: the multi-node lockers (deploy here, a transfer start,
	// the transfer engine) take node rows sorted by ID, every other create
	// and update locks one node (internal/panel/doc.go: node before server).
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
	nodes, err := s.lockedCandidates(ctx, tx, scope, d, tagged)
	if err != nil {
		return err
	}
	if nodes, err = s.networkCandidates(ctx, tx, subj, in, nodes); err != nil {
		return err
	}
	// Unlocked: the create locks the egg after the node and checks it again.
	def, err := s.eggOf(ctx, tx, deref(in.EggID))
	if err != nil {
		return err
	}
	auto := AutoSelection{PortStart: d.PortStart, PortEnd: d.PortEnd, Ranges: mergePortRanges(d.PortRanges), Dedicated: d.DedicatedIP, Count: 1}
	var best *deployCandidate
	rejections := []problem.DeployRejection{}
	var outdated error
	for _, id := range nodes {
		// A node that cannot run the server's settings or egg is no candidate; the contract has no rejection reason for it.
		node, err := s.Infra.GetNode(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := cmp.Or(requireContainerSupport(node, srv), requireEggSupport(node, def),
			requireLifecycleSupport(node, DefaultLifecycle(), srv.Lifecycle)); err != nil && node.Online(s.Clock.Now()) {
			outdated = err
			continue
		}
		free, reason, err := s.probeNode(ctx, tx, node, in, srv, auto)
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

// taggedNodes are the nodes in scope whose tags fit; without a tag every node
// does.
func (s *Service) taggedNodes(ctx context.Context, tx pgx.Tx, scope authz.NodeScope, d *DeployInput) ([]string, error) {
	if d.AnyTag && len(d.Tags) > 0 {
		return s.Infra.NodesWithAnyTag(ctx, tx, scope, d.Tags)
	}
	return s.Infra.NodesWithTags(ctx, tx, scope, d.Tags)
}

// lockedCandidates re-reads, under the candidates' node locks, which of the
// locked nodes still carry the tags and may receive a new server.
func (s *Service) lockedCandidates(ctx context.Context, tx pgx.Tx, scope authz.NodeScope, d *DeployInput, locked []string) ([]string, error) {
	now, err := s.taggedNodes(ctx, tx, scope, d)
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
// maintenance mode gets no new server (SPEC-0014 D70), and neither does a
// node that is not public (TASK-0536). It is no candidate and no rejection
// either, like a node without the tags.
func (s *Service) placementNodes(ctx context.Context, tx pgx.Tx, nodes []string) ([]string, error) {
	if len(nodes) == 0 {
		return nodes, nil
	}
	rows, err := tx.Query(ctx, `SELECT n.id FROM infra.nodes n WHERE n.id = ANY($1::text[]) AND `+nodemaint.PlacementFilterSQL("n")+` AND n.public ORDER BY n.id`, nodes)
	if err != nil {
		return nil, fmt.Errorf("servers: placement nodes: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// probeNode checks one locked candidate. reason is the catalog code that
// rules it out ("" for a candidate); free is its free memory before the new
// server (MiB).
func (s *Service) probeNode(ctx context.Context, tx pgx.Tx, node infra.Node, in *CreateInput, srv Server, auto AutoSelection) (int64, apierrors.Code, error) {
	nodeID := node.ID
	r, err := s.Infra.NodeResources(ctx, tx, nodeID)
	if err != nil {
		return 0, "", err
	}
	free, reason, err := s.nodeRoom(ctx, tx, node, r, srv, in.Confirm)
	if err != nil || reason != "" {
		return 0, reason, err
	}
	want, err := s.requestedNetwork(ctx, tx, *in, nodeID)
	if err != nil {
		return 0, "", err
	}
	network, err := s.resolveNetwork(ctx, tx, node, want.Mode, want.Name)
	switch code := problem.CodeOf(err); {
	case code == apierrors.MacvlanUnavailable, code == apierrors.NetworkModeUnavailable:
		return 0, code, nil
	case err != nil:
		return 0, "", err
	case in.ForceOutgoingIP && checkForcedEgress(network.Mode) != nil:
		return 0, apierrors.AllocationUnavailable, nil
	}
	// A server with an own address has no port yet: its egg is locked later.
	if network.pool != nil {
		ip, err := wantedAddress(&AllocationSelection{Auto: &auto})
		if err == nil {
			_, err = s.freeAddress(ctx, tx, nodeID, network, ip)
		}
		if err != nil {
			return rejection(err, apierrors.AllocationUnavailable)
		}
		return free, "", nil
	}
	// The allocation choice of the create in a savepoint, whose rollback
	// frees the allocation rows it locks.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	if _, err = s.pickIDs(ctx, sp, nodeID, r, auto); err != nil {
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
