package server

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/egg/configfile"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type request struct {
	ctx     context.Context
	command *daemonv1.Command
	reply   chan response
}
type response struct {
	message *daemonv1.ConnectRequest
	err     error
}
type exitEvent struct {
	id   string
	code int32
	err  error
}
type actor struct {
	// id is the ID of the server. It never changes, unlike record, which a lost
	// observation replaces: whatever runs outside the actor uses this one, and
	// takes what it needs of record and spec along when it begins.
	id                  string
	manager             *Manager
	record              *store.Server
	spec                *daemonv1.ServerSpec
	pending             []*store.Command
	mailbox             chan request
	stopDone            chan stopCompletion
	killDone            chan exitEvent
	retire              chan struct{}
	references          int
	reapable            bool
	inputMu             sync.Mutex
	inputState          daemonv1.ServerState
	inputFailed         bool
	inputBucket         console.Bucket
	writer              *inputWriter
	retryAt             time.Time
	retryDelay          time.Duration
	recoveryAt          time.Time
	killIssued          bool
	killConfirmDeadline time.Time
	ready               chan string // container ID
	exit                chan exitEvent
	pipeline            *console.Pipeline
	attachment          runtime.Attachment
	monitorCancel       context.CancelFunc
	monitorWG           sync.WaitGroup
	// overdue is the StartedAt of the start whose missing started line the
	// console reports (startOverdue).
	overdue time.Time

	// SPEC-0002: asynchronous phases, the resolved images of this session,
	// the startup volume check and the quarantine signal.
	work         map[string]context.CancelFunc
	workDone     chan workResult
	ops          chan syncOp
	quarantineCh chan struct{}
	// lateCreates are the names of the containers that Docker may still create
	// after the installation has ended (createOnce).
	lateCreates    sync.Map
	startFresh     map[string]bool
	image          string
	installImage   string
	installRef     string // what the last pull of an install asked for
	volumeFailed   bool
	restoreBlocked bool
	quarantined    bool

	// SPEC-0004: the start plan and rendered argv of the current container
	// (StartOutcome), its burst state and its running plan (D73).
	plan    *resources.Plan
	argv    []string
	burst   resources.BurstState
	running *store.RunningPlan
	// unsettled opens the write gate that a start without an answer from Docker
	// left closed (keepGate); nil otherwise.
	unsettled func()

	// SPEC-0005: the deletion fence (D47: every other command fails
	// server_deleting), the container-create fence (D63) and the worker
	// count of async phases (D63 acknowledgements).
	deleting        bool
	deletionChecked bool
	deletionRunning bool
	createFenced    bool
	workers         workerCount

	// SPEC-0013, SPEC-0017 D3: the quarantine signal of a guard, the verified
	// sandbox or host network of the current container with the ports it was
	// guarded for, and a failed reattach (its exit reports
	// EXIT_REASON_NETWORK_GUARD_FAILED).
	// networkOpen says that the server could not be cut off from the network.
	networkCh    chan struct{}
	networkOpen  atomic.Bool
	sandbox      string
	hostNetwork  *runtime.HostNetwork
	guardedPorts []runtime.PortBinding
	guardFailed  bool

	// SPEC-0014: a crash start waits for the mailbox to drain (D1, D38);
	// the reattach state of the current container's attach stream (D2).
	crashStartDue bool
	monitorCtx    context.Context
	// SPEC-0017 D2: the end of the crash backoff, and the end of the current
	// attach stream. TASK-0557: the wait for the start after a host restart.
	crashStartAt time.Time
	scanned      chan struct{}
	boot         bootWait
	input        *swapAttachment
	streamLost   chan streamLoss
	attachSeq    uint64
	lostAt       time.Time
	reattachAt   time.Time
	reattaches   []time.Time
	detached     bool
}

func (a *actor) ctx() context.Context { return a.manager.ctx }
func (a *actor) hook(point string, c *store.Command) error {
	if a.manager.options.Hook != nil {
		return a.manager.options.Hook(point, c)
	}
	return nil
}
func (a *actor) commit(commands []*store.Command, event *daemonv1.ServerStateChanged) error {
	return a.commitActivity(commands, event, nil)
}

// commitActivity is commit with an activity event journaled in the same
// transaction (server:crashed, SPEC-0008 D60): the transition and its event
// are durable together, so a crash between them cannot lose the event.
func (a *actor) commitActivity(commands []*store.Command, event *daemonv1.ServerStateChanged, activity *daemonv1.ActivityEvent) error {
	var record *store.Server
	// An orphan's failed observation is journaled too (SPEC-0014 AC-05:
	// its record says ObservationFailed); it carries no spec, so Hello and
	// the runtime report leave it out (TASK-0236 reverts TASK-0235 here).
	if len(a.record.Spec) > 0 || a.record.ObservationFailed {
		record = a.record
		if a.record.BootID == "" {
			a.record.BootID = a.manager.bootID
		}
		// Audit follow-up of TASK-0032 (F04): the disk limit in force is
		// journaled with the record, so a restart restores admission and
		// the policy from it, not from the last fetched spec.
		if st := a.manager.options.Resources.Update; st != nil {
			if applied := st.Applied(a.record.ID); applied != 0 {
				a.record.AppliedDisk = applied
			}
		}
	}
	commit := a.manager.options.Store.Commit
	if activity != nil {
		commit = func(ctx context.Context, server *store.Server, commands []*store.Command, event *daemonv1.ServerStateChanged) error {
			return a.manager.options.Store.CommitActivity(ctx, server, commands, event, activity)
		}
	}
	if err := commit(a.ctx(), record, commands, event); err != nil {
		if runtime.Code(err) == "event_buffer_full" {
			return err
		}
		return journalError{err}
	}
	a.publishInputState()
	if event != nil {
		a.pipeline.Status(stateName(a.record.State))
		a.pipeline.CrashReport(a.crashReport())
	}
	return nil
}
func (a *actor) phase(c *store.Command, phase string) error {
	if err := a.hook("before:"+phase, c); err != nil {
		return err
	}
	c.Phase = phase
	return a.commit([]*store.Command{c}, nil)
}
func (a *actor) event(state daemonv1.ServerState, exit *int32) *daemonv1.ServerStateChanged {
	if a.record.State == state {
		return nil
	}
	a.record.State = state
	if state == daemonv1.ServerState_SERVER_STATE_OFFLINE {
		a.forgetCrashReport() // a crash of this exit is recorded after this
	} else if state != daemonv1.ServerState_SERVER_STATE_STARTING {
		a.record.StartAfterBoot = false // up again; STARTING is stored before the process starts
	}
	generation := uint64(0)
	if a.spec != nil {
		generation = a.spec.GetGeneration()
	}
	return &daemonv1.ServerStateChanged{ServerId: a.record.ID, State: state, ObservedGeneration: generation, OccurredAt: timestamppb.Now(), ExitCode: exit}
}
func done(c *store.Command, code string) {
	if c.Action == "console" && c.Console != nil {
		// Lifecycle fencing may settle a command while its write completes.
		// Only the durable phase proves whether stdin could have changed.
		switch c.Phase {
		case "written":
			code = ""
			c.Console.State = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN
		case "writing":
			code = "console_write_uncertain"
			c.Console.State = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN
		default:
			c.Console.State = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN
			if code != "not_found" && code != "server_not_running" {
				code = "validation_failed"
			}
		}
	}
	c.Phase = "done"
	c.InstallerSpec = nil
	c.CompletedAt = time.Now()
	c.ErrorCode = code
	c.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED
	if code != "" {
		c.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED
	}
}
func (a *actor) finish(c *store.Command, code string) error {
	if isBootStart(c) {
		a.bootStartEnded(code)
	}
	if err := a.hook("before:done", c); err != nil {
		return err
	}
	done(c, code)
	return a.commit([]*store.Command{c}, nil)
}

