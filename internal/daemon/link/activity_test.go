package link

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/url"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var activityServerID = ids.New(ids.Server)

func consoleEvent(n int) *daemonv1.ActivityEvent {
	return &daemonv1.ActivityEvent{Event: string(gen.ServerConsoleCommand), ServerId: activityServerID, OccurredAt: timestamppb.Now(), Count: 1,
		Properties: []*daemonv1.ActivityProperty{{Key: "length", Value: &daemonv1.ActivityProperty_I{I: int64(n)}}, {Key: "source", Value: &daemonv1.ActivityProperty_S{S: "websocket"}}}}
}

func appendActivity(t *testing.T, s *store.Store, n int) {
	t.Helper()
	events := make([]*daemonv1.ActivityEvent, n)
	for i := range events {
		events[i] = consoleEvent(i)
	}
	if err := s.AppendActivity(context.Background(), events...); err != nil {
		t.Fatal(err)
	}
}

// activityMessages drains what the daemon sent so far and returns only the
// activity batches.
func activityMessages(p *peer) []*daemonv1.ActivityBatch {
	synctest.Wait()
	var out []*daemonv1.ActivityBatch
	for {
		select {
		case m := <-p.outgoing:
			if b := m.GetActivityBatch(); b != nil {
				out = append(out, b)
			}
		default:
			return out
		}
	}
}

func ackActivity(p *peer, seq uint64, rejected ...uint64) {
	p.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_ActivityAck{ActivityAck: &daemonv1.ActivityAck{Epoch: 1, Seq: seq, RejectedSeqs: rejected}}}
}

func heartbeatFromPanel(p *peer) {
	p.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_Heartbeat{Heartbeat: &daemonv1.Heartbeat{SentAt: timestamppb.Now()}}}
}

// AC-13: one batch in flight, the next after its ack; a lost ack resends
// the same events after a reconnect; no event is sent again once acked.
// AC: SPEC-0008 AC-13
func TestActivityBatchesAreAckedAcrossReconnects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		appendActivity(t, h.store, 3)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- h.client.session(ctx) }()
		p := <-h.peers
		batches := activityMessages(p)
		if len(batches) != 1 || batches[0].GetFirstSeq() != 1 || len(batches[0].GetEvents()) != 3 || batches[0].GetEpoch() != 1 {
			t.Fatalf("first batch: %v", batches)
		}
		appendActivity(t, h.store, 2)
		if b := activityMessages(p); len(b) != 0 {
			t.Fatal("second batch before the ack", b)
		}
		// Lost ACK: the stream ends before the panel's ack arrives.
		p.fail <- connect.NewError(connect.CodeUnavailable, "lost")
		if err := <-done; !Transient(err) {
			t.Fatal(err)
		}
		go func() { done <- h.client.session(ctx) }()
		p = <-h.peers
		batches = activityMessages(p)
		// The resend is the same batch: same events, same seqs.
		if len(batches) != 1 || batches[0].GetFirstSeq() != 1 || len(batches[0].GetEvents()) != 3 {
			t.Fatalf("resend after reconnect: %v", batches)
		}
		ackActivity(p, 3, 2)
		batches = activityMessages(p)
		if len(batches) != 1 || batches[0].GetFirstSeq() != 4 || len(batches[0].GetEvents()) != 2 {
			t.Fatalf("events buffered meanwhile: %v", batches)
		}
		ackActivity(p, 5)
		synctest.Wait()
		appendActivity(t, h.store, 1)
		batches = activityMessages(p)
		if len(batches) != 1 || batches[0].GetFirstSeq() != 6 || len(batches[0].GetEvents()) != 1 {
			t.Fatalf("duplicate or missing after ack: %v", batches)
		}
		ackActivity(p, 6)
		synctest.Wait()
		if c, _ := h.store.ActivityCursor(context.Background()); c.Ack != 6 || c.Buffered != 0 {
			t.Fatalf("cursor %+v", c)
		}
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

