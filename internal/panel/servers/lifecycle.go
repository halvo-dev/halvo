package servers

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The panel side of the command lifecycle (§ Command lifecycle, D18). Every
// Apply* runs inside the caller's NodeLink transaction, which has already
// bound the message to the authenticated node and its current epoch (D27).
// A command of another node is dropped and logged; nothing changes.

// ErrInvalidMessage means a NodeLink message is malformed (unset enum,
// unknown error code); the stream is closed with invalid_argument.
var ErrInvalidMessage = errors.New("servers: invalid NodeLink message")

// CommandResultRefusal identifies the action of an owned command whose
// result was incompatible with it.
type CommandResultRefusal struct {
	Action string
}

func (*CommandResultRefusal) Error() string { return ErrInvalidMessage.Error() }

func (*CommandResultRefusal) Unwrap() error { return ErrInvalidMessage }

func (s *Service) lockOwnCommand(ctx context.Context, tx pgx.Tx, nodeID, cmdID, what string, onUnrecognizedID func(string)) (store.LockCommandRow, bool, error) {
	if !ids.Valid(ids.Command, cmdID) {
		if onUnrecognizedID != nil {
			onUnrecognizedID(cmdID)
		} else {
			s.Logger.WarnContext(ctx, what+" with a malformed command ID dropped", "node_id", nodeID)
		}
		return store.LockCommandRow{}, false, nil
	}
	// The node filter is part of the locking SELECT: a foreign command is
	// never locked, only reported as not found.
	cmd, err := store.New(tx).LockCommand(ctx, store.LockCommandParams{ID: cmdID, NodeID: nodeID})
	if db.IsNoRows(err) {
		if onUnrecognizedID != nil {
			onUnrecognizedID(cmdID)
		} else {
			s.Logger.WarnContext(ctx, what+" for an unknown command or a command of another node dropped", "node_id", nodeID, "command_id", cmdID)
		}
		return store.LockCommandRow{}, false, nil
	}
	if err != nil {
		return store.LockCommandRow{}, false, dbErr("lock command", err)
	}
	if cmd.Action == ActionCreate {
		// An admin can retry a failed/expired/lost create via reinstall.
		// Only the current attempt may reopen or settle provisioning. A final
		// one changes nothing, so its server is not locked: it may have left
		// the node long ago (LockNodeServers).
		sql := `SELECT id FROM servers.servers WHERE id=$1 AND last_command_id=$2`
		if cmd.Status != StatusSucceeded && (cmd.Status != StatusFailed || lost(cmd)) {
			sql += ` FOR UPDATE`
		}
		var current string
		err := tx.QueryRow(ctx, sql, cmd.ServerID, cmd.ID).Scan(&current)
		if db.IsNoRows(err) {
			return cmd, false, nil
		}
		if err != nil {
			return cmd, false, err
		}
	}
	return cmd, true, nil
}

// commandOpen is the SQL condition for a command that a late message of its
// daemon can still change: not final, or final only provisionally (applyResult).
// LockNodeServers has the same condition.
const commandOpen = `(status IN ('pending', 'sent', 'accepted', 'expired')
 OR (status = 'failed' AND error_code IN ('command_lost', 'console_write_uncertain')))`

func lost(cmd store.LockCommandRow) bool {
	return cmd.Status == StatusFailed && cmd.ErrorCode != nil && *cmd.ErrorCode == string(apierrors.CommandLost)
}

// ApplyAccepted stores a CommandAccepted with its execution deadline.
func (s *Service) ApplyAccepted(ctx context.Context, tx pgx.Tx, nodeID string, msg *daemonv1.CommandAccepted, onUnrecognizedID func(string)) (bool, error) {
	if msg.GetExecutionDeadline() == nil || !msg.GetExecutionDeadline().IsValid() {
		return false, ErrInvalidMessage
	}
	cmd, ok, err := s.lockOwnCommand(ctx, tx, nodeID, msg.GetCommandId(), "CommandAccepted", onUnrecognizedID)
	if !ok || err != nil {
		return false, err
	}
	switch {
	case cmd.Status == StatusPending, cmd.Status == StatusSent, cmd.Status == StatusAccepted, lost(cmd):
	default:
		return false, nil // final: a duplicate ack changes nothing
	}
	deadline := msg.GetExecutionDeadline().AsTime()
	if err := s.markAccepted(ctx, tx, cmd, &deadline, nil); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) markAccepted(ctx context.Context, tx pgx.Tx, cmd store.LockCommandRow, deadline *time.Time, helloSession *int64) error {
	q := store.New(tx)
	if err := q.MarkCommandAccepted(ctx, store.MarkCommandAcceptedParams{
		ID: cmd.ID, ExecutionDeadline: deadline, Now: ptr(s.Clock.Now()), OpenHelloSession: helloSession,
	}); err != nil {
		return dbErr("accept command", err)
	}
	if cmd.Action == ActionUpdateResources {
		if err := s.updateReaccepted(ctx, tx, cmd.ID); err != nil {
			return err
		}
	}
	if lost(cmd) && cmd.Action == ActionCreate {
		// The provisional command_lost is replaced: provisioning is open again.
		return q.SetProvisioning(ctx, store.SetProvisioningParams{ID: cmd.ServerID, Provisioning: ProvisioningPending})
	}
	if isInstall(cmd.Action) {
		// pending → running, only for the current attempt (D43).
		if _, err := q.SetInstallRunning(ctx, store.SetInstallRunningParams{ID: cmd.ServerID, CommandID: &cmd.ID, Now: ptr(s.Clock.Now())}); err != nil {
			return dbErr("install running", err)
		}
	}
	if cmd.Action == ActionTransferPrepare {
		// SPEC-0011 D3: the acceptance is the journaled claim.
		return s.wakeForCommand(ctx, tx, cmd.ID)
	}
	if cmd.Action == ActionTransferOut {
		// Review H1: a stale TransferOut the source took after a cancel.
		if err := s.reopenSourceCancel(ctx, tx, cmd.ID); err != nil {
			return err
		}
		return s.wakeForCommand(ctx, tx, cmd.ID)
	}
	return nil
}

