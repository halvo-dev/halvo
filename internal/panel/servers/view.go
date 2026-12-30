package servers

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/backups/restoreview"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
)

// Extra are the computed SPEC-0004 values of a server's API view.
type Extra struct {
	HeapMiB       uint32
	CoreIndexes   []int
	PendingUpdate *PendingUpdate
	// Sample is the latest ServerResources sample as stored, nil if none.
	Sample json.RawMessage
	// NodeDiskQuotaMode is the node's quota mode ("" before a v1.3 Hello),
	// for an AppliedResources the daemon has not reported yet.
	NodeDiskQuotaMode string
	// Allocations are the server's desired allocations, the primary first
	// (SPEC-0005 D1, D44).
	Allocations []AllocationView
}

// PrimaryAllocation returns the server's primary allocation, nil without
// one (SPEC-0005 Server.primary_allocation).
func (x *Extra) PrimaryAllocation() *AllocationView {
	if x == nil {
		return nil
	}
	for i := range x.Allocations {
		if x.Allocations[i].Primary {
			return &x.Allocations[i]
		}
	}
	return nil
}

// PendingUpdate is the latest resource update while it is pending,
// uncertain or failed (Server.pending_resource_update); nil after success.
type PendingUpdate struct {
	CommandID   string
	State       string
	ErrorCode   *string
	RequestedAt time.Time
	FinishedAt  *time.Time
}

// decorate fills Extra of every server through dbtx: heap from the planner,
// the committed dedicated core indexes, the latest resource update and the
// latest sample. Errors of the optional parts never hide the server.
func (s *Service) decorate(ctx context.Context, dbtx db.DBTX, list []Server) error {
	if len(list) == 0 {
		return nil
	}
	q := store.New(dbtx)
	ids := make([]string, 0, len(list))
	for _, srv := range list {
		ids = append(ids, srv.ID)
	}
	updates, err := q.PendingResourceUpdates(ctx, ids)
	if err != nil {
		return dbErr("latest updates", err)
	}
	upd := map[string]*PendingUpdate{}
	for _, u := range updates {
		if u.State == updateApplied {
			continue
		}
		upd[u.ServerID] = &PendingUpdate{CommandID: u.CommandID, State: u.State, ErrorCode: u.ErrorCode, RequestedAt: u.RequestedAt, FinishedAt: u.FinishedAt}
	}
	syncing, err := q.OwnSpecSyncs(ctx, ids)
	if err != nil {
		return dbErr("own spec syncs", err)
	}
	samples, err := q.Samples(ctx, ids)
	if err != nil {
		return dbErr("samples", err)
	}
	sample := map[string]json.RawMessage{}
	for _, r := range samples {
		sample[r.ServerID] = r.Sample
	}
	allocs, err := s.Infra.ServersAllocations(ctx, dbtx, ids)
	if err != nil {
		return err
	}
	restores, err := restoreview.ForServers(ctx, dbtx, ids)
	if err != nil {
		return dbErr("latest restores", err)
	}
	facts, err := viewFacts(ctx, dbtx, ids)
	if err != nil {
		return err
	}
	// SPEC-0011 D1, D29 (P-SRV-04): the transfer conflict state.
	transferring, err := transferstate.ActiveSet(ctx, dbtx, ids)
	if err != nil {
		return err
	}
	// SPEC-0014 D70 (TASK-0183): the node's maintenance mode, nothing
	// else of the node.
	maintenance, err := nodemaint.ServersOn(ctx, dbtx, ids)
	if err != nil {
		return err
	}
	schedules := map[string]int64{}
	if s.ScheduleCount != nil {
		if schedules, err = s.ScheduleCount(ctx, dbtx, ids); err != nil {
			return err
		}
	}
	cores, err := s.dedicatedCores(ctx, q, list)
	if err != nil {
		return err
	}
	eggIDs := make([]string, 0, len(list))
	for _, srv := range list {
		eggIDs = append(eggIDs, srv.EggID)
	}
	eggIcons, err := s.Eggs.IconTimes(ctx, dbtx, eggIDs)
	if err != nil {
		return err
	}
	nodes := map[string]infra.Resources{}
	defs := map[string]format.Definition{}
	viewNodes := map[string]infra.Node{}
	crash := map[string]CrashPolicy{}
	for i := range list {
		srv := &list[i]
		srv.RestoreResult = restores[srv.ID]
		f, ok := facts[srv.ID]
		if !ok {
			return pgx.ErrNoRows // deleted after the page was read
		}
		srv.BackupLimit, srv.DatabaseLimit, srv.RestoreState, srv.RestoreID, srv.RestoreProgress = f.backupLimit, f.databaseLimit, f.restoreState, f.restoreID, f.restoreProgress
		srv.IconUpdatedAt, srv.EffectiveIconUpdatedAt = f.iconUpdatedAt, effectiveIcon(f.iconUpdatedAt, eggIcons, srv.EggID)
		srv.Transferring = transferring[srv.ID]
		srv.specSyncOnly = slices.Contains(syncing, srv.ID)
		// SPEC-0014 D1, D23, D37, D56 (TASK-0136): crash policy, IO
		// weight, the runtime report and whether the node is outdated.
		srv.Lifecycle, srv.IOWeight, srv.Runtime = f.runtime.values()
		defaults, ok := crash[srv.NodeID]
		if !ok {
			if defaults, err = s.Infra.CrashDefaults(ctx, dbtx, srv.NodeID); err != nil {
				return err
			}
			crash[srv.NodeID] = defaults
		}
		srv.CrashPolicy = srv.Lifecycle.Crash.Resolve(defaults)
		node, ok := viewNodes[srv.NodeID]
		if !ok {
			if node, err = s.Infra.GetNode(ctx, dbtx, srv.NodeID); err != nil {
				return err
			}
			viewNodes[srv.NodeID] = node
		}
		srv.ReportsPendingStart, srv.Runtime.PendingStart = ReportsPendingStarts(node), s.shownPendingStart(srv, node)
		srv.NodeMaintenance = maintenance[srv.ID]
		srv.ScheduleCount = schedules[srv.ID]
		r, ok := nodes[srv.NodeID]
		if !ok {
			if r, err = s.Infra.NodeResources(ctx, dbtx, srv.NodeID); err != nil {
				return err
			}
			nodes[srv.NodeID] = r
		}
		def, ok := defs[srv.EggID]
		if !ok {
			def = format.TestServer()
			if e, err := s.Eggs.Load(ctx, dbtx, srv.EggID); err == nil {
				def = e.Definition
			}
			defs[srv.EggID] = def
		}
		srv.NodeOutdated = NodeOutdated(node) || !eggSupported(node, def) || !limitsSupported(node, srv.Limits)
		if !def.Shell() {
			srv.StartupCommand = nil // without effect (startupArgv)
		}
		x := &Extra{HeapMiB: HeapMiB(def, *srv, r), CoreIndexes: []int{}, PendingUpdate: upd[srv.ID], Sample: sample[srv.ID],
			Allocations: views(*srv, allocs[srv.ID])}
		if r.DiskQuotaMode != nil {
			x.NodeDiskQuotaMode = *r.DiskQuotaMode
		}
		if srv.CPU.Mode == CPUDedicated {
			for _, c := range cores[srv.ID] {
				if c.Desired && c.PendingCommandID == nil {
					x.CoreIndexes = append(x.CoreIndexes, int(c.CoreIndex))
				}
			}
			x.CoreIndexes = committedCores(x.CoreIndexes, srv.CPU)
		}
		srv.Extra = x
	}
	return nil
}