// D51: a refused batch (ACK = the panel's last_seq) is not resent hot but
// after ActivityRefusedHold; an unanswered batch is resent after
// ActivityResendAfter; an ack beyond the last event ends the session.
func TestActivityRefusalResendAndInvalidAck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		appendActivity(t, h.store, 2)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- h.client.session(ctx) }()
		p := <-h.peers
		if b := activityMessages(p); len(b) != 1 {
			t.Fatal("no batch", b)
		}
		ackActivity(p, 0) // refused
		if b := activityMessages(p); len(b) != 0 {
			t.Fatal("refused batch resent at once")
		}
		heartbeatFromPanel(p)
		synctest.Sleep(ActivityRefusedHold)
		if b := activityMessages(p); len(b) != 1 || b[0].GetFirstSeq() != 1 {
			t.Fatal("refused batch not resent after the hold", b)
		}
		// Unanswered: resent once ActivityResendAfter passed (heartbeat flushes).
		for range int(ActivityResendAfter/(15*time.Second)) - 1 {
			heartbeatFromPanel(p)
			synctest.Sleep(15 * time.Second)
			if b := activityMessages(p); len(b) != 0 {
				t.Fatal("resent before ActivityResendAfter")
			}
		}
		heartbeatFromPanel(p)
		synctest.Sleep(15 * time.Second)
		if b := activityMessages(p); len(b) != 1 || b[0].GetFirstSeq() != 1 {
			t.Fatal("unanswered batch not resent", b)
		}
		ackActivity(p, 3)
		if err := <-done; connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatal("ack beyond the last event accepted", err)
		}
	})
}

func flowFor(t *testing.T) (*activityFlow, *store.Store, string, *time.Time) {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(context.Background(), dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Unix(1_800_000_000, 0)
	flow := newActivityFlow(s, slog.New(slog.DiscardHandler))
	flow.now = func() time.Time { return now }
	return flow, s, dir, &now
}

func sentBatchOf(t *testing.T, m *daemonv1.ConnectRequest, first uint64, n int) {
	t.Helper()
	b := m.GetActivityBatch()
	if b == nil || b.GetFirstSeq() != first || len(b.GetEvents()) != n {
		t.Fatalf("want batch %d+%d, got %v", first, n, m)
	}
}

// Review R1: a panel slower than ActivityResendAfter answers both sends of
// a batch; the late ack of the resend arrives after the next batch went
// out. It is stale: the next batch stays in flight, the session stays up,
// and the panel's real ack of the next batch is applied.
func TestActivityStaleAckFromSlowPanel(t *testing.T) {
	flow, s, _, now := flowFor(t)
	ctx := context.Background()
	appendActivity(t, s, 3)
	sentBatchOf(t, flow.next(ctx), 1, 3)
	*now = now.Add(ActivityResendAfter)
	sentBatchOf(t, flow.next(ctx), 1, 3) // resent
	if err := flow.ack(ctx, &daemonv1.ActivityAck{Epoch: 1, Seq: 3}); err != nil {
		t.Fatal(err) // the late ack of the first send
	}
	appendActivity(t, s, 2)
	sentBatchOf(t, flow.next(ctx), 4, 2)
	if err := flow.ack(ctx, &daemonv1.ActivityAck{Epoch: 1, Seq: 3}); err != nil {
		t.Fatal("stale ack ended the session:", err)
	}
	if flow.inflight == nil || flow.inflight.first != 4 {
		t.Fatal("stale ack dropped the batch in flight")
	}
	if err := flow.ack(ctx, &daemonv1.ActivityAck{Epoch: 1, Seq: 5}); err != nil {
		t.Fatal("ack of the next batch refused:", err)
	}
	if c, _ := s.ActivityCursor(ctx); c.Ack != 5 || c.Buffered != 0 {
		t.Fatalf("cursor %+v", c)
	}
}

// Review R2 (D60): the panel applied batch 1..5, its ack was lost, then row
// 3 became unreadable. The resend after the reconnect carries only 1..2;
// the panel answers with its cursor 5. That seq was assigned, so the ack
// is applied and delivery converges instead of failing every reconnect.
func TestActivityReconnectAfterDroppedRowInAppliedBatch(t *testing.T) {
	flow, s, dir, now := flowFor(t)
	ctx := context.Background()
	appendActivity(t, s, 5)
	sentBatchOf(t, flow.next(ctx), 1, 5) // the panel applies 1..5; the ack is lost
	if err := corruptActivity(dir, 3); err != nil {
		t.Fatal(err)
	}
	flow = newActivityFlow(s, slog.New(slog.DiscardHandler)) // reconnect
	flow.now = func() time.Time { return *now }
	sentBatchOf(t, flow.next(ctx), 1, 2)
	if err := flow.ack(ctx, &daemonv1.ActivityAck{Epoch: 1, Seq: 5}); err != nil {
		t.Fatal("ack of an assigned seq refused:", err)
	}
	if c, _ := s.ActivityCursor(ctx); c.Ack != 5 || c.Buffered != 0 || c.Dropped != 1 {
		t.Fatalf("cursor %+v", c)
	}
	if m := flow.next(ctx); m != nil {
		t.Fatal("delivery did not converge", m)
	}
	// An ack proactively sent before any batch (review N-e) is applied too.
	appendActivity(t, s, 1)
	sentBatchOf(t, flow.next(ctx), 6, 1)
	flow = newActivityFlow(s, slog.New(slog.DiscardHandler))
	flow.now = func() time.Time { return *now }
	if err := flow.ack(ctx, &daemonv1.ActivityAck{Epoch: 1, Seq: 6}); err != nil {
		t.Fatal(err)
	}
}

// Review F6, F9: an ack beyond every assigned seq is never applied and ends
// the session; it restarts the sequence after the panel's cursor, and the
// events in flight below it are removed as acknowledged (review N-c).
func TestActivityAckBeyondLastAssignedSeq(t *testing.T) {
	flow, s, _, _ := flowFor(t)
	ctx := context.Background()
	if err := flow.ack(ctx, &daemonv1.ActivityAck{Epoch: 1, Seq: 1}); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatal("ack with nothing assigned accepted", err)
	}
	appendActivity(t, s, 4)
	sentBatchOf(t, flow.next(ctx), 2, 4) // 2..5 in flight
	appendActivity(t, s, 1)
	if err := flow.ack(ctx, &daemonv1.ActivityAck{Epoch: 1, Seq: 6}); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatal("ack past the last assigned seq accepted", err)
	}
	if c, _ := s.ActivityCursor(ctx); c.Ack != 6 || c.Seq != 6 || c.Buffered != 1 {
		t.Fatalf("restart: %+v", c)
	}
	if err := flow.ack(ctx, &daemonv1.ActivityAck{Epoch: 2, Seq: 6}); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatal("ack of another epoch accepted", err)
	}
	sentBatchOf(t, flow.next(ctx), 7, 1)
}

