// Package server serializes each server through one actor and a durable journal.
package server

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var ErrCrash = errors.New("server: injected crash")

type Options struct {
	Backups   *backup.Service
	Store     *store.Store
	Runtime   runtime.Runtime
	Policy    runtime.Policy
	Admission *runtime.Admission
	GetSpec   func(context.Context, string) (*daemonv1.ServerSpec, error)
	// ApplyNodeSettings shares the durable firewall path with Hello/GetServer.
	ApplyNodeSettings func(context.Context, *daemonv1.NodeSettings) error
	NodeSettings      func(context.Context, *daemonv1.NodeSettings) (*daemonv1.NodeSettingsOutcome, error)
	// ValidNodeSettings checks the node settings an UpdateResources carries;
	// nil is resources.ValidNodeSettings. Under --no-remote-settings the
	// platform checks them after substituting the locked fields, so a
	// locked field never fails the command (SPEC-0014 D59, SPEC-0007 D69).
	ValidNodeSettings func(*daemonv1.NodeSettings) bool
	// Hook is used only for deterministic crash injection.
	Hook   func(string, *store.Command) error
	Logger *slog.Logger
	// Egg holds the SPEC-0002 dependencies.
	Egg EggOptions
	// Resources holds the SPEC-0004 CPU, cgroup and running-plan
	// dependencies.
	Resources ResourceOptions
	// Ports holds the SPEC-0005 port publishing and egress dependencies.
	Ports PortOptions
	// Mounts stages the SPEC-0011 admin mounts of a start (D16, D31–D34);
	// nil skips every mount with mount_invalid.
	Mounts Mounter
	// Delete holds the SPEC-0005 deletion dependencies (D47, D63, D64,
	// D69). With DeferDelete, deletions wait for EnableDelete (the daemon
	// installs the root registry and the sessions after the manager).
	Delete      DeleteOptions
	DeferDelete bool
	// DeleteFiles runs DeleteServerFiles; nil refuses it (not_implemented).
	DeleteFiles FileDeleter
	// Activity records server:crashed (SPEC-0008 D5). Nil records nothing.
	Activity *activity.Recorder
	// Transfers runs SPEC-0011 transfers; nil refuses them (not_implemented).
	Transfers Transfers
	// Macvlan is the SPEC-0013 macvlan mode and the operator's networks of
	// SPEC-0017 D4; nil refuses such starts with macvlan_unavailable or
	// network_mode_unavailable. HostNetwork is the mode HOST of SPEC-0017 D3;
	// nil refuses it with network_mode_unavailable.
	Macvlan     Macvlan
	HostNetwork HostNetwork
	// Updates is the SPEC-0012 daemon self-update; nil refuses
	// UpdateDaemon (not_implemented).
	Updates Updates
	// ConsoleLimits are the node's console rate and backlog (TASK-0560),
	// followed live by every server's pipeline. Nil keeps the defaults.
	ConsoleLimits *console.Limits
	// Denylist receives the file denylist of every spec the actor adopts
	// (SPEC-0014 D36: SyncServer, create, the stored spec at daemon start),
	// so the server's fs roots enforce the current list. Nil drops it.
	Denylist func(serverID string, generation uint64, patterns []string)
	// TakeNextDenylist comes before Denylist when a server takes a spec after a
	// restore of the panel: the list counts then, also with a lower generation.
	TakeNextDenylist func(serverID string)
	// BootIDFile holds the kernel's boot ID, which tells a restart of the
	// host from one of the daemon (TASK-0557); "" is the kernel's own file.
	BootIDFile string
}

// Updates accepts UpdateDaemon (a node command, journaled as
// ActionUpdateDaemon) and reports its progress samples (SPEC-0012 D16).
type Updates interface {
	Submit(context.Context, *daemonv1.Command) (*daemonv1.ConnectRequest, error)
	Reports() []*daemonv1.ConnectRequest
}

// ActionUpdateDaemon is the journal action and dispatch lane of
// UpdateDaemon; it never belongs to a server actor.
const ActionUpdateDaemon = "update-daemon"

