package server

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// inputNotAttempted proves the transport callback was never entered.
type inputNotAttempted struct{ cause error }

func (e inputNotAttempted) Error() string { return e.cause.Error() }
func (e inputNotAttempted) Unwrap() error { return e.cause }
func inputRefusal(err error) error        { return inputNotAttempted{err} }
func notAttempted(err error) bool         { var refused inputNotAttempted; return errors.As(err, &refused) }

type inputJob struct {
	ctx     context.Context
	line    string
	reply   chan error
	write   func(context.Context, string) error
	timeout time.Duration
	attempt *atomic.Uint32 // queued=0, transport entered=1, canceled before entry=2
}
type controlJob struct {
	effect   func(context.Context) error
	complete func(error)
}

// inputWriter bounds stdin independently of the actor and reserves a control slot.
type inputWriter struct {
	ctx        context.Context
	cancel     context.CancelFunc
	queue      chan inputJob
	priority   chan controlJob
	done       chan struct{}
	write      func(context.Context, string) error
	closeInput func() error
	mu         sync.Mutex
	active     context.CancelFunc
	disabled   bool
}

func newInputWriter(ctx context.Context, write func(context.Context, string) error, closeInput func() error) *inputWriter {
	ctx, cancel := context.WithCancel(ctx)
	w := &inputWriter{ctx: ctx, cancel: cancel, queue: make(chan inputJob, 8), priority: make(chan controlJob, 1), done: make(chan struct{}), write: write, closeInput: closeInput}
	go w.run()
	return w
}
func (w *inputWriter) console(ctx context.Context, line string) error {
	return w.consoleWrite(ctx, line, 2*time.Second, w.write)
}
func (w *inputWriter) consoleWrite(ctx context.Context, line string, timeout time.Duration, write func(context.Context, string) error) error {
	return w.enqueueConsole(ctx, line, timeout, write, false)
}

func (w *inputWriter) enqueueConsole(ctx context.Context, line string, timeout time.Duration, write func(context.Context, string) error, wait bool) error {
	if err := ctx.Err(); err != nil {
		return inputRefusal(err)
	}
	w.mu.Lock()
	disabled := w.disabled
	w.mu.Unlock()
	if disabled {
		return inputRefusal(runtime.Failure("server_not_running"))
	}
	reply := make(chan error, 1)
	attempt := &atomic.Uint32{}
	select {
	case <-w.ctx.Done():
		return inputRefusal(runtime.Failure("server_not_running"))
	case w.queue <- inputJob{ctx: ctx, line: line, reply: reply, timeout: timeout, write: write, attempt: attempt}:
	default:
		return inputRefusal(runtime.Failure("rate_limited"))
	}
	if wait {
		// A process may exit immediately after reading its stop line. Join
		// the bounded writer so stream closure cannot hide a completed write.
		select {
		case err := <-reply:
			return err
		case <-ctx.Done():
			if attempt.CompareAndSwap(0, 2) {
				return inputRefusal(ctx.Err())
			}
			select {
			case err := <-reply:
				return err
			case <-w.done:
				select {
				case err := <-reply:
					return err
				default:
					return runtime.Failure("runtime_failed")
				}
			}
		case <-w.done:
			select {
			case err := <-reply:
				return err
			default:
				if attempt.CompareAndSwap(0, 2) || attempt.Load() == 2 {
					return inputRefusal(runtime.Failure("server_not_running"))
				}
				return runtime.Failure("runtime_failed")
			}
		}
	}
	select {
	case err := <-reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-w.ctx.Done():
		return runtime.Failure("server_not_running")
	}
}
func (w *inputWriter) control(effect func(context.Context) error, complete func(error)) error {
	w.mu.Lock()
	w.disabled = true
	if w.active != nil {
		w.active()
	}
	w.mu.Unlock()
	select {
	case w.priority <- controlJob{effect: effect, complete: complete}:
		return nil
	case <-w.ctx.Done():
		return runtime.Failure("runtime_failed")
	default:
		return runtime.Failure("server_busy")
	}
}
func (w *inputWriter) close() {
	w.cancel()
	w.mu.Lock()
	if w.active != nil {
		w.active()
	}
	w.mu.Unlock()
	_ = w.closeInput()
	<-w.done
}
func (w *inputWriter) run() {
	defer close(w.done)
	for {
		select {
		case <-w.ctx.Done():
			return
		case job := <-w.priority:
			w.applyControl(job)
			continue
		default:
		}
		select {
		case <-w.ctx.Done():
			return
		case job := <-w.priority:
			w.applyControl(job)
		case job := <-w.queue:
			if err := job.ctx.Err(); err != nil {
				job.reply <- inputRefusal(err)
				continue
			}
			ctx, cancel := context.WithTimeout(job.ctx, job.timeout)
			stop := context.AfterFunc(w.ctx, cancel)
			w.mu.Lock()
			disabled := w.disabled
			w.active = cancel
			w.mu.Unlock()
			var err error
			if disabled {
				err = inputRefusal(runtime.Failure("server_not_running"))
			} else if err = ctx.Err(); err != nil {
				err = inputRefusal(err)
			} else {
				if job.attempt.CompareAndSwap(0, 1) {
					err = job.write(ctx, job.line)
				} else {
					err = inputRefusal(context.Canceled)
				}
			}
			// A canceled/zero-byte write does not poison later console input.
			// The transport closes a stream only if a partial line may remain.
			cancel()
			stop()
			w.mu.Lock()
			w.active = nil
			w.mu.Unlock()
			job.reply <- err
		}
	}
}
func (w *inputWriter) applyControl(job controlJob) {
	ctx, cancel := context.WithTimeout(w.ctx, 2*time.Second)
	defer cancel()
	job.complete(job.effect(ctx))
}

type stopCompletion struct {
	id  string
	err error
}

func (a *actor) publishInputState() {
	a.inputMu.Lock()
	defer a.inputMu.Unlock()
	a.inputState = a.record.State
	a.inputFailed = a.record.ObservationFailed
}
func (a *actor) consoleInput(ctx context.Context, line string) error {
	if restoring, err := a.manager.options.Store.Restoring(ctx, a.id); err != nil {
		return err
	} else if restoring {
		return runtime.Failure("server_restoring")
	}
	a.inputMu.Lock()
	writer, state, failed := a.writer, a.inputState, a.inputFailed
	allowed := a.inputBucket.Allow(time.Now())
	a.inputMu.Unlock()
	if failed {
		return runtime.Failure("runtime_failed")
	}
	if writer == nil || (state != daemonv1.ServerState_SERVER_STATE_STARTING && state != daemonv1.ServerState_SERVER_STATE_RUNNING) {
		return runtime.Failure("server_not_running")
	}
	if !allowed {
		return runtime.Failure("rate_limited")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return writer.console(ctx, line)
}
