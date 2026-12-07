package webhooks_test

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/webhooks"
)

// pause installs a hook that blocks the first arrival at point until
// release is closed; reached closes when it arrives.
func pause(d *webhooks.Deliverer, point string) (reached, release chan struct{}) {
	reached, release = make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	d.Hooks.Set(func(_ context.Context, p string) {
		if p == point && once.CompareAndSwap(false, true) {
			close(reached)
			<-release
		}
	})
	return reached, release
}

func (w *world) deliverAsync(id string) chan error {
	done := make(chan error, 1)
	go func() {
		_, err := w.p.App.WebhookDeliverer.Deliver(context.Background(), id)
		done <- err
	}()
	return done
}

// AC-22 (D43): an attempt whose lease expired is claimed again; the late
// result of the first worker is discarded, the second one counts.
// AC: SPEC-0008 AC-22
func TestLeaseExpiryReclaim(t *testing.T) {
	w := newWorld(t)
	c := w.globalHook("server:backup.complete")
	w.record(w.backupComplete())
	id := w.deliveries(c.ID)[0].ID
	d := w.p.App.WebhookDeliverer
	defer d.Hooks.Set(nil)
	reached, release := pause(d, webhooks.PointClaimed)
	first := w.deliverAsync(id)
	paneltest.Wait(t, reached)
	if sent, err := d.Deliver(context.Background(), id); sent || err != nil {
		t.Fatalf("claimed under a live lease: %v %v", sent, err)
	}
	w.p.Clock.Advance(webhooks.Lease + time.Second)
	before := d.Discarded.Load()
	if sent, err := d.Deliver(context.Background(), id); !sent || err != nil {
		t.Fatalf("re-claim: %v %v", sent, err)
	}
	close(release)
	if err := paneltest.Outcome(t, first); err != nil {
		t.Fatal(err)
	}
	if d.Discarded.Load() != before+1 {
		t.Fatal("the stale result was not discarded")
	}
	if ds := w.deliveries(c.ID); ds[0].State != "sent" || ds[0].Attempts != 2 {
		t.Fatalf("%+v", ds[0])
	}
}