func isInstall(action string) bool { return action == ActionInstall || action == ActionReinstall }

// startsServer: StartServer and RestartServer create port holds and carry a
// StartOutcome that the panel adopts the same way (SPEC-0005 D50, D59).
func startsServer(action string) bool { return action == ActionStart || action == ActionRestart }

// installOutcome stores the outcome of an install command in its own row
// (its history) and, if it is the server's current attempt, in the
// server's install status; never in runtime_state (D43).
func (s *Service) installOutcome(ctx context.Context, tx pgx.Tx, cmd store.LockCommandRow, code *string, out *daemonv1.InstallOutcome, now time.Time) error {
	q := store.New(tx)
	var exit *int32
	tail, truncated := []string{}, false
	if out != nil {
		exit = out.ExitCode
		var cut bool
		tail, cut = boundTail(out.GetLogTail())
		truncated = out.GetLogTruncated() || cut
	}
	if err := q.SetCommandInstallOutcome(ctx, store.SetCommandInstallOutcomeParams{
		ID: cmd.ID, InstallExitCode: exit, InstallLogTail: tailJSON(tail), InstallLogTruncated: truncated,
	}); err != nil {
		return dbErr("command install outcome", err)
	}
	state := InstallSucceeded
	if code != nil {
		state = InstallFailed
	} else if exit == nil {
		// Without a script the node has no exit code to report.
		if skips, err := q.ServerSkipsInstall(ctx, cmd.ServerID); err != nil && !db.IsNoRows(err) {
			return dbErr("skip install", err)
		} else if skips {
			state = InstallSkipped
		}
	}
	n, err := q.SetInstallOutcome(ctx, store.SetInstallOutcomeParams{
		ID: cmd.ServerID, CommandID: &cmd.ID, InstallState: &state, InstallErrorCode: code,
		InstallExitCode: exit, InstallLogTail: tailJSON(tail), InstallLogTruncated: truncated, FinishedAt: &now,
	})
	if err != nil {
		return dbErr("install outcome", err)
	}
	if n == 0 {
		return nil // another attempt's result (D43): no install finished
	}
	// SPEC-0008 D5, D14: the finished (re)install of the current attempt,
	// reported by the node or settled by the panel (expired, lost); the
	// exit code is -1 when no installer exit was reported. The mail
	// OutboxWriter queues install_finished / reinstall_finished.
	name := genactivity.ServerInstallFinish
	if cmd.Action == ActionReinstall {
		name = genactivity.ServerReinstallFinish
	}
	exitCode := int64(-1)
	if exit != nil {
		exitCode = int64(*exit)
	}
	ev := genactivity.Event{Name: name, Actor: genactivity.Actor{Kind: genactivity.SystemActor}, ServerID: cmd.ServerID,
		Properties: map[string]any{"succeeded": code == nil, "exit_code": exitCode}}
	if err := s.record(ctx, tx, ev); err != nil {
		return err
	}
	if cmd.Action == ActionInstall {
		return settleCompletionStartTx(ctx, tx, s.Inserter, cmd.ServerID, nil, false, code == nil)
	}
	return nil
}

// queueFirstInstall enqueues InstallServer{reinstall: false} in the
// transaction that applies a successful CreateServer result (D11), if the
// server still waits for its first install.
func (s *Service) queueFirstInstall(ctx context.Context, tx pgx.Tx, serverID string, now time.Time) error {
	srv, err := s.load(ctx, tx, serverID)
	if err != nil {
		return err
	}
	if srv.InstallState != InstallPending || srv.Install.CommandID != nil {
		return nil
	}
	return s.queueInstall(ctx, tx, ids.New(ids.Command), srv, ActionInstall, now.Add(InstallExpiry), now)
}

// ApplyResult applies a final CommandResult idempotently by command ID. It
// updates last_command and, for create, provisioning; never runtime_state.
// A late result replaces command_lost (and expired).
func (s *Service) ApplyResult(ctx context.Context, tx pgx.Tx, nodeID string, res *daemonv1.CommandResult) (bool, error) {
	return s.ApplyStreamResult(ctx, tx, nodeID, res, nil)
}

