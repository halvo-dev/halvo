package cli

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

type interruptedJobs struct{ canceled bool }

func (*interruptedJobs) Stop(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
func (j *interruptedJobs) StopAndCancel(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	j.canceled = true
	return nil
}

type shutdownArgs struct{}

func (shutdownArgs) Kind() string { return "test.interrupted" }

type shutdownWorker struct {
	river.WorkerDefaults[shutdownArgs]
	started chan struct{}
}

func (w *shutdownWorker) Work(ctx context.Context, _ *river.Job[shutdownArgs]) error {
	close(w.started)
	<-ctx.Done()
	return ctx.Err()
}

func TestJobShutdownPersistsInterruptedJobRetry(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	w := &shutdownWorker{started: make(chan struct{})}
	workers := river.NewWorkers()
	river.AddWorker(workers, w)
	client, err := river.NewClient(riverpgxv5.New(p.Pool), &river.Config{Workers: workers, Queues: map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	job, err := client.Insert(t.Context(), shutdownArgs{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = client.StopAndCancel(ctx)
	})
	select {
	case <-w.started:
	case <-t.Context().Done():
		t.Fatal("worker did not start")
	}
	if err := stopJobs(t.Context(), client, 0, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := p.Pool.QueryRow(t.Context(), `SELECT state FROM river_job WHERE id=$1`, job.Job.ID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "retryable" && state != "available" && state != "scheduled" {
		t.Fatalf("interrupted job is %s; it must be eligible for retry", state)
	}
}

func TestJobShutdownCancelsAfterGracePeriod(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		jobs := &interruptedJobs{}
		start := time.Now()
		if err := stopJobs(ctx, jobs, 10*time.Second, 15*time.Second); err != nil {
			t.Errorf("interrupted jobs were not drained: %v", err)
		}
		if !jobs.canceled || time.Since(start) != 10*time.Second {
			t.Fatal("grace timeout did not escalate to job cancellation")
		}
	})
}