// serverFacts are the per-server columns of a view that the page row does
// not carry.
type serverFacts struct {
	backupLimit, databaseLimit int64
	restoreState, restoreID    *string
	restoreProgress            json.RawMessage
	iconUpdatedAt              *time.Time
	runtime                    runtimeFacts
}

// viewFacts reads serverFacts of every server of ids in one statement
// (TASK-0228, PANEL-05: never one query per server).
func viewFacts(ctx context.Context, dbtx db.DBTX, ids []string) (map[string]*serverFacts, error) {
	rows, err := dbtx.Query(ctx, `SELECT id, backup_limit, database_limit, restore_state, restore_id, restore_progress,
	(SELECT i.updated_at FROM servers.server_icons i WHERE i.server_id = servers.id), `+runtimeColumns+`
FROM servers.servers WHERE id = ANY($1::text[])`, ids)
	if err != nil {
		return nil, dbErr("server facts", err)
	}
	defer rows.Close()
	out := make(map[string]*serverFacts, len(ids))
	for rows.Next() {
		var id string
		f := &serverFacts{}
		if err := rows.Scan(append([]any{&id, &f.backupLimit, &f.databaseLimit, &f.restoreState, &f.restoreID, &f.restoreProgress, &f.iconUpdatedAt}, f.runtime.targets()...)...); err != nil {
			return nil, dbErr("server facts", err)
		}
		out[id] = f
	}
	if err := rows.Err(); err != nil {
		return nil, dbErr("server facts", err)
	}
	return out, nil
}

// dedicatedCores reads the core rows of the page's dedicated servers in one
// statement; none without one.
func (s *Service) dedicatedCores(ctx context.Context, q *store.Queries, list []Server) (map[string][]store.ServersCoresRow, error) {
	var ids []string
	for _, srv := range list {
		if srv.CPU.Mode == CPUDedicated {
			ids = append(ids, srv.ID)
		}
	}
	out := map[string][]store.ServersCoresRow{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.ServersCores(ctx, ids)
	if err != nil {
		return nil, dbErr("server cores", err)
	}
	for _, r := range rows {
		out[r.ServerID] = append(out[r.ServerID], r)
	}
	return out, nil
}

// committedCores are the lowest N desired cores of a dedicated server: a
// shrinking update keeps the dropped cores desired until it is applied.
func committedCores(idx []int, cpu CPU) []int {
	if cpu.DedicatedCores != nil && len(idx) > int(*cpu.DedicatedCores) {
		return idx[:*cpu.DedicatedCores]
	}
	return idx
}
