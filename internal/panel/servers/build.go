package servers

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// ErrUnlimitedNotHeld refuses a build change of a server without a CPU or disk
// limit, or to one, by a caller without admin.servers.unlimited.
var ErrUnlimitedNotHeld = problem.New(apierrors.Forbidden, "You lack the permission for this action.")

// BuildChange changes what a server may use (SPEC-0016 D32, TASK-0528). A nil
// member keeps its value.
type BuildChange struct {
	// 0 in CPUPercent and DiskMiB is no limit.
	MemoryMiB, CPUPercent, DiskMiB *int32
	// DedicatedCores gives the server so many cores of its own, and without
	// CPUPercent the limit that belongs to them; 0 shares the cores.
	DedicatedCores *int32
	IOWeight       *int32
	OOMKiller      *bool

	// An allocation to add that the server has already, and one to remove that
	// it does not have, are no change: a request that comes twice is no error.
	AddAllocations, RemoveAllocations []string
	PrimaryAllocation                 *string
	AllocationLimit                   Override[int32]

	BackupLimit, DatabaseLimit *int
}

// Validate checks the bounds that the parsers of the native requests check.
func (in BuildChange) Validate() error {
	var fields []problem.FieldError
	check := func(pointer string, v *int32, lowest, highest int32, zero bool) {
		if v != nil && (*v < lowest || *v > highest) && (!zero || *v != 0) {
			fields = append(fields, problem.Field(pointer, apierrors.ValidationFailed))
		}
	}
	check("/limits/memory_mib", in.MemoryMiB, MinMemoryMiB, MaxMemoryMiB, false)
	check("/limits/cpu_percent", in.CPUPercent, MinCPU, MaxCPU, true)
	check("/limits/disk_mib", in.DiskMiB, MinDiskMiB, MaxDiskMiB, true)
	check("/cpu/dedicated_cores", in.DedicatedCores, 0, MaxDedicated, false)
	check("/io_weight", in.IOWeight, MinIOWeight, MaxIOWeight, false)
	check("/allocation_limit", in.AllocationLimit.Value, 0, infra.MaxAllocationsPerServer, false)
	if len(in.AddAllocations) > infra.MaxAllocationsPerServer {
		fields = append(fields, problem.Field("/add_ids", apierrors.ValidationFailed))
	}
	if len(in.RemoveAllocations) > infra.MaxAllocationsPerServer {
		fields = append(fields, problem.Field("/remove_ids", apierrors.ValidationFailed))
	}
	if len(fields) > 0 {
		return problem.Validation(fields...)
	}
	return nil
}

// UpdateBuild makes the changes of UpdateAllocations, UpdateDetails (only the
// OOM setting), UpdateResources and of the feature limits in one transaction:
// all of them or none. Each part needs the permission that it needs on its own
// and records its own event. A value that the server has already, or that its
// open resource update brings, is no change and needs nothing but
// admin.servers.resources. In the lock order of doc.go: the node with LockNode,
// the egg, the server; the allocations after it, which is safe under LockNode.
func (s *Service) UpdateBuild(ctx context.Context, subj authz.Subject, serverID string, in BuildChange) error {
	if err := s.adminServerCheck(ctx, subj, permissions.AdminServersResources, serverID); err != nil {
		return err
	}
	if err := in.Validate(); err != nil {
		return err
	}
	ref, err := s.load(ctx, s.Pool, serverID)
	if err != nil {
		return err
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockNode(ctx, tx, ref.NodeID); err != nil {
			return err
		}
		def, err := s.currentDefinition(ctx, tx, ref)
		if err != nil {
			return err
		}
		cur, err := s.lockAndLoad(ctx, tx, serverID)
		if err != nil {
			return err
		}
		if err := s.recheckAdmin(ctx, tx, subj, cur, permissions.AdminServersResources); err != nil {
			return err
		}
		if err := transferstate.Conflict(ctx, tx, cur.ID); err != nil {
			return err
		}
		switch {
		case cur.DeletionState != nil:
			return errDeleting
		case cur.NodeID != ref.NodeID:
			return problem.New(apierrors.Conflict, "The server moved; retry.")
		}
		held, err := s.Infra.ServerAllocations(ctx, tx, cur.ID)
		if err != nil {
			return err
		}
		if build, changed := in.allocations(cur, held); changed {
			if err := s.buildPermission(ctx, tx, subj, cur, permissions.AdminServersAllocations); err != nil {
				return err
			}
			if _, err := s.updateAllocationsTx(ctx, tx, subj, cur.ID, build); err != nil {
				return in.allocationFields(err, build)
			}
		}
		if in.OOMKiller != nil {
			if err := s.updateOOMKillerTx(ctx, tx, subj, cur, *in.OOMKiller); err != nil {
				return err
			}
		}
		// Last of what raises the generation: the update starts from it, and one
		// that is open already would lose its values with it.
		started := cur.Generation
		if cur, err = s.load(ctx, tx, cur.ID); err != nil {
			return err
		}
		if cur.Generation != started {
			if _, open, err := s.openUpdate(ctx, tx, cur.ID); err != nil {
				return err
			} else if open {
				return problem.New(apierrors.ServerBusy, "A resource update of this server is still open; retry when it has finished.")
			}
		}
		update, changed, err := s.requestedResources(ctx, tx, cur, in)
		if err != nil {
			return err
		}
		if changed {
			if update.Limits.UnlimitedCPU || update.Limits.UnlimitedDisk || cur.Limits.UnlimitedCPU || cur.Limits.UnlimitedDisk {
				err := s.buildPermission(ctx, tx, subj, cur, permissions.AdminServersUnlimited)
				if problem.CodeOf(err) == apierrors.Forbidden {
					return ErrUnlimitedNotHeld
				}
				if err != nil {
					return err
				}
			}
			if err := s.updateResourcesTx(ctx, tx, subj, ref, def, update, ids.New(ids.Command)); err != nil {
				return err
			}
		}
		if in.BackupLimit != nil || in.DatabaseLimit != nil {
			if err := s.updateFeatureLimitsTx(ctx, tx, subj, cur.ID, in); err != nil {
				return err
			}
		}
		return s.runBeforeCommit(ctx, tx)
	})
}