type Manager struct {
	nodeSettingsGate chan struct{}
	options          Options
	ctx              context.Context
	cancel           context.CancelFunc
	mu               sync.Mutex
	actors           map[string]*actor
	wg               sync.WaitGroup
	Errors           chan error

	deleteReady chan struct{}
	deleteOnce  sync.Once

	// TASK-0557: the host's boot ID ("" unknown) and, under mu, the time the
	// next server may start after a host restart.
	bootID        string
	nextBootStart time.Time

	// updating holds the IDs of servers whose resource update is applying
	// its steps. The monitor does not reconcile their cgroup values to the
	// running plan meanwhile: the plan changes only when the update ends,
	// so a rewrite would undo the update's new weight and burst and fail
	// its verify step (runtime_failed). Transient: a resumed update sets it
	// again.
	updatingMu sync.Mutex
	updating   map[string]bool

	// claiming holds the PrepareTransferIn commands that are journaled while
	// their claim still runs. An open command counts as accepted, and the
	// panel sends the source its TransferOut then, so Hello and the reports
	// leave them out until the claim is journaled (SPEC-0011 D3).
	claimingMu sync.Mutex
	claiming   map[string]bool

	// SPEC-0014 D37: the latest ServerRuntimeReport per known server and
	// the ones changed since the last ServerRuntime call.
	runtimeMu      sync.Mutex
	known          map[string]bool // servers with a spec or an open command (D2)
	runtime        map[string]*daemonv1.ServerRuntimeReport
	runtimeDirty   map[string]bool
	runtimeChanged chan struct{}

	monitor atomic.Pointer[Monitor] // for the live stats (liveSource)
}

// fenceUpdate keeps the monitor's reconcile away from the server's cgroup
// until the returned function is called. A reconcile already running holds
// updatingMu, so it ends before the update applies anything.
func (m *Manager) fenceUpdate(serverID string) func() {
	m.updatingMu.Lock()
	m.updating[serverID] = true
	m.updatingMu.Unlock()
	return func() {
		m.updatingMu.Lock()
		delete(m.updating, serverID)
		m.updatingMu.Unlock()
	}
}

// reconcileUnlessUpdating runs reconcile unless the server's resource
// update is applying (fenceUpdate).
func (m *Manager) reconcileUnlessUpdating(serverID string, reconcile func()) {
	m.updatingMu.Lock()
	defer m.updatingMu.Unlock()
	if !m.updating[serverID] {
		reconcile()
	}
}

