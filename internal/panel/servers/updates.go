package servers

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Resource updates (SPEC-0004 D41, D54, D55, D74, § Behavior 17).

// Update states as stored.
const (
	updatePending   = "pending"
	updateUncertain = "uncertain"
	updateApplied   = "applied"
	updateFailed    = "failed"
	// updateDrift: a late success that no longer fits the node (review M1).
	updateDrift = "drift"

	ActionUpdateResources = "update_resources"
	// UpdateExpiry is the command's expires_at (§ Limits).
	UpdateExpiry = 60 * time.Second
)

// UpdateInput is a parsed ServerResourcesUpdate: a nil part keeps the
// server's current part, a non-nil part replaces it completely.
type UpdateInput struct {
	ExpectedGeneration int64
	Limits             *Limits
	CPU                *CPU
	JVM                *JVMSettings
	Confirm            bool
	// IOWeight is SPEC-0014 D23, D49 (TASK-0136): nil keeps it; a change
	// takes effect with the update's success and applies at the next start.
	IOWeight *int32
	// TASK-0534: nil keeps the current value. Limits carries neither SwapMiB
	// nor Pids of a request; a non-nil Container replaces every override.
	SwapMiB   *int32
	Pids      *int32
	Container *ContainerSettings
}

// ResultNeedsExclusiveNode reports, from a lock-free read, whether the
// result of cmdID (a command of nodeID) is processed under the node row lock
// (LockNode): a resource update (its late success runs admission, D49) and a
// deletion (its success releases allocations, SPEC-0005 D37). A stale read
// only makes the lock stronger than needed; the processing revalidates
// everything under its locks.
func (s *Service) ResultNeedsExclusiveNode(ctx context.Context, nodeID, cmdID string) bool {
	if !ids.Valid(ids.Command, cmdID) {
		return false
	}
	cmd, err := store.New(s.Pool).GetCommand(ctx, cmdID)
	if err != nil || cmd.NodeID != nodeID {
		return false
	}
	return cmd.Action == ActionUpdateResources || cmd.Action == ActionDelete
}

// unlimitedChanged reports whether in sets an unlimited flag true or changes
// one of srv (S-01, SPEC-0004 § 16: then admin.servers.unlimited is required
// as well). Re-supplying a true flag needs the permission too (audit
// follow-up of TASK-0033, F10).
func unlimitedChanged(srv Server, l *Limits) bool {
	return l != nil && (l.UnlimitedDisk || l.UnlimitedCPU ||
		l.UnlimitedDisk != srv.Limits.UnlimitedDisk || l.UnlimitedCPU != srv.Limits.UnlimitedCPU)
}

