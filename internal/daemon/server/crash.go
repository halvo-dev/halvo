package server

import (
	"errors"
	"slices"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/egg/configfile"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/backoff"
)

// SPEC-0014 D1, D38: crash detection and auto-restart.
const (
	// CrashLockWindow is the lock window without crash_policy.lock_seconds: a
	// crash less than this after the previous one leaves the server offline
	// and crash-locked instead of restarting it.
	CrashLockWindow = 60 * time.Second
	// SPEC-0017 D2, D2.3: the bounds of crash_policy, and the restart backoff
	// of lock_seconds 0, which never locks, and of every other window below
	// CrashLockWindow: it doubles up to its maximum and starts over after
	// crashBackoffReset without a crash.
	maxCrashLock       = time.Hour
	defaultExcerpt     = 2
	maxExcerptLines    = ws.ServerCrashReportLinesMaxItems
	maxExcerptLine     = ws.ServerCrashReportLinesMaxBytes
	maxExcerptBytes    = 8 << 10
	crashBackoffMin    = time.Second
	crashBackoffMax    = time.Minute
	crashBackoffReset  = 10 * time.Minute
	crashOutputTimeout = 500 * time.Millisecond
	// crashStartPrefix names the daemon's own start after a crash. Like
	// every internal- command it is journaled (so a daemon restart resumes
	// it) and never reported to the panel.
	crashStartPrefix = "internal-start:crash:"
)

// policy is the effective crash policy the panel sends.
type policy struct {
	enabled, cleanExitIsCrash bool
	lock                      time.Duration // 0: always restart
	excerpt                   int
}

// crashPolicy is ServerSpec.crash_policy; unset reads as the defaults
// enabled = true, clean_exit_is_crash = true, lock_seconds = 60 and
// excerpt_lines = 2 (node_link.proto). A value beyond the contract's bound
// counts as the bound.
func crashPolicy(s *daemonv1.ServerSpec) policy {
	out := policy{enabled: true, cleanExitIsCrash: true, lock: CrashLockWindow, excerpt: defaultExcerpt}
	p := s.GetCrashPolicy()
	if p == nil {
		return out
	}
	out.enabled, out.cleanExitIsCrash = p.GetEnabled(), p.GetCleanExitIsCrash()
	if p.LockSeconds != nil {
		out.lock = min(time.Duration(p.GetLockSeconds())*time.Second, maxCrashLock)
	}
	if p.ExcerptLines != nil {
		out.excerpt = int(min(p.GetExcerptLines(), maxExcerptLines))
	}
	return out
}

// decideCrash records the crash in the server record (journaled with the
// transition's commit) and returns the restart decision: policy_disabled
// without crash_policy.enabled, crash_locked when the previous crash was
// less than the lock window ago (the persisted time, so the lock survives a
// daemon restart), restarted otherwise. With a window below CrashLockWindow
// the restart waits for a backoff, which does not count as part of the window:
// a window of 1 s could never lock otherwise.
//
// A window of 0 never locks. When the clock is behind the previous crash, the
// time since then is unknown and the crash does not lock: one restart too many
// is better than a server that stays down for no reason, and the next crash is
// measured from this one.
func (a *actor) decideCrash(reason string, code int32, now time.Time) string {
	p, prev := crashPolicy(a.spec), a.record.Crash
	next := &store.Crash{At: now, ExitCode: code, OOM: reason == activity.ExitOOMKilled, Decision: activity.DecisionRestarted, Latest: true, Excerpt: crashExcerpt(a.pipeline.Tail(p.excerpt))}
	switch {
	case !p.enabled:
		next.Decision = activity.DecisionPolicyDisabled
	case p.lock > 0 && prev != nil && !prev.At.IsZero() && !now.Before(prev.At) && now.Sub(prev.At)-a.crashPause() < p.lock:
		next.Decision, next.Locked = activity.DecisionCrashLocked, true
	case p.lock < CrashLockWindow:
		next.Backoff = crashBackoff(prev, now)
	}
	a.record.Crash = next
	return next.Decision
}

