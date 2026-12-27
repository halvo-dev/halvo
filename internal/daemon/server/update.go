package server

import (
	"context"
	"slices"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
)

// UpdateExecution is the execution deadline of an UpdateResources after
// acceptance (§ 17, resource_update_timeout).
const UpdateExecution = 60 * time.Second

// Effect steps in order (§ 17); undo runs them in reverse.
var updateSteps = []string{"quota", "burst_lower", "docker", "cgroup", "verify"}

// undoAttempts bounds a failing undo (§ 17: three times).
const undoAttempts = 3

// UpdateStorage is the disk part of an update (internal/daemon/datadir).
type UpdateStorage interface {
	SetLimit(ctx context.Context, id string, limit int64) error
	Applied(id string) int64
	Identity(id string, limit int64) (policyQuota int64, policyHost bool)
	SetPolicy(id string, quota int64, host bool)
	Blocked(id string) string
	RetryMigration(id string, limit int64)
}

// validateUpdate checks an UpdateResources like a ServerSpec (§ NodeLink
// rules): the current spec with limits, CPU placement and JVM replaced must
// pass the policy (ranges, UNSPECIFIED, placement rules, D40).
func (a *actor) mergedSpec(u *daemonv1.UpdateResources) (*daemonv1.ServerSpec, error) {
	if a.spec == nil || u.GetLimits() == nil || u.GetCpu() == nil || u.GetNewGeneration() <= u.GetBaseGeneration() || u.GetBaseGeneration() == 0 {
		return nil, runtime.Failure("validation_failed")
	}
	merged := proto.Clone(a.spec).(*daemonv1.ServerSpec)
	merged.Limits = proto.Clone(u.GetLimits()).(*daemonv1.ServerLimits)
	merged.Cpu = proto.Clone(u.GetCpu()).(*daemonv1.CpuPlacement)
	merged.Jvm = nil
	if u.GetJvm() != nil {
		merged.Jvm = proto.Clone(u.GetJvm()).(*daemonv1.JvmSettings)
	}
	merged.Generation = u.GetNewGeneration()
	if err := a.manager.options.Policy.Validate(merged); err != nil {
		return nil, err
	}
	return merged, nil
}

// fields classifies the changed fields into live and on-restart (§ 17, D41):
// live on a running server are cpu.weight/cpu.max/burst (CPU) of a shared
// server, memory increases and the disk quota; at the next start: memory
// decreases, CPU mode and cpuset changes, JVM settings and every change of
// the planner output. A stopped server applies only the disk live.
func (a *actor) fields(old, next *daemonv1.ServerSpec, running bool) (live, restart []daemonv1.ResourceField) {
	ol, nl := old.GetLimits(), next.GetLimits()
	add := func(list *[]daemonv1.ResourceField, f daemonv1.ResourceField) {
		if !slices.Contains(*list, f) {
			*list = append(*list, f)
		}
	}
	if ol.GetDiskBytes() != nl.GetDiskBytes() || ol.GetUnlimitedDisk() != nl.GetUnlimitedDisk() {
		add(&live, daemonv1.ResourceField_RESOURCE_FIELD_DISK)
	}
	modeChanged := old.GetCpu().GetMode() != next.GetCpu().GetMode() || !slices.Equal(old.GetCpu().GetDedicatedCpus(), next.GetCpu().GetDedicatedCpus())
	if modeChanged {
		add(&restart, daemonv1.ResourceField_RESOURCE_FIELD_CPUSET)
	}
	cpuChanged := ol.GetCpuPercent() != nl.GetCpuPercent() || ol.GetUnlimitedCpu() != nl.GetUnlimitedCpu()
	if cpuChanged || modeChanged {
		if running && !modeChanged && !resources.Dedicated(old) {
			add(&live, daemonv1.ResourceField_RESOURCE_FIELD_CPU)
		} else {
			add(&restart, daemonv1.ResourceField_RESOURCE_FIELD_CPU)
		}
	}
	if nl.GetMemoryBytes() != ol.GetMemoryBytes() {
		if running && nl.GetMemoryBytes() > ol.GetMemoryBytes() {
			add(&live, daemonv1.ResourceField_RESOURCE_FIELD_MEMORY)
		} else {
			add(&restart, daemonv1.ResourceField_RESOURCE_FIELD_MEMORY)
		}
	}
	oldPlan, err1 := resources.Compute(old, a.facts())
	newPlan, err2 := resources.Compute(next, a.facts())
	jvmChanged := !proto.Equal(old.GetJvm(), next.GetJvm())
	if err1 == nil && err2 == nil && (oldPlan.HeapMiB != newPlan.HeapMiB || (oldPlan.JVM != nil && newPlan.JVM != nil && (oldPlan.JVM.Profile != newPlan.JVM.Profile || oldPlan.JVM.ActiveProcessorCount != newPlan.JVM.ActiveProcessorCount))) {
		jvmChanged = jvmChanged || resources.IsJVM(next)
	}
	if jvmChanged {
		add(&restart, daemonv1.ResourceField_RESOURCE_FIELD_JVM)
	}
	return live, restart
}

