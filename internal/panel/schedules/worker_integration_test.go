package schedules_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/halvo/halvo/internal/panel/schedules"
	"github.com/halvo/halvo/internal/panel/servers"
)

func TestRiverWorkerSnoozePreservesAttemptsAndUsesBoundedRetry(t *testing.T) {
	w := setup(t)
	// River schedules on real wall time. Freeze the domain clock near that
	// baseline so its deliberately future retry is not clamped as stale.
	w.p.Clock.Set(time.Now().UTC().Truncate(time.Second))
	w.cookie = w.p.Login(w.owner)
	v := w.save("@daily", []any{command(1, "list", 120, false)})
	r := w.run(v)
	gate := &workerFailureGate{inner: w.p.App.Servers.Inserter}
	w.p.App.Servers.Inserter = gate
	workers := river.NewWorkers()
	river.AddWorker(workers, schedules.RunWorkerForTest(w.s))
	client, err := river.NewClient(riverpgxv5.New(w.p.Pool), &river.Config{Logger: w.p.Logs.Logger(), Workers: workers, Queues: map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 1}}, FetchOnlyKnownKinds: true, TestOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	events, cancel := client.Subscribe(river.EventKindJobSnoozed, river.EventKindJobFailed)
	defer cancel()
	var jobID int64
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM river_job WHERE kind='schedules.run' AND args->>'run_id'=$1`, r.ID).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := client.JobRetry(t.Context(), jobID); err != nil {
		t.Fatal(err)
	}
	if err := client.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := client.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	ctx, done := context.WithTimeout(t.Context(), 10*time.Second)
	defer done()
	for i := 0; i < 3; i++ {
		select {
		case event := <-events:
			if i < 2 {
				if event.Kind != river.EventKindJobSnoozed || event.Job.Attempt != 0 || event.Job.MaxAttempts != 10000 {
					t.Fatalf("snooze consumed attempts: %+v", event)
				}
				if i == 1 {
					gate.fail.Store(true)
					w.p.Clock.Advance(120 * time.Second)
					w.d.MustHello(t)
					w.exec(`UPDATE servers.servers SET runtime_state='running' WHERE id=$1`, w.server)
				}
				if _, err := client.JobRetry(t.Context(), event.Job.ID); err != nil {
					t.Fatal(err)
				}
			} else if event.Kind != river.EventKindJobFailed || event.Job.Attempt != 1 || !event.Job.ScheduledAt.Equal(w.p.Clock.Now().Add(5*time.Second)) {
				t.Fatalf("unexpected bounded retry: kind=%s attempt=%d scheduled=%v want=%v", event.Kind, event.Job.Attempt, event.Job.ScheduledAt, w.p.Clock.Now().Add(5*time.Second))
			}
		case <-ctx.Done():
			t.Fatalf("worker did not emit snooze/retry event %d", i)
		}
	}
}

type workerFailureGate struct {
	inner servers.Inserter
	fail  atomic.Bool
}

func (g *workerFailureGate) InsertTx(ctx context.Context, tx pgx.Tx, args river.JobArgs, opts *river.InsertOpts) error {
	if g.fail.Load() {
		return errInjectedCrash
	}
	return g.inner.InsertTx(ctx, tx, args, opts)
}

func TestRiverPeriodicDispatchRunsOnStartAndIsUnique(t *testing.T) {
	w := setup(t)
	workers := river.NewWorkers()
	schedules.Register(workers, w.s)
	client, err := river.NewClient(riverpgxv5.New(w.p.Pool), &river.Config{Logger: w.p.Logs.Logger(), Workers: workers, Queues: map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 1}}, PeriodicJobs: schedules.Periodic(), FetchOnlyKnownKinds: true, TestOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	events, cancel := client.Subscribe(river.EventKindJobCompleted)
	defer cancel()
	if err := client.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := client.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	ctx, done := context.WithTimeout(t.Context(), 10*time.Second)
	defer done()
	for {
		select {
		case event := <-events:
			if event.Job.Kind != (schedules.DispatchArgs{}).Kind() {
				continue
			}
			duplicate, err := client.Insert(t.Context(), schedules.DispatchArgs{}, &river.InsertOpts{ScheduledAt: event.Job.ScheduledAt, UniqueOpts: river.UniqueOpts{ByPeriod: 15 * time.Second}})
			if err != nil {
				t.Fatal(err)
			}
			if !duplicate.UniqueSkippedAsDuplicate || duplicate.Job.ID != event.Job.ID {
				t.Fatal("periodic dispatch did not retain its per-period uniqueness")
			}
			return
		case <-ctx.Done():
			t.Fatal("RunOnStart did not dispatch before the first 15-second interval")
		}
	}
}