// fail finishes a command with the catalog code of err. The panel only sees
// the code; an unexpected error (runtime_failed) is logged with its cause so
// that the operator can find it.
func (a *actor) fail(c *store.Command, err error) error {
	code := runtime.Code(err)
	if code == "runtime_failed" {
		a.manager.options.Logger.Warn("command failed", "server_id", a.record.ID, "command_id", c.ID, "action", c.Action, "error_code", code, "error", err.Error())
	}
	return a.finish(c, code)
}

// open lists the open commands of an action. A RestartServer (SPEC-0005
// D50) is also listed as a stop during its stop part and as a start during
// its start part (after its durable stopped), so every stop and start rule
// of SPEC-0001 to SPEC-0004 applies to it unchanged.
func (a *actor) open(action string) []*store.Command {
	var out []*store.Command
	for _, c := range a.pending {
		if c.Phase == "done" {
			continue
		}
		kind := c.Action
		if kind == "restart" && action != "restart" {
			kind = "stop"
			if !c.StoppedAt.IsZero() {
				kind = "start"
			}
		}
		if kind == action {
			out = append(out, c)
		}
	}
	return out
}

// loadSpec pulls the spec if the held one is older than generation.
func (a *actor) loadSpec(generation uint64) error {
	if a.spec != nil && a.spec.GetGeneration() >= generation {
		return a.manager.options.Policy.Validate(a.spec)
	}
	return a.pullSpec(generation)
}

// loadCommandSpec is loadSpec for a command from the panel. If the panel was
// restored since the server got its spec, the generation of the held one says
// nothing, and the server asks once. A command without a generation (a stop)
// does not wait for that.
func (a *actor) loadCommandSpec(generation uint64) error {
	if generation > 0 && a.specStale() {
		return a.pullSpec(generation)
	}
	return a.loadSpec(generation)
}

// specStale reports whether the panel was restored since the server got its spec.
func (a *actor) specStale() bool { return a.manager.options.Store.SpecStale(a.record) }

// adopted hands the adopted spec's file denylist to the fs roots
// (SPEC-0014 D36).
func (a *actor) adopted() {
	if a.spec != nil && a.manager.options.Denylist != nil {
		a.manager.options.Denylist(a.record.ID, a.spec.GetGeneration(), a.spec.GetFileDenylist())
	}
}

