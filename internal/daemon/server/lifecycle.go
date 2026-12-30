package server

import (
	"context"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
)

// SPEC-0005 D50 and § Command journal.
const (
	// RestartSlack is the image pull margin of a restart's execution
	// deadline (accepted + stop timeout + startup timeout + 120 s).
	RestartSlack = 120 * time.Second
	// KillExecution bounds a KillServer (SIGKILL, then the exit confirmed
	// within killConfirm).
	KillExecution = 60 * time.Second
	killConfirm   = 12 * time.Second
)

// restart runs RestartServer at acceptance under the D50 matrix: running →
// stop then start; offline → start only; stopping → joins the open stop,
// then starts; starting → server_busy while the start is open, afterwards like
// running; a second restart → server_busy. A server that could not start again,
// because the node does not know its time zone, is not stopped.
func (a *actor) restart(c *store.Command) error {
	for _, o := range a.open("restart") {
		if o.ID != c.ID {
			return a.finish(c, "server_busy")
		}
	}
	if a.volumeFailed {
		return a.finish(c, "volume_failed")
	}
	if a.installing() {
		return a.finish(c, "server_installing")
	}
	// A server can stay in starting after its start is done, for example because
	// its started line never matches.
	if a.record.State == daemonv1.ServerState_SERVER_STATE_STARTING && len(a.open("start")) > 0 {
		return a.finish(c, "server_busy")
	}
	if _, known := a.zone(); !known {
		return a.finish(c, codeZoneUnknown) // it could not start again
	}
	switch a.record.State {
	case daemonv1.ServerState_SERVER_STATE_STARTING, daemonv1.ServerState_SERVER_STATE_RUNNING, daemonv1.ServerState_SERVER_STATE_STOPPING:
		return a.stop(c, false)
	}
	// Offline: the stop part is empty; the start part begins now.
	a.markStopped(c)
	if err := a.commit([]*store.Command{c}, nil); err != nil {
		return err
	}
	return a.restartStart(c)
}

// refuseRestart is the same rule for a restart that was accepted and not looked
// at when the daemon ended. It comes before the state of the server is settled:
// an open restart counts as a stop.
func (a *actor) refuseRestart() error {
	if _, known := a.zone(); known {
		return nil
	}
	for _, c := range a.open("restart") {
		if c.Phase == "accepted" && a.work[c.ID] == nil {
			if err := a.finish(c, codeZoneUnknown); err != nil {
				return err
			}
		}
	}
	return nil
}

// restartResume continues a journaled restart after a crash: the stop part
// with the stop rows of SPEC-0001, the start part with a freshly pulled
// spec when it had not passed stopped yet.
func (a *actor) restartResume(c *store.Command) error {
	if c.StoppedAt.IsZero() {
		if a.spec == nil {
			return a.finish(c, "validation_failed")
		}
		return a.stop(c, true)
	}
	if c.Phase == "stopped" {
		return a.restartStart(c)
	}
	return a.start(c, true)
}

// markStopped journals the durable end of the stop part (with the next
// commit): start_deadline = stopped_at + startup timeout, set once (D65).
func (a *actor) markStopped(c *store.Command) {
	c.StoppedAt = time.Now()
	c.Phase = "stopped"
	if a.spec != nil {
		c.StartDeadline = c.StoppedAt.Add(time.Duration(a.spec.GetStartupTimeoutSeconds()) * time.Second)
	}
	if c.StartDeadline.After(c.ExecutionDeadline) {
		c.StartDeadline = c.ExecutionDeadline
	}
}

// restartStarts begins the start part of every restart whose stop part
// ended in the same transition.
func (a *actor) restartStarts(restarts []*store.Command) error {
	for _, c := range restarts {
		if err := a.restartStart(c); err != nil {
			return err
		}
	}
	return nil
}

// restartStart pulls the spec (always, D31: a restart applies every change
// of the generation it was queued with or later) and runs the start phases.
func (a *actor) restartStart(c *store.Command) error {
	if c.Phase == "done" {
		return nil
	}
	if a.deleting {
		return a.finish(c, "server_deleting")
	}
	if err := a.pullSpec(c.Generation); err != nil {
		return a.fail(c, err)
	}
	if a.spec.GetSuspended() {
		return a.finish(c, "server_suspended")
	}
	if st := a.manager.options.Egg.Storage; st != nil {
		if code := st.Blocked(a.record.ID); code != "" {
			return a.finish(c, string(code))
		}
	}
	return a.start(c, false)
}