func New(ctx context.Context, o Options) (result *Manager, err error) {
	if o.Store == nil || o.Runtime == nil || o.Admission == nil || o.GetSpec == nil {
		return nil, errors.New("server: missing dependency")
	}
	o.Logger = defaultLogger(o.Logger)
	ctx, cancel := context.WithCancel(ctx)
	m := &Manager{options: o, ctx: ctx, cancel: cancel, actors: map[string]*actor{}, updating: map[string]bool{}, Errors: make(chan error, 1), deleteReady: make(chan struct{}), nodeSettingsGate: make(chan struct{}, 1),
		known: map[string]bool{}, runtime: map[string]*daemonv1.ServerRuntimeReport{}, runtimeDirty: map[string]bool{}, runtimeChanged: make(chan struct{}, 1)}
	if o.BootIDFile == "" {
		o.BootIDFile = kernelBootID
	}
	if m.bootID, err = readBootID(o.BootIDFile); err != nil {
		o.Logger.Warn("boot ID not readable; servers do not start again after a host restart", "error", err.Error())
	}
	if !o.DeferDelete {
		m.deleteOnce.Do(func() { close(m.deleteReady) })
	}
	defer func() {
		if result == nil {
			cancel()
			for _, a := range m.actors {
				a.stopMonitor()
			}
		}
	}()
	containers, err := o.Runtime.List(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	o.Admission.Recount(containers)
	servers, err := o.Store.Servers(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	known := map[string]bool{}
	for _, s := range servers {
		known[s.ID] = true
	}
	for _, c := range containers {
		if !known[c.ServerID] {
			servers = append(servers, &store.Server{ID: c.ServerID, ContainerID: c.ID, ObservationFailed: true})
		}
	}
	commands, err := o.Store.Commands(ctx, time.Time{}, 100000)
	if err != nil {
		cancel()
		return nil, err
	}
	for _, s := range servers {
		a := m.newActor(s)
		// Volumes are mounted before the journal resumes or a container is
		// reattached; any failure fails the server closed (D51).
		if o.Egg.Volumes != nil && s.VolumeReady && len(s.Spec) > 0 {
			spec, e := s.ServerSpec()
			if e == nil {
				limit := s.RestoredDiskLimit(resources.DiskLimit(spec))
				if j, readErr := o.Store.RestoreFence(ctx, s.ID); readErr == nil && j != nil {
					if j.OriginalLimit != 0 {
						limit = j.OriginalLimit
					}
					if j.Budget > 0 && !j.KernelRestored && !j.Released && j.Phase < int32(daemonv1.RestorePhase_RESTORE_PHASE_QUOTA_RESTORED) {
						limit = j.Window
					}
				}
				e = o.Egg.Volumes.Remount(ctx, s.ID, limit)
			}
			if e != nil {
				a.volumeFailed = true
				o.Logger.Error("server volume failed its startup check; the server fails closed", "server_id", s.ID, "error_code", runtime.Code(e))
			}
		}
	}
	if o.Backups != nil {
		if err = o.Backups.RecoverRestores(ctx); err != nil {
			return nil, err
		}
		commands, err = o.Store.Commands(ctx, time.Time{}, 100000)
		if err != nil {
			return nil, err
		}
	}
	for _, c := range commands {
		if c.Action == ActionUpdateDaemon {
			// SPEC-0012 D16: the self-update settles its own command from
			// the update state, also across the restart it causes.
			continue
		}
		if c.Action == "node-settings" {
			if c.Phase != "done" {
				// Do not reapply a cached snapshot before the authenticated Hello.
				// Settle the interrupted attempt so the panel can retry fresh state.
				_ = c.SetNodeSettings(nil)
				done(c, "network_unavailable")
				if err = o.Store.Commit(ctx, nil, []*store.Command{c}, nil); err != nil {
					return nil, err
				}
			}
			continue
		}
		if c.Console != nil && c.Console.AliasOf != "" {
			continue
		}
		if c.Action == store.ActionDeleteFiles && c.Phase != "done" {
			// The daemon stopped during the deletion. How far it came is
			// unknown, and its paths are not journaled: it never runs again.
			done(c, "operation_interrupted")
			if err = o.Store.Commit(ctx, nil, []*store.Command{c}, nil); err != nil {
				return nil, err
			}
			continue
		}
		if c.Phase != "done" {
			if m.actors[c.ServerID] == nil {
				m.newActor(&store.Server{ID: c.ServerID})
			}
			if c.Action == "console" {
				if err = m.actors[c.ServerID].resumeConsole(c); err != nil {
					return nil, err
				}
				continue
			}
			m.actors[c.ServerID].pending = append(m.actors[c.ServerID].pending, c)
		}
	}
	// Reconcile independently so one server cannot serially delay every other
	// server at startup. Each runtime request has a short deadline; the first
	// Hello still sees either a reconciled or locally failed observation.
	var resumed sync.WaitGroup
	resumeErrors := make(chan error, len(m.actors))
	for _, a := range m.actors {
		resumed.Go(func() {
			if e := a.resume(); e != nil {
				if !a.isolate(e) {
					resumeErrors <- e
				}
			} else if a.record.ObservationFailed && !a.restoreBlocked {
				// A previously failed observation is a recovery, even when its
				// last durable runtime state has not changed.
				if e := a.recovered(); e != nil {
					resumeErrors <- e
				}
			}
		})
	}
	resumed.Wait()
	close(resumeErrors)
	for e := range resumeErrors {
		return nil, e
	}
	// A started actor may reap itself at once (a resumed deletion that
	// finishes), so the map is not iterated while actors run.
	started := make([]*actor, 0, len(m.actors))
	waiting := 0
	for _, a := range m.actors {
		started = append(started, a)
		if a.record.StartAfterBoot {
			waiting++
		}
	}
	if waiting > 0 {
		o.Logger.Info("host restarted; servers start again once the firewall is verified and the panel is connected", "servers", waiting)
	}
	for _, a := range started {
		a.publishRuntime()
		m.start(a)
	}
	if err = m.RemoveFinishedTasks(ctx); err != nil {
		o.Logger.Warn("removing finished installer containers failed", "error", err.Error())
	}
	return m, nil
}

// Quarantine stops every server (stop method, kill at the stop timeout) and
// kills installers and fixups with network_unavailable (D42).
func (m *Manager) Quarantine(context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.actors {
		select {
		case a.quarantineCh <- struct{}{}:
		default:
		}
	}
}

func (m *Manager) newActor(s *store.Server) *actor {
	a := &actor{id: s.ID, manager: m, record: s, mailbox: make(chan request, 32), stopDone: make(chan stopCompletion, 16), killDone: make(chan exitEvent, 1), retire: make(chan struct{}), inputBucket: console.NewBucket(5, 8, time.Now()), ready: make(chan string, 1), exit: make(chan exitEvent, 1), pipeline: console.NewLimitedPipeline(nil, m.options.ConsoleLimits),
		work: map[string]context.CancelFunc{}, workDone: make(chan workResult, 16), ops: make(chan syncOp), quarantineCh: make(chan struct{}, 1), networkCh: make(chan struct{}, 1), startFresh: map[string]bool{}, streamLost: make(chan streamLoss, 1)}
	a.pipeline.LiveStats(m.ctx, m.liveSource(s.ID))
	m.actors[s.ID] = a
	return a
}
func (m *Manager) start(a *actor) { m.wg.Add(1); go func() { defer m.wg.Done(); a.run() }() }

// Close stops the actors and waits for their work. What finished too late for
// its actor is discarded here.
func (m *Manager) Close() {
	m.cancel()
	m.wg.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.actors {
		for len(a.workDone) > 0 {
			discardResult((<-a.workDone).value)
		}
	}
}

func (m *Manager) fatal(err error) {
	select {
	case m.Errors <- err:
	default:
	}
	m.cancel()
}

// ValidateCommand checks every receiver-owned field, including unset oneofs.
func ValidateCommand(c *daemonv1.Command) (id, action string, generation uint64, err error) {
	if c == nil || proto.Size(c) > 1<<20 || !ids.Valid(ids.Command, c.GetCommandId()) || c.GetExpiresAt() == nil || c.GetExpiresAt().CheckValid() != nil {
		return "", "", 0, runtime.Failure("validation_failed")
	}
	if x, ok := c.GetAction().(*daemonv1.Command_ApplyNodeSettings); ok {
		if x.ApplyNodeSettings.GetNodeSettings() == nil {
			return "", "", 0, runtime.Failure("validation_failed")
		}
		return "node-settings", "node-settings", 0, nil
	}
	if x, ok := c.GetAction().(*daemonv1.Command_UpdateDaemon); ok {
		// The run fields are checked by the self-update, which journals
		// a refusal with its UpdateDaemonOutcome.
		if x.UpdateDaemon == nil {
			return "", "", 0, runtime.Failure("validation_failed")
		}
		return ActionUpdateDaemon, ActionUpdateDaemon, 0, nil
	}
	if id, action, generation, e := backup.Validate(c); e != nil || action != "" {
		return id, action, generation, e
	}
	switch v := c.GetAction().(type) {
	case *daemonv1.Command_SendConsoleCommand:
		if v.SendConsoleCommand != nil && validConsoleCommand(v.SendConsoleCommand) {
			id, action = v.SendConsoleCommand.GetServerId(), "console"
		}
	case *daemonv1.Command_CreateServer:
		if v.CreateServer != nil {
			id = v.CreateServer.GetServerId()
			generation = v.CreateServer.GetGeneration()
			action = "create"
		}
	case *daemonv1.Command_StartServer:
		if v.StartServer != nil {
			id = v.StartServer.GetServerId()
			generation = v.StartServer.GetGeneration()
			action = "start"
		}
	case *daemonv1.Command_StopServer:
		if v.StopServer != nil {
			id = v.StopServer.GetServerId()
			action = "stop"
		}
	case *daemonv1.Command_InstallServer:
		if v.InstallServer != nil {
			id = v.InstallServer.GetServerId()
			generation = v.InstallServer.GetGeneration()
			action = "install"
		}
	case *daemonv1.Command_RestartServer:
		if v.RestartServer != nil {
			id = v.RestartServer.GetServerId()
			generation = v.RestartServer.GetGeneration()
			action = "restart"
		}
	case *daemonv1.Command_KillServer:
		if v.KillServer != nil {
			id = v.KillServer.GetServerId()
			action = "kill"
		}
	case *daemonv1.Command_DeleteServer:
		if v.DeleteServer != nil {
			id = v.DeleteServer.GetServerId()
			action = "delete"
		}
	case *daemonv1.Command_DeleteServerFiles:
		// TASK-0622: a bad path is refused on its own, a bad list with the
		// whole command. The command has no generation.
		if v.DeleteServerFiles != nil && ids.Valid(ids.Server, v.DeleteServerFiles.GetServerId()) {
			if n := len(v.DeleteServerFiles.GetPaths()); n >= 1 && n <= MaxDeletePaths {
				return v.DeleteServerFiles.GetServerId(), store.ActionDeleteFiles, 0, nil
			}
		}
	case *daemonv1.Command_PrepareTransferIn:
		// SPEC-0011: the target's claim names the server by its spec.
		if p := v.PrepareTransferIn; p != nil && p.GetServerSpec() != nil {
			id, generation, action = p.GetServerSpec().GetServerId(), p.GetServerSpec().GetGeneration(), actionTransferIn
		}
	case *daemonv1.Command_TransferOut:
		if v.TransferOut != nil {
			id, action = v.TransferOut.GetServerId(), actionTransferOut
		}
	case *daemonv1.Command_CommitTransferIn:
		if v.CommitTransferIn != nil {
			id, action = v.CommitTransferIn.GetServerId(), actionTransferCommit
		}
	case *daemonv1.Command_CancelTransfer:
		if v.CancelTransfer != nil {
			id, action = v.CancelTransfer.GetServerId(), actionTransferCancel
		}
	case *daemonv1.Command_UpdateResources:
		// SPEC-0004 § 17: the spec is loaded at the base generation; the
		// panel commits the new generation only on success.
		if u := v.UpdateResources; u != nil && u.GetNewGeneration() > u.GetBaseGeneration() {
			id = u.GetServerId()
			generation = u.GetBaseGeneration()
			action = "update"
		}
	}
	if !ids.Valid(ids.Server, id) || action == "" || (!Reserved(action) && action != "console" && (!IsTransfer(action) || action == actionTransferIn) && generation == 0) {
		return "", "", 0, runtime.Failure("validation_failed")
	}
	return id, action, generation, nil
}

// Reserved reports the actions that carry no generation and use the
// reserved stop capacity of the mailbox and the dispatcher: stop, and the
// SPEC-0005 kill (it bypasses the power lock, D31) and delete.
func Reserved(action string) bool { return action == "stop" || action == "kill" || action == "delete" }

// Submit returns after durable acceptance, before the effect finishes.
func (m *Manager) Submit(ctx context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	if c.GetApplyNodeSettings() != nil {
		if _, _, _, err := ValidateCommand(c); err != nil {
			return nil, err
		}
		return m.submitNodeSettings(ctx, c)
	}
	if c.GetUpdateDaemon() != nil {
		if _, _, _, err := ValidateCommand(c); err != nil {
			return nil, err
		}
		if m.options.Updates == nil {
			return nil, runtime.Failure("not_implemented")
		}
		return m.options.Updates.Submit(ctx, c)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	id, action, _, err := ValidateCommand(c)
	if err != nil {
		return nil, err
	}
	if action == "backup-management" {
		if m.options.Backups == nil {
			return nil, runtime.Failure("not_implemented")
		}
		return m.options.Backups.Submit(ctx, c)
	}
	old, err := m.options.Store.Command(ctx, c.GetCommandId())
	if err != nil {
		return nil, err
	}
	if old != nil {
		if err = replayRefusal(old, id, action); err != nil {
			return nil, err
		}
		return report(old), nil
	}
	m.mu.Lock()
	a := m.actors[id]
	if a == nil {
		if len(m.actors) >= store.ServerLimit {
			m.mu.Unlock()
			return nil, runtime.Failure("node_full")
		}
		a = m.newActor(&store.Server{ID: id})
		m.start(a)
	}
	a.inputMu.Lock()
	failed := a.inputFailed
	a.inputMu.Unlock()
	if failed {
		m.mu.Unlock()
		if action == "console" {
			return nil, runtime.Failure("server_not_running")
		}
		return nil, runtime.Failure("runtime_failed")
	}
	a.references++
	m.mu.Unlock()
	defer m.releaseActor(a)
	reply := make(chan response, 1)
	mailbox := a.mailbox
	m.mu.Lock()
	if !Reserved(action) && len(mailbox) >= 16 {
		m.mu.Unlock()
		return nil, runtime.Failure("server_busy")
	}
	select {
	case mailbox <- request{ctx: ctx, command: proto.Clone(c).(*daemonv1.Command), reply: reply}:
	case <-ctx.Done():
		m.mu.Unlock()
		return nil, ctx.Err()
	case <-m.ctx.Done():
		m.mu.Unlock()
		return nil, m.ctx.Err()
	default:
		m.mu.Unlock()
		return nil, runtime.Failure("server_busy")
	}
	m.mu.Unlock()
	select {
	case r := <-reply:
		return r.message, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-m.ctx.Done():
		return nil, m.ctx.Err()
	}
}

// replayRefusal binds a repeated command ID to its first command: a console
// line or a file deletion never answers with the journal of another server or
// action.
func replayRefusal(old *store.Command, id, action string) error {
	switch {
	case action != "console" && action != store.ActionDeleteFiles:
		return nil
	case old.ServerID != id:
		return runtime.Failure("not_found")
	case old.Action != action:
		return runtime.Failure("validation_failed")
	}
	return nil
}

func report(c *store.Command) *daemonv1.ConnectRequest {
	if c.Phase == "done" {
		return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: c.Result()}}
	}
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandAccepted{CommandAccepted: &daemonv1.CommandAccepted{CommandId: c.ID, ExecutionDeadline: timestamppb.New(c.ExecutionDeadline)}}}
}

