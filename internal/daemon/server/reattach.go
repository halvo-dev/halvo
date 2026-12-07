package server

import (
	"context"
	"sync"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// SPEC-0014 D2: a lost attach stream of a running container is reattached
// after 1 s, 2 s and 4 s, at most 3 times per 5 minutes; then the console is
// detached (console_state, ServerRuntimeReport.console_detached) and the
// state still follows Docker (the Wait of the container keeps running). The
// next attempt is due when the oldest one leaves the window.
const (
	reattachWindow = 5 * time.Minute
	reattachLimit  = 3
)

var reattachDelays = [reattachLimit]time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// swapAttachment is the stdin side of the current attachment, so the input
// writer survives a reattach.
type swapAttachment struct {
	mu      sync.Mutex
	current runtime.Attachment
}

func (s *swapAttachment) get() runtime.Attachment {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (s *swapAttachment) set(a runtime.Attachment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = a
}

func (s *swapAttachment) Input(ctx context.Context, line string) error {
	return s.get().Input(ctx, line)
}

func (s *swapAttachment) CloseInput() error { return s.get().CloseInput() }

// scanAttachment feeds the attachment's output into the console pipeline and
// reports the end of the stream to the actor (attachLost), unless the
// monitor ended first.
func (a *actor) scanAttachment(ctx context.Context, id string, attachment runtime.Attachment, detector *console.Detector) {
	// Each scanned attachment gets its own token, so a loss that is not
	// about the current attachment is ignored (review N1).
	a.attachSeq++
	seq := a.attachSeq
	a.monitorWG.Add(1)
	go func() {
		defer a.monitorWG.Done()
		var once sync.Once
		ready := func() {
			once.Do(func() {
				select {
				case a.ready <- readyEvent{id: id, at: time.Now()}:
				case <-ctx.Done():
				}
			})
		}
		_ = a.pipeline.Scan(attachment, detector, ready)
		if ctx.Err() != nil {
			return
		}
		select {
		case a.streamLost <- streamLoss{id: id, seq: seq}:
		case <-ctx.Done():
		}
	}()
}

// streamLoss is the end of one attachment's stream.
type streamLoss struct {
	id  string
	seq uint64
}

// attachLost handles the end of the attach stream of container id: the
// container's exit arrives through Wait; a container Docker still reports
// running is reattached.
func (a *actor) attachLost(loss streamLoss) error {
	id := loss.id
	if id != a.record.ContainerID || a.monitorCtx == nil || loss.seq != a.attachSeq {
		return nil
	}
	observed, err := a.observe()
	if err == nil && (observed == nil || !observed.Running || observed.ID != id) {
		return nil
	}
	now := time.Now()
	if a.lostAt.IsZero() {
		a.lostAt = now
	}
	a.manager.options.Logger.Warn("console attach stream lost; reattaching", "server_id", a.record.ID)
	a.scheduleReattach(now)
	return nil
}

// scheduleReattach sets the next attempt by the backoff, or detaches the
// console when the window holds three attempts.
func (a *actor) scheduleReattach(now time.Time) {
	keep := a.reattaches[:0]
	for _, at := range a.reattaches {
		if now.Sub(at) < reattachWindow {
			keep = append(keep, at)
		}
	}
	a.reattaches = keep
	if len(a.reattaches) >= reattachLimit {
		if !a.detached {
			a.manager.options.Logger.Warn("console detached after the reattach backoff; the state still follows Docker", "server_id", a.record.ID)
		}
		a.setDetached(true)
		a.reattachAt = a.reattaches[0].Add(reattachWindow)
		return
	}
	a.reattachAt = now.Add(reattachDelays[len(a.reattaches)])
}

// reattach is one attempt: a new attachment, the output since the loss from
// the container log (readiness included while starting), then the live
// stream again.
func (a *actor) reattach() error {
	now := time.Now()
	a.reattachAt = time.Time{}
	if a.monitorCtx == nil {
		return nil
	}
	id := a.record.ContainerID
	observed, err := a.observe()
	if err == nil && (observed == nil || !observed.Running || observed.ID != id) {
		return nil // the exit arrives through Wait
	}
	a.reattaches = append(a.reattaches, now)
	var attachment runtime.Attachment
	if err == nil {
		attachment, err = a.newAttachment(id)
	}
	if err != nil {
		a.manager.options.Logger.Warn("console reattach failed", "server_id", a.record.ID, "error_code", runtime.Code(err))
		a.scheduleReattach(now)
		return nil
	}
	var detector *console.Detector
	if a.record.State == daemonv1.ServerState_SERVER_STATE_STARTING {
		detector = a.detector()
	}
	if !a.lostAt.IsZero() {
		if logs, e := a.history(id, a.lostAt, now); e == nil {
			ready := false
			_ = a.pipeline.Scan(logs, detector, func() { ready = true })
			_ = logs.Close()
			if ready {
				if err = a.becameReady(now); err != nil {
					_ = attachment.Close()
					return err
				}
			}
		}
	}
	old := a.attachment
	a.attachment = attachment
	a.input.set(attachment)
	if old != nil {
		_ = old.Close()
	}
	a.scanAttachment(a.monitorCtx, id, attachment, a.detector())
	a.lostAt = time.Time{}
	a.setDetached(false)
	return nil
}

// setDetached sets the console attach state and sends console_state on a
// change.
func (a *actor) setDetached(detached bool) {
	a.detached = detached
	a.pipeline.ConsoleState(detached)
}

// resetReattach forgets the reattach state of the previous container.
func (a *actor) resetReattach() {
	a.lostAt, a.reattachAt, a.reattaches = time.Time{}, time.Time{}, nil
	if a.detached {
		a.setDetached(false)
	}
}