func (a *actor) resume() error {
	if j, err := a.manager.options.Store.RestoreFence(a.ctx(), a.record.ID); err != nil || (j != nil && j.Blocked) {
		a.restoreBlocked, a.record.ObservationFailed = true, true
		if err := a.commit(nil, a.event(daemonv1.ServerState_SERVER_STATE_OFFLINE, nil)); err != nil {
			a.manager.options.Logger.Error("restore quarantine reporting deferred", "server_id", a.record.ID)
		}
		return nil
	}
	if len(a.record.Spec) > 0 {
		var err error
		a.spec, err = a.record.ServerSpec()
		if err != nil {
			return journalError{err}
		}
		if err = a.manager.options.Policy.Validate(a.spec); err != nil {
			return err
		}
		a.adopted()
	}
	if len(a.open("delete")) > 0 {
		// SPEC-0005 D47: a server being deleted is fenced before anything
		// else resumes; its spec is never pulled again.
		a.deleting, a.deletionChecked = true, true
	}
	if a.spec == nil && !a.deleting && !a.onlyTransfers() && (len(a.pending) > 0 || a.record.ObservationFailed) {
		generation := uint64(0)
		if len(a.pending) > 0 {
			generation = a.pending[0].Generation
		}
		if err := a.loadSpec(generation); err != nil {
			return err
		}
	}
	if a.spec == nil {
		// A deletion past store_cleared holds no spec any more; an incoming
		// transfer has none yet.
		for _, c := range a.open("delete") {
			if err := a.deleteResume(c); err != nil {
				return err
			}
		}
		sortedCommands(a.pending)
		for _, c := range a.pending {
			if c.Phase != "done" && a.work[c.ID] == nil && IsTransfer(c.Action) {
				if err := a.resumeTransfer(c); err != nil {
					return err
				}
			}
		}
		return nil
	}
	observed, err := a.observe()
	if err != nil {
		return err
	}
	if observed, err = a.settleStart(observed); err != nil {
		return err
	}
	defer a.settled()
	// SPEC-0013 D7: a macvlan container is re-verified before it is
	// reported up; a failed guard kills it (network_guard_failed). A server
	// being deleted is no exception: it never runs unverified.
	if observed, err = a.reattachNetwork(observed); err != nil {
		return err
	}
	// D73: the running plan is matched to the container identity; another
	// identity is a replaced container.
	if plan, e := a.manager.options.Store.RunningPlan(a.ctx(), a.record.ID); e == nil && plan != nil {
		if observed != nil && observed.Running && plan.ContainerID == observed.ID && plan.StartedAt.Equal(observed.StartedAt) {
			a.running = plan
		} else {
			a.dropRunning()
		}
	}
	if err = a.refuseRestart(); err != nil {
		return err
	}
	state := daemonv1.ServerState_SERVER_STATE_OFFLINE
	// A process that the record does not know: it started just before the daemon
	// ended.
	unknownRun := observed != nil && !observed.StartedAt.IsZero() && !observed.StartedAt.Equal(a.record.StartedAt)
	if observed != nil {
		ready := observed.ID == a.record.ContainerID && observed.StartedAt.Equal(a.record.StartedAt) && !a.record.ReadyAt.IsZero()
		a.record.ContainerID = observed.ID
		a.record.StartedAt = observed.StartedAt
		if observed.Running {
			state = daemonv1.ServerState_SERVER_STATE_STARTING
			if ready {
				state = daemonv1.ServerState_SERVER_STATE_RUNNING
			}
			if len(a.open("stop")) > 0 {
				state = daemonv1.ServerState_SERVER_STATE_STOPPING
			}
		}
	}
	previous := a.record.State
	wasUp := a.record.State != daemonv1.ServerState_SERVER_STATE_OFFLINE && a.record.State != daemonv1.ServerState_SERVER_STATE_UNSPECIFIED
	// TASK-0557: a restart of the host ended the server, not a crash. The mark
	// and the new boot ID are durable together with the transition.
	restarted := a.hostRestarted()
	var crashStarts []*store.Command
	if restarted {
		a.record.StartAfterBoot = a.record.StartAfterBoot || a.upBeforeBoot()
		crashStarts = a.endCrashStarts()
	}
	if a.keptDown() || unknownRun && !restarted {
		a.record.StartAfterBoot = false
	}
	if a.manager.bootID != "" {
		a.record.BootID = a.manager.bootID
	}
	event := a.event(state, nil)
	crash := ""
	if event != nil && state == daemonv1.ServerState_SERVER_STATE_OFFLINE && wasUp && observed != nil {
		// The process ended while the daemon was down: the exit reason
		// comes from the journaled stop commands or Docker (D19, AC-42).
		reason := a.exitReason(observed.ExitCode)
		code := observed.ExitCode
		event.ExitReason, event.ExitCode = &reason, &code
		a.lockPortConflict(reason, code)
		if !restarted {
			crash = a.crashReason(isUp(previous), reason, code)
		}
	}
	var crashed *daemonv1.ActivityEvent
	if event != nil && event.ExitCode != nil && crash != "" {
		// SPEC-0014 D1: a crash while the daemon was down is decided like
		// any other; a restart resumes with the journal below.
		now := time.Now()
		decision := a.decideCrash(crash, event.GetExitCode(), now)
		crashed = a.crashEvent(crash, event.GetExitCode(), decision)
		if decision == activity.DecisionRestarted {
			start := a.crashStart(now)
			crashStarts = append(crashStarts, start)
			a.pending = append(a.pending, start)
		}
	}
	if err = a.commitActivity(crashStarts, event, crashed); err != nil {
		return err
	}
	if a.guardFailed {
		a.guardFailed = false
		a.releaseNetwork()
	}
	a.pipeline.Status(stateName(state))
	a.pipeline.CrashReport(a.crashReport())
	sortedCommands(a.pending)
	for _, c := range a.pending {
		if c.Phase == "done" {
			continue
		}
		// Observation recovery shares this actor with live workers. Their
		// durable intent still owns the operation; only a daemon restart
		// (with no workers) may replay it from the journal.
		if a.work[c.ID] != nil {
			continue
		}
		switch c.Action {
		case "console":
			err = a.resumeConsole(c)
		case "create":
			err = a.create(c)
		case "start":
			// SPEC-0014 D1 (review M1): a crash start resumed after a
			// daemon restart passes the refusals of an accepted start, with
			// the panel's current spec (runCrashStarts).
			if isBootStart(c) && prePhases[c.Phase] {
				// Interrupted before its container existed: the server waits
				// again, for the guard and the panel's current spec.
				err = a.failStart(c, "start_canceled")
				break
			}
			if isCrashStart(c) && c.Phase == "accepted" {
				a.scheduleCrashStart(time.Now())
				break
			}
			err = a.start(c, true)
		case "stop":
			err = a.stop(c, true)
		case "install":
			err = a.installStart(c)
		case "update":
			err = a.update(c)
		case "restart":
			err = a.restartResume(c)
		case "kill":
			err = a.kill(c, true)
		case "delete":
			err = a.deleteResume(c)
		case actionTransferIn, actionTransferOut, actionTransferCommit, actionTransferCancel:
			err = a.resumeTransfer(c)
		case "restore":
			// No fence row means the accepted command crashed before its
			// first effect. RecoverRestores already settled every other case.
			j, e := a.manager.options.Store.RestoreFence(a.ctx(), a.record.ID)
			if e != nil {
				return e
			}
			if j == nil {
				err = a.finish(c, "backup_interrupted")
			}
		case store.ActionDeleteFiles:
			// Without a worker its progress is unknown: it never runs again.
			err = a.finish(c, "operation_interrupted")
		default:
			err = runtime.Failure("validation_failed")
		}
		if err != nil {
			return err
		}
	}
	if observed != nil && observed.Running && a.running == nil && len(a.open("start")) == 0 {
		// A running container without a plan (started by an earlier daemon,
		// or replaced): its plan is rebuilt from the spec and applied.
		a.resumeArgv(observed)
		if e := a.applyStart(&store.Command{}, observed); e != nil && (isCrash(e) || runtime.Code(e) != "runtime_failed") {
			return e
		}
	}
	if observed != nil && observed.Running && a.attachment == nil {
		if err = a.attachExisting(observed); err != nil {
			return err
		}
	}
	if observed != nil && observed.Running && !a.deleting {
		// SPEC-0005 D48: the running container's egress rule is part of the
		// derived set again after a restart (idempotent).
		if _, egress, e := a.bindings(); e == nil {
			if e = a.setEgress(observed.ID, egress); e != nil {
				a.manager.options.Logger.Warn("egress rule of a running server not restored", "server_id", a.record.ID, "error_code", runtime.Code(e))
			}
		}
		// D30: a running server whose spec is suspended is stopped.
		if err = a.stopSuspended(); err != nil {
			return err
		}
	}
	// A volume that failed its startup check (a hole, discard not disabled,
	// not mountable) fails the server closed: a container still running on it
	// is stopped, open commands fail volume_failed (D51).
	if a.volumeFailed {
		return a.fence("volume_failed")
	}
	return nil
}

func (a *actor) run() {
	defer a.stopMonitor()
	defer a.settled()
	for {
		deadline := a.nextDeadline()
		var timer *time.Timer
		var tick <-chan time.Time
		if !deadline.IsZero() {
			timer = time.NewTimer(max(0, time.Until(deadline)))
			tick = timer.C
		}
		var err error
		if a.crashStartDue {
			// SPEC-0014 D1: the crash start runs after every request the
			// mailbox already holds, so a stop that raced with the crash
			// cancels it before any container exists.
			a.crashStartDue = false
			err = a.runCrashStarts()
		} else {
			var retired bool
			if retired, err = a.wait(tick); retired {
				if timer != nil {
					timer.Stop()
				}
				return
			}
		}
		if timer != nil {
			timer.Stop()
		}
		if err != nil {
			if a.ctx().Err() == nil {
				if !a.isolate(err) {
					return
				}
			}
			if a.ctx().Err() != nil {
				return
			}
		}
		active := a.pending[:0]
		for _, c := range a.pending {
			if c.Phase != "done" {
				active = append(active, c)
			}
		}
		a.pending = active
		a.publishRuntime()
		a.manager.mu.Lock()
		a.reapable = !a.record.ObservationFailed && len(a.record.Spec) == 0 && a.record.ContainerID == "" && len(active) == 0
		a.manager.reapLocked(a)
		a.manager.mu.Unlock()
	}
}

