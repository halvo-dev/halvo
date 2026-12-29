package server

import (
	"slices"
	"sort"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/resources"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// SPEC-0014 D37: ServerRuntimeReport, the runtime state of every known
// server, sent after every connect and on every change (samples, not
// sequenced). The actor rebuilds its report after each event and the
// manager keeps the latest one per server.

var restartDecisions = map[string]daemonv1.RestartDecision{
	activity.DecisionRestarted:      daemonv1.RestartDecision_RESTART_DECISION_RESTARTED,
	activity.DecisionCrashLocked:    daemonv1.RestartDecision_RESTART_DECISION_CRASH_LOCKED,
	activity.DecisionPolicyDisabled: daemonv1.RestartDecision_RESTART_DECISION_POLICY_DISABLED,
}

// ioWeightSupported is the node's probe result (D49); nil options mean
// unsupported.
func (a *actor) ioWeightSupported() bool {
	f := a.manager.options.Resources.IOWeight
	return f != nil && f()
}

// ioWeight is the weight a new container gets: the spec's (0 reads as
// 500) on a supporting node, none otherwise.
func (a *actor) ioWeight() uint32 {
	if !a.ioWeightSupported() {
		return 0
	}
	return resources.EffectiveIOWeight(a.spec.GetIoWeight())
}

// ioWeightState is applied when the current container was created with the
// spec's weight, pending when it changed since (or no container exists
// yet), unsupported on a node without BFQ or iocost (D23, D49).
func (a *actor) ioWeightState() daemonv1.IoWeightState {
	if !a.ioWeightSupported() {
		return daemonv1.IoWeightState_IO_WEIGHT_STATE_UNSUPPORTED
	}
	if a.record.ContainerID != "" && a.record.IOWeight == a.ioWeight() {
		return daemonv1.IoWeightState_IO_WEIGHT_STATE_APPLIED
	}
	return daemonv1.IoWeightState_IO_WEIGHT_STATE_PENDING
}

// runtimeReport is the server's report; nil for a server without a spec
// (a labeled container the daemon does not know, or a transfer target
// before its commit). Fields 3–6 describe the last crash only. The skipped
// mounts are those of the last container, also of one that a crash or a reboot
// of the host made the daemon start by itself (TASK-0677).
func (a *actor) runtimeReport() *daemonv1.ServerRuntimeReport {
	if a.spec == nil || len(a.record.Spec) == 0 {
		return nil
	}
	r := &daemonv1.ServerRuntimeReport{ServerId: a.record.ID, ConsoleDetached: a.detached, IoWeightState: a.ioWeightState(), PendingStart: a.pendingStart(),
		SkippedMounts: skippedMounts(a.record.SkippedMounts)}
	if c := a.record.Crash; c != nil {
		r.CrashLocked = c.Locked
		if !c.At.IsZero() {
			r.LastCrashAt = timestamppb.New(c.At)
		}
		r.LastExitCode, r.LastOom, r.RestartDecision = c.ExitCode, c.OOM, restartDecisions[c.Decision]
	}
	return r
}

// pendingStart is the start the daemon is going to make by itself, nil without
// one (TASK-0653). It is offered until the process runs: a stop cancels it
// until then. The time is only set when it is fixed, never the next look at
// the firewall or the panel, which comes every second.
func (a *actor) pendingStart() *daemonv1.PendingStart {
	if a.record.State != daemonv1.ServerState_SERVER_STATE_OFFLINE {
		return nil
	}
	var reason daemonv1.PendingStartReason
	var at time.Time
	switch {
	case a.record.StartAfterBoot:
		reason, at = daemonv1.PendingStartReason_PENDING_START_REASON_HOST_RESTART, a.boot.slot
	case slices.ContainsFunc(a.open("start"), isCrashStart):
		reason, at = daemonv1.PendingStartReason_PENDING_START_REASON_CRASH_BACKOFF, a.crashStartAt
	default:
		return nil
	}
	p := &daemonv1.PendingStart{Reason: reason}
	if !at.IsZero() {
		p.NextAttemptAt = timestamppb.New(at)
	}
	return p
}

// publishRuntime stores the actor's current report and signals a change.
func (a *actor) publishRuntime() {
	a.manager.setRuntime(a.record.ID, a.runtimeReport(), a.known())
}

// known reports whether the daemon knows this server: it holds its spec or
// an open command. A labeled container of any other server is an orphan
// (SPEC-0014 D2).
func (a *actor) known() bool {
	if a.spec != nil || len(a.record.Spec) > 0 {
		return true
	}
	for _, c := range a.pending {
		if c.Phase != "done" {
			return true
		}
	}
	return false
}

func (m *Manager) setRuntime(id string, r *daemonv1.ServerRuntimeReport, known bool) {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	if known {
		m.known[id] = true
	} else {
		delete(m.known, id)
	}
	old, had := m.runtime[id]
	if r == nil {
		if had {
			delete(m.runtime, id)
			delete(m.runtimeDirty, id)
		}
		return
	}
	if had && proto.Equal(old, r) {
		return
	}
	m.runtime[id] = r
	m.runtimeDirty[id] = true
	select {
	case m.runtimeChanged <- struct{}{}:
	default:
	}
}

// ServerRuntime returns the reports of every known server (all, after a
// connect) or of those changed since the last call, ordered by server ID.
func (m *Manager) ServerRuntime(all bool) []*daemonv1.ServerRuntimeReport {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	out := make([]*daemonv1.ServerRuntimeReport, 0, len(m.runtimeDirty))
	for id, r := range m.runtime {
		if all || m.runtimeDirty[id] {
			out = append(out, proto.Clone(r).(*daemonv1.ServerRuntimeReport))
		}
	}
	clear(m.runtimeDirty)
	sort.Slice(out, func(i, j int) bool { return out[i].GetServerId() < out[j].GetServerId() })
	return out
}

// ServerRuntimeChanged receives after a report changed.
func (m *Manager) ServerRuntimeChanged() <-chan struct{} { return m.runtimeChanged }
