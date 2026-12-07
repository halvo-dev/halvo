package nodelink_test

import (
	"context"
	"testing"

	"connectrpc.com/connect/v2"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// AC-23: events are processed only in order with a cumulative ack;
// duplicates are ignored; a gap closes the stream with failed_precondition;
// after a reconnect the daemon redelivers from acked_event_seq + 1. Two
// servers, a reordered delivery and a reconnect.
// AC: SPEC-0001 AC-23
func TestEventOrdering(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	d := p.EnrollNode("events")
	d.MustHello(t)
	s1, _ := p.CreateServer(admin, d.NodeID, "")
	s2, _ := p.CreateServer(admin, d.NodeID, "")

	// The daemon's event log of this epoch.
	log := []*daemonv1.ConnectRequest{
		nil,
		paneltest.Event(1, 1, s1, starting),
		paneltest.Event(1, 2, s2, starting),
		paneltest.Event(1, 3, s1, running),
		paneltest.Event(1, 4, s2, running),
		paneltest.Event(1, 5, s1, stopping),
		paneltest.Event(1, 6, s1, offline),
	}

	s := d.Connect(t)
	for _, seq := range []uint64{1, 2} {
		if err := s.Send(log[seq]); err != nil {
			t.Fatal(err)
		}
		if a := ack(t, s); a.GetSeq() != seq || a.GetEpoch() != 1 {
			t.Fatalf("ack %v, want %d", a, seq)
		}
	}
	// A duplicate is ignored and acked with the current cursor.
	if err := s.Send(log[1]); err != nil {
		t.Fatal(err)
	}
	if a := ack(t, s); a.GetSeq() != 2 {
		t.Fatalf("duplicate ack %v", a)
	}
	// Reordered delivery: 4 before 3 is a gap.
	if err := s.Send(log[4]); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "gap", s.Closed(t), connect.CodeFailedPrecondition, "")
	if e, q := p.Cursor(d.NodeID); e != 1 || q != 2 {
		t.Fatalf("cursor after gap (%d, %d)", e, q)
	}
	if p.Server(s1).RuntimeState != "starting" || p.Server(s2).RuntimeState != "starting" {
		t.Fatal("the gap event was applied")
	}

	// Reconnect: Hello reports acked_event_seq; redeliver from there.
	hello, err := d.Hello([]*daemonv1.ServerObservation{obs(s1, offline), obs(s2, running)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if hello.GetAckedEventSeq() != 2 || hello.GetEnrollmentEpoch() != 1 {
		t.Fatalf("hello %v", hello)
	}
	s = d.Connect(t)
	for seq := hello.GetAckedEventSeq() + 1; seq < uint64(len(log)); seq++ {
		if err := s.Send(log[seq]); err != nil {
			t.Fatal(err)
		}
		if seq == 4 {
			if err := s.Send(log[3]); err != nil { // a late duplicate in between
				t.Fatal(err)
			}
		}
	}
	var last uint64
	for last < 6 {
		a := ack(t, s)
		if a.GetSeq() < last {
			t.Fatalf("ack went backwards: %d after %d", a.GetSeq(), last)
		}
		last = a.GetSeq()
	}
	if e, q := p.Cursor(d.NodeID); e != 1 || q != 6 {
		t.Fatalf("final cursor (%d, %d)", e, q)
	}
	if got1, got2 := p.Server(s1).RuntimeState, p.Server(s2).RuntimeState; got1 != "offline" || got2 != "running" {
		t.Fatalf("final states %s / %s", got1, got2)
	}
}

// AC-23, D19: with a cursor of (1, 57), a re-enrolled daemon with an empty
// database sends Hello with epoch 2: the panel takes the snapshot and resets
// the cursor to (2, 0) atomically, processes (2, 1) and rejects epoch 1.
// AC: SPEC-0001 AC-23
func TestEpochReset(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	ctx := context.Background()
	d := p.EnrollNode("epoch")
	d.MustHello(t)
	srv, _ := p.CreateServer(admin, d.NodeID, "")
	if _, err := d.Hello([]*daemonv1.ServerObservation{obs(srv, running)}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(ctx, "UPDATE nodelink.event_cursors SET seq = 57 WHERE node_id = $1", d.NodeID); err != nil {
		t.Fatal(err)
	}
	if p.Server(srv).RuntimeState != "running" {
		t.Fatal("setup")
	}

	fresh, _ := p.App.Infra.IssueEnrollmentToken(ctx, d.NodeID)
	d2, _, err := p.EnrollWith(fresh.Token)
	if err != nil {
		t.Fatal(err)
	}
	// Before the first Hello of epoch 2 the stream is refused.
	pre, err := d2.Client().Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = pre.SendHeaders()
	_, err = pre.Receive()
	wantCode(t, "Connect before the epoch's Hello", err, connect.CodeFailedPrecondition, "")
	_ = pre.Close()

	hello, err := d2.Hello(nil, nil) // empty database: no servers, no commands
	if err != nil {
		t.Fatal(err)
	}
	if hello.GetEnrollmentEpoch() != 2 || hello.GetAckedEventSeq() != 0 {
		t.Fatalf("hello %v", hello)
	}
	if e, q := p.Cursor(d.NodeID); e != 2 || q != 0 {
		t.Fatalf("cursor (%d, %d), want (2, 0)", e, q)
	}
	if got := p.Server(srv).RuntimeState; got != "unknown" {
		t.Fatalf("snapshot: server %s, want unknown", got)
	}
	s := d2.Connect(t)
	if err := s.Send(paneltest.Event(2, 1, srv, offline)); err != nil {
		t.Fatal(err)
	}
	if a := ack(t, s); a.GetEpoch() != 2 || a.GetSeq() != 1 {
		t.Fatalf("ack %v", a)
	}
	if p.Server(srv).RuntimeState != "offline" {
		t.Fatal("event (2, 1) not applied")
	}
	if err := s.Send(paneltest.Event(1, 58, srv, running)); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "event of epoch 1", s.Closed(t), connect.CodeUnauthenticated, "node_auth_failed")
	if e, q := p.Cursor(d.NodeID); e != 2 || q != 1 || p.Server(srv).RuntimeState != "offline" {
		t.Fatalf("epoch-1 event changed state: cursor (%d, %d)", e, q)
	}
}