// wait handles the next event of the actor loop; retired reports that the
// actor ends (retired or the daemon stops).
func (a *actor) wait(tick <-chan time.Time) (retired bool, err error) {
	select {
	case <-a.retire:
		return true, nil
	case <-a.ctx().Done():
		return true, nil
	case req := <-a.mailbox:
		err = a.accept(req)
	case r := <-a.workDone:
		err = a.workCompleted(r)
	case op := <-a.ops:
		op.done <- op.fn()
	case <-a.quarantineCh:
		err = a.quarantine()
	case <-a.networkCh:
		err = a.networkQuarantine()
	case completed := <-a.stopDone:
		err = a.stoppedMethod(completed)
	case completed := <-a.killDone:
		if a.killIssued && completed.id == a.record.ContainerID && completed.err != nil {
			observed, observeErr := a.observe()
			if observeErr != nil {
				err = observeErr
			} else if observed != nil && !observed.Running {
				err = a.exited(observed.ExitCode)
			} else {
				err = completed.err
			}
		}
	case ready := <-a.ready:
		if ready == a.record.ContainerID {
			err = a.becameReady()
		}
	case loss := <-a.streamLost:
		err = a.attachLost(loss)
	case e := <-a.exit:
		if e.id == a.record.ContainerID {
			if e.err != nil {
				err = e.err
			} else {
				err = a.exited(e.code)
			}
		}
	case <-tick:
		select {
		case ready := <-a.ready:
			if ready == a.record.ContainerID {
				err = a.becameReady()
			} else {
				err = a.timeout()
			}
		default:
			err = a.timeout()
		}
	}
	return false, err
}

func (a *actor) accept(req request) error {
	// The actor of a server this node does not know may end once nobody waits
	// for it. That was decided before this command: its caller leaves with the
	// answer, and the work can begin only then.
	a.manager.mu.Lock()
	a.reapable = false
	a.manager.mu.Unlock()
	if a.record.ObservationFailed && !a.restoreBlocked {
		return reject(req, runtime.Failure("runtime_failed"))
	}
	if req.ctx != nil {
		if err := req.ctx.Err(); err != nil {
			return reject(req, err)
		}
	}
	id, action, generation, err := ValidateCommand(req.command)
	if err != nil {
		return reject(req, err)
	}
	if err = a.checkDeleting(); err != nil {
		return err
	}
	old, err := a.manager.options.Store.Command(a.ctx(), req.command.GetCommandId())
	if err != nil {
		return journalError{err}
	}
	if old != nil {
		// Repeat the binding check inside the actor: a concurrent Submit may
		// have accepted this ID after the manager's initial journal lookup.
		if err = replayRefusal(old, id, action); err != nil {
			return reject(req, err)
		}
		req.reply <- response{message: report(old)}
		return nil
	}
	// SPEC-0011: transfer commands, and the source's fence refusal of every
	// other command but stop, kill and delete (D29, D35(5)).
	if IsTransfer(action) {
		return a.acceptTransfer(req, action)
	}
	if err = a.transferRefusal(action); err != nil {
		return reject(req, err)
	}
	if action == "console" {
		return a.acceptConsole(req)
	}
	if action == "backup" {
		if err = a.restoreRefusal(action); err != nil {
			return reject(req, err)
		}
		return a.acceptBackup(req, generation)
	}
	if action == "restore" {
		return a.acceptRestore(req)
	}
	if action == "download" {
		return a.acceptDownload(req)
	}
	if action == "compare-backup" {
		return a.acceptComparison(req)
	}
	if len(a.open("restore")) > 0 && action != "delete" {
		return reject(req, runtime.Failure("server_restoring"))
	}
	if err = a.restoreRefusal(action); err != nil {
		return reject(req, err)
	}
	if action == store.ActionDeleteFiles {
		return a.acceptDeleteFiles(req)
	}
	if action == "install" && (len(a.open("backup")) > 0 || len(a.open(store.ActionDeleteFiles)) > 0) {
		return reject(req, runtime.Failure("server_busy"))
	}
	if action == "delete" {
		return a.acceptDelete(req, id)
	}
	var specErr error
	if action == "update" && len(a.record.Spec) == 0 && a.record.ContainerID == "" && !a.record.VolumeReady {
		// S-04: an update for a server this node does not know.
		return reject(req, runtime.Failure("not_found"))
	}
	if action != "create" && action != "kill" && !a.deleting {
		specErr = a.loadCommandSpec(generation)
	}
	now := time.Now()
	startTimeout, stopTimeout := 30*time.Second, 30*time.Second
	if a.spec != nil {
		startTimeout = time.Duration(a.spec.GetStartupTimeoutSeconds()) * time.Second
		stopTimeout = time.Duration(a.spec.GetStopTimeoutSeconds()) * time.Second
	}
	c := &store.Command{ID: req.command.GetCommandId(), ServerID: id, Action: action, Generation: generation, ReceivedAt: now, Reinstall: req.command.GetInstallServer().GetReinstall()}
	// The execution deadline is fixed at acceptance as the sum of the phase
	// budgets plus 60 s (SPEC-0002 § Deadlines); the start deadline is
	// written with applying_start.
	switch action {
	case "create":
		c.ExecutionDeadline = now.Add(createExecution)
	case "start":
		c.ExecutionDeadline = now.Add(PullBudget + ConfigBudget + startTimeout + ExecutionSlack)
		if starts := a.open("start"); len(starts) > 0 && !starts[0].StartDeadline.IsZero() {
			c.StartDeadline = starts[0].StartDeadline
		}
	case "stop":
		c.ExecutionDeadline = now.Add(stopTimeout + 30*time.Second)
	case "install":
		if a.spec != nil {
			c.ExecutionDeadline = now.Add(installExecution(a.spec, c.Reinstall))
		} else {
			c.ExecutionDeadline = now.Add(PullBudget + ExecutionSlack)
		}
	case "update":
		c.ExecutionDeadline = now.Add(UpdateExecution)
	case "restart":
		// SPEC-0005 D50: absolute deadlines at acceptance, never reset.
		c.KillDeadline = now.Add(stopTimeout)
		c.ExecutionDeadline = now.Add(stopTimeout + startTimeout + RestartSlack)
	case "kill":
		c.ExecutionDeadline = now.Add(KillExecution)
	}
	c, fresh, err := a.manager.options.Store.Accept(a.ctx(), c, req.command.GetExpiresAt().AsTime())
	if err != nil {
		return reject(req, err)
	}
	req.reply <- response{message: report(c)}
	if !fresh {
		return nil
	}
	a.pending = append(a.pending, c)
	if store.EndsBootStart(action) {
		a.record.StartAfterBoot = false // as Accept stored it
	}
	if err = a.hook("after:accepted", c); err != nil {
		return err
	}
	if a.deleting {
		// SPEC-0005 D47 (1): a fenced server refuses every other command.
		return a.finish(c, "server_deleting")
	}
	if specErr != nil {
		return a.fail(c, specErr)
	}
	// SPEC-0005 D30: a suspended spec refuses start, restart and install
	// and stops a running server.
	if a.spec.GetSuspended() {
		switch action {
		case "start", "restart", "install":
			if err = a.finish(c, "server_suspended"); err != nil {
				return err
			}
			return a.stopSuspended()
		case "update":
			if err = a.stopSuspended(); err != nil {
				return err
			}
		}
	}
	// SPEC-0004 D47: a server with an unfinished loop-volume migration
	// refuses create, start and install (stops and updates still run).
	if st := a.manager.options.Egg.Storage; st != nil && (action == "create" || action == "start" || action == "restart" || action == "install") {
		if code := st.Blocked(a.record.ID); code != "" {
			return a.finish(c, string(code))
		}
	}
	if action == "start" || action == "restart" {
		// SPEC-0014 D37: every StartServer and RestartServer that passes
		// the refusals above clears the crash lock (a manual power action or
		// a transfer's start_on_completion; the panel skips a schedule's
		// step, D67). A refused start leaves the lock (review L2).
		if err = a.clearCrashLock(); err != nil {
			return err
		}
	}
	switch action {
	case "create":
		return a.create(c)
	case "start":
		return a.start(c, false)
	case "stop":
		if len(a.open("restart")) > 0 {
			// SPEC-0005 D50: a stop while a restart is open.
			return a.finish(c, "server_busy")
		}
		return a.stop(c, false)
	case "install":
		return a.installStart(c)
	case "update":
		return a.acceptUpdate(c, req.command.GetUpdateResources())
	case "restart":
		return a.restart(c)
	case "kill":
		return a.kill(c, false)
	}
	return nil
}