func (m *Manager) Hello(ctx context.Context) ([]*daemonv1.ServerObservation, []*daemonv1.CommandStatus, error) {
	snapshot, err := m.HelloSnapshot(ctx)
	if err != nil {
		return nil, nil, err
	}
	return snapshot.GetServers(), snapshot.GetCommands(), nil
}

func (m *Manager) HelloSnapshot(ctx context.Context) (*daemonv1.HelloRequest, error) {
	servers, commands, seq, err := m.options.Store.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	observations := make([]*daemonv1.ServerObservation, 0, len(servers))
	for _, s := range servers {
		if len(s.Spec) == 0 || s.State == daemonv1.ServerState_SERVER_STATE_UNSPECIFIED {
			continue
		}
		spec, e := s.ServerSpec()
		if e != nil {
			return nil, e
		}
		observations = append(observations, &daemonv1.ServerObservation{ServerId: s.ID, ObservedGeneration: spec.GetGeneration(), State: s.State})
	}
	statuses, truncation := boundedStatuses(m.withoutRunningClaims(commands))
	return &daemonv1.HelloRequest{Servers: observations, Commands: statuses, LastEventSeq: seq, AppliedPorts: appliedPorts(servers), Truncation: truncation}, nil
}

// beginClaim keeps a transfer command out of Hello and the reports until the
// returned function is called.
func (m *Manager) beginClaim(id string) (end func()) {
	m.claimingMu.Lock()
	defer m.claimingMu.Unlock()
	if m.claiming == nil {
		m.claiming = map[string]bool{}
	}
	m.claiming[id] = true
	return func() {
		m.claimingMu.Lock()
		defer m.claimingMu.Unlock()
		delete(m.claiming, id)
	}
}