// ApplyStreamResult applies a final result and reports unknown command IDs
// to the stream's logger when a callback is supplied.
func (s *Service) ApplyStreamResult(ctx context.Context, tx pgx.Tx, nodeID string, res *daemonv1.CommandResult, onUnrecognizedID func(string)) (bool, error) {
	applied, err := s.applyResult(ctx, tx, nodeID, res, false, onUnrecognizedID)
	var refusal *CommandResultRefusal
	if errors.As(err, &refusal) {
		return applied, ErrInvalidMessage
	}
	return applied, err
}

// applyResult is ApplyResult; keepArgv keeps the stored effective startup
// (a Hello whose start-outcome argv section was truncated, SPEC-0005 D60).
func (s *Service) applyResult(ctx context.Context, tx pgx.Tx, nodeID string, res *daemonv1.CommandResult, keepArgv bool, onUnrecognizedID func(string)) (bool, error) {
	if err := ValidateResult(res); err != nil {
		return false, err
	}
	var code *string
	if res.GetOutcome() == daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED {
		c := NodeCode(res.GetErrorCode())
		code = &c
	}
	cmd, ok, err := s.lockOwnCommand(ctx, tx, nodeID, res.GetCommandId(), "CommandResult", onUnrecognizedID)
	if !ok || err != nil {
		return false, err
	}
	// SPEC-0011 D41: a transfer outcome only on its own command (S-07).
	if (cmd.Action == "console") != (res.GetConsole() != nil) || res.GetNodeSettings() != nil || !validTransferOutcome(cmd.Action, res) ||
		!validDeleteFilesResult(cmd.Action, res) {
		return false, &CommandResultRefusal{Action: cmd.Action}
	}
	definitiveConsole := cmd.Action == "console" && cmd.ErrorCode != nil && *cmd.ErrorCode == string(apierrors.ConsoleWriteUncertain) && res.GetConsole().GetState() != daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN
	if cmd.Status == StatusSucceeded || (cmd.Status == StatusFailed && !lost(cmd) && !definitiveConsole) {
		return false, nil // already final: idempotent
	}
	if cmd.Action == "console" {
		state := "not_written"
		switch res.GetConsole().GetState() {
		case daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN:
			state = "written"
		case daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN:
			state = "uncertain"
		}
		if _, err := tx.Exec(ctx, `UPDATE servers.commands SET console_state=$2 WHERE id=$1`, cmd.ID, state); err != nil {
			return false, err
		}
	}
	if cmd.Action == ActionDeleteFiles && code == nil {
		if err := s.storeDeleteFilesOutcome(ctx, tx, cmd, res.GetDeleteServerFiles()); err != nil {
			return false, err
		}
	}
	q := store.New(tx)
	status := StatusSucceeded
	if code != nil {
		status = StatusFailed
	}
	if err := q.CompleteCommand(ctx, store.CompleteCommandParams{
		ID: cmd.ID, Status: status, ErrorCode: code, CompletedAt: ptr(s.Clock.Now()),
	}); err != nil {
		return false, dbErr("complete command", err)
	}
	now := s.Clock.Now()
	switch {
	case cmd.Action == ActionCreate:
		prov := ProvisioningReady
		if code != nil {
			prov = ProvisioningFailed
		}
		if err := q.SetProvisioning(ctx, store.SetProvisioningParams{ID: cmd.ServerID, Provisioning: prov, ErrorCode: code}); err != nil {
			return false, dbErr("set provisioning", err)
		}
		if code == nil {
			var source *string
			if err := tx.QueryRow(ctx, `SELECT from_backup_id FROM servers.servers WHERE id=$1`, cmd.ServerID).Scan(&source); err != nil {
				return false, err
			}
			if source != nil && s.Backups != nil {
				if err := s.Backups.ProvisionedTx(ctx, tx, cmd.ServerID, *source); err != nil {
					return false, err
				}
			} else if err := s.queueFirstInstall(ctx, tx, cmd.ServerID, now); err != nil {
				return false, err
			}
		}
		if err := settleCompletionStartTx(ctx, tx, s.Inserter, cmd.ServerID, nil, code == nil, code == nil); err != nil {
			return false, err
		}
	case isInstall(cmd.Action):
		if err := s.installOutcome(ctx, tx, cmd, code, res.GetInstall(), now); err != nil {
			return false, err
		}
	case cmd.Action == ActionDelete:
		// SPEC-0005 D32, D62: success deletes the server, a failure records
		// it for the retry.
		if err := s.deleteOutcome(ctx, tx, nodeID, cmd, code); err != nil {
			return false, err
		}
	case startsServer(cmd.Action) && code == nil:
		completed := now
		if ts := res.GetCompletedAt(); ts != nil {
			completed = ts.AsTime()
		}
		// SPEC-0005 D59: the holds (allocation rows) before the server row.
		if err := s.startSucceeded(ctx, tx, cmd, res.GetStart()); err != nil {
			return false, err
		}
		if err := s.applyStartOutcome(ctx, tx, nodeID, cmd, res.GetStart(), completed, keepArgv); err != nil {
			return false, err
		}
	case startsServer(cmd.Action):
		if err := s.startTerminated(ctx, tx, cmd); err != nil {
			return false, err
		}
	case (cmd.Action == ActionStop || cmd.Action == ActionKill) && code == nil:
		// TASK-0653: an offline server has no state change that would say so.
		if err := q.ClearPendingStart(ctx, store.ClearPendingStartParams{ID: cmd.ServerID, NodeID: nodeID}); err != nil {
			return false, dbErr("clear pending start", err)
		}
	case cmd.Action == ActionUpdateResources:
		if err := s.applyUpdateResult(ctx, tx, nodeID, cmd, code, res.GetResourceUpdate()); err != nil {
			return false, err
		}
	case isTransferAction(cmd.Action):
		// SPEC-0011 D6, D27: lost results are settled from Hello the same
		// way (CommandStatus, kept 7 days).
		if err := s.applyTransferResult(ctx, tx, cmd, code, res); err != nil {
			return false, err
		}
	}
	return true, nil
}

