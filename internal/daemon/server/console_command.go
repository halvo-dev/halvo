package server

import (
	"context"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

func validConsoleCommand(c *daemonv1.SendConsoleCommand) bool {
	if len(c.GetCommand()) == 0 || len(c.GetCommand()) > 1024 || !utf8.ValidString(c.GetCommand()) || len(c.GetIdempotencyKey()) == 0 || len(c.GetIdempotencyKey()) > 128 || !utf8.ValidString(c.GetIdempotencyKey()) {
		return false
	}
	return !strings.ContainsFunc(c.GetCommand(), unicode.IsControl) && !strings.ContainsFunc(c.GetIdempotencyKey(), unicode.IsControl)
}

// takesCommands reports that a console command may be written: the server is
// running, or it is still starting although its start is done, for example
// because its started line never matches (SPEC-0007 D81).
func (a *actor) takesCommands() bool {
	return a.record.State == daemonv1.ServerState_SERVER_STATE_RUNNING ||
		a.record.State == daemonv1.ServerState_SERVER_STATE_STARTING && len(a.open("start")) == 0
}

func (a *actor) acceptConsole(req request) error {
	v := req.command.GetSendConsoleCommand()
	now := time.Now()
	effect, err := a.manager.options.Store.ConsoleEffect(a.ctx(), a.id, v.GetIdempotencyKey())
	if err != nil {
		return journalError{err}
	}
	if effect == nil {
		a.inputMu.Lock()
		allowed := a.inputBucket.Allow(now)
		a.inputMu.Unlock()
		if !allowed {
			return reject(req, runtime.Failure("validation_failed"))
		}
	}
	c := &store.Command{ID: req.command.GetCommandId(), ServerID: a.id, Action: "console", ReceivedAt: now, ExecutionDeadline: now.Add(5 * time.Second), Console: &store.ConsoleWrite{Key: v.GetIdempotencyKey(), State: daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN}}
	c, fresh, err := a.manager.options.Store.Accept(a.ctx(), c, req.command.GetExpiresAt().AsTime())
	if err != nil {
		return reject(req, err)
	}
	if !fresh {
		req.reply <- response{message: report(c)}
		return nil
	}
	// Refusals are durable too, but have no writing intent and no stdin effect.
	code := ""
	if a.spec == nil || len(a.record.Spec) == 0 {
		code = "not_found"
	} else if !a.takesCommands() || a.record.ObservationFailed || a.deleting || a.spec.GetSuspended() || a.writer == nil {
		code = "server_not_running"
	} else if j, e := a.manager.options.Store.RestoreFence(a.ctx(), a.id); e != nil {
		return e
	} else if j != nil {
		code = "server_not_running"
	}
	if code != "" {
		if err = a.finish(c, code); err != nil {
			return err
		}
		req.reply <- response{message: report(c)}
		return nil
	}
	a.pending = append(a.pending, c)
	req.reply <- response{message: report(c)}
	if err = a.hook("after:accepted", c); err != nil {
		return err
	}
	c.Console.Stop = v.GetCommand() == a.spec.GetStop().GetStdinCommand()
	if err = a.hook("before:writing", c); err != nil {
		return err
	}
	c.Phase = "writing"
	changed := []*store.Command{c}
	var event *daemonv1.ServerStateChanged
	if c.Console.Stop {
		// The durable stop intent and its original timer precede stdin too.
		// A restart must never mistake this intentional stop for a crash.
		stop := &store.Command{ID: "internal-stop:console:" + c.ID, ServerID: a.id, Action: "stop", Phase: "stopping", ReceivedAt: now, KillDeadline: now.Add(time.Duration(a.spec.GetStopTimeoutSeconds()) * time.Second), ExecutionDeadline: now.Add(time.Duration(a.spec.GetStopTimeoutSeconds())*time.Second + 30*time.Second), ContainerID: a.record.ContainerID}
		a.pending = append(a.pending, stop)
		changed = append(changed, stop)
		event = a.event(daemonv1.ServerState_SERVER_STATE_STOPPING, nil)
	}
	if err = a.commit(changed, event); err != nil {
		return err
	}
	if err = a.hook("before:console-write", c); err != nil {
		return err
	}
	writer, attachment := a.writer, a.attachment
	line := v.GetCommand()
	a.async(c, c.ExecutionDeadline, func(ctx context.Context) (any, error) {
		var count atomic.Uint32
		err := writer.enqueueConsole(ctx, line, 5*time.Second, func(ctx context.Context, line string) error {
			if counted, ok := attachment.(interface {
				InputBytes(context.Context, string) (uint32, error)
			}); ok {
				n, e := counted.InputBytes(ctx, line)
				count.Store(n)
				return e
			}
			e := attachment.Input(ctx, line)
			if e == nil {
				n := len(line) + 1
				if n > 1025 {
					return runtime.Failure("validation_failed")
				}
				count.Store(uint32(n))
			}
			return e
		}, true)
		return count.Load(), err
	})
	return nil
}

func (a *actor) consoleFinished(c *store.Command, r workResult) error {
	if err := a.hook("after:console-write", c); err != nil {
		return err
	}
	c.Console.BytesWritten, _ = r.value.(uint32)
	if notAttempted(r.err) {
		c.Phase = "not_written"
		code := "validation_failed"
		if runtime.Code(r.err) == "server_not_running" {
			code = "server_not_running"
		}
		changed := []*store.Command{c}
		var event *daemonv1.ServerStateChanged
		if c.Console.Stop {
			for _, stop := range a.open("stop") {
				if stop.ID == "internal-stop:console:"+c.ID {
					done(stop, "start_canceled")
					changed = append(changed, stop)
				}
			}
			if len(a.open("stop")) == 0 && a.record.State == daemonv1.ServerState_SERVER_STATE_STOPPING && !a.killIssued {
				// Back to the state before the stop line.
				state := daemonv1.ServerState_SERVER_STATE_RUNNING
				if a.record.ReadyAt.IsZero() {
					state = daemonv1.ServerState_SERVER_STATE_STARTING
				}
				event = a.event(state, nil)
			}
		}
		done(c, code)
		return a.commit(changed, event)
	}
	if r.err != nil {
		// An intent without a proven full write is never replayed, including
		// a lost transport completion. Do not infer zero bytes from an error.
		c.Console.State = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN
		return a.finish(c, "console_write_uncertain")
	}
	c.Console.State = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN
	if err := a.phase(c, "written"); err != nil {
		return err
	}
	return a.finish(c, "")
}

func (a *actor) resumeConsole(c *store.Command) error {
	code := "validation_failed"
	if c.Console == nil {
		c.Console = &store.ConsoleWrite{}
	}
	switch c.Phase {
	case "writing":
		c.Console.State = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN
		code = "console_write_uncertain"
	case "written":
		c.Console.State = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN
		code = ""
	default:
		c.Console.State = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN
	}
	return a.finish(c, code)
}

// Keep the catalog boundary explicit for transports that refuse admission.
func ConsoleRefusalCode(err error) string {
	switch code := runtime.Code(err); code {
	case "not_found", "server_not_running", "console_write_uncertain":
		return code
	case "validation_failed", "server_busy", "node_full", "rate_limited", "command_expired":
		return "validation_failed"
	default:
		// A lost acceptance response or storage error may follow the commit.
		// It cannot prove that stdin was untouched.
		return "console_write_uncertain"
	}
}