// crashBackoff is the wait before the restart of a crash at now when prev is
// the crash before it.
func crashBackoff(prev *store.Crash, now time.Time) time.Duration {
	if prev == nil || prev.Backoff == 0 || now.Sub(prev.At) >= crashBackoffReset {
		return crashBackoffMin
	}
	return backoff.Grow(prev.Backoff, crashBackoffMin, crashBackoffMax)
}

// crashPause is the part of the last crash's backoff that passed before the
// server started again.
func (a *actor) crashPause() time.Duration {
	c := a.record.Crash
	return min(max(a.record.StartedAt.Sub(c.At), 0), c.Backoff)
}

// crashDelay is how long the restart of the last crash still waits. The
// stored time bounds it, so a changed clock never makes it longer.
func (a *actor) crashDelay(now time.Time) time.Duration {
	c := a.record.Crash
	if c == nil {
		return 0
	}
	return min(max(c.At.Add(c.Backoff).Sub(now), 0), c.Backoff)
}

// crashExcerpt bounds the console lines kept with a crash: each line is cut
// at 1 KiB, and the oldest ones go until 8 KiB remain. Sign-in codes are
// masked.
func crashExcerpt(lines []string) []string {
	out, total := make([]string, 0, len(lines)), 0
	for _, line := range slices.Backward(lines) {
		line = console.MaskCodes(line) // the record is stored
		if len(line) > maxExcerptLine {
			// The backlog is valid UTF-8, so only the cut can split a rune.
			line = strings.Clone(strings.ToValidUTF8(line[:maxExcerptLine], ""))
		}
		if total += len(line); total > maxExcerptBytes {
			break
		}
		out = append(out, line)
	}
	slices.Reverse(out)
	return out
}

// crashReport is the console message of the last crash, or nil when another
// exit followed it.
func (a *actor) crashReport() *ws.ServerCrashReport {
	c := a.record.Crash
	if c == nil || !c.Latest {
		return nil
	}
	m := &ws.ServerCrashReport{CrashedAt: c.At.UTC().Format(time.RFC3339Nano), ExitCode: int64(c.ExitCode), Reason: ws.ServerCrashReportReasonExited, RestartDecision: ws.ServerCrashReportRestartDecision(c.Decision), Lines: c.Excerpt}
	if c.OOM {
		m.Reason = ws.ServerCrashReportReasonOutOfMemory
	}
	return m
}

// forgetCrashReport drops the excerpt: another exit or a reinstall followed
// the crash. The crash itself stays, for the lock and the runtime report. The
// caller commits the record.
func (a *actor) forgetCrashReport() {
	if c := a.record.Crash; c != nil && c.Latest {
		next := *c
		next.Latest, next.Excerpt = false, nil
		a.record.Crash = &next
	}
}

// awaitOutput waits until the output before an exit is in the backlog: the
// stream of an exited container ends, but the exit can be seen first.
func (a *actor) awaitOutput() {
	if a.scanned == nil || crashPolicy(a.spec).excerpt == 0 {
		return
	}
	timer := time.NewTimer(crashOutputTimeout)
	defer timer.Stop()
	select {
	case <-a.scanned:
	case <-timer.C:
	case <-a.ctx().Done():
	}
}

// crashStart is the journaled start of a restarted crash. It is committed
// with the crash's transition and run by the actor loop only after the
// requests already in its mailbox (runCrashStarts): a stop that raced with
// the crash cancels it before any container exists, so it never
// auto-restarts.
//
// The backoff of a short lock window passes before it runs (crashDelay); its
// deadline counts from then.
func (a *actor) crashStart(now time.Time) *store.Command {
	return a.internalStart(crashStartPrefix, now, a.crashDelay(now))
}

// internalStart is a start the daemon decided itself, due after delay.
func (a *actor) internalStart(prefix string, now time.Time, delay time.Duration) *store.Command {
	startTimeout := time.Duration(a.spec.GetStartupTimeoutSeconds()) * time.Second
	return &store.Command{ID: prefix + a.record.ID + "-" + now.UTC().Format("20060102T150405.000000000"), ServerID: a.record.ID, Action: "start", Generation: a.spec.GetGeneration(), Phase: "accepted", ReceivedAt: now, ExecutionDeadline: now.Add(delay + PullBudget + ConfigBudget + startTimeout + ExecutionSlack)}
}

