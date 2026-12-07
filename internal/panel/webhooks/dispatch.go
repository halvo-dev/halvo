package webhooks

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

// Dispatch bounds (D23; cross-review F2). Deliveries run on their own River
// queue with one dispatcher at a time; the dispatcher sends on at most
// DispatchWorkers connections, at most PerWebhookInFlight attempts of one
// webhook and PerOwnerInFlight of one owner (a server webhook's server
// owner; every global webhook is its own owner). Each attempt is bounded by
// RequestTimeout, so a tarpit endpoint holds only its own slots.
const (
	Queue              = "webhooks"
	DispatchWorkers    = 8
	PerWebhookInFlight = 2
	PerOwnerInFlight   = 4
	// DispatchRun is the lifetime of one dispatcher job; the periodic job
	// starts the next one (never two at once: unique by state).
	DispatchRun      = 50 * time.Second
	DispatchInterval = 10 * time.Second
	// dispatchPoll is how often a running dispatcher looks for new due
	// deliveries while slots are free.
	dispatchPoll = time.Second
)

// candidate is one due delivery with its fairness keys.
type candidate struct {
	id, webhook, owner string
}

// candidates returns due deliveries in round-robin order across webhooks
// (each webhook's oldest first, then each webhook's second, …), at most
// PerWebhookInFlight per webhook. Deliveries of a suspended server are not
// due until they expire (D46 (4)), so held rows never take a slot.
func (d *Deliverer) candidates(ctx context.Context, limit int) ([]candidate, error) {
	rows, err := d.Pool.Query(ctx, `WITH due AS (
		SELECT d.id, d.webhook_id, d.next_attempt_at,
			CASE WHEN w.scope = 'server' THEN 'owner:' || coalesce(s.owner_id, w.server_id) ELSE 'webhook:' || w.id END AS owner,
			row_number() OVER (PARTITION BY d.webhook_id ORDER BY d.next_attempt_at, d.id) AS rn
		FROM webhooks.deliveries d
		JOIN webhooks.webhooks w ON w.id = d.webhook_id
		LEFT JOIN servers.servers s ON s.id = w.server_id
		WHERE ((d.state = 'pending' AND d.next_attempt_at <= $1) OR (d.state = 'sending' AND d.lease_expires_at < $1))
		  AND (s.id IS NULL OR s.suspended_at IS NULL OR d.created_at <= $1 - interval '24 hours'))
		SELECT id, webhook_id, owner FROM due WHERE rn <= $2 ORDER BY rn, next_attempt_at, id LIMIT $3`,
		d.now(), PerWebhookInFlight, limit)
	if err != nil {
		return nil, fmt.Errorf("webhooks: due: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := r.Scan(&c.id, &c.webhook, &c.owner)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("webhooks: due: %w", err)
	}
	return out, nil
}

// inFlight is the dispatcher's accounting of running attempts.
type inFlight struct {
	mu        sync.Mutex
	ids       map[string]bool
	byWebhook map[string]int
	byOwner   map[string]int
}

func newInFlight() *inFlight {
	return &inFlight{ids: map[string]bool{}, byWebhook: map[string]int{}, byOwner: map[string]int{}}
}

// pick takes up to free candidates in their order, skipping deliveries
// already running and those whose webhook or owner is at its limit.
func (f *inFlight) pick(cands []candidate, free int) []candidate {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []candidate
	for _, c := range cands {
		if len(out) >= free {
			break
		}
		if f.ids[c.id] || f.byWebhook[c.webhook] >= PerWebhookInFlight || f.byOwner[c.owner] >= PerOwnerInFlight {
			continue
		}
		f.ids[c.id] = true
		f.byWebhook[c.webhook]++
		f.byOwner[c.owner]++
		out = append(out, c)
	}
	return out
}

func (f *inFlight) done(c candidate) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.ids, c.id)
	f.byWebhook[c.webhook]--
	f.byOwner[c.owner]--
}

func (f *inFlight) running() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.ids)
}

func (d *Deliverer) start(ctx context.Context, wg *sync.WaitGroup, f *inFlight, c candidate, freed chan<- struct{}, count func(bool)) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		sent, err := d.Deliver(ctx, c.id)
		if err != nil {
			d.logger().WarnContext(ctx, "Webhook delivery failed to run", "delivery_id", c.id, "error", err.Error())
		}
		f.done(c)
		if count != nil {
			count(sent)
		}
		select {
		case freed <- struct{}{}:
		default:
		}
	}()
}