// nodeCode is the form of every code in the catalog.
var nodeCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// ValidNodeCode reports whether code can be an error code of a node. A node can
// be newer than the panel, for example after a rollback of the panel, so the code
// need not be in the catalog of the panel.
func ValidNodeCode(code string) bool { return nodeCode.MatchString(code) }

// NodeCode returns the code of a node to store and show: itself, or runtime_failed
// for one that is not in the catalog. This is also what a node says when it has
// no better code.
func NodeCode(code string) string {
	if !KnownCode(code) {
		return string(apierrors.RuntimeFailed)
	}
	return code
}

// KnownCode reports whether code is in the catalog.
func KnownCode(code string) bool {
	_, ok := apierrors.Describe(apierrors.Code(code))
	return ok
}

// ValidateResult checks a CommandResult without state: a known outcome, an error
// code exactly when it failed, a valid completion time. The code of a newer node
// may be missing in the catalog; it is stored as a general one (NodeCode).
func ValidateResult(res *daemonv1.CommandResult) error {
	if outcome := res.GetNodeSettings(); outcome != nil {
		if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || outcome.GetSettingsRevision() == 0 || res.GetConsole() != nil || res.GetResourceUpdate() != nil || res.GetStart() != nil || res.GetInstall() != nil || res.GetBackup() != nil || res.GetRestore() != nil || res.GetSnapshots() != nil || res.GetManagement() != nil {
			return ErrInvalidMessage
		}
	}
	if ts := res.GetCompletedAt(); ts != nil && !ts.IsValid() {
		return ErrInvalidMessage
	}
	switch res.GetOutcome() {
	case daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED:
		if res.GetErrorCode() != "" {
			return ErrInvalidMessage
		}
	case daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED:
		if !ValidNodeCode(res.GetErrorCode()) {
			return ErrInvalidMessage
		}
	default:
		return ErrInvalidMessage
	}
	if o := res.GetStart(); o != nil {
		if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || ValidateStartOutcome(o) != nil {
			return ErrInvalidMessage
		}
	}
	if o := res.GetResourceUpdate(); o != nil && ValidateUpdateOutcome(o) != nil {
		return ErrInvalidMessage
	}
	if o := res.GetDeleteServerFiles(); o != nil && (res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || ValidateDeleteFilesOutcome(o) != nil) {
		return ErrInvalidMessage
	}
	if o := res.GetConsole(); o != nil {
		switch o.GetState() {
		case daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN:
			if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || o.GetBytesWritten() == 0 || o.GetBytesWritten() > 1025 {
				return ErrInvalidMessage
			}
		case daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN:
			code := res.GetErrorCode()
			if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || o.GetBytesWritten() != 0 || (code != "server_not_running" && code != "validation_failed" && code != "not_found") {
				return ErrInvalidMessage
			}
		case daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN:
			if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || res.GetErrorCode() != "console_write_uncertain" || o.GetBytesWritten() > 1025 {
				return ErrInvalidMessage
			}
		default:
			return ErrInvalidMessage
		}
	}
	return nil
}

// ValidateCommandStatus checks a Hello command entry without state: an open
// entry has no result and a valid deadline if any; a finished one has a
// valid result for the same command. A fenced entry names its attempt and is
// finished; it carries the attempt's receipt when the attempt reached one
// (D63: the daemon fences every finished restore and download).
func ValidateCommandStatus(st *daemonv1.CommandStatus) error {
	if st.GetFenced() {
		if st.GetOpen() || st.GetAttemptId() == "" || len(st.GetAttemptId()) > 64 {
			return ErrInvalidMessage
		}
		if st.GetResult() == nil {
			return nil
		}
	}
	if !st.GetOpen() {
		if st.GetResult() == nil || st.GetResult().GetCommandId() != st.GetCommandId() {
			return ErrInvalidMessage
		}
		return ValidateResult(st.GetResult())
	}
	if st.GetResult() != nil {
		return ErrInvalidMessage
	}
	if d := st.GetExecutionDeadline(); d != nil && !d.IsValid() {
		return ErrInvalidMessage
	}
	return nil
}

