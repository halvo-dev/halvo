package server

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
)

// ResourceOptions are the SPEC-0004 CPU, cgroup and running-plan
// dependencies of the manager. A nil member skips that step (M1 tests).
type ResourceOptions struct {
	Placement *Placement
	Cgroups   resources.Cgroups
	// Burst is --cpu-burst (D13) or the value of the panel (SPEC-0017 D9),
	// read whenever CPU values are written; nil is false.
	Burst func() bool
	// Disk reports the limit in force and the migration phase of a server
	// for AppliedResources (internal/daemon/datadir); nil reports the spec.
	Disk func(id string) (limit int64, mode daemonv1.DiskQuotaMode, phase daemonv1.MigrationPhase)
	// RepairPending is D61's quota_repair_pending of a server.
	RepairPending func(id string) bool
	// Started is called after a successful start (the migration moves from
	// awaiting_start to removing_image, § Command journal).
	Started func(id string)
	// Update is the disk side of UpdateResources (§ 17).
	Update UpdateStorage
	// IOWeight reports the start-time probe of SPEC-0014 D49 (BFQ or
	// iocost on the data device); nil is unsupported, so io_weight is
	// ignored and reported unsupported.
	IOWeight func() bool
}

// cpuValues are the cgroup values of a spec (D13, D14, D40, D67).
func cpuValues(s *daemonv1.ServerSpec, dedicated, burst bool) resources.CPUValues {
	v := resources.CPUValues{Weight: resources.Weight(s.GetLimits().GetCpuPercent())}
	if burst && !dedicated && !s.GetLimits().GetUnlimitedCpu() {
		v.BurstUs = resources.QuotaUs(s.GetLimits().GetCpuPercent())
	}
	return v
}

// place computes the cpuset of a new server container under the placement
// lock (the caller holds it): the dedicated CPUs after narrowing the shared
// containers, or the shared pool. It also returns the pool size for the
// planner.
func (a *actor) place(ctx context.Context) (cpuset string, dedicated bool, pool uint32, err error) {
	p := a.manager.options.Resources.Placement
	if resources.Dedicated(a.spec) {
		cpus := a.spec.GetCpu().GetDedicatedCpus()
		set, err := p.DedicatedLocked(ctx, a.record.ID, cpus)
		return set, true, uint32(len(cpus)), err //nolint:gosec // policy bounds the cpuset to 512
	}
	if p == nil {
		return "", false, 0, nil
	}
	set, n, err := p.SharedLocked(ctx, a.record.ID)
	return set, false, uint32(n), err //nolint:gosec // ≤ 4096 logical CPUs
}

// applyStart is the waiting_ready step of § Command journal: the cgroup
// apply of § 7.2 (weight, then burst, each read back) and the running plan
// bound to the container identity (D73). It is idempotent on resume.
func (a *actor) applyStart(c *store.Command, observed *runtime.Container) error {
	o := a.manager.options.Resources
	dedicated := resources.Dedicated(a.spec)
	values := cpuValues(a.spec, dedicated, o.burst())
	burst := resources.BurstDisabled
	if o.Cgroups != nil && observed.Pid > 0 {
		dir, err := o.Cgroups.Path(observed.Pid, observed.ID)
		if err != nil {
			return runtime.Failure("runtime_failed")
		}
		if burst, err = resources.ApplyCPU(o.Cgroups, dir, values); err != nil {
			return runtime.Failure("runtime_failed")
		}
		if err = a.hook("after:cgroup", c); err != nil {
			return err
		}
	}
	a.burst = burst
	limit := resources.DiskLimit(a.spec)
	plan := &store.RunningPlan{ContainerID: observed.ID, StartedAt: observed.StartedAt, Generation: a.spec.GetGeneration(), Dedicated: dedicated, Cpuset: observed.Cpuset,
		DedicatedSet: append([]uint32{}, a.spec.GetCpu().GetDedicatedCpus()...), NanoCPUs: nanoCPUs(a.spec, dedicated), CPUPercent: a.spec.GetLimits().GetCpuPercent(),
		UnlimitedCPU: a.spec.GetLimits().GetUnlimitedCpu(), Weight: values.Weight, BurstUs: values.BurstUs, MemoryBytes: int64(a.spec.GetLimits().GetMemoryBytes()), //nolint:gosec // policy bounds memory
		DiskBytes: limit, QuotaGeneration: a.spec.GetGeneration(), CPUGeneration: a.spec.GetGeneration(), MemoryGeneration: a.spec.GetGeneration(),
		SkippedMounts: a.record.SkippedMounts}
	if err := a.manager.options.Store.SetRunningPlan(a.ctx(), a.record.ID, plan); err != nil {
		return journalError{err}
	}
	a.running = plan
	c.StartOutcome = a.startOutcome(plan)
	return nil
}