// withoutRunningClaims drops the commands of beginClaim. It is called with
// commands already read from the store: a claim starts before its command is
// journaled, so none of them can be missed.
func (m *Manager) withoutRunningClaims(commands []*store.Command) []*store.Command {
	m.claimingMu.Lock()
	defer m.claimingMu.Unlock()
	if len(m.claiming) == 0 {
		return commands
	}
	return slices.DeleteFunc(slices.Clone(commands), func(c *store.Command) bool { return c.Phase != "done" && m.claiming[c.ID] })
}

// Hello bounds (SPEC-0002 D39, D54; SPEC-0005 D60: install tails ≤ 256 KiB).
const (
	HelloCommandLimit = 1000
	HelloTailBytes    = 256 << 10
	// HelloMaxBytes is the whole HelloRequest (D60).
	HelloMaxBytes = 1 << 20
	// HelloCommandBytes bounds the encoded command entries, so they fit
	// beside the never-truncated sections (≤ 512 KiB) and SystemInfo.
	HelloCommandBytes = 448 << 10
)

// boundedStatuses lists at most HelloCommandLimit commands in total, open
// ones first (the store orders open, then finished newest first). The install
// tails of the listed results total at most HelloTailBytes: the tails of the
// oldest finished commands are emptied first and marked log_truncated. No
// listed open command and no final outcome is dropped. The truncation flags
// of SPEC-0005 D60 report a cut section: command_entries when an entry was
// left out or a tail emptied, start_outcome_argv when an argv was emptied.
func boundedStatuses(commands []*store.Command) ([]*daemonv1.CommandStatus, *daemonv1.HelloTruncation) {
	// Apply the same priority before both the entry and byte budgets. A
	// recent management page cannot crowd out older settlement evidence.
	priorities := map[string]int{}
	latest := map[[2]string]bool{}
	for _, c := range commands {
		switch {
		case c.Phase != "done":
			priorities[c.ID] = 3
		case (c.Action == "backup" || c.Action == "restore") && c.Backup != nil && (c.Backup.Fenced || c.Result().GetBackup().GetReceipt() != nil || c.Result().GetRestore() != nil):
			priorities[c.ID] = 2
		case c.Action == ActionUpdateDaemon:
			// SPEC-0012 D16: a daemon update result settles its run from
			// Hello after the restart; it is never crowded out.
			priorities[c.ID] = 2
		case store.LatestInHello(c.Action) && !latest[[2]string{c.ServerID, c.Action}]:
			priorities[c.ID] = 1
			latest[[2]string{c.ServerID, c.Action}] = true
		}
	}
	commands = append([]*store.Command(nil), commands...)
	sort.SliceStable(commands, func(i, j int) bool { return priorities[commands[i].ID] > priorities[commands[j].ID] })
	truncation := &daemonv1.HelloTruncation{}
	statuses := make([]*daemonv1.CommandStatus, 0, min(HelloCommandLimit, len(commands)))
	// keep marks the latest update and installation per server (SPEC-0004 D74,
	// TASK-0720), dropped by the size bound only when nothing else is left.
	var keep []int
	tails := 0
	for _, c := range commands {
		if strings.HasPrefix(c.ID, "internal-") {
			continue
		}
		entry := &daemonv1.CommandStatus{CommandId: c.ID, Open: c.Phase != "done", ExecutionDeadline: timestamppb.New(c.ExecutionDeadline)}
		if c.Backup != nil {
			entry.AttemptId = c.Backup.ID
			entry.Fenced = c.Backup.Fenced
		}
		if !entry.Open {
			entry.Result = c.Result()
			for _, line := range entry.Result.GetInstall().GetLogTail() {
				tails += len(line)
			}
		}
		if len(statuses) == HelloCommandLimit {
			truncation.CommandEntries = true
			break
		}
		statuses = append(statuses, entry)
		keep = append(keep, priorities[c.ID])
	}
	// SPEC-0004 D24: the start outcomes of the listed commands total at most
	// 128 KiB; the oldest finished ones are emptied first (argv_truncated).
	outcomes := 0
	for _, st := range statuses {
		outcomes += startBytes(st)
	}
	for i := len(statuses) - 1; i >= 0 && outcomes > resources.MaxHelloOutcomes; i-- {
		start := statuses[i].GetResult().GetStart()
		if start == nil || len(start.GetEffectiveArgv()) == 0 {
			continue
		}
		outcomes -= startBytes(statuses[i])
		start.EffectiveArgv = nil
		start.ArgvTruncated = true
		truncation.StartOutcomeArgv = true
	}
	for i := len(statuses) - 1; i >= 0 && tails > HelloTailBytes; i-- {
		install := statuses[i].GetResult().GetInstall()
		if install == nil || len(install.GetLogTail()) == 0 {
			continue
		}
		for _, line := range install.GetLogTail() {
			tails -= len(line)
		}
		install.LogTail = nil
		install.LogTruncated = true
		truncation.CommandEntries = true
	}
	// Audit follow-up of TASK-0032 (F07): the whole command section is
	// bounded by its encoded size, not only argv and tails (cpusets and
	// applied resources of retained outcomes count too). The oldest finished
	// entries are left out (flagged); open commands never are, the latest
	// update and installation per server only last.
	size := 0
	sizes := make([]int, len(statuses))
	for i, st := range statuses {
		sizes[i] = protowire.SizeBytes(proto.Size(st)) + 1
		size += sizes[i]
	}
	for priority := 0; priority <= 2; priority++ {
		for i := len(statuses) - 1; i >= 0 && size > HelloCommandBytes; i-- {
			if statuses[i] == nil || statuses[i].GetOpen() || keep[i] != priority {
				continue
			}
			size -= sizes[i]
			statuses[i] = nil
			truncation.CommandEntries = true
		}
	}
	out := statuses[:0]
	for _, st := range statuses {
		if st != nil {
			out = append(out, st)
		}
	}
	return out, truncation
}