// ApplyCommandStatus applies one Hello command entry: an open entry marks
// the command accepted and binds it to this Hello session (D25); a finished
// one applies its result. keepArgv is HelloTruncation.start_outcome_argv
// (SPEC-0005 D60): the truncated argv never replaces the stored one.
// onUnrecognizedID collects malformed IDs and IDs absent from the node's
// commands for Hello logging.
func (s *Service) ApplyCommandStatus(ctx context.Context, tx pgx.Tx, nodeID string, helloSession int64, st *daemonv1.CommandStatus, keepArgv bool, onUnrecognizedID func(string)) (bool, error) {
	if !st.GetOpen() {
		if st.GetResult() == nil {
			return false, ErrInvalidMessage
		}
		if st.GetResult().GetCommandId() != st.GetCommandId() {
			return false, ErrInvalidMessage
		}
		return s.applyResult(ctx, tx, nodeID, st.GetResult(), keepArgv, onUnrecognizedID)
	}
	if st.GetResult() != nil {
		return false, ErrInvalidMessage
	}
	var deadline *time.Time
	if d := st.GetExecutionDeadline(); d != nil {
		if !d.IsValid() {
			return false, ErrInvalidMessage
		}
		t := d.AsTime()
		deadline = &t
	}
	cmd, ok, err := s.lockOwnCommand(ctx, tx, nodeID, st.GetCommandId(), "Hello command entry", onUnrecognizedID)
	if !ok || err != nil {
		return false, err
	}
	switch {
	case cmd.Status == StatusPending, cmd.Status == StatusSent, cmd.Status == StatusAccepted, lost(cmd):
	default:
		return false, nil
	}
	return true, s.markAccepted(ctx, tx, cmd, deadline, &helloSession)
}

// RuntimeState maps a reported state; UNSPECIFIED is rejected.
func RuntimeState(st daemonv1.ServerState) (string, error) {
	switch st {
	case daemonv1.ServerState_SERVER_STATE_OFFLINE:
		return "offline", nil
	case daemonv1.ServerState_SERVER_STATE_STARTING:
		return "starting", nil
	case daemonv1.ServerState_SERVER_STATE_RUNNING:
		return "running", nil
	case daemonv1.ServerState_SERVER_STATE_STOPPING:
		return "stopping", nil
	default:
		return "", ErrInvalidMessage
	}
}

// ApplyStateChange applies one in-order ServerStateChanged event; an event
// for a server of another node is dropped (S-04).
func (s *Service) ApplyStateChange(ctx context.Context, tx pgx.Tx, nodeID string, ev *daemonv1.ServerStateChanged) (bool, error) {
	state, err := RuntimeState(ev.GetState())
	if err != nil {
		return false, err
	}
	if !ids.Valid(ids.Server, ev.GetServerId()) {
		s.Logger.WarnContext(ctx, "event with a malformed server ID dropped", "node_id", nodeID)
		return false, nil
	}
	if ev.GetState() == daemonv1.ServerState_SERVER_STATE_OFFLINE {
		// SPEC-0005 D44, D59: the container is gone; the holds (allocation
		// rows) are settled before the server row is written (lock order).
		// Only a server of this node (S-04).
		if node, err := store.New(tx).ServerNode(ctx, ev.GetServerId()); err == nil && node == nodeID {
			if err := s.holdsOffline(ctx, tx, nodeID, ev.GetServerId()); err != nil {
				return false, err
			}
		} else if err != nil && !db.IsNoRows(err) {
			return false, dbErr("server node", err)
		}
	}
	n, err := store.New(tx).SetRuntimeState(ctx, store.SetRuntimeStateParams{
		ID: ev.GetServerId(), NodeID: nodeID, RuntimeState: state, ObservedGeneration: clampGen(ev.GetObservedGeneration()),
	})
	if err != nil {
		return false, dbErr("set runtime state", err)
	}
	if n == 0 {
		s.logForeign(ctx, tx, "event", nodeID, ev.GetServerId())
		return false, nil
	}
	if ev.GetState() == daemonv1.ServerState_SERVER_STATE_OFFLINE {
		if err := s.applyExit(ctx, tx, nodeID, ev); err != nil {
			return false, err
		}
	}
	return true, nil
}

// ValidExitReason reports whether an event's exit reason is absent or set
// (UNSPECIFIED is rejected).
func ValidExitReason(ev *daemonv1.ServerStateChanged) bool {
	return ev.ExitReason == nil || ev.GetExitReason() != daemonv1.ExitReason_EXIT_REASON_UNSPECIFIED
}

// KnownExitReason reports whether the panel can store the exit reason r.
func KnownExitReason(r daemonv1.ExitReason) bool {
	_, ok := exitReasons[r]
	return ok
}

// ValidateObservations rejects a Hello whose observations are malformed.
func ValidateObservations(obs []*daemonv1.ServerObservation) error {
	for _, o := range obs {
		if _, err := RuntimeState(o.GetState()); err != nil {
			return err
		}
	}
	return nil
}

// LockNodeServers locks every server of the node in ID order, together with
// each server that has moved to another node but has an open transfer cleanup,
// an uncertain resource update or one of commandIDs on this one. The caller
// holds the node row; commandIDs are the commands and backup operations its
// message names, of which only the node's own ones that are not final count
// (S-04): a server that left the node with nothing open is not touched. A
// transaction that reaches several of these servers calls it before the first
// of them: the daemon's lists have their own order, one server can be in more
// than one list, and the node row does not hold back an egg update or a mount
// change, which take their servers in ID order (doc.go).
func (s *Service) LockNodeServers(ctx context.Context, tx pgx.Tx, nodeID string, commandIDs []string) error {
	_, err := store.New(tx).LockNodeServers(ctx, store.LockNodeServersParams{NodeID: nodeID, CommandIds: commandIDs})
	return dbErr2("lock servers of node", err)
}