// Rejected deliveries are reported without terminating the server actor.
func reject(req request, err error) error { req.reply <- response{err: err}; return nil }

// create runs CreateServer: accepted → applying_volume → pulling →
// applying_create → done (SPEC-0002 § Phases).
func (a *actor) create(c *store.Command) error {
	if err := a.loadSpec(c.Generation); err != nil {
		return a.fail(c, err)
	}
	if a.work[c.ID] != nil {
		return nil
	}
	switch c.Phase {
	case "accepted", "applying_volume":
		if c.Phase == "applying_volume" && !c.ProvisionDeadline.IsZero() && !time.Now().Before(c.ProvisionDeadline) {
			return a.finish(c, "provision_timeout")
		}
		return a.createVolume(c)
	case "pulling":
		return a.createPulling(c)
	}
	return a.createApply(c)
}

func (a *actor) start(c *store.Command, resume bool) error {
	if err := a.loadSpec(c.Generation); err != nil {
		return a.fail(c, err)
	}
	if a.volumeFailed {
		return a.finish(c, "volume_failed")
	}
	if a.installing() {
		return a.finish(c, "server_installing")
	}
	if a.work[c.ID] != nil {
		return nil
	}
	if a.record.State == daemonv1.ServerState_SERVER_STATE_STOPPING {
		return a.finish(c, "server_busy")
	}
	if a.record.State == daemonv1.ServerState_SERVER_STATE_RUNNING {
		c.ContainerID, c.ReadyAt = a.record.ContainerID, a.record.ReadyAt
		return a.finish(c, "")
	}
	if !resume && a.record.State == daemonv1.ServerState_SERVER_STATE_STARTING {
		return a.joinStart(c)
	}
	observed, err := a.observe()
	if err != nil {
		return err
	}
	if observed != nil && observed.Running {
		c.ContainerID = observed.ID
		a.record.ContainerID = observed.ID
		a.record.StartedAt = observed.StartedAt
		a.record.StartAfterBoot = false // up again
		if resume && c.Phase == "applying_start" {
			// The start ended before it could look at the mounts.
			a.verifyMounts(observed)
			a.reportSkippedMounts()
		}
		if err = a.joinStart(c); err != nil {
			return err
		}
		// Resume after Docker started the container: the cgroup apply runs
		// again (idempotent, § Command journal).
		if resume {
			a.resumeArgv(observed)
			if err = a.applyStart(c, observed); err != nil && (isCrash(err) || runtime.Code(err) != "runtime_failed") {
				return err
			}
		}
		if a.attachment == nil {
			return a.attachExisting(observed)
		}
		return nil
	}
	if resume && c.Phase == "waiting_ready" {
		return a.finish(c, "process_exited")
	}
	if _, known := a.zone(); !known {
		return a.failStart(c, codeZoneUnknown)
	}
	if prePhases[c.Phase] {
		if !a.startLeader(c) {
			return nil // waits in accepted for the running start's pre-phases
		}
		return a.startPre(c)
	}
	return a.startApply(c)
}

// joinStart persists the active startup's original deadline before a
// follower can participate in readiness or timeout handling. Older journal
// rows may have no deadline; derive it from the container start in that case.
func (a *actor) joinStart(c *store.Command) error {
	if c.StartDeadline.IsZero() {
		c.StartDeadline = a.startDeadline()
		if c.StartDeadline.After(c.ExecutionDeadline) {
			c.StartDeadline = c.ExecutionDeadline
		}
	}
	c.ContainerID = a.record.ContainerID
	return a.phase(c, "waiting_ready")
}