// scheduleCrashStart lets the journaled crash start run now, or at the end
// of its backoff.
func (a *actor) scheduleCrashStart(now time.Time) {
	if delay := a.crashDelay(now); delay > 0 {
		a.crashStartAt = now.Add(delay)
		return
	}
	a.crashStartDue = true
}

// crashStartWaits reports a crash start whose backoff has not passed.
func (a *actor) crashStartWaits(c *store.Command) bool {
	return isCrashStart(c) && c.Phase == "accepted" && !a.crashStartAt.IsZero()
}

// isCrashStart reports the daemon's own start after a crash.
func isCrashStart(c *store.Command) bool { return strings.HasPrefix(c.ID, crashStartPrefix) }

// endCrashStarts cancels the open crash starts when the host restarted: the
// start after the restart, with the panel's current spec, takes over. The
// caller commits them.
func (a *actor) endCrashStarts() (ended []*store.Command) {
	for _, c := range a.open("start") {
		if isCrashStart(c) {
			_ = configfile.Discard(a.stagingDir(c.ID))
			done(c, "start_canceled")
			ended = append(ended, c)
		}
	}
	return ended
}

// runCrashStarts runs the open crash starts once the mailbox is drained. An
// error while draining keeps the crash start due (review N3), so a surviving
// actor still runs it.
func (a *actor) runCrashStarts() error {
	if err := a.drainMailbox(); err != nil {
		return err
	}
	for _, c := range a.open("start") {
		if !isCrashStart(c) || c.Phase != "accepted" || !a.startLeader(c) {
			continue // behind another start: kickStarts comes back to it
		}
		code, err := a.crashStartRefusal()
		if err != nil {
			return err
		}
		if c.Phase == "done" {
			continue // canceled while the panel was asked
		}
		if code != "" {
			a.manager.options.Logger.Warn("server not started after its crash", "server_id", a.record.ID, "error_code", code)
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

// drainMailbox handles the requests that already wait, before a crash start.
func (a *actor) drainMailbox() error {
	for {
		select {
		case req := <-a.mailbox:
			if err := a.accept(req); err != nil {
				a.crashStartDue = true
				return err
			}
		default:
			return nil
		}
	}
}

// crashStartRefusal decides with the panel's current spec whether a crash start
// may run: the server can have been suspended since the daemon last read it
// (TASK-0671). The spec of a server being deleted is never read again.
//
// Without an answer the held spec decides, so a server comes back from a crash
// while the panel is down; a suspended one is stopped once the node is
// connected again. A refusal of the panel counts as no answer: it also says
// not_found when its database fails.
func (a *actor) crashStartRefusal() (string, error) {
	if code, err := a.internalStartRefusal(); code != "" || err != nil {
		return code, err
	}
	if err := a.pullSpec(a.spec.GetGeneration()); err != nil {
		if code := runtime.Code(err); code != "runtime_failed" {
			return code, nil // the daemon itself refuses this spec
		}
		a.manager.options.Logger.Warn("the panel did not send the settings; the crashed server starts with its stored settings", "server_id", a.record.ID, "error", err.Error())
	}
	// A stop that arrived meanwhile comes first.
	if err := a.drainMailbox(); err != nil {
		return "", err
	}
	return a.internalStartRefusal()
}

// internalStartRefusal is the refusal of the daemon's own start (after a crash
// or a host restart) that an accepted StartServer would get (review M1):
// deletion, a transfer (source fence or an accepted TransferOut), a restore
// (durable fence or an open restore), an install or reinstall, suspension and
// a blocked loop-volume migration.
// "" lets it run; an error is a journal failure.
func (a *actor) internalStartRefusal() (string, error) {
	if err := a.checkDeleting(); err != nil {
		return "", err
	}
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