// LockNodeServersAndCores is LockNodeServers for a Hello, which also changes
// the dedicated cores of these servers, some of them on other nodes.
func (s *Service) LockNodeServersAndCores(ctx context.Context, tx pgx.Tx, nodeID string, commandIDs []string) error {
	list, err := store.New(tx).LockNodeServers(ctx, store.LockNodeServersParams{NodeID: nodeID, CommandIds: commandIDs})
	if err != nil {
		return dbErr("lock servers of node", err)
	}
	_, err = lockServerCores(ctx, tx, list...)
	return err
}

// ApplySnapshot sets runtime_state of every server of the node from the
// Hello observations; servers missing from the list become unknown and
// observations of other nodes' servers are dropped (D19, S-04).
func (s *Service) ApplySnapshot(ctx context.Context, tx pgx.Tx, nodeID string, obs []*daemonv1.ServerObservation) error {
	q := store.New(tx)
	keep := make([]string, 0, len(obs))
	for _, o := range obs {
		state, err := RuntimeState(o.GetState())
		if err != nil {
			return err
		}
		if !ids.Valid(ids.Server, o.GetServerId()) {
			s.Logger.WarnContext(ctx, "Hello observation with a malformed server ID dropped", "node_id", nodeID)
			continue
		}
		n, err := q.SetRuntimeState(ctx, store.SetRuntimeStateParams{
			ID: o.GetServerId(), NodeID: nodeID, RuntimeState: state, ObservedGeneration: clampGen(o.GetObservedGeneration()),
		})
		if err != nil {
			return dbErr("snapshot", err)
		}
		if n == 0 {
			s.logForeign(ctx, tx, "Hello observation", nodeID, o.GetServerId())
			continue
		}
		keep = append(keep, o.GetServerId())
	}
	if _, err := q.SetUnknownExcept(ctx, store.SetUnknownExceptParams{NodeID: nodeID, Keep: keep}); err != nil {
		return dbErr("snapshot unknown", err)
	}
	// D76: reconcile after the authoritative snapshot, including a suspended
	// server omitted by a daemon still holding its old unsuspended spec.
	_, err := s.reconcileSuspensions(ctx, tx, nodeID)
	return err
}

func clampGen(g uint64) int64 {
	if g > 1<<62 {
		return 1 << 62
	}
	return int64(g)
}

// DeliveryOutcome tells the delivery job what to do next.
type DeliveryOutcome struct {
	Done  bool
	Retry time.Duration
}