// appliedSpec is the spec with the values in force: the running plan's CPU
// and memory while a container runs (D73) and the disk limit in force.
func (a *actor) appliedSpec(running bool, snap *store.UndoSnapshot) *daemonv1.ServerSpec {
	s := proto.Clone(a.spec).(*daemonv1.ServerSpec)
	if p := a.running; running && p != nil {
		s.Limits.CpuPercent, s.Limits.UnlimitedCpu = p.CPUPercent, p.UnlimitedCPU
		s.Limits.MemoryBytes = uint64(max(p.MemoryBytes, 0))
	}
	if st := a.manager.options.Resources.Update; st != nil {
		limit := st.Applied(a.record.ID)
		if snap != nil {
			limit = snap.Quota // the value before this update's quota step
		}
		switch {
		case limit == resources.UnlimitedDisk:
			s.Limits.UnlimitedDisk = true
		case limit > 0:
			s.Limits.UnlimitedDisk, s.Limits.DiskBytes = false, uint64(limit)
		}
	}
	return s
}

// acceptUpdate is UpdateResources after durable acceptance (§ 17): the
// actor fences one open update per server; a blocked (migrating) server only
// stores the raised quota and schedules the migration retry (D66).
func (a *actor) acceptUpdate(c *store.Command, u *daemonv1.UpdateResources) error {
	for _, o := range a.open("update") {
		if o.ID != c.ID {
			return a.finish(c, "server_busy")
		}
	}
	if a.spec == nil {
		return a.finish(c, "not_found")
	}
	settings := runtime.SupportedNodeSettings(u.GetNodeSettings())
	valid := resources.ValidNodeSettings
	if v := a.manager.options.ValidNodeSettings; v != nil {
		valid = v
	}
	if settings != nil && !valid(settings) {
		return a.finish(c, "validation_failed")
	}
	if !runtime.ValidContainerDefaults(settings) {
		return a.finish(c, "validation_failed")
	}
	next, err := a.mergedSpec(u)
	if err != nil {
		return a.fail(c, err)
	}
	// D48: stored only once the request is validated.
	if settings != nil {
		if apply := a.manager.options.ApplyNodeSettings; apply != nil {
			if err := apply(a.ctx(), settings); err != nil {
				if code := runtime.Code(err); code == "container_access_protected" || code == "network_unavailable" {
					a.manager.options.Logger.Warn("node settings refused", "error_code", code)
				} else {
					return a.fail(c, err)
				}
			}
		} else if err := a.manager.options.Store.SetNodeSettings(a.ctx(), settings); err != nil {
			return err
		}
	}
	b, err := proto.Marshal(u)
	if err != nil {
		return journalError{err}
	}
	c.ResourceUpdate = &store.ResourceUpdate{Request: b, Steps: map[string]*store.StepState{}, Direction: "forward"}
	if st := a.manager.options.Resources.Update; st != nil && st.Blocked(a.record.ID) != "" {
		st.RetryMigration(a.record.ID, resources.DiskLimit(next))
		live, restart := a.fields(a.appliedSpec(false, nil), next, false)
		restart = append(restart, live...)
		return a.finishUpdate(c, nil, restart, "")
	}
	if err = a.commit([]*store.Command{c}, nil); err != nil {
		return err
	}
	return a.runUpdate(c)
}

// update resumes or continues an UpdateResources after a restart (§ 17):
// it follows the journaled direction; forward only within the deadline.
func (a *actor) update(c *store.Command) error {
	if c.ResourceUpdate == nil {
		return a.finish(c, "validation_failed")
	}
	return a.runUpdate(c)
}