func nanoCPUs(s *daemonv1.ServerSpec, dedicated bool) int64 {
	if dedicated || s.GetLimits().GetUnlimitedCpu() {
		return 0
	}
	return int64(s.GetLimits().GetCpuPercent()) * 10000000
}

// startOutcome is D24 for the command result (marshaled for the journal).
func (a *actor) startOutcome(plan *store.RunningPlan) []byte {
	argv, truncated := resources.EffectiveArgv(a.argv, resources.HiddenValues(a.spec))
	out := &daemonv1.StartOutcome{EffectiveArgv: argv, ArgvTruncated: truncated, Applied: a.applied(plan).Proto()}
	// SPEC-0005 D60, D70: the binding set this container published.
	out.AppliedPortSet = &daemonv1.PortSetRef{Generation: a.spec.GetGeneration(), Sha256: PortSetHash(a.record.Ports)}
	if a.plan != nil {
		out.Jvm = resources.JVMPlan(*a.plan, a.spec.GetJvm().GetJavaMajor())
	}
	if cpus, err := resources.ParseCPUList(plan.Cpuset); err == nil {
		out.Cpuset = cpus
	}
	// SPEC-0011 D19: the mounts this start skipped.
	out.SkippedMounts = skippedMounts(plan.SkippedMounts)
	b, err := proto.Marshal(out)
	if err != nil {
		return nil
	}
	return b
}

// applied is AppliedResources of this server (D74): the running plan when a
// container runs, the storage facts always.
func (a *actor) applied(plan *store.RunningPlan) resources.Applied {
	out := resources.Applied{ServerID: a.record.ID, QuotaMode: daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_MEASURED, UpdateOpen: len(a.open("update")) > 0}
	if a.spec != nil {
		out.DiskBytes = resources.DiskLimit(a.spec)
		out.QuotaGeneration = a.spec.GetGeneration()
		out.Dedicated = resources.Dedicated(a.spec)
	}
	fromStorage := false
	if st := a.manager.options.Resources.Update; st != nil {
		if limit := st.Applied(a.record.ID); limit != 0 {
			out.DiskBytes, fromStorage = limit, true
		}
	}
	if d := a.manager.options.Resources.Disk; d != nil {
		limit, mode, phase := d(a.record.ID)
		if limit != 0 {
			out.DiskBytes, fromStorage = limit, true
		}
		out.QuotaMode, out.MigrationPhase = mode, phase
	}
	if plan != nil {
		out.Running = true
		out.Generation, out.ContainerID, out.StartedAt, out.Dedicated = plan.Generation, plan.ContainerID, plan.StartedAt, plan.Dedicated
		out.MemoryBytes, out.CPUPercent, out.UnlimitedCPU = uint64(max(plan.MemoryBytes, 0)), plan.CPUPercent, plan.UnlimitedCPU
		if cpus, err := resources.ParseCPUList(plan.Cpuset); err == nil {
			out.Cpuset = cpus
		}
		out.QuotaGeneration, out.CPUGeneration, out.MemoryGeneration = plan.QuotaGeneration, plan.CPUGeneration, plan.MemoryGeneration
		// F01: the disk limit in force comes from storage (kernel/policy)
		// when it is known; the plan's value is only a fallback.
		if plan.DiskBytes != 0 && !fromStorage {
			out.DiskBytes = plan.DiskBytes
		}
	}
	return out
}

// exitReason is D19 for a transition to offline after a process exit.
func (a *actor) exitReason(code int32) daemonv1.ExitReason {
	if a.guardFailed {
		return daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED
	}
	if len(a.open("kill")) > 0 {
		return daemonv1.ExitReason_EXIT_REASON_KILLED
	}
	for _, c := range a.open("stop") {
		switch {
		case strings.HasPrefix(c.ID, diskPrefix):
			return daemonv1.ExitReason_EXIT_REASON_DISK_QUOTA_EXCEEDED
		case strings.HasPrefix(c.ID, reservePrefix):
			return daemonv1.ExitReason_EXIT_REASON_DISK_RESERVE_REACHED
		case strings.HasPrefix(c.ID, networkPrefix):
			return daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED
		case strings.HasPrefix(c.ID, portPrefix):
			return daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT
		}
	}
	if len(a.open("stop")) > 0 {
		if a.killIssued {
			return daemonv1.ExitReason_EXIT_REASON_KILLED
		}
		return daemonv1.ExitReason_EXIT_REASON_STOPPED
	}
	if a.oomKilled(code) {
		return daemonv1.ExitReason_EXIT_REASON_OOM_KILLED
	}
	return daemonv1.ExitReason_EXIT_REASON_EXITED
}