// Deliver runs one delivery attempt of a command (outside any
// transaction): it expires the command at expires_at, sends it otherwise
// and asks to be run again after ResendAfter until it is accepted.
func (s *Service) Deliver(ctx context.Context, cmdID string) (DeliveryOutcome, error) {
	cmd, err := store.New(s.Pool).GetCommand(ctx, cmdID)
	if db.IsNoRows(err) {
		return DeliveryOutcome{Done: true}, nil
	}
	if err != nil {
		return DeliveryOutcome{}, dbErr("get command", err)
	}
	if cmd.Status != StatusPending && cmd.Status != StatusSent {
		return DeliveryOutcome{Done: true}, nil
	}
	now := s.Clock.Now()
	if !now.Before(cmd.ExpiresAt) {
		if err := s.expire(ctx, cmdID); err != nil {
			return DeliveryOutcome{}, err
		}
		return DeliveryOutcome{Done: true}, nil
	}
	msg := &daemonv1.Command{CommandId: cmd.ID, ExpiresAt: timestamppb.New(cmd.ExpiresAt)}
	gen := uint64(cmd.Generation) //nolint:gosec // generation >= 1 (check constraint)
	switch cmd.Action {
	case "console":
		var line string
		if err := s.Pool.QueryRow(ctx, `SELECT console_line FROM servers.commands WHERE id=$1`, cmd.ID).Scan(&line); err != nil {
			return DeliveryOutcome{}, err
		}
		msg.Action = &daemonv1.Command_SendConsoleCommand{SendConsoleCommand: &daemonv1.SendConsoleCommand{ServerId: cmd.ServerID, Command: line, IdempotencyKey: cmd.ID}}
	case ActionCreate:
		msg.Action = &daemonv1.Command_CreateServer{CreateServer: &daemonv1.CreateServer{ServerId: cmd.ServerID, Generation: gen}}
	case ActionStart:
		msg.Action = &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: cmd.ServerID, Generation: gen}}
	case ActionStop:
		msg.Action = &daemonv1.Command_StopServer{StopServer: &daemonv1.StopServer{ServerId: cmd.ServerID}}
	case ActionRestart:
		msg.Action = &daemonv1.Command_RestartServer{RestartServer: &daemonv1.RestartServer{ServerId: cmd.ServerID, Generation: gen}}
	case ActionKill:
		msg.Action = &daemonv1.Command_KillServer{KillServer: &daemonv1.KillServer{ServerId: cmd.ServerID}}
	case ActionDelete:
		// S-04: only on the stream of the command's node, which is the
		// server's node (the command row is bound to it).
		msg.Action = &daemonv1.Command_DeleteServer{DeleteServer: &daemonv1.DeleteServer{ServerId: cmd.ServerID}}
	case ActionUpdateResources:
		u, err := store.New(s.Pool).GetResourceUpdate(ctx, cmd.ID)
		if db.IsNoRows(err) {
			return DeliveryOutcome{Done: true}, nil
		}
		if err != nil {
			return DeliveryOutcome{}, dbErr("get resource update", err)
		}
		upd, err := s.updateMessage(ctx, u)
		if err != nil {
			return DeliveryOutcome{}, err
		}
		msg.Action = &daemonv1.Command_UpdateResources{UpdateResources: upd}
	case ActionInstall, ActionReinstall:
		msg.Action = &daemonv1.Command_InstallServer{InstallServer: &daemonv1.InstallServer{
			ServerId: cmd.ServerID, Generation: gen, Reinstall: cmd.Action == ActionReinstall,
		}}
	case ActionDeleteFiles:
		action, err := s.deleteFilesMessage(ctx, cmd)
		if err != nil {
			return DeliveryOutcome{}, err
		}
		msg.Action = action
	case ActionTransferPrepare, ActionTransferOut, ActionTransferCommit, ActionTransferCancel, ActionTransferCleanup:
		// SPEC-0011 D11, D27 (S-04): only on the stream of the command's
		// node, which the engine chose by the command's side.
		current, err := s.transferMessage(ctx, cmd, msg)
		if err != nil {
			return DeliveryOutcome{}, err
		}
		if !current {
			return DeliveryOutcome{Retry: max(cmd.ExpiresAt.Sub(now), time.Second)}, nil
		}
	default:
		return DeliveryOutcome{Done: true}, nil
	}
	remaining := cmd.ExpiresAt.Sub(now)
	if s.Sender == nil {
		return DeliveryOutcome{Retry: min(retryBackoff(now.Sub(cmd.CreatedAt)), remaining)}, nil
	}
	if sendErr := s.Sender.Send(ctx, cmd.NodeID, msg); sendErr != nil {
		// Not connected or the outbound queue is full: retry with backoff
		// until expires_at.
		s.Logger.DebugContext(ctx, "command not delivered yet", "command_id", cmd.ID, "node_id", cmd.NodeID, "reason", sendErr.Error())
		return DeliveryOutcome{Retry: min(retryBackoff(now.Sub(cmd.CreatedAt)), remaining)}, nil
	}
	if _, err := store.New(s.Pool).MarkCommandSent(ctx, store.MarkCommandSentParams{ID: cmd.ID, Now: &now}); err != nil {
		return DeliveryOutcome{}, dbErr("mark sent", err)
	}
	return DeliveryOutcome{Retry: min(ResendAfter, remaining)}, nil
}

// retryBackoff grows with the command's age: 1 s up to ResendAfter.
func retryBackoff(age time.Duration) time.Duration {
	return min(max(age/10, time.Second), ResendAfter)
}

// expire marks a command that was not accepted before expires_at as expired
// (command_expired); a create also fails provisioning.
func (s *Service) expire(ctx context.Context, cmdID string) error {
	return s.inNodeOrder(ctx, cmdID, func(tx pgx.Tx, cmd store.LockCommandRow, _ infra.Liveness) error {
		q := store.New(tx)
		if cmd.Status != StatusPending && cmd.Status != StatusSent {
			return nil
		}
		now := s.Clock.Now()
		if now.Before(cmd.ExpiresAt) {
			return nil
		}
		code := string(apierrors.CommandExpired)
		if err := q.CompleteCommand(ctx, store.CompleteCommandParams{ID: cmd.ID, Status: StatusExpired, ErrorCode: &code, CompletedAt: &now}); err != nil {
			return dbErr("expire command", err)
		}
		switch {
		case cmd.Action == ActionCreate:
			if err := q.SetProvisioning(ctx, store.SetProvisioningParams{ID: cmd.ServerID, Provisioning: ProvisioningFailed, ErrorCode: &code}); err != nil {
				return err
			}
			return settleCompletionStartTx(ctx, tx, s.Inserter, cmd.ServerID, nil, false, false)
		case isInstall(cmd.Action):
			// An install not accepted before expires_at (§ Behavior 5.5).
			return s.installOutcome(ctx, tx, cmd, &code, nil, now)
		case cmd.Action == ActionUpdateResources:
			return s.updateFailedBy(ctx, tx, cmd.ID, code)
		case startsServer(cmd.Action):
			// SPEC-0005 D66: command_expired before acceptance is terminal.
			return s.startTerminated(ctx, tx, cmd)
		case cmd.Action == ActionDelete:
			return s.deleteOutcome(ctx, tx, cmd.NodeID, cmd, &code)
		case isTransferAction(cmd.Action):
			return s.applyTransferResult(ctx, tx, cmd, &code, &daemonv1.CommandResult{})
		}
		return nil
	})
}