// buildPermission checks the permission of one part on the server cur that tx
// holds. The caller may change its resources and so knows of it: a permission on
// other nodes only is a refusal here, not a server that does not exist.
func (s *Service) buildPermission(ctx context.Context, tx pgx.Tx, subj authz.Subject, cur Server, p permissions.Permission) error {
	return denied(s.lockedCheck(ctx, tx).check(subj, p, authz.AdminNode(cur.NodeID)))
}

// allocations is the part of in that UpdateAllocations makes.
func (in BuildChange) allocations(cur Server, held []infra.Allocation) (BuildInput, bool) {
	missing := func(id string) bool {
		return !slices.ContainsFunc(held, func(a infra.Allocation) bool { return a.ID == id })
	}
	out := BuildInput{ExpectedGeneration: cur.ConfigGeneration,
		AddIDs:     slices.DeleteFunc(slices.Clone(in.AddAllocations), func(id string) bool { return !missing(id) }),
		RemoveIDs:  slices.DeleteFunc(slices.Clone(in.RemoveAllocations), missing),
		PrimarySet: in.PrimaryAllocation != nil, PrimaryID: in.PrimaryAllocation, LimitSet: in.AllocationLimit.Set, Limit: in.AllocationLimit.Value}
	return out, len(out.AddIDs) > 0 || len(out.RemoveIDs) > 0 || out.PrimarySet && !eqPtr(out.PrimaryID, cur.PrimaryAllocationID) ||
		out.LimitSet && !eqPtr32(out.Limit, cur.AllocationLimit)
}

// allocationFields gives a refusal of build, a part of in, the positions that
// the allocations have in the lists of in.
func (in BuildChange) allocationFields(err error, build BuildInput) error {
	var p *problem.Error
	if !errors.As(err, &p) || len(p.Fields) == 0 {
		return err
	}
	position := map[string]string{}
	for _, list := range []struct {
		pointer     string
		whole, part []string
	}{{"/add_ids/", in.AddAllocations, build.AddIDs}, {"/remove_ids/", in.RemoveAllocations, build.RemoveIDs}} {
		n := 0
		for at, id := range list.whole {
			if slices.Contains(list.part, id) {
				position[list.pointer+strconv.Itoa(n)] = list.pointer + strconv.Itoa(at)
				n++
			}
		}
	}
	out := *p
	out.Fields = slices.Clone(p.Fields)
	for i, f := range out.Fields {
		out.Fields[i].Pointer = cmp.Or(position[f.Pointer], f.Pointer)
	}
	return &out
}

