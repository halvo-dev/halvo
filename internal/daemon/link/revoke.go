package link

import (
	"context"
	"log/slog"
	"sync"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

// revocationQueue is the dedicated RevokeSessions path of one NodeLink
// session (SPEC-0003 § 6.5, review B1). The stream reader only appends; one
// worker takes everything pending, journals it and raises the watermark in
// one transaction (coalesced: the highest version per user and per server
// wins), then scans and closes sessions, then answers every command. There
// is no per-server cap and a valid revocation is never refused. If the batch
// cannot be applied, the session reconnects so the next Hello delivers the
// entries by catch-up.
type revocationQueue struct {
	authority *revocation.Authority
	taken     *taken
	send      func(*daemonv1.ConnectRequest)
	log       *slog.Logger
	reconnect func()
	wake      chan struct{}

	mu      sync.Mutex
	pending []*daemonv1.Command
}

func (q *revocationQueue) push(c *daemonv1.Command) {
	q.mu.Lock()
	q.pending = append(q.pending, c)
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *revocationQueue) take() []*daemonv1.Command {
	q.mu.Lock()
	defer q.mu.Unlock()
	batch := q.pending
	q.pending = nil
	return batch
}

// run applies batches until ctx ends; what is pending then is still applied
// (its answers may no longer reach the panel, which resends or catches up).
func (q *revocationQueue) run(ctx context.Context) {
	for {
		select {
		case <-q.wake:
			q.apply(q.take())
		case <-ctx.Done():
			q.apply(q.take())
			return
		}
	}
}

func (q *revocationQueue) apply(batch []*daemonv1.Command) {
	if len(batch) == 0 {
		return
	}
	if q.authority == nil {
		for _, c := range batch {
			q.send(commandFailure(c, errNoRevocations))
		}
		return
	}
	records := make([]*store.Command, 0, len(batch))
	for _, c := range batch {
		rec, err := revocation.Record(c)
		if err != nil {
			q.log.Warn("revocation rejected", "command_id", c.GetCommandId(), "error_code", "validation_failed")
			q.send(commandFailure(c, err))
			continue
		}
		records = append(records, rec)
	}
	if len(records) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	applied, err := q.authority.ApplyCommands(ctx, records)
	if err != nil {
		q.log.Error("revocations not applied; reconnecting to catch up", "commands", len(records), "error", err.Error())
		if q.reconnect != nil {
			q.reconnect()
		}
		return
	}
	for _, r := range applied {
		q.log.Info("revocation applied", "command_id", r.ID)
		q.send(revocation.Result(r))
	}
	// One event for the whole batch, at once: a restore can follow right away.
	err = q.taken.now(ctx)
	if err == nil {
		err = q.taken.tell(ctx)
	}
	if err != nil {
		q.log.Error("event after the revocations not stored", "error", err.Error())
	}
}

var errNoRevocations = runtime.Failure("validation_failed")