// Sweep expires undelivered commands and marks accepted commands without a
// result command_lost 60 s after their execution deadline, unless the node
// is online and its current Hello session listed the command as open (D25).
//
// Both scans page through their candidates by ID (keyset), so candidates
// that stay open (an online node listed them in its current Hello) never
// hide later ones. One sweep looks at most SweepMaxPages pages per scan.
func (s *Service) Sweep(ctx context.Context) error {
	now := s.Clock.Now()
	q := store.New(s.Pool)
	after := ""
	for range SweepMaxPages {
		page, err := q.ExpirableCommands(ctx, store.ExpirableCommandsParams{Now: now, After: after, Max: sweepPage})
		if err != nil {
			return dbErr("expirable", err)
		}
		for _, id := range page {
			if err := s.expire(ctx, id); err != nil {
				return err
			}
		}
		if len(page) < sweepPage {
			break
		}
		after = page[len(page)-1]
	}
	after = ""
	for range SweepMaxPages {
		page, err := q.LostCandidates(ctx, store.LostCandidatesParams{Cutoff: ptr(now.Add(-LostGrace)), After: after, Max: sweepPage})
		if err != nil {
			return dbErr("lost candidates", err)
		}
		for _, c := range page {
			if err := s.markLost(ctx, c.ID); err != nil {
				return err
			}
		}
		if len(page) < sweepPage {
			break
		}
		after = page[len(page)-1].ID
	}
	// SPEC-0005 D49, D62: every command sweep also re-queues deletions.
	if err := s.SweepDeletions(ctx); err != nil {
		return err
	}
	if err := s.sweepSuspensions(ctx); err != nil {
		return err
	}
	// A failed spec sync holds back no transfer.
	syncErr := s.sweepSpecSyncs(ctx)
	// SPEC-0011 D10, D24, D27: due transfers and open cleanup records.
	return errors.Join(syncErr, s.SweepTransfers(ctx))
}

const sweepPage = 500

// SweepMaxPages bounds one sweep: 200 pages of 500 = 100 000 candidates
// per scan. Every sweep restarts at the first ID; more kept-open candidates
// than that delay later ones (known limit, internal/panel/doc.go).
const SweepMaxPages = 200

// inNodeOrder runs fn with the command's node row and then the command row
// locked, the panel's lock order (internal/panel/doc.go): Hello and message
// processing lock the node first too. The node ID is read without a lock
// first; command rows never change their node.
func (s *Service) inNodeOrder(ctx context.Context, cmdID string, fn func(tx pgx.Tx, cmd store.LockCommandRow, live infra.Liveness) error) error {
	ref, err := store.New(s.Pool).GetCommand(ctx, cmdID)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return dbErr("get command", err)
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		live, err := s.Infra.LockLiveness(ctx, tx, ref.NodeID)
		if err != nil {
			return err
		}
		cmd, err := store.New(tx).LockCommand(ctx, store.LockCommandParams{ID: cmdID, NodeID: ref.NodeID})
		if db.IsNoRows(err) {
			return nil // gone, or no longer on that node: nothing to sweep
		}
		if err != nil {
			return dbErr("lock command", err)
		}
		return fn(tx, cmd, live)
	})
}

func (s *Service) markLost(ctx context.Context, cmdID string) error {
	return s.inNodeOrder(ctx, cmdID, func(tx pgx.Tx, cmd store.LockCommandRow, live infra.Liveness) error {
		q := store.New(tx)
		now := s.Clock.Now()
		if cmd.Status != StatusAccepted || cmd.ExecutionDeadline == nil || now.Before(cmd.ExecutionDeadline.Add(LostGrace)) {
			return nil
		}
		if live.Online(now) && cmd.OpenHelloSession != nil && *cmd.OpenHelloSession == live.HelloSession {
			return nil // the node is online and its current Hello listed it open
		}
		code := string(apierrors.CommandLost)
		if err := q.CompleteCommand(ctx, store.CompleteCommandParams{ID: cmd.ID, Status: StatusFailed, ErrorCode: &code, CompletedAt: &now}); err != nil {
			return dbErr("lose command", err)
		}
		switch {
		case cmd.Action == ActionCreate:
			if err := q.SetProvisioning(ctx, store.SetProvisioningParams{ID: cmd.ServerID, Provisioning: ProvisioningFailed, ErrorCode: &code}); err != nil {
				return err
			}
			return settleCompletionStartTx(ctx, tx, s.Inserter, cmd.ServerID, nil, false, false)
		case isInstall(cmd.Action):
			return s.installOutcome(ctx, tx, cmd, &code, nil, now)
		case cmd.Action == ActionUpdateResources:
			// D55: the result is unknown; reservations stay, the server
			// stays fenced until a Hello settles it.
			return s.updateCommandLost(ctx, tx, cmd.ID)
		case startsServer(cmd.Action):
			// SPEC-0005 D44, D66: a locally declared command_lost is not an
			// authoritative absence: the node may be disconnected while its
			// start still binds the ports. The holds stay (pending or
			// releasing, tied to this command) until a Hello shows the
			// command finished or absent and no binding (ApplyAppliedPorts),
			// the offline event of the server, or a fence settles them.
			return nil
		case cmd.Action == ActionDelete:
			return s.deleteOutcome(ctx, tx, cmd.NodeID, cmd, &code)
		case isTransferAction(cmd.Action):
			return s.applyTransferResult(ctx, tx, cmd, &code, &daemonv1.CommandResult{})
		}
		return nil
	})
}
