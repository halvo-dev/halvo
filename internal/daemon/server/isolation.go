package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type journalError struct{ error }

func (e journalError) Unwrap() error { return e.error }

// Only database/corruption failures and explicit crash injection stop the node.
// Observation failures preserve the last durable state and retry locally.
func (a *actor) isolate(err error) bool {
	var journal journalError
	if errors.Is(err, ErrCrash) || errors.As(err, &journal) {
		a.manager.fatal(err)
		return false
	}
	a.stopMonitor()
	records, readErr := a.manager.options.Store.Servers(a.ctx())
	if readErr != nil {
		a.manager.fatal(readErr)
		return false
	}
	for _, record := range records {
		if record.ID == a.record.ID {
			a.record = record
			break
		}
	}
	a.record.ObservationFailed = true
	for _, command := range a.pending {
		// A live worker starts only after its phase was committed. It may
		// still read this command or retain it in actor.call callbacks; do
		// not replace or overwrite its row while it owns the operation.
		if a.work[command.ID] != nil {
			continue
		}
		// A failed atomic commit may have changed only the in-memory phase.
		// Resume the durable intent, especially an unconfirmed stop.
		durable, readErr := a.manager.options.Store.Command(a.ctx(), command.ID)
		if readErr != nil {
			a.manager.fatal(readErr)
			return false
		}
		if durable != nil {
			*command = *durable
		}
	}
	// An observation failure proves nothing about an operation's effects.
	// Keep every open intent (and its worker/holds) until its normal bounded
	// completion or recovery, rather than reporting an unfenced failure.
	// Only observation state changed. In particular, a backup worker may
	// have persisted newer fencing/receipt evidence than this actor's copy.
	if writeErr := a.commit(nil, nil); writeErr != nil {
		a.manager.fatal(writeErr)
		return false
	}
	a.killIssued = false
	a.killConfirmDeadline = time.Time{}
	if a.retryDelay == 0 {
		a.retryDelay = time.Second
	} else {
		a.retryDelay = backoff.Grow(a.retryDelay, time.Second, 30*time.Second)
	}
	a.retryAt = time.Now().Add(a.retryDelay)
	a.manager.options.Logger.Error("server observation failed", "server_id", a.record.ID, "error_code", runtime.Code(err), "error", err.Error(), "retry_in", a.retryDelay.String())
	return true
}
func (a *actor) retryObservation() error {
	if err := a.resume(); err != nil {
		return err
	}
	return a.recovered()
}
func (a *actor) recovered() error {
	a.record.ObservationFailed = false
	a.record.RecoveryPending = true
	if err := a.flushRecovery(); err != nil {
		return err
	}
	a.retryDelay = 0
	a.retryAt = time.Time{}
	return nil
}

func (a *actor) flushRecovery() error {
	// Recovery is an observation transition even if the runtime state is unchanged.
	event := &daemonv1.ServerStateChanged{ServerId: a.record.ID, State: a.record.State, ObservedGeneration: a.spec.GetGeneration(), OccurredAt: timestamppb.Now()}
	if event.GetState() == daemonv1.ServerState_SERVER_STATE_UNSPECIFIED {
		return fmt.Errorf("observation: no state")
	}
	if err := a.manager.options.Store.CommitRecovery(a.ctx(), a.record, event); err != nil {
		return journalError{err}
	}
	a.publishInputState()
	a.recoveryAt = time.Now().Add(30 * time.Second)
	return nil
}
func (a *actor) observe() (*runtime.Container, error) {
	ctx, cancel := context.WithTimeout(a.ctx(), 2*time.Second)
	defer cancel()
	return a.manager.options.Runtime.Find(ctx, a.id) // the deletion asks from outside the actor
}

// containerWriteTimeout bounds one server container write (create, start,
// remove), as for installer and fixup containers. Reads keep 2 s. Docker's
// overlay2 graphdriver, used with userns-remap (ADR-0028), took up to 3.2 s
// for a create on an Ubuntu 26.04 host (TASK-0028); the bound still holds a
// hung Docker to this server's actor.
const containerWriteTimeout = 10 * time.Second

