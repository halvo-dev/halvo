package nodelink_test

import (
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Review finding 5 (AC-22): the per-node inbound budget survives a
// reconnect; a new stream does not get a fresh burst.
// AC: SPEC-0001 AC-22
func TestInboundBudgetSurvivesReconnect(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("budget")
	d.MustHello(t)
	admin := p.Login(p.CreateUser("admin", true))
	srv, _ := p.CreateServer(admin, d.NodeID, "")
	first := d.Connect(t)
	for i := uint64(1); i <= 600; i++ {
		if err := first.Send(paneltest.Event(1, i, srv, running)); err != nil {
			t.Fatal(err)
		}
		if a := ack(t, first); a.GetSeq() != i {
			t.Fatalf("ack %d, want %d", a.GetSeq(), i)
		}
	}
	first.Close()
	// The clock stands still: no refill. The node has 400 messages left.
	second := d.Connect(t)
	for i := uint64(601); i <= 1000; i++ {
		if err := second.Send(paneltest.Event(1, i, srv, running)); err != nil {
			t.Fatal(err)
		}
		if a := ack(t, second); a.GetSeq() != i {
			t.Fatalf("ack %d, want %d", a.GetSeq(), i)
		}
	}
	_ = second.Send(paneltest.Event(1, 1001, srv, running))
	wantCode(t, "message 1001 after a reconnect", second.Closed(t), connect.CodeResourceExhausted, "rate_limited")
	// Time refills it.
	p.Clock.Advance(time.Second)
	third := d.Connect(t)
	if err := third.Send(paneltest.Event(1, 1001, srv, running)); err != nil {
		t.Fatal(err)
	}
	if a := ack(t, third); a.GetSeq() != 1001 {
		t.Fatalf("after refill: ack %v", a)
	}
}