func (a *actor) updateRequest(c *store.Command) (*daemonv1.UpdateResources, *daemonv1.ServerSpec, error) {
	var u daemonv1.UpdateResources
	if err := proto.Unmarshal(c.ResourceUpdate.Request, &u); err != nil {
		return nil, nil, runtime.Failure("validation_failed")
	}
	next, err := a.mergedSpec(&u)
	return &u, next, err
}

// runUpdate drives the steps of § 17 with the D72 durability rules.
func (a *actor) runUpdate(c *store.Command) error {
	_, next, err := a.updateRequest(c)
	if err != nil {
		return a.fail(c, err)
	}
	defer a.manager.fenceUpdate(a.record.ID)()
	ru := c.ResourceUpdate
	running := a.running != nil && a.record.State != daemonv1.ServerState_SERVER_STATE_OFFLINE
	if ru.Snapshot == nil {
		// D72: the immutable undo snapshot, read in one pass before the
		// first mutation (the burst included).
		snap, err := a.snapshot(running)
		if err != nil {
			return a.fail(c, err)
		}
		ru.Snapshot = snap
		if err = a.hook("update:snapshot", c); err != nil {
			return err
		}
		if err = a.commit([]*store.Command{c}, nil); err != nil {
			return err
		}
	}
	running = running && ru.Snapshot.Running
	if ru.Direction == "forward" {
		for _, step := range updateSteps {
			st := ru.Steps[step]
			if st != nil && st.Done {
				continue
			}
			if !time.Now().Before(c.ExecutionDeadline) {
				return a.rollback(c, next, running, "resource_update_timeout")
			}
			if st == nil {
				st = &store.StepState{}
				ru.Steps[step] = st
			}
			st.Intent = true
			if err = a.commit([]*store.Command{c}, nil); err != nil {
				return err
			}
			if err = a.hook("update:"+step+":intent", c); err != nil {
				return err
			}
			if err = a.effect(c, step, next, running); err != nil {
				if isCrash(err) {
					return err
				}
				return a.rollback(c, next, running, runtime.Code(err))
			}
			// The effect is applied and not yet journaled (crash tests).
			if err = a.hook("update:"+step+":effect", c); err != nil {
				return err
			}
			st.Done = true
			if err = a.commit([]*store.Command{c}, nil); err != nil {
				return err
			}
			if err = a.hook("update:"+step+":done", c); err != nil {
				return err
			}
		}
		live, restart := a.fields(a.appliedSpec(running, ru.Snapshot), next, running)
		a.updatePlan(next, live)
		return a.finishUpdate(c, live, restart, "")
	}
	return a.rollback(c, next, running, ru.Failure)
}

// snapshot reads every value an update may change (D72).
func (a *actor) snapshot(running bool) (*store.UndoSnapshot, error) {
	s := &store.UndoSnapshot{Running: running}
	if st := a.manager.options.Resources.Update; st != nil {
		s.Quota = st.Applied(a.record.ID)
		s.PolicyQuota, s.PolicyHost = st.Identity(a.record.ID, s.Quota)
	}
	if !running {
		return s, nil
	}
	if up, ok := a.manager.options.Runtime.(runtime.Updater); ok {
		ctx, cancel := context.WithTimeout(a.ctx(), containerWriteTimeout)
		r, err := up.Resources(ctx, a.record.ContainerID)
		cancel()
		if err != nil {
			return nil, runtime.Failure("runtime_failed")
		}
		s.NanoCPUs, s.Memory, s.MemorySwap, s.Cpuset = r.NanoCPUs, r.MemoryBytes, r.MemorySwap, r.Cpuset
	}
	if dir, ok := a.cgroupDir(); ok {
		w, burst, err := resources.Observed(a.manager.options.Resources.Cgroups, dir)
		if err != nil {
			return nil, runtime.Failure("runtime_failed")
		}
		s.Weight, s.BurstUs = w, max(burst, 0)
	}
	return s, nil
}

func (a *actor) cgroupDir() (string, bool) {
	cg := a.manager.options.Resources.Cgroups
	if cg == nil || a.record.ContainerID == "" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(a.ctx(), containerWriteTimeout)
	defer cancel()
	observed, err := a.manager.options.Runtime.Find(ctx, a.record.ID)
	if err != nil || observed == nil || observed.ID != a.record.ContainerID || observed.Pid <= 0 {
		return "", false
	}
	dir, err := cg.Path(observed.Pid, observed.ID)
	return dir, err == nil
}