// BoundHello keeps the whole HelloRequest within HelloMaxBytes (D60): the
// never-truncated sections (observations, applied resources, migrations,
// applied ports) stay complete; finished command entries are dropped from
// the oldest end and flagged. Open commands are never dropped.
func BoundHello(r *daemonv1.HelloRequest) {
	for proto.Size(r) > HelloMaxBytes {
		i := -1
		for priority := 0; priority <= 1 && i < 0; priority++ {
			for j := len(r.Commands) - 1; j >= 0; j-- {
				st := r.Commands[j]
				protected := st.GetFenced() || st.GetResult().GetBackup().GetReceipt() != nil || st.GetResult().GetRestore() != nil
				if !st.GetOpen() && (priority == 1 || !protected) {
					i = j
					break
				}
			}
		}
		if i < 0 {
			return
		}
		r.Commands = append(r.Commands[:i], r.Commands[i+1:]...)
		if r.Truncation == nil {
			r.Truncation = &daemonv1.HelloTruncation{}
		}
		r.Truncation.CommandEntries = true
	}
}

func startBytes(st *daemonv1.CommandStatus) int {
	n := 0
	for _, a := range st.GetResult().GetStart().GetEffectiveArgv() {
		n += len(a)
	}
	return n
}

// MaxApplied bounds AppliedResources and MigrationStatus in Hello (D60).
const MaxApplied = 100