// AC-22 (D43, D52): complete vs delete in both arrival orders on real
// PostgreSQL, without deadlock: a delete first makes the result discarded,
// a complete first makes the delete wait and keep the sent row in the log.
// AC: SPEC-0008 AC-22
func TestCompleteVersusDelete(t *testing.T) {
	w := newWorld(t)
	d := w.p.App.WebhookDeliverer
	defer d.Hooks.Set(nil)
	del := func(id string) chan error {
		done := make(chan error, 1)
		go func() {
			res := w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: adminPath(id), Cookie: w.rootC})
			if res.Status != http.StatusNoContent {
				done <- &statusError{res}
				return
			}
			done <- nil
		}()
		return done
	}
	// Delete first: the claimed attempt's webhook disappears.
	a := w.globalHook("server:backup.complete")
	w.record(w.backupComplete())
	id := w.deliveries(a.ID)[0].ID
	reached, release := pause(d, webhooks.PointClaimed)
	sending := w.deliverAsync(id)
	paneltest.Wait(t, reached)
	before := d.Discarded.Load()
	if err := paneltest.Outcome(t, del(a.ID)); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := paneltest.Outcome(t, sending); err != nil {
		t.Fatal(err)
	}
	if d.Discarded.Load() != before+1 {
		t.Fatal("result not discarded")
	}
	if ds := w.deliveries(""); len(ds) != 1 || ds[0].ID != id || ds[0].State != "canceled" || ds[0].WebhookID != nil {
		t.Fatalf("%+v", ds)
	}
	// Complete first: the delete waits for the complete transaction.
	b := w.globalHook("server:backup.complete")
	w.record(w.backupComplete())
	id = w.deliveries(b.ID)[0].ID
	reached, release = pause(d, webhooks.PointCompleting)
	sending = w.deliverAsync(id)
	paneltest.Wait(t, reached)
	deleted := del(b.ID)
	w.p.WaitReadyOrBlocked(t, make(chan struct{}))
	close(release)
	if err := paneltest.Outcome(t, sending); err != nil {
		t.Fatal(err)
	}
	if err := paneltest.Outcome(t, deleted); err != nil {
		t.Fatal(err)
	}
	var state string
	var webhook *string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT state, webhook_id FROM webhooks.deliveries WHERE id = $1`, id).Scan(&state, &webhook); err != nil {
		t.Fatal(err)
	}
	if state != "sent" || webhook != nil {
		t.Fatalf("%s %v", state, webhook)
	}
}

type statusError struct{ res paneltest.Response }

func (e *statusError) Error() string { return string(e.res.Body) }

// AC-22 (D52): two transactions deleting webhooks A and B in opposite
// request order both lock in ID order: one waits, none deadlocks (40P01).
// AC: SPEC-0008 AC-22
func TestMutualDeletesNoDeadlock(t *testing.T) {
	w := newWorld(t)
	a, b := w.globalHook("server:backup.complete"), w.globalHook("server:backup.complete")
	w.record(w.backupComplete())
	ctx := context.Background()
	tx1, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := webhooks.DeleteLocked(ctx, tx1, []string{b.ID, a.ID}); err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	go func() {
		second <- pgx.BeginFunc(ctx, w.p.Pool, func(tx pgx.Tx) error { return webhooks.DeleteLocked(ctx, tx, []string{a.ID, b.ID}) })
	}()
	w.p.WaitReadyOrBlocked(t, make(chan struct{}))
	if err := tx1.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := paneltest.Outcome(t, second); err != nil {
		t.Fatalf("second delete: %v", err)
	}
	if n := w.count(`SELECT count(*) FROM webhooks.webhooks`); n != 0 {
		t.Fatalf("%d left", n)
	}
	if ds := w.deliveries(""); len(ds) != 2 || ds[0].State != "canceled" || ds[1].State != "canceled" {
		t.Fatalf("%+v", ds)
	}
}

// AC-22 (D52): the Recorder's fan-out to {A, B} (FOR KEY SHARE in ID
// order) against deleting B then A, in both arrival orders, never
// deadlocks; deliveries are written only for webhooks that still exist and
// are canceled by a later delete.
// AC: SPEC-0008 AC-22
func TestFanOutVersusDeletes(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	a, b := w.globalHook("server:backup.complete"), w.globalHook("server:backup.complete")
	// Fan-out first.
	tx1, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.p.App.Recorder.Record(ctx, tx1, w.backupComplete()); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() {
		deleted <- pgx.BeginFunc(ctx, w.p.Pool, func(tx pgx.Tx) error { return webhooks.DeleteLocked(ctx, tx, []string{b.ID, a.ID}) })
	}()
	w.p.WaitReadyOrBlocked(t, make(chan struct{}))
	if err := tx1.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := paneltest.Outcome(t, deleted); err != nil {
		t.Fatal(err)
	}
	if ds := w.deliveries(""); len(ds) != 2 || ds[0].State != "canceled" || ds[1].State != "canceled" {
		t.Fatalf("%+v", ds)
	}
	// Delete first: the fan-out waits and then sees no webhook.
	c, d := w.globalHook("server:backup.complete"), w.globalHook("server:backup.complete")
	tx2, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := webhooks.DeleteLocked(ctx, tx2, []string{d.ID, c.ID}); err != nil {
		t.Fatal(err)
	}
	recorded := make(chan error, 1)
	go func() {
		recorded <- pgx.BeginFunc(ctx, w.p.Pool, func(tx pgx.Tx) error { return w.p.App.Recorder.Record(ctx, tx, w.backupComplete()) })
	}()
	w.p.WaitReadyOrBlocked(t, make(chan struct{}))
	if err := tx2.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := paneltest.Outcome(t, recorded); err != nil {
		t.Fatal(err)
	}
	if n := w.count(`SELECT count(*) FROM webhooks.deliveries`); n != 2 {
		t.Fatalf("%d deliveries", n)
	}
}