// effect applies one step (§ 17 table). Every step is idempotent.
func (a *actor) effect(c *store.Command, step string, next *daemonv1.ServerSpec, running bool) error {
	o := a.manager.options.Resources
	snap := c.ResourceUpdate.Snapshot
	newLimit := resources.DiskLimit(next)
	shared := !resources.Dedicated(a.spec) && !resources.Dedicated(next)
	newNano := nanoCPUs(next, !shared)
	newValues := cpuValues(next, !shared, o.burst())
	ctx, cancel := context.WithDeadline(a.ctx(), c.ExecutionDeadline)
	defer cancel()
	switch step {
	case "quota":
		if o.Update == nil || newLimit == snap.Quota {
			return nil
		}
		return o.Update.SetLimit(ctx, a.record.ID, newLimit)
	case "burst_lower":
		// D63: lowering the ceiling clears the burst first.
		if !running || !shared || !ceilingDrops(snap.NanoCPUs, newNano) {
			return nil
		}
		if dir, ok := a.cgroupDir(); ok {
			if _, err := resources.SetBurst(o.Cgroups, dir, 0); err != nil {
				return runtime.Failure("runtime_failed")
			}
		}
		return nil
	case "docker":
		// Audit follow-up of TASK-0032 (F02): a running container's RAM
		// grow is live in every CPU mode; the CPU ceiling only for a shared
		// server whose mode does not change (it waits for the restart).
		if !running {
			return nil
		}
		up, ok := a.manager.options.Runtime.(runtime.Updater)
		if !ok {
			return nil
		}
		r := runtime.Resources{}
		if shared {
			r.NanoCPUs = newNano
		}
		if mem := int64(next.GetLimits().GetMemoryBytes()); mem > snap.Memory { //nolint:gosec // policy bounds memory
			r.MemoryBytes = mem
			// Preserve the running container's extra swap allowance. A
			// desired swap change is applied when the container is recreated.
			r.MemorySwap = snap.MemorySwap
			if r.MemorySwap > 0 {
				r.MemorySwap += mem - snap.Memory
			}
		}
		if (!shared || newNano == snap.NanoCPUs) && r.MemoryBytes == 0 {
			return nil
		}
		if r.NanoCPUs != 0 || r.MemoryBytes != 0 {
			if err := up.Update(ctx, a.record.ContainerID, r, false); err != nil {
				return runtime.Failure("runtime_failed")
			}
		}
		if shared && newNano == 0 && snap.NanoCPUs != 0 {
			// Unlimited CPU (D40): Docker's update cannot clear a ceiling, so
			// cpu.max is set to max in the container's cgroup.
			dir, ok := a.cgroupDir()
			if !ok || resources.SetNoCeiling(o.Cgroups, dir) != nil {
				return runtime.Failure("runtime_failed")
			}
		}
		return nil
	case "cgroup":
		if !running || !shared {
			return nil
		}
		dir, ok := a.cgroupDir()
		if !ok {
			return nil
		}
		unlock := o.Placement.Lock()
		defer unlock()
		if err := resources.SetWeight(o.Cgroups, dir, newValues.Weight); err != nil {
			return runtime.Failure("runtime_failed")
		}
		if _, err := resources.SetBurst(o.Cgroups, dir, newValues.BurstUs); err != nil {
			return runtime.Failure("runtime_failed")
		}
		return nil
	case "verify":
		if o.Update != nil && o.Update.Applied(a.record.ID) != newLimit && newLimit != snap.Quota {
			return runtime.Failure("storage_failed")
		}
		if !running {
			return nil
		}
		// F02: the RAM grow is read back from the runtime.
		if mem := int64(next.GetLimits().GetMemoryBytes()); mem > snap.Memory { //nolint:gosec // policy bounds memory
			if up, ok := a.manager.options.Runtime.(runtime.Updater); ok {
				r, err := up.Resources(ctx, a.record.ContainerID)
				if err != nil || r.MemoryBytes != mem {
					return runtime.Failure("runtime_failed")
				}
			}
		}
		if !shared {
			return nil
		}
		if dir, ok := a.cgroupDir(); ok {
			w, burst, err := resources.Observed(o.Cgroups, dir)
			if err != nil || w != newValues.Weight || (burst >= 0 && burst != newValues.BurstUs) {
				return runtime.Failure("runtime_failed")
			}
		}
		return nil
	}
	return nil
}