// crashReason is the server:crashed exit_reason of a process exit the
// daemon did not cause (SPEC-0008 D5, D-LIFE-09), or "" when the server was
// not up before the exit or a stop, restart, kill or delete was open. It is decided, like
// exitReason, before those commands are finished. A SIGKILL from outside
// (137 without an OOM) is "killed"; Docker's own failures to run the
// command (125-127) are "runtime_error".
//
// SPEC-0014 D38: every stop a Halvo component initiates or forwards is a
// journaled stop command (power stop, kill, restart, schedules through the
// panel's commands, disk quota and reserve, suspension, transfer, update and
// reinstall through their internal stops, deletion); the daemon's own
// shutdown never stops a server. A clean exit (code 0) is a crash only with
// crash_policy.clean_exit_is_crash.
func (a *actor) crashReason(up bool, reason daemonv1.ExitReason, code int32) string {
	if !up || len(a.open("stop")) > 0 || len(a.open("kill")) > 0 || len(a.open("delete")) > 0 {
		return ""
	}
	switch reason {
	case daemonv1.ExitReason_EXIT_REASON_OOM_KILLED:
		return activity.ExitOOMKilled
	case daemonv1.ExitReason_EXIT_REASON_EXITED:
		switch {
		case code == 137:
			return activity.ExitKilled
		case code >= 125 && code <= 127:
			return activity.ExitRuntimeError
		case code == 0:
			if !crashPolicy(a.spec).cleanExitIsCrash {
				return ""
			}
		}
		return activity.ExitExited
	}
	return ""
}

// crashEvent builds server:crashed for the offline transition it is
// journaled with: exit code, reason, the number of buffered console lines
// (never their text, D39, D54, D60) and the restart decision (SPEC-0014
// D63). Nil when no crash.
func (a *actor) crashEvent(reason string, code int32, decision string) *daemonv1.ActivityEvent {
	if reason == "" {
		return nil
	}
	return a.manager.options.Activity.CrashEvent(a.record.ID, code, reason, a.pipeline.BufferedLines(), decision)
}

// oomKilled: an oom_kill increase recorded for this container start and a
// SIGKILL exit, or Docker's OOMKilled (covers an OOM while the daemon was
// down, D19).
func (a *actor) oomKilled(code int32) bool {
	ctx, cancel := context.WithTimeout(a.ctx(), 2*time.Second)
	defer cancel()
	if observed, err := a.manager.options.Runtime.Find(ctx, a.record.ID); err == nil && observed != nil && observed.ID == a.record.ContainerID && observed.OOMKilled {
		return true
	}
	if code != 137 {
		return false
	}
	seen, err := a.manager.options.Store.OOMObserved(ctx, a.record.ID, a.record.ContainerID, a.record.StartedAt)
	return err == nil && seen
}

// dropRunning drops the running plan when the container stopped (D73).
func (a *actor) dropRunning() {
	a.running = nil
	_ = a.manager.options.Store.SetRunningPlan(a.ctx(), a.record.ID, nil)
}

func isCrash(err error) bool { return errors.Is(err, ErrCrash) }

// resumeArgv recomputes the plan and rendered argv of a running container
// after a restart (for its StartOutcome), without placing it again.
func (a *actor) resumeArgv(observed *runtime.Container) {
	facts := a.facts()
	if cpus, err := resources.ParseCPUList(observed.Cpuset); err == nil && len(cpus) > 0 && !resources.Dedicated(a.spec) {
		facts.PoolCPUs = uint32(len(cpus)) //nolint:gosec // ≤ 4096
	}
	plan, err := resources.Compute(a.spec, facts)
	if err != nil {
		return
	}
	gateway := ""
	if n := a.manager.options.Egg.Network; n != nil {
		if g, err := n.Gateway(); err == nil {
			gateway = g.String()
		}
	}
	if argv, err := renderStartup(a.spec, gateway, plan); err == nil {
		a.plan, a.argv = &plan, argv
	}
}

