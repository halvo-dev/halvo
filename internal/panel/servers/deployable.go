package servers

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
)

// Room for a new server on a node: the one check behind automatic placement
// (deploy.go) and listDeployableNodes (TASK-0536 AC-02).

// allowedCPUPercent is the node's CPU capacity with its overallocation in
// percent of one logical core; false for a node without a capacity, whose CPU
// is not limited.
func allowedCPUPercent(p infra.NodeProfile) (int64, bool) {
	capacity := int64(p.CPUCapacityPercent)
	return capacity * (100 + int64(p.CPUOverallocationPercent)) / 100, capacity > 0
}

var errCPU = problem.New(apierrors.NodeCapacityExceeded, "The node's CPU allocation would exceed its allowed CPU.")

// admitCPU is the CPU admission of automatic placement: the limits of the
// shared servers and the dedicated cores together stay within the allowed
// CPU. A server that changes its CPU mode counts with the larger of both, as
// in every other claim (D54). An unlimited server has no limit to count, and
// a node whose operator set no capacity takes servers whatever their CPU
// limits are, as before TASK-0536.
func admitCPU(r infra.Resources, p infra.NodeProfile, cs []claim, rows []*coreRow) error {
	allowed, ok := allowedCPUPercent(p)
	if !ok {
		return nil
	}
	dedicated := map[string]int64{}
	for _, c := range rows {
		if core, ok := r.Core(c.index); ok {
			dedicated[c.server] += int64(len(core.LogicalCPUs)) * 100
		}
	}
	var used int64
	for _, c := range cs {
		used += max(c.sharedCPU, dedicated[c.id])
		delete(dedicated, c.id)
	}
	for _, cpu := range dedicated { // a transfer's reservation has no claim here
		used += cpu
	}
	if used > allowed {
		return errCPU
	}
	return nil
}

// nodeRoom reports whether the online node has room for the new server srv:
// the server count, memory, disk, dedicated cores and CPU. A zero limit asks for nothing. It
// takes no locks and writes nothing, so automatic placement calls it under
// the node lock, and the create runs its own admission afterwards. reason is the catalog code
// that rules the node out ("" when it has room); free is its free memory
// before the new server (MiB). confirm acknowledges the CPU contention of
// unlimited servers with dedicated cores, as a create does.
func (s *Service) nodeRoom(ctx context.Context, dbtx db.DBTX, node infra.Node, r infra.Resources, srv Server, confirm bool) (free int64, reason apierrors.Code, err error) {
	if !node.Online(s.Clock.Now()) {
		return 0, apierrors.NodeOffline, nil
	}
	q := store.New(dbtx)
	if n, err := q.CountServersOnNode(ctx, node.ID); err != nil {
		return 0, "", err
	} else if n >= MaxServersPerNode {
		return 0, apierrors.NodeCapacityExceeded, nil
	}
	claims, err := nodeClaims(ctx, dbtx, node.ID, "")
	if err != nil {
		return 0, "", err
	}
	allowed, _ := allowedMemoryMiB(r)
	free = allowed - sumMemory(claims)
	mine := claim{id: srv.ID, unlimitedD: true}
	mine.add(values{memoryMiB: int64(srv.Limits.MemoryMiB), cpuPercent: int64(srv.Limits.CPUPercent), diskMiB: int64(srv.Limits.DiskMiB),
		unlimitedDisk: srv.Limits.UnlimitedDisk, unlimitedCPU: srv.Limits.UnlimitedCPU, mode: srv.CPU.Mode})
	all := append(claims, mine)
	if err := admitMemory(r, all); err != nil {
		return rejection(err, apierrors.NodeCapacityExceeded)
	}
	if mine.diskMiB > 0 {
		u, err := s.Infra.GetUsage(ctx, dbtx, node.ID)
		if err != nil {
			return 0, "", err
		}
		if err := admitDisk(r, u, all); err != nil {
			return rejection(err, apierrors.NodeCapacityExceeded)
		}
	}
	cores, err := q.NodeCores(ctx, node.ID)
	if err != nil {
		return 0, "", dbErr("node cores", err)
	}
	rows := make([]*coreRow, 0, len(cores)+MaxDedicated)
	for _, c := range cores {
		rows = append(rows, &coreRow{index: int(c.CoreIndex), server: c.ServerID, desired: c.Desired, running: c.Running, acked: c.ContentionAcknowledged})
	}
	if srv.CPU.Mode == CPUDedicated {
		if rows, _, err = allocate(r, rows, srv.ID, int(*srv.CPU.DedicatedCores), nil); err != nil {
			return rejection(err, apierrors.CpuCoresUnavailable)
		}
	}
	for _, c := range rows {
		c.acked = c.acked || confirm
	}
	if err := checkSharedPool(r, all, rows); err != nil {
		return rejection(err, apierrors.NodeCapacityExceeded)
	}
	if err := admitCPU(r, node.Profile, all, rows); err != nil {
		return rejection(err, apierrors.NodeCapacityExceeded)
	}
	return free, "", nil
}

// DeployableFilter is the request of listDeployableNodes; a zero value asks
// for no capacity of its kind.
type DeployableFilter struct {
	Tags       []string
	MemoryMiB  int32
	DiskMiB    int32
	CPUPercent int32
	After      string
	Limit      int
}

// DeployableNodes returns up to f.Limit nodes of scope, in ID order after
// f.After, on which automatic placement could put a server of that size. It
// is advisory: a create decides again under the node locks and also needs a
// free allocation. The caller checked admin.nodes.read for scope.
func (s *Service) DeployableNodes(ctx context.Context, scope authz.NodeScope, f DeployableFilter) ([]infra.Node, error) {
	srv := Server{Limits: Limits{MemoryMiB: f.MemoryMiB, DiskMiB: f.DiskMiB, CPUPercent: f.CPUPercent}, CPU: CPU{Mode: CPUShared}}
	out := []infra.Node{}
	err := db.InReadSnapshot(ctx, s.Pool, func(tx pgx.Tx) error {
		tagged, err := s.Infra.NodesWithTags(ctx, tx, scope, f.Tags)
		if err != nil {
			return err
		}
		nodes, err := s.placementNodes(ctx, tx, tagged)
		if err != nil {
			return err
		}
		slices.Sort(nodes)
		for _, id := range nodes {
			if id <= f.After {
				continue
			}
			if len(out) == f.Limit {
				return nil
			}
			node, err := s.Infra.GetNode(ctx, tx, id)
			if err != nil {
				return err
			}
			if !limitsSupported(node, srv.Limits) {
				continue
			}
			r, err := s.Infra.NodeResources(ctx, tx, id)
			if err != nil {
				return err
			}
			_, reason, err := s.nodeRoom(ctx, tx, node, r, srv, false)
			if err != nil {
				return err
			}
			if reason == "" {
				out = append(out, node)
			}
		}
		return nil
	})
	return out, err
}