// ceilingDrops reports a lower CPU ceiling (0 = no ceiling).
func ceilingDrops(old, next int64) bool {
	return next != 0 && (old == 0 || next < old)
}

// rollback journals direction = rollback with the cursor before the first
// undo (D72), then undoes from the cursor backwards, each step with its own
// undo_done marker; it never returns to forward. A failing undo (three
// attempts) leaves the real values, which AppliedResources reports.
func (a *actor) rollback(c *store.Command, next *daemonv1.ServerSpec, running bool, code string) error {
	ru := c.ResourceUpdate
	if ru.Direction != "rollback" {
		cursor := ""
		for _, step := range updateSteps {
			if st := ru.Steps[step]; st != nil && st.Intent {
				cursor = step
			}
		}
		ru.Direction, ru.Cursor, ru.Failure = "rollback", cursor, code
		if err := a.commit([]*store.Command{c}, nil); err != nil {
			return err
		}
		if err := a.hook("update:rollback", c); err != nil {
			return err
		}
	}
	start := slices.Index(updateSteps, ru.Cursor)
	for i := start; i >= 0; i-- {
		step := updateSteps[i]
		st := ru.Steps[step]
		if st == nil || !st.Intent || st.UndoDone {
			continue
		}
		if err := a.hook("update:undo:"+step, c); err != nil {
			return err
		}
		if err := a.undo(step, ru.Snapshot, next, running); err != nil {
			st.Attempts++
			if err = a.commit([]*store.Command{c}, nil); err != nil {
				return err
			}
			if st.Attempts < undoAttempts {
				i++ // retry this step
				continue
			}
			a.manager.options.Logger.Error("resource update rollback incomplete; the applied values are reported", "server_id", a.record.ID, "step", step)
		}
		st.UndoDone = true
		if err := a.commit([]*store.Command{c}, nil); err != nil {
			return err
		}
	}
	if ru.Failure == "" {
		ru.Failure = "resource_update_timeout"
	}
	// Audit follow-up of TASK-0032 (F01): the failed outcome reports what
	// is in force after the rollback, read back from the runtime and the
	// cgroup and journaled into the running plan, not the old plan.
	a.reconcileRunning(running)
	return a.finishUpdate(c, nil, nil, ru.Failure)
}

// reconcileRunning reads the container's memory, CPU ceiling, weight and
// burst back into the running plan (D73) after a rollback; values that
// cannot be read keep the plan's.
func (a *actor) reconcileRunning(running bool) {
	p := a.running
	if !running || p == nil {
		return
	}
	if up, ok := a.manager.options.Runtime.(runtime.Updater); ok {
		ctx, cancel := context.WithTimeout(a.ctx(), containerWriteTimeout)
		r, err := up.Resources(ctx, a.record.ContainerID)
		cancel()
		if err == nil {
			if r.MemoryBytes > 0 {
				p.MemoryBytes = r.MemoryBytes
			}
			if !p.Dedicated && r.NanoCPUs > 0 {
				p.NanoCPUs = r.NanoCPUs
				p.CPUPercent, p.UnlimitedCPU = uint32(r.NanoCPUs/10000000), false //nolint:gosec // bounded by the policy's CPU limit
			}
		}
	}
	if dir, ok := a.cgroupDir(); ok {
		cg := a.manager.options.Resources.Cgroups
		if w, burst, err := resources.Observed(cg, dir); err == nil {
			p.Weight = w
			if burst >= 0 {
				p.BurstUs = burst
			}
		}
		// Final review X2: the ceiling in force is the cgroup's cpu.max
		// (SetNoCeiling writes it directly; Docker's NanoCPUs can be stale);
		// "max" is a valid value: no ceiling, unlimited CPU.
		if b, err := cg.Read(dir, "cpu.max"); err == nil && !p.Dedicated {
			if m, err := resources.ParseCPUMax(b); err == nil {
				if m.Quota < 0 {
					p.NanoCPUs, p.CPUPercent, p.UnlimitedCPU = 0, 0, true
				} else {
					p.NanoCPUs = m.Quota * 1000000000 / m.Period
					p.CPUPercent, p.UnlimitedCPU = uint32(m.Quota*100/m.Period), false //nolint:gosec // bounded by the cgroup period
				}
			}
		}
	}
	_ = a.manager.options.Store.SetRunningPlan(a.ctx(), a.record.ID, p)
}