// startContainer is applying_start onwards: the start deadline is written with
// the phase (startup_timeout from applying_start, D40), then the M1 start. It
// leaves the write gate of points as soon as the container has started, and
// on every other way out but one: a start call without an answer (keepGate).
func (a *actor) startContainer(c *store.Command, points *mountPoints) error {
	defer points.release()
	if c.StartDeadline.IsZero() {
		c.StartDeadline = time.Now().Add(time.Duration(a.spec.GetStartupTimeoutSeconds()) * time.Second)
		if c.StartDeadline.After(c.ExecutionDeadline) {
			c.StartDeadline = c.ExecutionDeadline
		}
	}
	if !time.Now().Before(c.StartDeadline) {
		return a.failStart(c, "start_timeout")
	}
	observed, err := a.observe()
	if err != nil {
		return err
	}
	// SPEC-0005 D12, § Behavior 3.2: bindings validated and every concrete
	// address checked on the host before the container exists.
	ports, egress, err := a.bindings()
	if err != nil {
		return a.failStart(c, runtime.Code(err))
	}
	if err = a.checkAddresses(ports, egress); err != nil {
		return a.failStart(c, runtime.Code(err))
	}
	fresh, err := a.manager.options.Admission.Acquire(a.ctx(), a.record.ID)
	if err != nil {
		return a.fail(c, err)
	}
	fresh = fresh || a.startFresh[c.ID]
	delete(a.startFresh, c.ID)
	_ = configfile.Discard(a.stagingDir(c.ID))
	a.unhold("staging:" + c.ID)
	if err = a.phase(c, "applying_start"); err != nil {
		return err
	}
	if err = a.hook("before:start", c); err != nil {
		return err
	}
	if observed != nil {
		ctx, cancel := context.WithTimeout(a.ctx(), containerWriteTimeout)
		err = a.manager.options.Runtime.Remove(ctx, observed.ID)
		cancel()
		if err != nil {
			return a.runtimeFailure(c, err)
		}
	}
	// SPEC-0013 D34: the next start clears the features the last one
	// detected; monitor arms the new start.
	a.pipeline.Features("", nil)
	// SPEC-0013 D4, D22, SPEC-0017 D3, D4: the verified guard of a server that
	// is not on the Halvo bridge exists before its container; no server process
	// runs unguarded.
	a.releaseNetwork()
	if runtime.OffBridge(a.spec) {
		if err = a.prepareNetwork(ports); err != nil {
			a.releaseNetwork()
			if fresh {
				a.manager.options.Admission.Release(a.record.ID)
			}
			return a.failStart(c, runtime.Code(err))
		}
		if err = a.hook("macvlan:guarded", c); err != nil {
			return err
		}
	} else {
		end, err := a.beginStart(a.ctx())
		if err != nil {
			return a.startRefused(c, fresh, runtime.Code(err))
		}
		defer end()
	}
	// D62: compute the cpuset, create and start under the placement lock.
	unlock, err := a.lockStart(points)
	if err != nil {
		a.releaseNetwork()
		if a.ctx().Err() != nil {
			return a.ctx().Err() // the next daemon goes on
		}
		if fresh {
			a.manager.options.Admission.Release(a.record.ID)
		}
		return a.failMountPoints(c, err)
	}
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()
	observed, err = a.createContainer(c.ID, points)
	if err != nil {
		a.releaseNetwork()
		if fresh {
			a.manager.options.Admission.Release(a.record.ID)
		}
		return a.runtimeFailure(c, err)
	}
	if a.guarded() {
		if err = a.networkCreated(observed); err != nil {
			// Never started: removed with its guard, the start fails.
			return a.startRefused(c, fresh, codeGuardFailed)
		}
	}
	a.stopMonitor()
	attachment, err := a.newAttachment(observed.ID)
	if err != nil {
		return err
	}
	a.attachment = attachment
	a.record.ContainerID = observed.ID
	a.record.ReadyAt = time.Time{}
	if err = a.commit([]*store.Command{c}, a.event(daemonv1.ServerState_SERVER_STATE_STARTING, nil)); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(a.ctx(), containerWriteTimeout)
	err = a.manager.options.Runtime.Start(ctx, observed.ID)
	cancel()
	unlock()
	locked = false
	if err != nil {
		_ = attachment.Close()
		a.attachment = nil
		if code := runtime.Code(err); code != "runtime_failed" && !isCrash(err) {
			// SPEC-0005 D12, § Behavior 3.3: a catalog failure of the Docker
			// start (allocation_in_use, allocation_unavailable) is the
			// start's result; the runtime removed the container.
			return a.startRefused(c, fresh, code)
		}
		if !isCrash(err) {
			a.keepGate(points)
		}
		return err
	}
	points.release()
	if err = a.hook("after:start", c); err != nil {
		return err
	}
	observed, err = a.observe()
	if err != nil {
		return err
	}
	if observed == nil {
		return a.finish(c, "process_exited")
	}
	a.record.StartedAt = observed.StartedAt
	c.ContainerID = observed.ID
	a.verifyMounts(observed)
	a.reportSkippedMounts()
	// SPEC-0013 D22: the started process must be behind its guard.
	if a.guarded() {
		if err = a.networkStarted(observed); err != nil {
			return a.killUnguarded(c, fresh, observed.ID, attachment)
		}
	}
	// § Behavior 3.4: the egress rule exists before the start counts as
	// applied; a failure kills and removes the container.
	if err = a.setEgress(observed.ID, egress); err != nil {
		a.removeFailed(observed.ID, attachment)
		return a.failStart(c, runtime.Code(err))
	}
	a.record.StartAfterBoot = false // up again
	if err = a.phase(c, "waiting_ready"); err != nil {
		return err
	}
	// § 7.2: the cgroup apply after waiting_ready is journaled; a failure
	// kills and removes the container (runtime_failed).
	if err = a.applyStart(c, observed); err != nil {
		if runtime.Code(err) != "runtime_failed" || isCrash(err) {
			return err
		}
		a.removeFailed(observed.ID, attachment)
		return a.failStart(c, "runtime_failed")
	}
	a.monitor(observed, attachment)
	return a.kickStarts()
}

// removeFailed kills and removes a container whose cgroup apply failed.
func (a *actor) removeFailed(id string, attachment runtime.Attachment) {
	_ = attachment.Close()
	a.attachment = nil
	ctx, cancel := context.WithTimeout(a.ctx(), containerWriteTimeout)
	defer cancel()
	_ = a.manager.options.Runtime.Kill(ctx, id)
	_ = a.manager.options.Runtime.Remove(ctx, id)
	a.dropRunning()
	a.clearEgress()
}

func (a *actor) stop(c *store.Command, resume bool) error {
	if a.spec == nil {
		return a.finish(c, "validation_failed")
	}
	observed, err := a.observe()
	if err != nil {
		return err
	}
	if observed == nil || !observed.Running {
		// The process ended while the daemon was down (resume): a journaled
		// internal stop still names its reason (D19, AC-42).
		var reason *daemonv1.ExitReason
		if a.record.State != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			code := int32(0)
			if observed != nil {
				code = observed.ExitCode
			}
			r := a.exitReason(code)
			reason = &r
			a.guardFailed = false
			a.lockPortConflict(r, code)
		}
		var restarts []*store.Command
		changed := []*store.Command{c}
		if c.Action == "restart" {
			a.markStopped(c)
			restarts = append(restarts, c)
		} else {
			done(c, "")
			// A start still in its pre-container phases is canceled by the stop.
			for _, start := range a.open("start") {
				if prePhases[start.Phase] {
					a.cancelWork(start.ID)
					done(start, "start_canceled")
					changed = append(changed, start)
				}
			}
		}
		event := a.event(daemonv1.ServerState_SERVER_STATE_OFFLINE, nil)
		if event != nil {
			event.ExitReason = reason
		}
		if err = a.commit(changed, event); err != nil {
			return err
		}
		a.clearEgress()
		return a.restartStarts(restarts)
	}
	if !resume && a.record.State == daemonv1.ServerState_SERVER_STATE_STOPPING {
		stops := a.open("stop")
		for _, old := range stops {
			if old.ID != c.ID && !old.KillDeadline.IsZero() {
				// A restart joins the open stop but keeps its own
				// kill_deadline, journaled at acceptance (D50).
				if c.Action != "restart" {
					c.KillDeadline = old.KillDeadline
				}
				return a.phase(c, "stopping")
			}
		}
	}
	if c.Phase == "stopping" {
		if a.attachment == nil {
			return a.attachExisting(observed)
		}
		return nil
	}
	if c.KillDeadline.IsZero() {
		c.KillDeadline = time.Now().Add(time.Duration(a.spec.GetStopTimeoutSeconds()) * time.Second)
	}
	c.ContainerID = observed.ID
	if err = a.hook("before:applying_stop", c); err != nil {
		return err
	}
	c.Phase = "applying_stop"
	changed := []*store.Command{c}
	for _, start := range a.open("start") {
		done(start, "start_canceled")
		changed = append(changed, start)
	}
	if err = a.commit(changed, a.event(daemonv1.ServerState_SERVER_STATE_STOPPING, nil)); err != nil {
		return err
	}
	if a.attachment == nil {
		if err = a.attachExisting(observed); err != nil {
			return err
		}
	}
	if err = a.hook("before:stop", c); err != nil {
		return err
	}
	writer := a.writer
	if writer == nil {
		return runtime.Failure("runtime_failed")
	}
	method := a.spec.GetStop().GetMethod()
	attachment := a.attachment
	return writer.control(func(ctx context.Context) error {
		switch value := method.(type) {
		case *daemonv1.StopMethod_StdinCommand:
			return attachment.Input(ctx, value.StdinCommand)
		case *daemonv1.StopMethod_Signal:
			return a.manager.options.Runtime.Signal(ctx, observed.ID, value.Signal)
		case *daemonv1.StopMethod_Native:
			// The container's own stop signal. Like every other method it ends
			// with a SIGKILL at the journaled kill deadline.
			return a.manager.options.Runtime.Signal(ctx, observed.ID, daemonv1.StopSignal_STOP_SIGNAL_UNSPECIFIED)
		default:
			return runtime.Failure("validation_failed")
		}
	}, func(err error) {
		select {
		case a.stopDone <- stopCompletion{id: c.ID, err: err}:
		case <-a.ctx().Done():
		}
	})
}