// requestedResources is the part of in that UpdateResources makes, over what
// the server has or its open update brings.
func (s *Service) requestedResources(ctx context.Context, tx pgx.Tx, cur Server, in BuildChange) (UpdateInput, bool, error) {
	base, err := s.withOpenUpdate(ctx, tx, cur)
	if err != nil {
		return UpdateInput{}, false, err
	}
	_, weight, _, err := runtimeOf(ctx, tx, cur.ID)
	if err != nil {
		return UpdateInput{}, false, dbErr("io weight", err)
	}
	open, err := openIOWeights(ctx, tx, cur.ID)
	if err != nil {
		return UpdateInput{}, false, err
	}
	if w, ok := open[cur.ID]; ok {
		weight = w
	}
	limits, cpu := base.Limits, base.CPU
	if in.MemoryMiB != nil {
		limits.MemoryMiB = *in.MemoryMiB
	}
	limits.DiskMiB, limits.UnlimitedDisk = orUnlimited(in.DiskMiB, limits.DiskMiB, limits.UnlimitedDisk)
	if in.DedicatedCores != nil {
		cpu = CPU{Mode: CPUShared}
		if n := *in.DedicatedCores; n > 0 {
			cpu = CPU{Mode: CPUDedicated, DedicatedCores: &n}
			limits.CPUPercent, limits.UnlimitedCPU = 100*n, false
		}
	}
	limits.CPUPercent, limits.UnlimitedCPU = orUnlimited(in.CPUPercent, limits.CPUPercent, limits.UnlimitedCPU)
	next := weight
	if in.IOWeight != nil {
		next = *in.IOWeight
	}
	cpuChanged := limits.CPUPercent != base.Limits.CPUPercent || limits.UnlimitedCPU != base.Limits.UnlimitedCPU ||
		cpu.Mode != base.CPU.Mode || !eqPtr32(cpu.DedicatedCores, base.CPU.DedicatedCores)
	return UpdateInput{
		ExpectedGeneration: cur.ConfigGeneration, Limits: &limits, CPU: &cpu, IOWeight: &next,
		// Nobody can be asked for the acknowledgement of SPEC-0004 D46 here, which
		// counts for every core of the node: a change of the CPU to one of the two
		// that need it gives it, and no other.
		Confirm: cpuChanged && (limits.UnlimitedCPU || cpu.Mode == CPUDedicated),
	}, cpuChanged || limits != base.Limits || next != weight, nil
}

// orUnlimited is a limit and its flag after a change to v, where 0 is no limit:
// the last limit stays below the flag.
func orUnlimited(v *int32, cur int32, unlimited bool) (int32, bool) {
	switch {
	case v == nil:
		return cur, unlimited
	case *v == 0:
		return cur, true
	}
	return *v, false
}

// updateOOMKillerTx is UpdateDetails with only the OOM setting, for the server
// cur that tx holds.
func (s *Service) updateOOMKillerTx(ctx context.Context, tx pgx.Tx, subj authz.Subject, cur Server, on bool) error {
	life, err := lifecycleOf(ctx, tx, cur.ID)
	if err != nil || life.OOMKiller == on {
		return err
	}
	if err := s.buildPermission(ctx, tx, subj, cur, permissions.AdminServersDetails); err != nil {
		return err
	}
	if _, err := s.applyLifecycle(ctx, tx, cur, DetailsInput{OOMKiller: &on}, &DetailsResult{}); err != nil {
		return err
	}
	p, err := activity.Properties(genactivity.AdminServerDetailsProperties{Changed: []string{"oom_killer"}})
	if err != nil {
		return err
	}
	return s.recordAdmin(ctx, tx, subj, cur.ID, genactivity.AdminServerDetails, p, serverSubject(cur.ID))
}

// updateFeatureLimitsTx changes the limits of backups and databases of a server
// that tx holds.
func (s *Service) updateFeatureLimitsTx(ctx context.Context, tx pgx.Tx, subj authz.Subject, serverID string, in BuildChange) error {
	if s.Backups == nil {
		return problem.New(apierrors.BackupTargetUnavailable, "Backup service unavailable.")
	}
	backups := in.BackupLimit
	if backups == nil {
		backups = new(int)
		if err := tx.QueryRow(ctx, `SELECT backup_limit FROM servers.servers WHERE id = $1`, serverID).Scan(backups); err != nil {
			return dbErr("backup limit", err)
		}
	}
	_, err := s.Backups.UpdateFeatureLimitsTx(ctx, tx, subj, serverID, *backups, in.DatabaseLimit)
	return err
}

// openIOWeights returns the IO weight that the open resource update of a server
// brings, for each server that has one.
func openIOWeights(ctx context.Context, dbtx db.DBTX, serverIDs ...string) (map[string]int32, error) {
	rows, err := dbtx.Query(ctx, `SELECT server_id, io_weight FROM servers.resource_updates
WHERE server_id = ANY($1::text[]) AND state IN ('pending', 'uncertain') AND io_weight IS NOT NULL`, serverIDs)
	if err != nil {
		return nil, dbErr("open io weights", err)
	}
	out := map[string]int32{}
	var id string
	var weight int32
	if _, err := pgx.ForEachRow(rows, []any{&id, &weight}, func() error {
		out[id] = weight
		return nil
	}); err != nil {
		return nil, dbErr("open io weights", err)
	}
	return out, nil
}