// FuzzActivityAck drives the delivery against a real store and a model of
// the panel's D51 inbox: appends, batches, lost, delayed and stale acks
// (an old ack overtaking a resend), clock steps, reconnects, rows that
// become unreadable in flight, and acks beyond the last assigned seq (a
// restored daemon state). Every batch must be D51-valid and accepted by the
// model; the daemon's cursor never passes the panel's; no panel ack ends
// the session; an ack beyond the last assigned seq is refused without
// losing a buffered event not yet in flight; and after a final drain every
// appended event reached the panel exactly once, except events that were
// in flight at a restore restart or whose row became unreadable before the
// panel applied it.
func FuzzActivityAck(f *testing.F) {
	f.Add([]byte{0, 3, 1, 0, 2, 0, 1, 0, 2, 0})
	f.Add([]byte{0, 200, 1, 1, 3, 70, 1, 0, 2, 0, 4, 0, 1, 0})
	f.Add([]byte{0, 9, 1, 0, 5, 3, 1, 0, 2, 0})
	f.Add([]byte{0, 4, 1, 0, 3, 61, 1, 0, 2, 0, 0, 1, 1, 0, 6, 0, 2, 0})
	f.Add([]byte{0, 4, 1, 1, 7, 2, 4, 0, 1, 0, 2, 0})
	f.Add(bytes.Repeat([]byte{0, 31, 1, 1, 3, 61, 4, 0}, 20))
	f.Fuzz(func(t *testing.T, ops []byte) {
		if len(ops) > 256 {
			return
		}
		ctx := context.Background()
		dir := t.TempDir()
		s, err := store.Open(ctx, dir, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		now := time.Unix(1_800_000_000, 0)
		clock := func() time.Time { return now }
		newFlow := func() *activityFlow {
			fl := newActivityFlow(s, slog.New(slog.DiscardHandler))
			fl.now = clock
			return fl
		}
		flow := newFlow()
		var panelLast uint64
		applied := map[int64]int{}
		mayMiss := map[int64]bool{}
		var appended int64
		var corrupted uint64
		var inFlight []*daemonv1.ActivityEvent // the last batch sent
		var acks []uint64                      // every ack the panel ever sent
		id := func(ev *daemonv1.ActivityEvent) int64 { return ev.GetProperties()[0].GetI() }
		deliver := func(b *daemonv1.ActivityBatch) *daemonv1.ActivityAck {
			if b.GetFirstSeq() < 1 || b.GetPrunedThrough() >= b.GetFirstSeq() || len(b.GetEvents()) == 0 || len(b.GetEvents()) > store.MaxActivityBatch || proto.Size(b) > store.MaxActivityBatchBytes {
				t.Fatalf("invalid batch first %d pruned %d", b.GetFirstSeq(), b.GetPrunedThrough())
			}
			for j, ev := range b.GetEvents() {
				if ev.GetSeq() != b.GetFirstSeq()+uint64(j) {
					t.Fatal("not contiguous")
				}
			}
			if b.GetFirstSeq() > panelLast+1 && b.GetPrunedThrough() < b.GetFirstSeq()-1 {
				t.Fatalf("unproven gap: panel %d first %d pruned %d", panelLast, b.GetFirstSeq(), b.GetPrunedThrough())
			}
			for _, ev := range b.GetEvents() {
				if ev.GetSeq() > panelLast {
					applied[id(ev)]++
				}
			}
			panelLast = max(panelLast, b.GetEvents()[len(b.GetEvents())-1].GetSeq())
			acks = append(acks, panelLast)
			return &daemonv1.ActivityAck{Epoch: 1, Seq: panelLast}
		}
		var pending *daemonv1.ActivityAck
		for i := 0; i+1 < len(ops); i += 2 {
			op, arg := ops[i]%8, ops[i+1]
			switch op {
			case 0: // append 1..32 events, each with its own identity
				events := make([]*daemonv1.ActivityEvent, 1+int(arg)%32)
				for j := range events {
					events[j] = consoleEvent(int(appended))
					appended++
				}
				if err = s.AppendActivity(ctx, events...); err != nil {
					t.Fatal(err)
				}
			case 1: // the daemon sends; odd arg loses the panel's ack
				if m := flow.next(ctx); m != nil {
					inFlight = m.GetActivityBatch().GetEvents()
					pending = deliver(m.GetActivityBatch())
					if arg&1 == 1 {
						pending = nil
					}
				}
			case 2: // the panel's ack arrives
				if pending != nil {
					if err = flow.ack(ctx, pending); err != nil {
						t.Fatalf("panel ack %d refused: %v", pending.GetSeq(), err)
					}
					pending = nil
				}
			case 3: // time passes
				now = now.Add(time.Duration(arg) * time.Second)
			case 4: // reconnect: acks of the old session are lost
				flow, pending = newFlow(), nil
			case 5: // an ack beyond every assigned seq (a restored daemon state)
				before, _ := s.ActivityCursor(ctx)
				seq := max(before.Seq, panelLast) + 1 + uint64(arg%8)
				if e := flow.ack(ctx, &daemonv1.ActivityAck{Epoch: 1, Seq: seq}); connect.CodeOf(e) != connect.CodeFailedPrecondition {
					t.Fatalf("ack %d beyond the last assigned seq: %v", seq, e)
				}
				after, _ := s.ActivityCursor(ctx)
				if after.Ack != seq || after.Seq != seq || after.Buffered > before.Buffered {
					t.Fatalf("restart %+v -> %+v", before, after)
				}
				// The panel's cursor really is there; the session ended. The
				// events in flight count as held by the panel.
				for _, ev := range inFlight {
					if ev.GetSeq() > before.Ack {
						mayMiss[id(ev)] = true
					}
				}
				panelLast, inFlight = seq, nil
				flow, pending = newFlow(), nil
			case 6: // an old ack arrives late (overtaking a resend)
				if len(acks) > 0 {
					if e := flow.ack(ctx, &daemonv1.ActivityAck{Epoch: 1, Seq: acks[int(arg)%len(acks)]}); e != nil {
						t.Fatalf("stale ack ended the session: %v", e)
					}
				}
			case 7: // a row of the batch in flight becomes unreadable
				if len(inFlight) > 0 {
					ev := inFlight[int(arg)%len(inFlight)]
					if c, _ := s.ActivityCursor(ctx); ev.GetSeq() > c.Ack {
						if err = corruptActivity(dir, ev.GetSeq()); err != nil {
							t.Fatal(err)
						}
						mayMiss[id(ev)] = true
						corrupted++
					}
				}
			}
			c, _ := s.ActivityCursor(ctx)
			if c.Ack > panelLast || c.Ack > c.Seq || c.Dropped > corrupted {
				t.Fatalf("cursor %+v, panel %d, corrupted %d", c, panelLast, corrupted)
			}
		}
		// Drain over a reliable link.
		for range 1000 {
			flow = newFlow()
			m := flow.next(ctx)
			if m == nil {
				break
			}
			if err = flow.ack(ctx, deliver(m.GetActivityBatch())); err != nil {
				t.Fatal(err)
			}
		}
		if c, _ := s.ActivityCursor(ctx); c.Buffered != 0 {
			t.Fatalf("not drained: %+v", c)
		}
		for ev := range appended {
			if n := applied[ev]; n > 1 || (n == 0 && !mayMiss[ev]) {
				t.Fatalf("event %d applied %d times", ev, n)
			}
		}
	})
}

// corruptActivity makes the buffered row with seq unreadable, through a
// second connection to the store's database file.
func corruptActivity(dir string, seq uint64) error {
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(dir, "daemon.db")}).String()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	_, err = db.ExecContext(context.Background(), "UPDATE activity_buffer SET data=x'ffff' WHERE seq=?", seq)
	return err
}
