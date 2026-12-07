package server

import (
	"errors"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

// SPEC-0014 D1, D38: crash detection and auto-restart.
const (
	// CrashLockWindow: a crash less than this after the previous one leaves
	// the server offline and crash-locked instead of restarting it.
	CrashLockWindow = 60 * time.Second
	// crashStartPrefix names the daemon's own start after a crash. Like
	// every internal- command it is journaled (so a daemon restart resumes
	// it) and never reported to the panel.
	crashStartPrefix = "internal-start:crash:"
)

// crashPolicy is ServerSpec.crash_policy; unset reads as the defaults
// enabled = true, clean_exit_is_crash = true (node_link.proto).
func crashPolicy(s *daemonv1.ServerSpec) (enabled, cleanExitIsCrash bool) {
	p := s.GetCrashPolicy()
	if p == nil {
		return true, true
	}
	return p.GetEnabled(), p.GetCleanExitIsCrash()
}

// decideCrash records the crash in the server record (journaled with the
// transition's commit) and returns the restart decision: policy_disabled
// without crash_policy.enabled, crash_locked when the previous crash was
// less than CrashLockWindow ago (the persisted time, so the lock survives a
// daemon restart), restarted otherwise.
func (a *actor) decideCrash(reason string, code int32, now time.Time) string {
	enabled, _ := crashPolicy(a.spec)
	decision := activity.DecisionRestarted
	if prev := a.record.Crash; !enabled {
		decision = activity.DecisionPolicyDisabled
	} else if prev != nil && !prev.At.IsZero() && now.Sub(prev.At) < CrashLockWindow {
		decision = activity.DecisionCrashLocked
	}
	a.record.Crash = &store.Crash{At: now, ExitCode: code, OOM: reason == activity.ExitOOMKilled, Decision: decision, Locked: decision == activity.DecisionCrashLocked}
	return decision
}

// crashStart is the journaled start of a restarted crash. It is committed
// with the crash's transition and run by the actor loop only after the
// requests already in its mailbox (runCrashStarts): a stop that raced with
// the crash cancels it before any container exists, so it never
// auto-restarts.
func (a *actor) crashStart(now time.Time) *store.Command {
	startTimeout := time.Duration(a.spec.GetStartupTimeoutSeconds()) * time.Second
	return &store.Command{ID: crashStartPrefix + a.record.ID + "-" + now.UTC().Format("20060102T150405.000000000"), ServerID: a.record.ID, Action: "start", Generation: a.spec.GetGeneration(), Phase: "accepted", ReceivedAt: now, ExecutionDeadline: now.Add(PullBudget + ConfigBudget + startTimeout + ExecutionSlack)}
}

// isCrashStart reports the daemon's own start after a crash.
func isCrashStart(c *store.Command) bool { return strings.HasPrefix(c.ID, crashStartPrefix) }

// runCrashStarts runs the open crash starts once the mailbox is drained.
// The refusals of an accepted start apply to them as well
// (crashStartRefusal). An error while draining keeps the crash start due
// (review N3), so a surviving actor still runs it.
func (a *actor) runCrashStarts() error {
drain:
	for {
		select {
		case req := <-a.mailbox:
			if err := a.accept(req); err != nil {
				a.crashStartDue = true
				return err
			}
		default:
			break drain
		}
	}
	for _, c := range a.open("start") {
		if !isCrashStart(c) || c.Phase != "accepted" {
			continue
		}
		code, err := a.crashStartRefusal()
		if err != nil {
			return err
		}
		if code != "" {
			if err = a.finish(c, code); err != nil {
				return err
			}
			continue
		}
		if err = a.start(c, false); err != nil {
			return err
		}
	}
	return nil
}

// crashStartRefusal is the refusal of a crash start that an accepted
// StartServer would get (review M1): deletion, a transfer (source fence or
// an accepted TransferOut), a restore (durable fence or an open restore),
// an install or reinstall, suspension and a blocked loop-volume migration.
// "" lets it run; an error is a journal failure.
func (a *actor) crashStartRefusal() (string, error) {
	if a.deleting {
		return "server_deleting", nil
	}
	for _, refusal := range []func(string) error{a.transferRefusal, a.restoreRefusal} {
		if err := refusal("start"); err != nil {
			var journal journalError
			if errors.As(err, &journal) {
				return "", err
			}
			return runtime.Code(err), nil
		}
	}
	if len(a.open("restore")) > 0 {
		return "server_restoring", nil
	}
	if a.installing() {
		return "server_installing", nil
	}
	if a.spec.GetSuspended() {
		return "server_suspended", nil
	}
	if st := a.manager.options.Egg.Storage; st != nil {
		// Blocked returns a catalog code, not an error to propagate.
		if blocked := string(st.Blocked(a.record.ID)); blocked != "" {
			return blocked, nil
		}
	}
	return "", nil
}

// clearCrashLock is D37's "a manual start clears crash_locked": every
// StartServer and RestartServer the panel sends.
func (a *actor) clearCrashLock() error {
	if a.record.Crash == nil || !a.record.Crash.Locked {
		return nil
	}
	a.record.Crash.Locked = false
	return a.commit(nil, nil)
}