// Applied returns AppliedResources for every known server (D74), at most
// 100, one per server, ordered by server ID.
func (m *Manager) Applied(ctx context.Context) []*daemonv1.AppliedResources {
	m.mu.Lock()
	actors := make([]*actor, 0, len(m.actors))
	for _, a := range m.actors {
		a.references++
		actors = append(actors, a)
	}
	m.mu.Unlock()
	sort.Slice(actors, func(i, j int) bool { return actors[i].id < actors[j].id })
	out := make([]*daemonv1.AppliedResources, 0, min(len(actors), MaxApplied))
	for _, a := range actors {
		if len(out) < MaxApplied {
			var applied *daemonv1.AppliedResources
			if err := a.call(ctx, func() error {
				if a.spec != nil || len(a.record.Spec) > 0 {
					applied = a.applied(a.running).Proto()
				}
				return nil
			}); err == nil && applied != nil {
				out = append(out, applied)
			}
		}
		m.releaseActor(a)
	}
	return out
}

// Reports returns the bounded reconciliation set; open commands come first.
func (m *Manager) Reports(ctx context.Context) ([]*daemonv1.ConnectRequest, error) {
	_, commands, err := m.Hello(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*daemonv1.ConnectRequest, 0, len(commands))
	for _, c := range commands {
		if c.GetOpen() {
			out = append(out, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandAccepted{CommandAccepted: &daemonv1.CommandAccepted{CommandId: c.GetCommandId(), ExecutionDeadline: c.GetExecutionDeadline()}}})
		} else {
			out = append(out, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: c.GetResult()}})
		}
	}
	if m.options.Backups != nil {
		out = append(out, m.options.Backups.Reports(ctx)...)
	}
	if m.options.Transfers != nil {
		out = append(out, m.options.Transfers.Reports()...)
	}
	if m.options.Updates != nil {
		out = append(out, m.options.Updates.Reports()...)
	}
	return out, nil
}