// UpdateResources validates and queues a resource update (§ Behavior 17): in
// one transaction under the lock order of D49 (node, egg, server, core rows) it
// checks the generation, the open-update fence and the node, re-runs every
// admission with this server's new values against max(desired, running,
// pending) of the others, adds the new desired core rows and inserts the
// update, its UpdateResources command and the delivery job.
func (s *Service) UpdateResources(ctx context.Context, subj authz.Subject, serverID string, in UpdateInput) (string, error) {
	if err := s.adminServerCheck(ctx, subj, permissions.AdminServersResources, serverID); err != nil {
		return "", err
	}
	ref, err := s.load(ctx, s.Pool, serverID)
	if err != nil {
		return "", err
	}
	// S-01: the unlimited flags need the extra permission before their
	// values are used (checked against the current state again below).
	if unlimitedChanged(ref, in.Limits) {
		if err := s.adminTargetNodeCheck(ctx, subj, permissions.AdminServersUnlimited, ref.NodeID); err != nil {
			return "", err
		}
	}
	cmdID := ids.New(ids.Command)
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockNode(ctx, tx, ref.NodeID); err != nil {
			return err
		}
		// The egg before the server row, as an egg update (lock order,
		// internal/panel/doc.go).
		def, err := s.currentDefinition(ctx, tx, ref)
		if err != nil {
			return err
		}
		if err := s.updateResourcesTx(ctx, tx, subj, ref, def, in, cmdID); err != nil {
			return err
		}
		if fn := s.beforeCommit.Load(); fn != nil && *fn != nil {
			return (*fn)(ctx, tx)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return cmdID, nil
}

// updateResourcesTx is UpdateResources in tx, which holds the node of ref with
// LockNode and the egg with the definition def. ref is the server as it was
// read before the locks.
func (s *Service) updateResourcesTx(ctx context.Context, tx pgx.Tx, subj authz.Subject, ref Server, def format.Definition, in UpdateInput, cmdID string) error {
	srv, err := s.lockAndLoad(ctx, tx, ref.ID)
	if err != nil {
		return err
	}
	if err := s.recheckAdmin(ctx, tx, subj, srv, permissions.AdminServersResources); err != nil {
		return err
	}
	if unlimitedChanged(srv, in.Limits) {
		c := s.lockedCheck(ctx, tx)
		if err := c.check(subj, permissions.AdminServersUnlimited, authz.AdminNode(srv.NodeID)); err != nil {
			return denied(err)
		}
	}
	// SPEC-0011 D29: 409 server_transferring before any change.
	if err := transferstate.Conflict(ctx, tx, srv.ID); err != nil {
		return err
	}
	if srv.NodeID != ref.NodeID {
		return problem.New(apierrors.Conflict, "The server moved; retry.")
	}
	if srv.DeletionState != nil {
		return errDeleting // SPEC-0005 D73
	}
	node, err := s.Infra.GetNode(ctx, tx, srv.NodeID)
	if err != nil {
		return err
	}
	now := s.Clock.Now()
	open, _, err := s.openUpdate(ctx, tx, srv.ID)
	if err != nil {
		return err
	}
	switch {
	case srv.ConfigGeneration != in.ExpectedGeneration, srv.EggID != ref.EggID:
		return problem.New(apierrors.Conflict, "The server changed; reload it and retry.")
	case open:
		return problem.New(apierrors.ServerBusy, "A resource update of this server is still open.")
	case !node.Online(now):
		return problem.New(apierrors.NodeOffline, "The node is offline.")
	case srv.Provisioning != ProvisioningReady:
		return problem.New(apierrors.ServerNotReady, "The server is not provisioned.")
	}
	next := srv
	if in.Limits != nil {
		next.Limits = *in.Limits
		next.Limits.SwapMiB, next.Limits.Pids = srv.Limits.SwapMiB, srv.Limits.Pids
	}
	if in.SwapMiB != nil {
		next.Limits.SwapMiB = *in.SwapMiB
	}
	if in.Pids != nil {
		next.Limits.Pids = *in.Pids
	}
	if in.Container != nil {
		next.Container = *in.Container
	}
	if in.CPU != nil {
		next.CPU = *in.CPU
	}
	if in.JVM != nil {
		next.JVM = *in.JVM
	}
	if err := requireContainerSupport(node, next); err != nil {
		return err
	}
	res := resourceInput{Limits: next.Limits, CPU: next.CPU, JVM: next.JVM, Confirm: in.Confirm}
	if err := validateCPU(res); err != nil {
		return err
	}
	vals, err := s.variableValues(ctx, tx, srv, def)
	if err != nil {
		return err
	}
	r, err := s.Infra.NodeResources(ctx, tx, srv.NodeID)
	if err != nil {
		return err
	}
	if next, err = s.withPrimary(ctx, tx, next); err != nil {
		return err
	}
	if err := s.validateRender(def, next, vals, r); err != nil {
		return err
	}
	if err := s.insertCommand(ctx, tx, cmdID, Server{ID: srv.ID, NodeID: srv.NodeID, Generation: srv.Generation + 1}, ActionUpdateResources, now.Add(UpdateExpiry), now); err != nil {
		return err
	}
	if err := s.admit(ctx, tx, subj, r, srv, next, in.Confirm, &cmdID, false); err != nil {
		return err
	}
	if err := insertResourceUpdate(ctx, tx, cmdID, srv, next, now); err != nil {
		return err
	}
	// SPEC-0014 D49 (TASK-0136): the IO weight the update sets.
	_, curWeight, _, err := runtimeOf(ctx, tx, srv.ID)
	if err != nil {
		return dbErr("io weight", err)
	}
	weightChanged := in.IOWeight != nil && *in.IOWeight != curWeight
	if weightChanged {
		if _, err := tx.Exec(ctx, `UPDATE servers.resource_updates SET io_weight = $2 WHERE command_id = $1`, cmdID, *in.IOWeight); err != nil {
			return dbErr("resource update io weight", err)
		}
	}
	// D56: the requested change is recorded with its field names (D3);
	// the daemon's outcome is not a second event.
	// An update that changes no field records nothing (review N1).
	changed := resourcesChanged(srv, next)
	if weightChanged {
		changed = append(changed, "io_weight")
	}
	if len(changed) > 0 {
		p, err := activity.Properties(genactivity.AdminServerResourcesProperties{CommandId: cmdID, Changed: changed})
		if err != nil {
			return err
		}
		if err := s.recordAdmin(ctx, tx, subj, srv.ID, genactivity.AdminServerResources, p, serverSubject(srv.ID)); err != nil {
			return err
		}
	}
	return nil
}

// insertResourceUpdate inserts the open update cmdID from srv to next.
func insertResourceUpdate(ctx context.Context, tx pgx.Tx, cmdID string, srv, next Server, now time.Time) error {
	return dbErr2("insert resource update", store.New(tx).InsertResourceUpdate(ctx, store.InsertResourceUpdateParams{
		CommandID: cmdID, ServerID: srv.ID, NodeID: srv.NodeID, BaseGeneration: srv.Generation,
		MemoryMib: next.Limits.MemoryMiB, CpuPercent: next.Limits.CPUPercent, DiskMib: next.Limits.DiskMiB,
		UnlimitedDisk: next.Limits.UnlimitedDisk, UnlimitedCpu: next.Limits.UnlimitedCPU, CpuMode: next.CPU.Mode,
		DedicatedCores: next.CPU.DedicatedCores, JvmMode: next.JVM.Mode, JvmProfile: next.JVM.Profile,
		JvmExtraFlags: flagsJSON(next.JVM.ExtraFlags), RequestedAt: now,
		SwapMib: &next.Limits.SwapMiB, Pids: optPids(next.Limits.Pids), ContainerSettings: next.Container.stored(),
	}))
}

// openUpdate reports whether an update of the server is open, and whether it is
// one that somebody asked for: a change of the server waits only for those
// (spec_sync.go).
func (s *Service) openUpdate(ctx context.Context, tx pgx.Tx, serverID string) (anyOpen, requested bool, err error) {
	rows, err := store.New(tx).LatestResourceUpdates(ctx, []string{serverID})
	if err != nil {
		return false, false, dbErr("open update", err)
	}
	anyOpen = len(rows) > 0 && (rows[0].State == updatePending || rows[0].State == updateUncertain)
	return anyOpen, anyOpen && !rows[0].SpecSync, nil
}

// withOpenUpdate is srv with the values of its open resource update and the
// command of that update; without one it is srv and nil.
func (s *Service) withOpenUpdate(ctx context.Context, tx pgx.Tx, srv Server) (Server, *string, error) {
	rows, err := store.New(tx).LatestResourceUpdates(ctx, []string{srv.ID})
	if err != nil {
		return Server{}, nil, dbErr("open update", err)
	}
	if len(rows) == 0 || rows[0].State != updatePending && rows[0].State != updateUncertain {
		return srv, nil, nil
	}
	u, err := store.New(tx).GetResourceUpdate(ctx, rows[0].CommandID)
	if err != nil {
		return Server{}, nil, dbErr("get resource update", err)
	}
	return updateServer(srv, u), &u.CommandID, nil
}

// admit runs the memory, disk and CPU admission of a create (old is the
// zero Server with only ID and NodeID) or an update of old to next, in the
// caller's transaction that holds the node and server rows, and plans and
// writes the dedicated core rows (S-11, D46, D49, D51, D54, D69). pending
// is the update's command ID (nil at create). late is an update that the node
// reports as done after its reservation was released. Its container has the new
// values by then, so the update counts as a raise from old alone: what the
// container uses is taken, but it is no reason to let the values apply.
func (s *Service) admit(ctx context.Context, tx pgx.Tx, subj authz.Subject, r infra.Resources, old, next Server, confirm bool, pending *string, late bool) error {
	others, err := nodeClaims(ctx, tx, old.NodeID, old.ID)
	if err != nil {
		return err
	}
	mine := claim{id: old.ID, unlimitedD: true}
	mine.add(desiredValues(next))
	before := claim{id: old.ID, unlimitedD: true}
	if pending != nil {
		before.add(desiredValues(old))
	}
	if v, ok := appliedValues(old.Applied); ok && pending != nil {
		mine.add(v)
		if !late {
			before.add(v)
		}
	}
	all := append(slices.Clone(others), mine)
	// D69: an update that raises no memory value of the server is exempt.
	if pending == nil || int64(next.Limits.MemoryMiB) > before.memoryMiB {
		if err := admitMemory(r, all); err != nil {
			return err
		}
	}
	// § Behavior 2: the disk pre-check on create or grow.
	if !next.Limits.UnlimitedDisk && (pending == nil || int64(next.Limits.DiskMiB) > before.diskMiB) {
		u, err := s.Infra.GetUsage(ctx, tx, old.NodeID)
		if err != nil {
			return err
		}
		if err := admitDisk(r, u, all); err != nil {
			return err
		}
	}
	rows, err := lockCores(ctx, tx, old.NodeID)
	if err != nil {
		return err
	}
	snap := snapshot(rows)
	if next.CPU.Mode == CPUDedicated {
		var changed bool
		if rows, changed, err = allocate(r, rows, old.ID, int(*next.CPU.DedicatedCores), pending); err != nil {
			return err
		}
		if changed && pending != nil && old.CPU.Mode == CPUDedicated {
			// D51: a changed core set is a new allocation; its earlier
			// acknowledgement ends.
			for _, c := range rows {
				if c.server == old.ID {
					c.acked = false
				}
			}
			if err := store.New(tx).ClearAcknowledgement(ctx, old.ID); err != nil {
				return dbErr("clear acknowledgement", err)
			}
		}
	}
	if confirm {
		for _, c := range rows {
			c.acked = true
		}
	}
	if err := checkSharedPool(r, all, rows); err != nil {
		return err
	}
	if err := writeCores(ctx, tx, old.NodeID, rows, snap); err != nil {
		return err
	}
	if confirm {
		if err := store.New(tx).AcknowledgeCores(ctx, store.AcknowledgeCoresParams{NodeID: old.NodeID, Now: ptr(s.Clock.Now()), Actor: &subj.UserID}); err != nil {
			return dbErr("acknowledge cores", err)
		}
	}
	return nil
}

// admitTransferTarget is the admission of a transfer to the node target, whose
// row the caller holds (SPEC-0011 D2, S-11). While an update of the resources is
// open, the source decides whether srv or next applies, also after the move and
// without another admission. So the target needs room for both. The cores that
// only next needs carry the update's command, and settleTransferCores releases
// them if it fails. Without an open update next is srv and updateID nil.
func (s *Service) admitTransferTarget(ctx context.Context, tx pgx.Tx, r infra.Resources, target string, srv, next Server, updateID *string) error {
	all, err := nodeClaims(ctx, tx, target, srv.ID)
	if err != nil {
		return err
	}
	mine := claim{id: srv.ID, unlimitedD: true}
	mine.add(desiredValues(srv))
	mine.add(desiredValues(next))
	all = append(all, mine)
	if err := admitMemory(r, all); err != nil {
		return err
	}
	if !mine.unlimitedD {
		u, err := s.Infra.GetUsage(ctx, tx, target)
		if err != nil {
			return err
		}
		if err := admitDisk(r, u, all); err != nil {
			return err
		}
	}
	rows, err := lockCores(ctx, tx, target)
	if err != nil {
		return err
	}
	snap := snapshot(rows)
	if srv.CPU.Mode == CPUDedicated {
		if rows, _, err = allocate(r, rows, srv.ID, int(*srv.CPU.DedicatedCores), nil); err != nil {
			return err
		}
	}
	if next.CPU.Mode == CPUDedicated {
		if rows, _, err = allocate(r, rows, srv.ID, int(*next.CPU.DedicatedCores), updateID); err != nil {
			return err
		}
	}
	if err := checkSharedPool(r, all, rows); err != nil {
		return err
	}
	return writeCores(ctx, tx, target, rows, snap)
}

var restartField = map[daemonv1.ResourceField]string{
	daemonv1.ResourceField_RESOURCE_FIELD_MEMORY: "memory",
	daemonv1.ResourceField_RESOURCE_FIELD_CPU:    "cpu",
	daemonv1.ResourceField_RESOURCE_FIELD_CPUSET: "cpuset",
	daemonv1.ResourceField_RESOURCE_FIELD_JVM:    "jvm",
}

// applyUpdateResult settles a resource update by its command's result
// (§ Behavior 17 table): success makes the values the desired resources
// (generation + 1, restart_required from on_restart); a spec sync or a late
// success whose base generation is outdated is only recorded, and so is a late
// success of a server that moves, has moved or has another open update. Failure
// deletes the update's new core rows. The reported AppliedResources are stored either
// way. The caller has locked the command row of nodeID.
func (s *Service) applyUpdateResult(ctx context.Context, tx pgx.Tx, nodeID string, cmd store.LockCommandRow, code *string, out *daemonv1.ResourceUpdateOutcome) error {
	q := store.New(tx)
	u, err := q.GetResourceUpdate(ctx, cmd.ID)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return dbErr("get resource update", err)
	}
	// late: the update already failed with command_lost; its reservation
	// and core rows are gone, so a success is reconciled by admission.
	late := u.State == updateFailed && u.ErrorCode != nil && *u.ErrorCode == string(apierrors.CommandLost)
	if u.State != updatePending && u.State != updateUncertain && !late {
		return nil
	}
	// D49: a late success runs admission, which needs the node row
	// exclusively. The caller holds it FOR UPDATE already (Hello, or a
	// Connect result that ResultNeedsExclusiveNode routed accordingly); it
	// is never upgraded here after the command row (audit follow-up of
	// TASK-0033, F11).
	srv, err := s.lockAndLoad(ctx, tx, u.ServerID)
	if err != nil {
		return err
	}
	// Only the update's own server's applied values (review minor 3).
	if a := out.GetApplied(); a != nil && (a.GetServerId() == u.ServerID || a.GetServerId() == "") {
		if a.GetServerId() == "" {
			c, _ := proto.Clone(a).(*daemonv1.AppliedResources)
			c.ServerId = u.ServerID
			a = c
		}
		if err := s.storeApplied(ctx, tx, nodeID, a, nil); err != nil {
			return err
		}
		if srv, err = s.load(ctx, tx, u.ServerID); err != nil {
			return err
		}
	}
	now := s.Clock.Now()
	if code != nil {
		if err := s.dropPendingCores(ctx, tx, srv, cmd.ID); err != nil {
			return err
		}
		if err := s.retrySpecSync(ctx, tx, srv.ID, cmd.ID, *code); err != nil {
			return err
		}
		return dbErr2("fail update", q.SetResourceUpdateState(ctx, store.SetResourceUpdateStateParams{CommandID: cmd.ID, State: updateFailed, ErrorCode: code, FinishedAt: &now}))
	}
	// A port, a mount, a setting of the node or a suspension that changed while the
	// update was open raised the generation, too. It is no value of the update, and
	// the changes that the values depend on wait (the startup, the egg: SPEC-0004
	// D88), so both count (TASK-0719, TASK-0724). A sync of the panel is sent again
	// instead, and a late success may be older than another update.
	outdated := srv.Generation != u.BaseGeneration && (u.SpecSync || late)
	if late && !outdated {
		// The admission below covers only the node that reports the success, and the
		// caller holds no other node row. So a server that moves or has moved keeps
		// its values. So does one with another open update: that one was asked for when
		// this one had failed, and the cores that it has reserved are not for this one.
		_, moving, err := activeTransfer(ctx, tx, srv.ID, false)
		if err != nil {
			return dbErr("active transfer", err)
		}
		another, _, err := s.openUpdate(ctx, tx, srv.ID)
		if err != nil {
			return err
		}
		outdated = moving || another || srv.NodeID != u.NodeID
	}
	if outdated {
		// Recorded only. The node works with the values of a late success, so it gets
		// those that apply.
		if late {
			if err := q.RequestSpecSync(ctx, srv.ID); err != nil {
				return dbErr("request spec sync", err)
			}
		}
		if err := s.dropPendingCores(ctx, tx, srv, cmd.ID); err != nil {
			return err
		}
		if err := s.retrySpecSync(ctx, tx, srv.ID, cmd.ID, "outdated"); err != nil {
			return err
		}
		return dbErr2("outdated update", q.SetResourceUpdateState(ctx, store.SetResourceUpdateStateParams{CommandID: cmd.ID, State: updateApplied, Outdated: true, FinishedAt: &now}))
	}
	next := updateServer(srv, u)
	if late {
		// Review M1 (S-11): the reservation was released when the update
		// failed, so the values must pass admission and core allocation
		// again, under the node row lock. If they no longer fit, the node
		// keeps running the applied values (admission counts them, D54),
		// the desired values stay and the update is recorded as drift for
		// the operator; nothing is overallocated.
		r, err := s.Infra.NodeResources(ctx, tx, u.NodeID)
		if err != nil {
			return err
		}
		if err := s.admit(ctx, tx, authz.Subject{}, r, srv, next, false, &cmd.ID, true); err != nil {
			pc := problem.CodeOf(err)
			if pc == "" || pc == apierrors.Internal {
				return err
			}
			c := string(pc)
			s.Logger.WarnContext(ctx, "late resource update success does not fit the node; recorded as drift",
				"node_id", nodeID, "server_id", u.ServerID, "command_id", cmd.ID, "code", c)
			return dbErr2("drift update", q.SetResourceUpdateState(ctx, store.SetResourceUpdateStateParams{CommandID: cmd.ID, State: updateDrift, ErrorCode: &c, FinishedAt: &now}))
		}
	}
	fields := slices.Clone(srv.RestartRequiredFields)
	for _, f := range out.GetOnRestart() {
		if name, ok := restartField[f]; ok && !slices.Contains(fields, name) {
			fields = append(fields, name)
		}
	}
	// SPEC-0014 D49 (TASK-0136): a changed IO weight takes effect with the
	// update and applies at the next container create (Docker BlkioWeight),
	// so a running container needs a restart for it.
	var weight *int32
	if err := tx.QueryRow(ctx, `SELECT io_weight FROM servers.resource_updates WHERE command_id = $1`, cmd.ID).Scan(&weight); err != nil {
		return dbErr("resource update io weight", err)
	}
	if weight != nil && srv.Applied.running() && !slices.Contains(fields, "io_weight") {
		fields = append(fields, "io_weight")
	}
	// TASK-0534: swap, the PID limit, labels and /tmp apply at the next
	// container create. The daemon does not name them, so the panel marks
	// the restart: swap and PIDs as memory (limits of the container), labels
	// and /tmp without a field, as the contract has none for them. A
	// restart that is already required stays required.
	if srv.Applied.running() && (next.Limits.SwapMiB != srv.Limits.SwapMiB || next.Limits.Pids != srv.Limits.Pids) && !slices.Contains(fields, "memory") {
		fields = append(fields, "memory")
	}
	containerChanged := !next.Container.equal(srv.Container)
	restart := len(fields) > 0 || srv.RestartRequired || containerChanged && srv.Applied.running()
	slices.Sort(fields)
	// Above the change of meanwhile: a start that was asked for between the two
	// may have loaded the values of before.
	gen := max(u.NewGeneration, srv.Generation+1)
	var restartGen *int64
	if restart {
		restartGen = &gen
	}
	if err := q.ApplyResources(ctx, store.ApplyResourcesParams{
		ID: srv.ID, MemoryMib: u.MemoryMib, CpuPercent: u.CpuPercent, DiskMib: u.DiskMib, UnlimitedDisk: u.UnlimitedDisk,
		UnlimitedCpu: u.UnlimitedCpu, CpuMode: u.CpuMode, DedicatedCores: u.DedicatedCores, JvmMode: u.JvmMode,
		JvmProfile: u.JvmProfile, JvmExtraFlags: u.JvmExtraFlags, Generation: gen, SpecSync: u.SpecSync,
		RestartRequired: restart, RestartRequiredFields: fields, RestartRequiredGeneration: restartGen,
		SwapMib: next.Limits.SwapMiB, Pids: optPids(next.Limits.Pids), ContainerSettings: next.Container.stored(),
	}); err != nil {
		return dbErr("apply resources", err)
	}
	// SPEC-0014 D49 (TASK-0136 review F1): UpdateResources carries no IO
	// weight, labels or /tmp settings, and the daemon stamps its merged spec
	// with new_generation; a second generation bump makes the next start
	// pull the spec with the new values (the daemon fetches a spec older
	// than the command's generation).
	if weight != nil || containerChanged {
		if gen, err = q.BumpNodeGeneration(ctx, srv.ID); err != nil {
			return dbErr("bump generation", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE servers.servers SET restart_required_generation = $2 WHERE id = $1 AND restart_required`, srv.ID, gen); err != nil {
			return dbErr("restart generation", err)
		}
	}
	// The state is pending until the node reports the container created
	// with the weight; a node that cannot apply it keeps reporting
	// unsupported.
	if weight != nil {
		if _, err := tx.Exec(ctx, `UPDATE servers.servers SET io_weight = $2,
io_weight_state = CASE WHEN io_weight_state = 'unsupported' THEN io_weight_state ELSE 'pending' END WHERE id = $1`, srv.ID, *weight); err != nil {
			return dbErr("apply io weight", err)
		}
	}
	if err := s.adoptCores(ctx, tx, next, cmd.ID); err != nil {
		return err
	}
	if late {
		// Another server may have got a core of the container since the update was
		// lost. The node then gets the cores that the server has now.
		taken, err := s.usesCoreOfAnother(ctx, tx, srv)
		if err != nil {
			return err
		}
		if taken {
			if err := q.RequestSpecSync(ctx, srv.ID); err != nil {
				return dbErr("request spec sync", err)
			}
		}
	}
	if s.Backups != nil {
		if err := s.Backups.RefreshBoundsTx(ctx, tx, cmd.ServerID); err != nil {
			return err
		}
	}
	return dbErr2("apply update", q.SetResourceUpdateState(ctx, store.SetResourceUpdateStateParams{CommandID: cmd.ID, State: updateApplied, FinishedAt: &now}))
}

// dropPendingCores deletes the core rows a failed or outdated update added.
func (s *Service) dropPendingCores(ctx context.Context, tx pgx.Tx, srv Server, cmdID string) error {
	rows, err := serverCoresOn(ctx, tx, srv.NodeID, srv.ID)
	if err != nil {
		return err
	}
	snap := snapshot(rows)
	for _, c := range rows {
		if c.pending != nil && *c.pending == cmdID {
			c.pending, c.desired = nil, false
		}
	}
	if err := writeCores(ctx, tx, srv.NodeID, rows, snap); err != nil {
		return err
	}
	return s.wakeForCores(ctx, tx, srv.ID)
}

// adoptCores makes the rows of an applied update desired and drops the
// desired flag of the cores the new CPU mode no longer wants: shared → none,
// dedicated N → the lowest N. A dropped core with a running container stays
// until its stop event (D54, D74).
func (s *Service) adoptCores(ctx context.Context, tx pgx.Tx, next Server, cmdID string) error {
	rows, err := serverCoresOn(ctx, tx, next.NodeID, next.ID)
	if err != nil {
		return err
	}
	snap := snapshot(rows)
	var mine []*coreRow
	for _, c := range rows {
		if c.pending != nil && *c.pending == cmdID {
			c.pending = nil
		}
		if c.desired && c.pending == nil {
			mine = append(mine, c)
		}
	}
	slices.SortFunc(mine, func(a, b *coreRow) int { return a.index - b.index })
	keep := 0
	if next.CPU.Mode == CPUDedicated && next.CPU.DedicatedCores != nil {
		keep = int(*next.CPU.DedicatedCores)
	}
	for i, c := range mine {
		if i >= keep {
			c.desired = false
		}
	}
	if err := writeCores(ctx, tx, next.NodeID, rows, snap); err != nil {
		return err
	}
	return s.wakeForCores(ctx, tx, next.ID)
}

// wakeForCores wakes the server's transfer, if there is one, for its cores on
// the other node (settleTransferCores).
func (s *Service) wakeForCores(ctx context.Context, tx pgx.Tx, serverID string) error {
	t, moving, err := activeTransfer(ctx, tx, serverID, false)
	if err != nil {
		return dbErr("active transfer", err)
	}
	if !moving {
		return nil
	}
	return s.wake(ctx, tx, t.ID)
}

// updateCommandLost marks an accepted update without result uncertain
// (D55): reservations stay and the server stays fenced.
func (s *Service) updateCommandLost(ctx context.Context, tx pgx.Tx, cmdID string) error {
	u, err := store.New(tx).GetResourceUpdate(ctx, cmdID)
	if db.IsNoRows(err) || (err == nil && u.State != updatePending) {
		return nil
	}
	if err != nil {
		return dbErr("get resource update", err)
	}
	return dbErr2("uncertain update", store.New(tx).SetResourceUpdateState(ctx, store.SetResourceUpdateStateParams{CommandID: cmdID, State: updateUncertain}))
}

// updateReaccepted moves an uncertain update back to pending when its
// command is accepted again (a Hello lists it open).
func (s *Service) updateReaccepted(ctx context.Context, tx pgx.Tx, cmdID string) error {
	u, err := store.New(tx).GetResourceUpdate(ctx, cmdID)
	if db.IsNoRows(err) || (err == nil && u.State != updateUncertain) {
		return nil
	}
	if err != nil {
		return dbErr("get resource update", err)
	}
	return dbErr2("reaccept update", store.New(tx).SetResourceUpdateState(ctx, store.SetResourceUpdateStateParams{CommandID: cmdID, State: updatePending}))
}

// updateFailedBy fails an open update with code (command_expired before
// acceptance; command_lost when a Hello no longer knows it or its node is
// decommissioned) and deletes its new core rows.
func (s *Service) updateFailedBy(ctx context.Context, tx pgx.Tx, cmdID, code string) error {
	q := store.New(tx)
	u, err := q.GetResourceUpdate(ctx, cmdID)
	if db.IsNoRows(err) || (err == nil && u.State != updatePending && u.State != updateUncertain) {
		return nil
	}
	if err != nil {
		return dbErr("get resource update", err)
	}
	srv, err := s.lockAndLoad(ctx, tx, u.ServerID)
	if err != nil {
		return err
	}
	if err := s.dropPendingCores(ctx, tx, srv, cmdID); err != nil {
		return err
	}
	if err := s.retrySpecSync(ctx, tx, srv.ID, cmdID, code); err != nil {
		return err
	}
	now := s.Clock.Now()
	return dbErr2("fail update", q.SetResourceUpdateState(ctx, store.SetResourceUpdateStateParams{CommandID: cmdID, State: updateFailed, ErrorCode: &code, FinishedAt: &now}))
}

// SettleUncertain fails every uncertain update of the node whose command a
// Hello lists neither as open nor with its outcome (D74: the journal no
// longer has it; never settled as applied by generations). listed are the
// command IDs of the Hello.
func (s *Service) SettleUncertain(ctx context.Context, tx pgx.Tx, nodeID string, listed map[string]bool) error {
	open, err := store.New(tx).UncertainUpdatesOfNode(ctx, nodeID)
	if err != nil {
		return dbErr("uncertain updates", err)
	}
	for _, id := range open {
		if listed[id] {
			continue
		}
		if err := s.loseUpdate(ctx, tx, nodeID, id); err != nil {
			return err
		}
	}
	return nil
}

// loseUpdate ends the open update cmdID of the node as command_lost, together
// with its command: the node will not answer. The caller holds the node row and
// the server.
func (s *Service) loseUpdate(ctx context.Context, tx pgx.Tx, nodeID, cmdID string) error {
	q, code := store.New(tx), string(apierrors.CommandLost)
	cmd, err := q.LockCommand(ctx, store.LockCommandParams{ID: cmdID, NodeID: nodeID})
	if err != nil && !db.IsNoRows(err) {
		return dbErr("lock command", err)
	}
	if err == nil && cmd.Status != StatusFailed {
		now := s.Clock.Now()
		if err := q.CompleteCommand(ctx, store.CompleteCommandParams{ID: cmdID, Status: StatusFailed, ErrorCode: &code, CompletedAt: &now}); err != nil {
			return dbErr("lose command", err)
		}
	}
	return s.updateFailedBy(ctx, tx, cmdID, code)
}

// resourcesChanged names the resource fields next changes against cur (D3).
func resourcesChanged(cur, next Server) []string {
	return activity.Changed(
		activity.Field("memory_mib", cur.Limits.MemoryMiB != next.Limits.MemoryMiB),
		activity.Field("cpu_percent", cur.Limits.CPUPercent != next.Limits.CPUPercent),
		activity.Field("disk_mib", cur.Limits.DiskMiB != next.Limits.DiskMiB),
		activity.Field("unlimited_disk", cur.Limits.UnlimitedDisk != next.Limits.UnlimitedDisk),
		activity.Field("unlimited_cpu", cur.Limits.UnlimitedCPU != next.Limits.UnlimitedCPU),
		activity.Field("swap_mib", cur.Limits.SwapMiB != next.Limits.SwapMiB),
		activity.Field("pids", cur.Limits.Pids != next.Limits.Pids),
		activity.Field("container_settings", !cur.Container.equal(next.Container)),
		activity.Field("cpu", cur.CPU.Mode != next.CPU.Mode || !eqPtr32(cur.CPU.DedicatedCores, next.CPU.DedicatedCores)),
		activity.Field("jvm", cur.JVM.Mode != next.JVM.Mode || !eqPtr(cur.JVM.Profile, next.JVM.Profile) || !slices.Equal(cur.JVM.ExtraFlags, next.JVM.ExtraFlags)),
	)
}

func eqPtr32(a, b *int32) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