// undo restores the snapshot values of one step (cgroup values in D63
// order: weight, then the burst after the ceiling is back).
func (a *actor) undo(step string, snap *store.UndoSnapshot, next *daemonv1.ServerSpec, running bool) error {
	o := a.manager.options.Resources
	ctx, cancel := context.WithTimeout(a.ctx(), 10*time.Second)
	defer cancel()
	switch step {
	case "quota":
		if o.Update == nil || o.Update.Applied(a.record.ID) == snap.Quota {
			return nil
		}
		if err := o.Update.SetLimit(ctx, a.record.ID, snap.Quota); err != nil {
			return err
		}
		o.Update.SetPolicy(a.record.ID, snap.PolicyQuota, snap.PolicyHost)
		return nil
	case "burst_lower", "cgroup":
		if !running {
			return nil
		}
		dir, ok := a.cgroupDir()
		if !ok {
			return nil
		}
		if step == "cgroup" {
			if err := resources.SetWeight(o.Cgroups, dir, snap.Weight); err != nil {
				return err
			}
			// The ceiling may still be the new one: clear the burst; the
			// burst_lower or docker undo restores it with the old ceiling.
			_, err := resources.SetBurst(o.Cgroups, dir, 0)
			return err
		}
		_, err := resources.SetBurst(o.Cgroups, dir, snap.BurstUs)
		return err
	case "docker":
		if !running {
			return nil
		}
		up, ok := a.manager.options.Runtime.(runtime.Updater)
		if !ok {
			return nil
		}
		if err := up.Update(ctx, a.record.ContainerID, runtime.Resources{NanoCPUs: snap.NanoCPUs, MemoryBytes: snap.Memory, MemorySwap: snap.MemorySwap}, false); err != nil {
			return err
		}
		// D63 raise order on undo: the old ceiling is back, then its burst.
		if dir, ok := a.cgroupDir(); ok {
			_, err := resources.SetBurst(o.Cgroups, dir, snap.BurstUs)
			return err
		}
		return nil
	}
	return nil
}

// updatePlan changes the running plan by the live fields (D73).
func (a *actor) updatePlan(next *daemonv1.ServerSpec, live []daemonv1.ResourceField) {
	p := a.running
	if p == nil {
		return
	}
	gen := next.GetGeneration()
	for _, f := range live {
		switch f {
		case daemonv1.ResourceField_RESOURCE_FIELD_CPU:
			values := cpuValues(next, false, a.manager.options.Resources.burst())
			p.CPUPercent, p.UnlimitedCPU, p.NanoCPUs, p.Weight, p.BurstUs, p.CPUGeneration = next.GetLimits().GetCpuPercent(), next.GetLimits().GetUnlimitedCpu(), nanoCPUs(next, false), values.Weight, values.BurstUs, gen
		case daemonv1.ResourceField_RESOURCE_FIELD_MEMORY:
			p.MemoryBytes, p.MemoryGeneration = int64(next.GetLimits().GetMemoryBytes()), gen //nolint:gosec // policy bounds memory
		case daemonv1.ResourceField_RESOURCE_FIELD_DISK:
			p.DiskBytes, p.QuotaGeneration = resources.DiskLimit(next), gen
		}
	}
	_ = a.manager.options.Store.SetRunningPlan(a.ctx(), a.record.ID, p)
}

// finishUpdate ends the command with ResourceUpdateOutcome (also on failure:
// the rollback result in applied).
func (a *actor) finishUpdate(c *store.Command, live, restart []daemonv1.ResourceField, code string) error {
	out := &daemonv1.ResourceUpdateOutcome{AppliedLive: live, OnRestart: restart}
	done(c, code)
	out.Applied = a.applied(a.running).Proto()
	if b, err := proto.Marshal(out); err == nil {
		if c.ResourceUpdate == nil {
			c.ResourceUpdate = &store.ResourceUpdate{}
		}
		c.ResourceUpdate.Outcome = b
	}
	if err := a.hook("before:done", c); err != nil {
		return err
	}
	return a.commit([]*store.Command{c}, nil)
}