func (m *Manager) Pipeline(id string) (*console.Pipeline, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.actors[id]
	if a == nil {
		return nil, false
	}
	return a.pipeline, true
}

func (m *Manager) Input(ctx context.Context, id, line string) error {
	if !runtime.ValidLine(line) {
		return runtime.Failure("validation_failed")
	}
	m.mu.Lock()
	a := m.actors[id]
	m.mu.Unlock()
	if a == nil {
		return runtime.Failure("server_not_running")
	}
	return a.consoleInput(ctx, line)
}

func sortedCommands(commands []*store.Command) {
	sort.SliceStable(commands, func(i, j int) bool { return commands[i].ReceivedAt.Before(commands[j].ReceivedAt) })
}
func stateName(state daemonv1.ServerState) ws.ServerStatusState {
	switch state {
	case daemonv1.ServerState_SERVER_STATE_STARTING:
		return ws.ServerStatusStateStarting
	case daemonv1.ServerState_SERVER_STATE_RUNNING:
		return ws.ServerStatusStateRunning
	case daemonv1.ServerState_SERVER_STATE_STOPPING:
		return ws.ServerStatusStateStopping
	default:
		return ws.ServerStatusStateOffline
	}
}

func (m *Manager) releaseActor(a *actor) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a.references--
	m.reapLocked(a)
}
func (m *Manager) reapLocked(a *actor) {
	if a.reapable && a.references == 0 && len(a.mailbox) == 0 && m.actors[a.id] == a {
		delete(m.actors, a.id)
		m.setRuntime(a.id, nil, false)
		close(a.retire)
	}
}
