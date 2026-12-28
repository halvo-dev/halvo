package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// A running panel listens for revocations, and a connected node gets one while
// the queue of the delivery jobs is paused. When the jobs stop, the listener
// ends with them.
//
// Task: TASK-0659 AC-01
func TestPanelDeliversRevocationsDirectly(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{Workers: 2})
	owner := p.CreateUser("owner", false)
	d := p.EnrollNode("a")
	d.MustHello(t)
	stream := d.Connect(t)
	paneltest.Eventually(t, 20*time.Second, "the node is connected", func() bool { return p.App.Registry.(*nodelink.MemRegistry).Connected(d.NodeID) })
	listeners := func() (n int) {
		if err := p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND query = 'LISTEN `+authz.RevocationChannel+`'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	paneltest.Eventually(t, 20*time.Second, "the panel listens", func() bool { return listeners() == 1 })
	events, unsubscribe := p.App.River.Subscribe(river.EventKindQueuePaused)
	defer unsubscribe()
	paneltest.Eventually(t, 20*time.Second, "the queue of the jobs is paused", func() bool {
		// The queue does not exist, or does not listen yet, right after the start.
		_ = p.App.River.QueuePause(t.Context(), authz.RevocationQueue, nil)
		select {
		case e := <-events:
			return e.Queue.Name == authz.RevocationQueue
		default:
			return false
		}
	})
	if err := db.InTx(t.Context(), p.Pool, func(tx pgx.Tx) error { return p.App.Revoker.RevokeUser(t.Context(), tx, owner.ID, 2) }); err != nil {
		t.Fatal(err)
	}
	msg, err := stream.NextIgnoringNodeSettings(t)
	if err != nil || msg.GetCommand().GetRevokeSessions().GetRevocation().GetUser().GetUserId() != owner.ID {
		t.Fatalf("pushed %v %v", msg, err)
	}
	stop, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// As halvo serve does at its end: a job that still runs, for example one that
	// looks up a name, is canceled and does not use up the time.
	if err := p.App.Jobs.StopAndCancel(stop); err != nil {
		t.Fatal(err)
	}
	paneltest.Eventually(t, 20*time.Second, "the listener is gone", func() bool { return listeners() == 0 })
}