func (a *actor) attachExisting(c *runtime.Container) error {
	attachment, err := a.newAttachment(c.ID)
	if err != nil {
		return err
	}
	a.attachment = attachment
	a.armFeatures(c)
	// Snapshot history after attaching live output. Readiness from downtime is
	// applied before an already-expired timer can race the historical scan.
	ready := false
	if err = a.replay(c.ID, c.StartedAt, time.Now(), a.detector(), func() { ready = true }); err != nil {
		_ = attachment.Close()
		a.attachment = nil
		return err
	}
	if ready {
		if err = a.becameReady(); err != nil {
			return err
		}
	}
	a.monitor(c, attachment)
	return nil
}

// replay feeds the log of container id from since to until into the console
// pipeline, in the parts the pipeline needs to know the age of a sign-in code
// (SPEC-0013 D35(2)).
func (a *actor) replay(id string, since, until time.Time, detector *console.Detector, ready func()) error {
	now := time.Now()
	for {
		end := a.pipeline.ReplayPart(since, until, now)
		logs, err := a.history(id, since, end)
		if err != nil {
			return err
		}
		err = a.pipeline.Replay(logs, since, detector, ready)
		_ = logs.Close()
		if err != nil || !end.Before(until) {
			return err
		}
		since = end.Add(time.Nanosecond)
	}
}

func (a *actor) monitor(c *runtime.Container, attachment runtime.Attachment) {
	ctx, cancel := context.WithCancel(a.ctx())
	a.monitorCancel = cancel
	a.monitorCtx = ctx
	a.resetReattach()
	// SPEC-0014 D2: stdin goes to the current attachment, which a
	// reattach replaces.
	a.input = &swapAttachment{current: attachment}
	a.inputMu.Lock()
	a.writer = newInputWriter(ctx, a.input.Input, a.input.CloseInput)
	a.inputState = a.record.State
	a.inputFailed = a.record.ObservationFailed
	a.inputMu.Unlock()
	id := c.ID
	a.armFeatures(c)
	a.scanAttachment(ctx, id, attachment, a.detector())
	a.monitorWG.Add(1)
	go func() {
		defer a.monitorWG.Done()
		code, err := a.manager.options.Runtime.Wait(ctx, id)
		if ctx.Err() != nil {
			return
		}
		select {
		case a.exit <- exitEvent{id: id, code: code, err: err}:
		case <-ctx.Done():
		}
	}()
}

func (a *actor) stopMonitor() {
	a.inputMu.Lock()
	writer := a.writer
	a.writer = nil
	a.inputMu.Unlock()
	if writer != nil {
		writer.close()
	}
	if a.monitorCancel != nil {
		a.monitorCancel()
		a.monitorCancel = nil
	}
	a.monitorCtx = nil
	a.resetReattach()
	if a.attachment != nil {
		_ = a.attachment.Close()
		a.attachment = nil
	}
	a.monitorWG.Wait()
}

// becameReady is the started line of a starting server, before or after its
// start deadline.
func (a *actor) becameReady() error {
	if a.record.State != daemonv1.ServerState_SERVER_STATE_STARTING {
		return nil
	}
	a.record.ReadyAt = time.Now()
	if err := a.commit(a.startsSucceeded(), a.event(daemonv1.ServerState_SERVER_STATE_RUNNING, nil)); err != nil {
		return err
	}
	if started := a.manager.options.Resources.Started; started != nil {
		started(a.record.ID)
	}
	return nil
}

// startsSucceeded finishes the open starts of the running container. The caller
// commits them.
func (a *actor) startsSucceeded() []*store.Command {
	starts := a.open("start")
	for _, c := range starts {
		c.ContainerID = a.record.ContainerID
		c.ReadyAt = a.record.ReadyAt
		if c.StartOutcome == nil && a.running != nil {
			c.StartOutcome = a.startOutcome(a.running)
		}
		done(c, "")
	}
	return starts
}

// startExpired ends the wait of the start commands at the start deadline. A
// slow server is not stopped (TASK-0556): while its container runs, the starts
// succeed and the server stays starting until a started line or its exit. The
// console says so once per start, when the container has run for the start
// timeout. That is later than the deadline of a start that first waited for
// something else, such as a slow disk.
func (a *actor) startExpired() error {
	observed, err := a.observe()
	if err != nil {
		return err
	}
	if observed == nil {
		return runtime.Failure("runtime_failed") // removed: the recovery settles the starts
	}
	if !observed.Running {
		// The exit itself may still be on its way. exited ended the monitor, so
		// it cannot arrive later and hit the start after a crash.
		err = a.exited(observed.ExitCode)
		select {
		case <-a.exit:
		default:
		}
		return err
	}
	if starts := a.startsSucceeded(); len(starts) > 0 {
		if err = a.commit(starts, nil); err != nil {
			return err
		}
	}
	timeout := time.Duration(a.spec.GetStartupTimeoutSeconds()) * time.Second
	if !a.startOverdue() && time.Since(a.record.StartedAt) >= timeout {
		a.overdue = a.record.StartedAt
		a.pipeline.DaemonLine(fmt.Sprintf("[halvo] no started line after %d s", a.spec.GetStartupTimeoutSeconds()))
	}
	return nil
}

// startOverdue reports that the console has the line of startExpired for the
// current start.
func (a *actor) startOverdue() bool {
	return !a.overdue.IsZero() && a.overdue.Equal(a.record.StartedAt)
}

func (a *actor) startDeadline() time.Time {
	deadline := a.record.StartedAt.Add(time.Duration(a.spec.GetStartupTimeoutSeconds()) * time.Second)
	for _, c := range a.open("start") {
		if !c.StartDeadline.IsZero() && c.StartDeadline.Before(deadline) {
			deadline = c.StartDeadline
		}
	}
	return deadline
}