// InternalStop stops a running server with its stop method and kill
// deadline through a journaled internal stop command (the measurement's
// internal-stop:disk:<scan>, the reserve monitor's internal-stop:reserve:,
// the migration's internal-stop:migration:). The stops of the measurement, of
// the reserve monitor and for a port are safety stops. A stopped server is a
// no-op.
func (m *Manager) InternalStop(ctx context.Context, id, prefix string) error {
	m.mu.Lock()
	a := m.actors[id]
	if a != nil {
		a.references++
	}
	m.mu.Unlock()
	if a == nil {
		return nil
	}
	defer m.releaseActor(a)
	return a.call(ctx, func() error {
		if prefix == diskPrefix || prefix == reservePrefix || prefix == portPrefix {
			return a.safetyStop(prefix)
		}
		if a.spec == nil || a.record.State == daemonv1.ServerState_SERVER_STATE_OFFLINE || a.record.State == daemonv1.ServerState_SERVER_STATE_STOPPING {
			return nil
		}
		return a.internalStop(prefix, time.Duration(a.spec.GetStopTimeoutSeconds())*time.Second)
	})
}

const (
	diskPrefix    = "internal-stop:disk:"
	reservePrefix = "internal-stop:reserve:"
	// safetyStopTimeout bounds how long a server may take to end after a stop
	// the daemon orders to protect the node (SPEC-0004 D5). The stop timeout of
	// an egg can be 600 s, and until its end the server goes on writing.
	safetyStopTimeout = 30 * time.Second
)

// safetyStop stops the server for the disk quota, the disk reserve or the
// network guard: with its stop method, but it is killed after 30 s at the
// latest. A stop that is already running and may take longer ends then, too.
func (a *actor) safetyStop(prefix string) error { return a.stopWithin(prefix, safetyStopTimeout) }

func (a *actor) stopWithin(prefix string, limit time.Duration) error {
	if a.spec == nil || a.record.State == daemonv1.ServerState_SERVER_STATE_OFFLINE {
		return nil
	}
	timeout := min(time.Duration(a.spec.GetStopTimeoutSeconds())*time.Second, limit)
	if a.record.State != daemonv1.ServerState_SERVER_STATE_STOPPING {
		return a.internalStop(prefix, timeout)
	}
	latest := time.Now().Add(timeout)
	var changed []*store.Command
	for _, c := range a.open("stop") {
		if c.KillDeadline.After(latest) {
			c.KillDeadline = latest
			changed = append(changed, c)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	return a.commit(changed, nil)
}

// internalStop journals a stop the daemon orders and begins it. timeout is the
// time until the kill.
func (a *actor) internalStop(prefix string, timeout time.Duration) error {
	now := time.Now()
	stop := &store.Command{ID: prefix + a.record.ID + "-" + now.UTC().Format("20060102T150405.000000000"), ServerID: a.record.ID, Action: "stop", Phase: "accepted", ReceivedAt: now, KillDeadline: now.Add(timeout), ExecutionDeadline: now.Add(timeout + stopGrace)}
	if err := a.commit([]*store.Command{stop}, nil); err != nil {
		return err
	}
	a.pending = append(a.pending, stop)
	return a.stop(stop, false)
}

// Running lists the servers with a running container (measurement and
// reserve monitor). A stopping server is one of them: it can still write.
func (m *Manager) Running() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for id, a := range m.actors {
		a.inputMu.Lock()
		state := a.inputState
		a.inputMu.Unlock()
		if isUp(state) {
			out = append(out, id)
		}
	}
	return out
}

// MigrationServer adapts the manager for the loop-volume migration job.
type MigrationServer struct{ M *Manager }

// Stop stops the server with internal-stop:migration:<id>.
func (s MigrationServer) Stop(ctx context.Context, id string) error {
	return s.M.InternalStop(ctx, id, "internal-stop:migration:")
}

// Running reports a running container.
func (s MigrationServer) Running(id string) bool {
	return slices.Contains(s.M.Running(), id)
}

// StopTimeout is the server's stop timeout (30 s without a spec).
func (s MigrationServer) StopTimeout(id string) time.Duration {
	servers, err := s.M.options.Store.Servers(context.Background())
	if err == nil {
		for _, srv := range servers {
			if srv.ID == id && len(srv.Spec) > 0 {
				if spec, e := srv.ServerSpec(); e == nil {
					return time.Duration(spec.GetStopTimeoutSeconds()) * time.Second
				}
			}
		}
	}
	return 30 * time.Second
}