// pullSpec reads the spec from the panel even when the held one is current. After
// a restore of the panel its answer counts whatever the generation: the held one,
// and those of the commands from before, are numbers that it gives again.
func (a *actor) pullSpec(generation uint64) error {
	restores, stale := a.manager.options.Store.Restores(), a.specStale()
	ctx, cancel := context.WithTimeout(a.ctx(), 2*time.Second)
	defer cancel()
	s, err := a.manager.options.GetSpec(ctx, a.record.ID)
	if err != nil {
		return err
	}
	if err = a.manager.options.Policy.ValidateNew(s, a.spec); err != nil {
		return err
	}
	if s.GetServerId() != a.record.ID || s.GetGeneration() < generation && !stale {
		return runtime.Failure("validation_failed")
	}
	b, err := proto.Marshal(s)
	if err != nil {
		return err
	}
	if stale {
		for _, c := range a.pending {
			c.Generation = min(c.Generation, s.GetGeneration())
		}
		if a.manager.options.TakeNextDenylist != nil {
			a.manager.options.TakeNextDenylist(a.record.ID)
		}
	}
	a.spec = s
	a.record.Adopt(b, restores)
	a.adopted()
	return nil
}

// kill runs KillServer (D31): SIGKILL without the stop method, bypassing
// the stop and restart rules; it succeeds at offline and every waiting
// start, stop and restart fails start_canceled.
func (a *actor) kill(c *store.Command, resume bool) error {
	observed, err := a.observe()
	if err != nil {
		return err
	}
	var changed []*store.Command
	// Starts and restarts before their container exists are canceled now.
	for _, s := range a.open("start") {
		if prePhases[s.Phase] {
			a.cancelWork(s.ID)
			_ = a.finishStartCleanup(s)
			done(s, "start_canceled")
			changed = append(changed, s)
		}
	}
	if observed == nil || !observed.Running {
		for _, s := range append(a.open("stop"), a.open("start")...) {
			done(s, "start_canceled")
			changed = append(changed, s)
		}
		done(c, "")
		changed = append(changed, c)
		var event *daemonv1.ServerStateChanged
		if a.record.State != daemonv1.ServerState_SERVER_STATE_OFFLINE && a.record.State != daemonv1.ServerState_SERVER_STATE_UNSPECIFIED {
			event = a.event(daemonv1.ServerState_SERVER_STATE_OFFLINE, nil)
			if event != nil {
				reason := daemonv1.ExitReason_EXIT_REASON_KILLED
				event.ExitReason = &reason
			}
		}
		if err = a.commit(changed, event); err != nil {
			return err
		}
		a.clearEgress()
		return a.kickStarts()
	}
	c.ContainerID = observed.ID
	if err = a.hook("before:applying_kill", c); err != nil {
		return err
	}
	c.Phase = "applying_kill"
	if err = a.commit(append(changed, c), nil); err != nil {
		return err
	}
	if a.attachment == nil {
		// The exit is observed through the monitor's Wait.
		if err = a.attachExisting(observed); err != nil {
			return err
		}
	}
	if a.killIssued && !resume {
		return nil
	}
	a.killIssued = true
	a.killConfirmDeadline = time.Now().Add(killConfirm)
	id := observed.ID
	a.manager.wg.Go(func() {
		ctx, cancel := context.WithTimeout(a.ctx(), 10*time.Second)
		defer cancel()
		err := a.manager.options.Runtime.Kill(ctx, id)
		select {
		case a.killDone <- exitEvent{id: id, err: err}:
		case <-a.ctx().Done():
		}
	})
	return nil
}

// finishStartCleanup releases what a canceled pre-container start held
// (staging, its admission).
func (a *actor) finishStartCleanup(c *store.Command) error {
	if a.startFresh[c.ID] {
		a.manager.options.Admission.Release(a.record.ID)
	}
	delete(a.startFresh, c.ID)
	a.unhold("staging:" + c.ID)
	return nil
}

// stopSuspended stops a running server whose pulled spec is suspended
// (D30) through a journaled internal stop with the stop method and kill
// deadline; an offline or stopping server is left alone.
func (a *actor) stopSuspended() error {
	if a.spec == nil || !a.spec.GetSuspended() {
		return nil
	}
	if a.record.State != daemonv1.ServerState_SERVER_STATE_RUNNING && a.record.State != daemonv1.ServerState_SERVER_STATE_STARTING {
		return nil
	}
	if len(a.open("stop")) > 0 {
		return nil
	}
	stop := &store.Command{ID: "internal-stop:suspended:" + a.record.ID + "-" + time.Now().UTC().Format("20060102T150405.000000000"), ServerID: a.record.ID, Action: "stop", Phase: "accepted", ReceivedAt: time.Now(), ExecutionDeadline: time.Now().Add(time.Duration(a.spec.GetStopTimeoutSeconds())*time.Second + stopGrace)}
	if err := a.commit([]*store.Command{stop}, nil); err != nil {
		return err
	}
	a.pending = append(a.pending, stop)
	return a.stop(stop, false)
}