func (a *actor) exited(code int32) error {
	// The reason comes from the open stop commands (their IDs journal why
	// the daemon stopped the server, e.g. internal-stop:disk:), so it is
	// decided before they are finished.
	reason := a.exitReason(code)
	a.guardFailed = false // consumed by this exit (review F12)
	a.lockPortConflict(reason, code)
	crash := a.crashReason(isUp(a.record.State), reason, code)
	if crash != "" {
		a.awaitOutput()
	}
	a.killIssued = false
	a.killConfirmDeadline = time.Time{}
	// SPEC-0005 D31, D50: an open KillServer succeeds at offline and fails
	// every waiting start, stop and restart with start_canceled, in the same
	// journal transaction (D66: the canceled start's result is explicit).
	kills := a.open("kill")
	startCode, stopCode := "process_exited", ""
	if len(kills) > 0 {
		startCode, stopCode = "start_canceled", "start_canceled"
	}
	changed := a.open("start")
	for _, c := range changed {
		done(c, startCode)
	}
	var restarts []*store.Command
	for _, c := range a.open("stop") {
		if c.Action == "restart" && len(kills) == 0 {
			a.markStopped(c)
			restarts = append(restarts, c)
		} else {
			done(c, stopCode)
		}
		changed = append(changed, c)
	}
	for _, c := range kills {
		done(c, "")
		changed = append(changed, c)
	}
	a.record.ReadyAt = time.Time{}
	event := a.event(daemonv1.ServerState_SERVER_STATE_OFFLINE, &code)
	if event != nil {
		event.ExitReason = &reason
	}
	var crashed *daemonv1.ActivityEvent
	var crashStart *store.Command
	if event != nil && crash != "" {
		// SPEC-0014 D1: the decision is journaled with the transition; a
		// restart runs after the mailbox is drained (runCrashStarts).
		now := time.Now()
		decision := a.decideCrash(crash, code, now)
		crashed = a.crashEvent(crash, code, decision)
		if decision == activity.DecisionRestarted {
			crashStart = a.crashStart(now)
			changed = append(changed, crashStart)
			a.pending = append(a.pending, crashStart)
			a.scheduleCrashStart(now)
		}
	}
	if err := a.commitActivity(changed, event, crashed); err != nil {
		return err
	}
	if crashStart != nil {
		if err := a.hook("crash:start-due", crashStart); err != nil {
			return err
		}
	}
	a.dropRunning()
	a.clearEgress()
	a.stopMonitor()
	if err := a.continueInstalls(); err != nil {
		return err
	}
	return a.restartStarts(restarts)
}

func (a *actor) nextDeadline() time.Time {
	if a.record.ObservationFailed {
		return a.retryAt
	}
	deadline := a.runtimeDeadline()
	if !a.reattachAt.IsZero() && (deadline.IsZero() || a.reattachAt.Before(deadline)) {
		deadline = a.reattachAt
	}
	if !a.crashStartAt.IsZero() && (deadline.IsZero() || a.crashStartAt.Before(deadline)) {
		deadline = a.crashStartAt
	}
	if a.record.StartAfterBoot && (deadline.IsZero() || a.boot.at.Before(deadline)) {
		deadline = a.boot.at
		if deadline.IsZero() {
			deadline = time.Now()
		}
	}
	if a.record.RecoveryPending && (deadline.IsZero() || a.recoveryAt.Before(deadline)) {
		deadline = a.recoveryAt
		if deadline.IsZero() {
			deadline = time.Now()
		}
	}
	return deadline
}

func (a *actor) runtimeDeadline() time.Time {
	var deadline time.Time
	if a.killIssued && a.record.State != daemonv1.ServerState_SERVER_STATE_STOPPING {
		// A KillServer waits for the exit within its confirm deadline.
		return a.killConfirmDeadline
	}
	// A start that joins an overdue one is due at once.
	if a.record.State == daemonv1.ServerState_SERVER_STATE_STARTING && (!a.startOverdue() || len(a.open("start")) > 0) {
		deadline = a.startDeadline()
	}
	if a.record.State == daemonv1.ServerState_SERVER_STATE_STOPPING {
		if a.killIssued {
			return a.killConfirmDeadline
		}
		for _, c := range a.open("stop") {
			waiting := false
			for _, console := range a.open("console") {
				if console.Phase == "writing" && c.ID == "internal-stop:console:"+console.ID {
					waiting = true
					break
				}
			}
			if waiting {
				continue
			}
			if !c.KillDeadline.IsZero() && (deadline.IsZero() || c.KillDeadline.Before(deadline)) {
				deadline = c.KillDeadline
			}
		}
	}
	// SPEC-0005 D50: a restart before its container exists (between stop and
	// start, pulling, configuring) is bounded by its execution deadline.
	for _, c := range a.open("restart") {
		if bound := restartBound(c); prePhases[c.Phase] && !bound.IsZero() && (deadline.IsZero() || bound.Before(deadline)) {
			deadline = bound
		}
	}
	return deadline
}

func (a *actor) timeout() error {
	if a.record.ObservationFailed {
		return a.retryObservation()
	}
	if !a.reattachAt.IsZero() && !time.Now().Before(a.reattachAt) {
		if err := a.reattach(); err != nil {
			return err
		}
	}
	if !a.crashStartAt.IsZero() && !time.Now().Before(a.crashStartAt) {
		a.crashStartAt, a.crashStartDue = time.Time{}, true
	}
	if a.record.StartAfterBoot && !time.Now().Before(a.boot.at) {
		if err := a.bootStart(); err != nil {
			return err
		}
	}
	deadline := a.runtimeDeadline()
	if a.record.RecoveryPending && !time.Now().Before(a.recoveryAt) {
		if err := a.flushRecovery(); err != nil {
			return err
		}
	}
	// D50: a restart past its execution deadline before its container
	// exists fails start_timeout (a hang becomes a failed result).
	for _, c := range a.open("restart") {
		if bound := restartBound(c); prePhases[c.Phase] && !bound.IsZero() && !time.Now().Before(bound) {
			a.cancelWork(c.ID)
			if err := a.failStart(c, "start_timeout"); err != nil {
				return err
			}
		}
	}
	if deadline.IsZero() || time.Now().Before(deadline) {
		return nil
	}
	if a.killIssued && a.record.State != daemonv1.ServerState_SERVER_STATE_STOPPING {
		return runtime.Failure("runtime_failed")
	}
	switch a.record.State {
	case daemonv1.ServerState_SERVER_STATE_STARTING:
		return a.startExpired()
	case daemonv1.ServerState_SERVER_STATE_STOPPING:
		if a.killIssued {
			return runtime.Failure("runtime_failed")
		}
		a.killIssued = true
		a.killConfirmDeadline = time.Now().Add(12 * time.Second)
		id := a.record.ContainerID
		// Docker may wait for output cleanup while processing SIGKILL. Keep that
		// bounded RPC outside the actor just like stdin; Wait confirms the exit.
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
	return nil
}

func (a *actor) stoppedMethod(completed stopCompletion) error {
	for _, c := range a.open("stop") {
		if c.ID == completed.id {
			if completed.err != nil {
				a.manager.options.Logger.Warn("graceful stop failed; kill deadline retained", "server_id", a.record.ID, "error_code", runtime.Code(completed.err))
			}
			if err := a.hook("after:stop", c); err != nil {
				return err
			}
			return a.phase(c, "stopping")
		}
	}
	return nil
}

// armFeatures arms the egg feature detection (SPEC-0013 D11) for the start
// of container c: once per feature per start, keyed by the container and
// its start time, so re-attaching to the same start never re-arms it.
func (a *actor) armFeatures(c *runtime.Container) {
	a.pipeline.Features(c.ID+"@"+c.StartedAt.UTC().Format(time.RFC3339Nano), console.FeatureIDs(a.spec.GetFeatures()))
}

// detector builds the started detection of the validated spec.
func (a *actor) detector() *console.Detector {
	d := a.spec.GetStarted()
	detector, err := console.NewDetector(d.GetSubstrings(), d.GetRegexes(), d.GetStripAnsi())
	if err != nil {
		return nil // unreachable: the policy compiled every regex
	}
	return detector
}
