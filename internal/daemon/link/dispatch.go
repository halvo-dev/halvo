package link

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/version"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type dispatchJob struct {
	command  *daemonv1.Command
	action   string
	stop     bool
	deadline time.Time
}
type dispatchSlots struct {
	normal, stop int
	queue        []dispatchJob
}

// dispatcher reserves independent stop capacity for each server. It never
// waits for an actor from the stream reader, preserves FIFO admission per
// server, and bounds every outstanding RPC.
type dispatcher struct {
	mu           sync.Mutex
	slots        map[string]*dispatchSlots
	normal, stop int
	wg           sync.WaitGroup
	ctx          context.Context
	backend      Backend
	send         func(*daemonv1.ConnectRequest)
	// log is nil in tests that construct a dispatcher directly.
	log *slog.Logger
}

func (d *dispatcher) logger() *slog.Logger {
	if d.log == nil {
		return slog.Default()
	}
	return d.log
}

// logOutcome records what the daemon answers to a command; only IDs, the
// action and catalog codes, never command payloads.
// A report from the journal has no action at hand; it is then left out.
func (d *dispatcher) logOutcome(id, action string, message *daemonv1.ConnectRequest) {
	log := d.logger().With("command_id", id)
	if action != "" {
		log = log.With("action", action)
	}
	if a := message.GetCommandAccepted(); a != nil {
		log.Info("command accepted")
		return
	}
	if r := message.GetCommandResult(); r != nil {
		if r.GetOutcome() == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			log.Info("command succeeded")
		} else {
			log.Warn("command failed", "error_code", r.GetErrorCode())
		}
	}
}

func (d *dispatcher) submit(command *daemonv1.Command) {
	id, action, err := validateCommand(command)
	if err != nil {
		d.logger().Warn("command rejected", "command_id", command.GetCommandId(), "error_code", runtime.Code(err))
		d.send(commandFailure(command, err))
		return
	}
	d.logger().Info("command received", "command_id", command.GetCommandId(), "server_id", id, "action", action)
	if action == actionLinkToken {
		id = actionLinkToken + ":" + id // a queue of its own
	}
	d.mu.Lock()
	if d.slots == nil {
		d.slots = map[string]*dispatchSlots{}
	}
	slots := d.slots[id]
	fresh := slots == nil
	if fresh {
		slots = &dispatchSlots{}
	}
	isStop := server.Reserved(action)
	full := (!isStop && (slots.normal >= 4 || d.normal >= 256)) || (isStop && (slots.stop >= 2 || d.stop >= 128))
	switch action {
	case "node-settings":
		full = slots.normal >= 4
	case actionLinkToken:
		full = slots.normal >= linkTokenSlots
	}
	if full {
		d.mu.Unlock()
		d.logger().Warn("command failed", "command_id", command.GetCommandId(), "action", action, "error_code", "server_busy")
		d.send(commandFailure(command, runtime.Failure("server_busy")))
		return
	}
	d.slots[id] = slots
	if isStop {
		slots.stop++
		d.stop++
	} else {
		slots.normal++
		if countsForNode(action) {
			d.normal++
		}
	}
	budget := 3 * time.Second
	if action == "node-settings" {
		budget = server.NodeSettingsWindow
	}
	slots.queue = append(slots.queue, dispatchJob{command: command, action: action, stop: isStop, deadline: time.Now().Add(budget)})
	if fresh {
		d.wg.Add(1)
	}
	d.mu.Unlock()
	if fresh {
		go d.run(id, slots)
	}
}

// countsForNode reports whether a command counts toward the node's limit of
// normal commands. The others have a queue and a limit of their own.
func countsForNode(action string) bool {
	return action != "node-settings" && action != actionLinkToken
}

func (d *dispatcher) run(id string, slots *dispatchSlots) {
	defer d.wg.Done()
	for {
		d.mu.Lock()
		if len(slots.queue) == 0 {
			delete(d.slots, id)
			d.mu.Unlock()
			return
		}
		job := slots.queue[0]
		slots.queue = slots.queue[1:]
		d.mu.Unlock()
		// Queue time consumes normal-command admission time. Stops retain their
		// reserved bounded RPC budget after preceding deliveries have settled.
		deadline := job.deadline
		if job.stop {
			deadline = time.Now().Add(3 * time.Second)
		}
		ctx, cancel := context.WithDeadline(d.ctx, deadline)
		var message *daemonv1.ConnectRequest
		var err error
		if ctx.Err() == nil {
			message, err = d.backend.Submit(ctx, job.command)
		} else {
			err = runtime.Failure("server_busy")
		}
		cancel()
		if err != nil {
			message = commandFailure(job.command, err)
		}
		d.logOutcome(job.command.GetCommandId(), job.action, message)
		d.send(message)
		d.mu.Lock()
		if job.stop {
			slots.stop--
			d.stop--
		} else {
			slots.normal--
			if countsForNode(job.action) {
				d.normal--
			}
		}
		d.mu.Unlock()
	}
}
func commandFailure(command *daemonv1.Command, err error) *daemonv1.ConnectRequest {
	r := &daemonv1.CommandResult{CommandId: command.GetCommandId(), Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, ErrorCode: runtime.Code(err), CompletedAt: timestamppb.Now()}
	if _, comparison := command.GetAction().(*daemonv1.Command_CompareBackup); comparison {
		r.CompareBackup = &daemonv1.CompareBackupOutcome{}
	}
	if u := command.GetUpdateDaemon(); u != nil {
		// SPEC-0012 D16: every UpdateDaemon result carries its outcome; a
		// refusal here never started the run.
		installed := strings.TrimPrefix(version.Version, "v")
		r.UpdateDaemon = &daemonv1.UpdateDaemonOutcome{FromVersion: installed, ToVersion: installed}
		if ids.Valid(ids.UpdateRun, u.GetRunId()) {
			r.UpdateDaemon.RunId = u.GetRunId()
		}
	}
	if _, console := command.GetAction().(*daemonv1.Command_SendConsoleCommand); console {
		r.ErrorCode = server.ConsoleRefusalCode(err)
		r.Console = &daemonv1.ConsoleCommandOutcome{State: daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN}
		if r.ErrorCode == "console_write_uncertain" {
			r.Console.State = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN
		}
	}
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: r}}
}