// createContainer creates the server container. points are the mount points of
// a start, which stages the SPEC-0011 admin mounts; the CreateServer container
// has none (nil): it never runs and the first start removes it. For the same
// reason only a start needs a time zone that the node knows.
func (a *actor) createContainer(command string, points *mountPoints) (*runtime.Container, error) {
	launch, err := a.launch(command)
	if err != nil {
		return nil, err
	}
	if a.createFenced {
		// SPEC-0005 D63: no container is created for a server whose
		// deletion stopped its workers.
		return nil, runtime.Failure("server_deleting")
	}
	zone, known := a.zone()
	if !known && points != nil {
		return nil, runtime.Failure(codeZoneUnknown)
	}
	launch.Timezone = zone
	var skipped []store.SkippedMount
	if points != nil {
		launch.Mounts, skipped = a.prepareMounts(points)
		launch.ImageID = points.imageID
	}
	ctx, cancel := context.WithTimeout(a.ctx(), containerWriteTimeout)
	defer cancel()
	observed, err := a.manager.options.Runtime.Create(ctx, a.spec, launch)
	if err == nil && observed != nil {
		// The bindings and the skipped mounts belong to this container
		// identity (D44, D60; SPEC-0011 D19): journaled with the record, so
		// a start resumed after a daemon restart still reports them. Behind a
		// guard of its own the container publishes nothing itself: its ports
		// are those the guard was made for.
		a.record.Ports = storeBindings(launch.Ports)
		if a.guarded() {
			a.record.Ports = storeBindings(a.guardedPorts)
		}
		a.record.SkippedMounts = skipped
		// SPEC-0014 D49: the weight Docker kept for this container, read
		// back from its inspection (review L3: Docker discards a weight its
		// cgroup cannot apply, with only a create warning).
		a.record.IOWeight = observed.IOWeight
	} else if points != nil {
		a.releaseMounts()
	}
	return observed, err
}

func (a *actor) runtimeFailure(command *store.Command, err error) error {
	// Expected policy/catalog rejections finish only this command. Transport and
	// observation failures quarantine the server until reconciliation succeeds.
	if runtime.Code(err) != "runtime_failed" {
		return a.finish(command, runtime.Code(err))
	}
	return err
}
func defaultLogger(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		return slog.Default()
	}
	return logger
}

// Setup deadlines stop applying after a successful hijack; the stream itself
// lives until its server monitor closes the attachment.
type scopedAttachment struct {
	runtime.Attachment
	cancel context.CancelFunc
}

func (a scopedAttachment) Close() error { a.cancel(); return a.Attachment.Close() }

// InputBytes preserves the optional counted transport through the lifetime wrapper.
func (a scopedAttachment) InputBytes(ctx context.Context, line string) (uint32, error) {
	if counted, ok := a.Attachment.(interface {
		InputBytes(context.Context, string) (uint32, error)
	}); ok {
		return counted.InputBytes(ctx, line)
	}
	err := a.Input(ctx, line)
	if err != nil {
		return 0, err
	}
	n := len(line) + 1
	if n > 2049 {
		return 0, runtime.Failure("validation_failed")
	}
	return uint32(n), nil
}
func (a *actor) newAttachment(id string) (runtime.Attachment, error) {
	ctx, cancel := context.WithCancel(a.ctx())
	timer := time.AfterFunc(2*time.Second, cancel)
	attachment, err := a.manager.options.Runtime.Attach(ctx, id)
	timely := timer.Stop()
	if err != nil {
		cancel()
		return nil, err
	}
	if !timely {
		cancel()
		_ = attachment.Close()
		return nil, context.DeadlineExceeded
	}
	return scopedAttachment{Attachment: attachment, cancel: cancel}, nil
}

type historyReader struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (r historyReader) Close() error { r.cancel(); return r.ReadCloser.Close() }
func (a *actor) history(id string, since, until time.Time) (io.ReadCloser, error) {
	ctx, cancel := context.WithTimeout(a.ctx(), 2*time.Second)
	reader, err := a.manager.options.Runtime.Logs(ctx, id, since, until)
	if err != nil {
		cancel()
		return nil, err
	}
	return historyReader{ReadCloser: reader, cancel: cancel}, nil
}