// RunDue runs one fair round: the due candidates the limits admit, at most
// max, concurrently; it waits for them and returns how many attempts were
// made. The River dispatcher uses Dispatch; tests drive rounds directly.
func (d *Deliverer) RunDue(ctx context.Context, max int) (int, error) {
	cands, err := d.candidates(ctx, max)
	if err != nil {
		return 0, err
	}
	f := newInFlight()
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		count int
	)
	freed := make(chan struct{}, DispatchWorkers)
	for _, batch := range chunks(f.pick(cands, max), DispatchWorkers) {
		for _, c := range batch {
			d.start(ctx, &wg, f, c, freed, func(sent bool) {
				mu.Lock()
				defer mu.Unlock()
				if sent {
					count++
				}
			})
		}
		wg.Wait()
	}
	return count, nil
}

func chunks(list []candidate, n int) [][]candidate {
	var out [][]candidate
	for len(list) > n {
		out = append(out, list[:n])
		list = list[n:]
	}
	if len(list) > 0 {
		out = append(out, list)
	}
	return out
}

// Dispatch keeps up to DispatchWorkers attempts running for run: whenever a
// slot frees (or every dispatchPoll), it claims the next fair candidates.
// A slow endpoint therefore never blocks the next tenant's delivery; it
// only keeps its own (bounded) slots for at most RequestTimeout each.
func (d *Deliverer) Dispatch(ctx context.Context, run time.Duration) error {
	deadline := time.Now().Add(run)
	f := newInFlight()
	freed := make(chan struct{}, DispatchWorkers)
	var wg sync.WaitGroup
	defer wg.Wait()
	for time.Now().Before(deadline) {
		if free := DispatchWorkers - f.running(); free > 0 {
			cands, err := d.candidates(ctx, free+DispatchWorkers*PerWebhookInFlight)
			if err != nil && !errors.Is(err, context.Canceled) {
				d.logger().WarnContext(ctx, "Webhook dispatch could not list due deliveries", "error", err.Error())
			}
			for _, c := range f.pick(cands, free) {
				d.start(ctx, &wg, f, c, freed, nil)
			}
		}
		timer := time.NewTimer(dispatchPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-freed:
		case <-timer.C:
		}
		timer.Stop()
	}
	return nil
}

// DispatchArgs is the delivery dispatcher job (D23).
type DispatchArgs struct{}

// Kind implements river.JobArgs.
func (DispatchArgs) Kind() string { return "webhooks.dispatch" }

// dispatchOpts puts the dispatcher on its own queue; uniqueness by state
// (not by period) means a new dispatcher is inserted only when none is
// waiting or running.
func dispatchOpts() *river.InsertOpts {
	return &river.InsertOpts{Queue: Queue, MaxAttempts: 1, UniqueOpts: river.UniqueOpts{ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	}}}
}

// InsertOpts implements river.JobArgsWithInsertOpts.
func (DispatchArgs) InsertOpts() river.InsertOpts { return *dispatchOpts() }

type dispatchWorker struct {
	river.WorkerDefaults[DispatchArgs]
	d *Deliverer
}

// Timeout covers one dispatcher run and its last attempts.
func (w *dispatchWorker) Timeout(*river.Job[DispatchArgs]) time.Duration {
	return DispatchRun + 2*RequestTimeout
}

func (w *dispatchWorker) Work(ctx context.Context, _ *river.Job[DispatchArgs]) error {
	err := w.d.Dispatch(ctx, DispatchRun)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil // the next periodic job continues; leases cover in-flight rows
	}
	return err
}

// Register adds the dispatcher worker.
func Register(w *river.Workers, d *Deliverer) { river.AddWorker(w, &dispatchWorker{d: d}) }

// QueueConfig is the webhooks queue: one dispatcher, never the default
// queue that revocations and schedules use.
func QueueConfig() river.QueueConfig { return river.QueueConfig{MaxWorkers: 1} }

// Periodic returns the dispatcher job.
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{river.NewPeriodicJob(river.PeriodicInterval(DispatchInterval), func() (river.JobArgs, *river.InsertOpts) {
		return DispatchArgs{}, dispatchOpts()
	}, &river.PeriodicJobOpts{RunOnStart: true})}
}
