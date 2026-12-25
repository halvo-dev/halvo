package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var activityServer = ids.New(ids.Server)

func activityEvent(n int64) *daemonv1.ActivityEvent {
	return &daemonv1.ActivityEvent{Event: string(gen.ServerConsoleCommand), ServerId: activityServer, OccurredAt: timestamppb.Now(), Count: 1,
		Properties: []*daemonv1.ActivityProperty{{Key: "length", Value: &daemonv1.ActivityProperty_I{I: n}}, {Key: "source", Value: &daemonv1.ActivityProperty_S{S: "websocket"}}}}
}

func bigEvent() *daemonv1.ActivityEvent {
	paths := make([]string, 20)
	for i := range paths {
		paths[i] = strings.Repeat("p", 512)
	}
	return &daemonv1.ActivityEvent{Event: string(gen.ServerSftpWrite), ServerId: activityServer, OccurredAt: timestamppb.Now(), Count: 20,
		Properties: []*daemonv1.ActivityProperty{{Key: "file_count", Value: &daemonv1.ActivityProperty_I{I: 20}}, {Key: "paths", Value: &daemonv1.ActivityProperty_List{List: &daemonv1.StringList{Values: paths}}}, {Key: "samples_truncated", Value: &daemonv1.ActivityProperty_B{B: false}}}}
}

func appendN(t *testing.T, s *Store, n int) { appendFor(t, s, activityServer, n) }

func appendFor(t *testing.T, s *Store, server string, n int) {
	t.Helper()
	events := make([]*daemonv1.ActivityEvent, n)
	for i := range events {
		events[i] = activityEvent(int64(i))
		events[i].ServerId = server
	}
	if err := s.AppendActivity(context.Background(), events...); err != nil {
		t.Fatal(err)
	}
}

func cursor(t *testing.T, s *Store) ActivityCursor {
	t.Helper()
	c, err := s.ActivityCursor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// checkBatch asserts the D51 batch validity rules.
func checkBatch(t *testing.T, b *daemonv1.ActivityBatch) {
	t.Helper()
	if b.GetFirstSeq() < 1 || b.GetPrunedThrough() >= b.GetFirstSeq() || len(b.GetEvents()) == 0 || len(b.GetEvents()) > MaxActivityBatch || proto.Size(b) > MaxActivityBatchBytes || b.GetEpoch() != 1 {
		t.Fatalf("invalid batch: first %d pruned %d events %d size %d", b.GetFirstSeq(), b.GetPrunedThrough(), len(b.GetEvents()), proto.Size(b))
	}
	for i, ev := range b.GetEvents() {
		if ev.GetSeq() != b.GetFirstSeq()+uint64(i) {
			t.Fatal("batch not contiguous")
		}
	}
}

// AC-13: batches start after the acknowledgment, are contiguous, bounded
// to 500 events, resent unchanged until acknowledged, and an ack removes
// exactly the acknowledged prefix.
// AC: SPEC-0008 AC-13
func TestActivityBatchesAndCumulativeAcks(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	ctx := context.Background()
	if b := batch(t, s); b != nil {
		t.Fatal("batch from an empty buffer", b)
	}
	appendN(t, s, 1200)
	b := batch(t, s)
	checkBatch(t, b)
	if b.GetFirstSeq() != 1 || len(b.GetEvents()) != 500 || b.GetPrunedThrough() != 0 || b.GetDropped() != 0 {
		t.Fatalf("first batch: %d %d", b.GetFirstSeq(), len(b.GetEvents()))
	}
	// Unacknowledged: the same batch again (lost ACK, reconnect).
	if again := batch(t, s); !proto.Equal(again, b) {
		t.Fatal("resend differs")
	}
	if err := s.AckActivity(ctx, 1, 500, 0); err != nil {
		t.Fatal(err)
	}
	b = batch(t, s)
	checkBatch(t, b)
	if b.GetFirstSeq() != 501 || b.GetPrunedThrough() != 500 {
		t.Fatalf("after ack: first %d pruned_through %d", b.GetFirstSeq(), b.GetPrunedThrough())
	}
	// A refusal (ACK = the panel's last_seq) and a stale ack change nothing.
	for _, seq := range []uint64{500, 3} {
		if err := s.AckActivity(ctx, 1, seq, 0); err != nil {
			t.Fatal(err)
		}
	}
	if c := cursor(t, s); c.Ack != 500 || c.Buffered != 700 || c.Seq != 1000 {
		t.Fatalf("cursor %+v", c)
	}
	if err := s.AckActivity(ctx, 1, 1001, 0); err == nil {
		t.Fatal("ack beyond the last assigned seq accepted")
	}
	if err := s.AckActivity(ctx, 2, 600, 0); err == nil {
		t.Fatal("ack of another epoch accepted")
	}
	if err := s.AckActivity(ctx, 1, 1000, 0); err != nil {
		t.Fatal(err)
	}
	if b = batch(t, s); b.GetFirstSeq() != 1001 || len(b.GetEvents()) != 200 {
		t.Fatalf("last batch first %d len %d", b.GetFirstSeq(), len(b.GetEvents()))
	}
	if err := s.AckActivity(ctx, 1, 1200, 0); err != nil {
		t.Fatal(err)
	}
	if b = batch(t, s); b != nil {
		t.Fatal("acknowledged events resent")
	}
	if c := cursor(t, s); c.Buffered != 0 || c.Bytes != 0 {
		t.Fatalf("accounting after the last ack %+v", c)
	}
}

func batch(t *testing.T, s *Store) *daemonv1.ActivityBatch {
	t.Helper()
	b, skipped, err := s.ActivityBatch(context.Background())
	if err != nil || skipped != 0 {
		t.Fatal(err, skipped)
	}
	return b
}

// § Limits: a batch is at most 256 KiB protobuf even with maximal events.
func TestActivityBatchByteBound(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	events := make([]*daemonv1.ActivityEvent, 40)
	for i := range events {
		events[i] = bigEvent()
	}
	if err := s.AppendActivity(context.Background(), events...); err != nil {
		t.Fatal(err)
	}
	b := batch(t, s)
	checkBatch(t, b)
	if len(b.GetEvents()) >= 40 || proto.Size(b) < MaxActivityBatchBytes-2*proto.Size(bigEvent()) {
		t.Fatalf("%d events, %d bytes", len(b.GetEvents()), proto.Size(b))
	}
	tooBig := bigEvent()
	tooBig.Properties[1].GetList().Values = append(tooBig.Properties[1].GetList().Values, strings.Repeat("x", 8000))
	if err := s.AppendActivity(context.Background(), tooBig); err == nil {
		t.Fatal("event over the wire budget buffered")
	}
}

// D9, D51: at the count bound the oldest events are pruned before they get
// a seq, so the sequence has no gap; the dropped count is reported once.
// Events of the batch in flight are never pruned.
func TestActivityBufferPrunesOldestWithoutGaps(t *testing.T) {
	t.Parallel()
	if ranInOwnProcess(t) {
		return
	}
	s := openStore(t)
	ctx := context.Background()
	appendN(t, s, 100)
	inflight := batch(t, s) // seqs 1..100 assigned
	if err := s.AckActivity(ctx, 1, 40, 0); err != nil {
		t.Fatal(err)
	}
	appendN(t, s, ActivityLimit-60) // exactly full
	if c := cursor(t, s); c.Buffered != ActivityLimit || c.Dropped != 0 {
		t.Fatalf("full buffer %+v", c)
	}
	appendN(t, s, 25)
	c := cursor(t, s)
	if c.Buffered != ActivityLimit || c.Dropped != 25 || c.Unreported != 25 || c.Seq != 100 {
		t.Fatalf("after pruning %+v", c)
	}
	// The batch in flight (41..100) is resent whole; then the buffer goes
	// on at 101 with no gap: pruned_through = first_seq - 1 = the ack.
	b := batch(t, s)
	checkBatch(t, b)
	if b.GetFirstSeq() != 41 || len(b.GetEvents()) != 60 || !proto.Equal(b.GetEvents()[0], inflight.GetEvents()[40]) {
		t.Fatalf("in-flight batch pruned: first %d len %d", b.GetFirstSeq(), len(b.GetEvents()))
	}
	if err := s.AckActivity(ctx, 1, 100, b.GetDropped()); err != nil {
		t.Fatal(err)
	}
	b = batch(t, s)
	checkBatch(t, b)
	if b.GetFirstSeq() != 101 || b.GetPrunedThrough() != 100 || b.GetDropped() != 0 {
		t.Fatalf("after pruning: first %d pruned_through %d dropped %d", b.GetFirstSeq(), b.GetPrunedThrough(), b.GetDropped())
	}
	// The pruned events were the oldest: the first unpruned has length 25
	// (appendN numbers its events 0, 1, ...).
	if v := b.GetEvents()[0].GetProperties()[0].GetI(); v != 25 {
		t.Fatalf("oldest not pruned first: first remaining length %d", v)
	}
}

// D60, review F3: one server flooding the buffer prunes only its own events
// once another server holds events; the other server's events survive.
func TestActivityBufferFairSharePerServer(t *testing.T) {
	t.Parallel()
	if ranInOwnProcess(t) {
		return
	}
	s := openStore(t)
	ctx := context.Background()
	flooder, quiet := ids.New(ids.Server), ids.New(ids.Server)
	appendFor(t, s, quiet, 3)
	appendFor(t, s, flooder, ActivityLimit+500)
	perServer := func() map[string]int {
		r, err := s.db.QueryContext(ctx, "SELECT server,count FROM activity_servers")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		out := map[string]int{}
		for r.Next() {
			var id string
			var n int
			if err = r.Scan(&id, &n); err != nil {
				t.Fatal(err)
			}
			out[id] = n
		}
		return out
	}
	if got := perServer(); got[quiet] != 3 || got[flooder] != ActivityLimit-3 {
		t.Fatalf("quiet server pruned by the flooder: %v", got)
	}
	// A server joining a full buffer takes its share from the server over
	// its share, not from itself.
	late := ids.New(ids.Server)
	appendFor(t, s, late, 2)
	if got := perServer(); got[quiet] != 3 || got[late] != 2 || got[flooder] != ActivityLimit-5 {
		t.Fatalf("late server: %v", got)
	}
	if c := cursor(t, s); c.Buffered != ActivityLimit || c.Dropped != 505 {
		t.Fatalf("cursor %+v", c)
	}
	// The quiet server's events are the oldest and are delivered first.
	b := batch(t, s)
	for i, ev := range b.GetEvents()[:3] {
		if ev.GetServerId() != quiet {
			t.Fatalf("event %d is not the quiet server's", i)
		}
	}
}

// D60, review F4: the buffer is bounded by bytes as well as by count.
func TestActivityBufferByteBound(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	one := int64(len(mustEncode(t, bigEvent())))
	n := int(ActivityMaxBytes/one) + 50
	for range (n + 99) / 100 {
		events := make([]*daemonv1.ActivityEvent, 100)
		for i := range events {
			events[i] = bigEvent()
		}
		if err := s.AppendActivity(context.Background(), events...); err != nil {
			t.Fatal(err)
		}
	}
	c := cursor(t, s)
	if c.Bytes > ActivityMaxBytes || c.Bytes < ActivityMaxBytes-2*one || c.Dropped == 0 {
		t.Fatalf("byte bound: %+v (event %d bytes)", c, one)
	}
	var stored int64
	if err := s.db.QueryRowContext(context.Background(), "SELECT sum(size) FROM activity_buffer").Scan(&stored); err != nil || stored != c.Bytes {
		t.Fatal("byte accounting differs from the rows", stored, c.Bytes, err)
	}
}

func mustEncode(t *testing.T, ev *daemonv1.ActivityEvent) []byte {
	t.Helper()
	b, err := encodeActivity(ev)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// D60, review F8: an unreadable buffered row is dropped and counted, never
// failing the batch; a dropped row inside the batch in flight leaves a hole
// the next batch proves with pruned_through.
func TestActivityUnreadableRowIsDropped(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	ctx := context.Background()
	appendN(t, s, 5)
	if _, err := s.db.ExecContext(ctx, "UPDATE activity_buffer SET data=x'ffff' WHERE id=(SELECT min(id) FROM activity_buffer)+1"); err != nil {
		t.Fatal(err)
	}
	b, skipped, err := s.ActivityBatch(ctx)
	if err != nil || skipped != 1 || len(b.GetEvents()) != 4 || b.GetFirstSeq() != 1 || b.GetDropped() != 1 {
		t.Fatalf("unassigned bad row: %v %d %v", err, skipped, b)
	}
	checkBatch(t, b)
	// Now a bad row among assigned events: seq 2 of 1..4.
	if _, err = s.db.ExecContext(ctx, "UPDATE activity_buffer SET data=x'ffff' WHERE seq=2"); err != nil {
		t.Fatal(err)
	}
	b, skipped, err = s.ActivityBatch(ctx)
	if err != nil || skipped != 1 || len(b.GetEvents()) != 1 || b.GetFirstSeq() != 1 {
		t.Fatalf("assigned bad row: %v %d %v", err, skipped, b)
	}
	if err = s.AckActivity(ctx, 1, 1, 0); err != nil {
		t.Fatal(err)
	}
	b = batch(t, s)
	checkBatch(t, b)
	if b.GetFirstSeq() != 3 || b.GetPrunedThrough() != 2 || len(b.GetEvents()) != 2 {
		t.Fatalf("hole not proven: first %d pruned_through %d", b.GetFirstSeq(), b.GetPrunedThrough())
	}
	// Every event in flight unreadable: the same call goes on with the
	// events not yet in a batch.
	appendN(t, s, 2)
	if _, err = s.db.ExecContext(ctx, "UPDATE activity_buffer SET data=x'ffff' WHERE seq IS NOT NULL"); err != nil {
		t.Fatal(err)
	}
	b, skipped, err = s.ActivityBatch(ctx)
	if err != nil || skipped != 2 || b.GetFirstSeq() != 5 || len(b.GetEvents()) != 2 || b.GetPrunedThrough() != 4 {
		t.Fatalf("all in flight unreadable: %v %d %v", err, skipped, b)
	}
}

// D60, review F9: a panel cursor beyond every assigned seq (the daemon state
// was restored) restarts the sequence after it, never reusing a seq below
// the panel's cursor; the events in flight lie below it and are removed as
// acknowledged (review N-c), the events not yet in a batch follow.
func TestActivityRestartSequenceAfterRestore(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	ctx := context.Background()
	appendN(t, s, 3)
	_ = batch(t, s) // 1..3 in flight
	appendN(t, s, 2)
	if err := s.RestartActivitySequence(ctx, 1, 3); err == nil {
		t.Fatal("restart at or below the last assigned seq accepted")
	}
	if err := s.RestartActivitySequence(ctx, 2, 50); err == nil {
		t.Fatal("restart of another epoch accepted")
	}
	if err := s.RestartActivitySequence(ctx, 1, 100); err != nil {
		t.Fatal(err)
	}
	b := batch(t, s)
	checkBatch(t, b)
	if b.GetFirstSeq() != 101 || len(b.GetEvents()) != 2 || b.GetPrunedThrough() != 100 || b.GetDropped() != 0 {
		t.Fatalf("after restart: first %d len %d", b.GetFirstSeq(), len(b.GetEvents()))
	}
	if c := cursor(t, s); c.Ack != 100 || c.Seq != 102 || c.Buffered != 2 {
		t.Fatalf("cursor %+v", c)
	}
}

// D60, review F7: CommitActivity journals the state change and its event
// in one transaction.
func TestCommitActivityIsAtomic(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	ctx := context.Background()
	server := &Server{ID: activityServer, State: daemonv1.ServerState_SERVER_STATE_OFFLINE}
	event := &daemonv1.ServerStateChanged{ServerId: activityServer, State: daemonv1.ServerState_SERVER_STATE_OFFLINE, OccurredAt: timestamppb.Now()}
	if err := s.CommitActivity(ctx, server, nil, event, activityEvent(1)); err != nil {
		t.Fatal(err)
	}
	events, err := s.Events(ctx, 0, 10)
	if err != nil || len(events) != 1 {
		t.Fatal(events, err)
	}
	if b := batch(t, s); len(b.GetEvents()) != 1 {
		t.Fatal("activity not journaled with the state change")
	}
	// An event that cannot be encoded never blocks the state change
	// (review N-b): the transition is journaled without it.
	event2 := proto.Clone(event).(*daemonv1.ServerStateChanged)
	if err = s.CommitActivity(ctx, server, nil, event2, nil); err != nil {
		t.Fatal(err)
	}
	if events, _ = s.Events(ctx, 0, 10); len(events) != 2 {
		t.Fatal("state change blocked by an unencodable event")
	}
	if c := cursor(t, s); c.Buffered != 1 {
		t.Fatalf("unencodable event buffered: %+v", c)
	}
}

// D10, D60: SFTP aggregates are journaled per operation, keyed by name,
// server, user, IP and minute, survive a restart, are bounded, and become
// events in opening order when flushed.
func TestActivityAggregatesAreDurable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx := context.Background()
	s, err := Open(ctx, dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 25, 10, 0, 5, 0, time.UTC)
	var built []ActivityAggregate
	build := func(a ActivityAggregate) (*daemonv1.ActivityEvent, error) {
		built = append(built, a)
		if a.IP == "bad" {
			return nil, errors.New("refused")
		}
		return activityEvent(a.Files), nil
	}
	op := ActivityOp{Name: string(gen.ServerSftpWrite), ServerID: activityServer, UserID: "usr_a", IP: "192.0.2.1", At: at}
	for i := range 25 {
		op.Sample = strings.Repeat("s", i+1)
		if err = s.AggregateActivity(ctx, []ActivityOp{op}, build); err != nil {
			t.Fatal(err)
		}
	}
	other := op
	other.IP = "198.51.100.9" // another client IP is another aggregate (review F5)
	if err = s.AggregateActivity(ctx, []ActivityOp{other}, build); err != nil {
		t.Fatal(err)
	}
	bad := op
	bad.IP = "bad"
	if err = s.AggregateActivity(ctx, []ActivityOp{bad}, build); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if s, err = Open(ctx, dir, 1); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if n, _ := s.OpenActivityAggregates(ctx); n != 3 {
		t.Fatalf("aggregates lost across restart: %d", n)
	}
	if err = s.FlushActivityAggregates(ctx, at, build); err != nil || len(built) != 0 {
		t.Fatal("a running minute was flushed", err, len(built))
	}
	if err = s.FlushActivityAggregates(ctx, at.Add(time.Minute), build); err != nil {
		t.Fatal(err)
	}
	if len(built) != 3 || built[0].Files != 25 || len(built[0].Samples) != MaxActivitySamples || built[0].Samples[0] != "s" || !built[0].FirstAt.Equal(at) || built[1].IP != other.IP {
		t.Fatalf("built %+v", built)
	}
	if c := cursor(t, s); c.Buffered != 2 {
		t.Fatalf("refused aggregate buffered: %+v", c)
	}
	if n, _ := s.OpenActivityAggregates(ctx); n != 0 {
		t.Fatal("flushed aggregates left open")
	}
	// The bound: a new aggregate at MaxActivityAggregates closes the oldest.
	built = nil
	for i := range MaxActivityAggregates + 2 {
		o := op
		o.UserID = "usr_" + strings.Repeat("x", 1) + string(rune('a'+i%26)) + strings.Repeat("y", i/26)
		if err = s.AggregateActivity(ctx, []ActivityOp{o}, build); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := s.OpenActivityAggregates(ctx); n != MaxActivityAggregates || len(built) != 2 || !slices.Equal([]string{built[0].UserID, built[1].UserID}, []string{"usr_xa", "usr_xb"}) {
		t.Fatalf("open %d, closed early %d", n, len(built))
	}
}

// Review R3: one group commit folds many operations into their aggregates;
// an aggregate with 20 samples only counts further operations.
func TestActivityAggregateGroupCommit(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 25, 10, 0, 5, 0, time.UTC)
	var built []ActivityAggregate
	build := func(a ActivityAggregate) (*daemonv1.ActivityEvent, error) {
		built = append(built, a)
		return activityEvent(a.Files), nil
	}
	var ops []ActivityOp
	for i := range 30 {
		ops = append(ops, ActivityOp{Name: string(gen.ServerSftpWrite), ServerID: activityServer, UserID: "usr_a", At: at.Add(time.Duration(29-i) * time.Millisecond), Sample: strings.Repeat("s", i+1)})
	}
	ops = append(ops, ActivityOp{Name: string(gen.ServerSftpDelete), ServerID: activityServer, UserID: "usr_a", At: at, Sample: "d"})
	if err := s.AggregateActivity(ctx, ops[:10], build); err != nil {
		t.Fatal(err)
	}
	if err := s.AggregateActivity(ctx, ops[10:], build); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.OpenActivityAggregates(ctx); n != 2 {
		t.Fatalf("open %d", n)
	}
	if err := s.FlushActivityAggregates(ctx, time.Time{}, build); err != nil {
		t.Fatal(err)
	}
	if len(built) != 2 || built[0].Files != 30 || len(built[0].Samples) != MaxActivitySamples || built[0].Samples[19] != strings.Repeat("s", 20) || !built[0].FirstAt.Equal(at) || built[1].Files != 1 {
		t.Fatalf("built %+v", built)
	}
}

// TASK-0068 re-check R1: buffered events of one server get strictly
// increasing occurred_at, at least 1 µs apart (two events in the same
// microsecond, a clock step backwards), across a restart and through the
// crash commit; another server's times are its own.
func TestActivityTimestampsStrictlyIncreasePerServer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx := context.Background()
	s, err := Open(ctx, dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	other := ids.New(ids.Server)
	stamped := func(server string, ts time.Time) *daemonv1.ActivityEvent {
		ev := activityEvent(1)
		ev.ServerId, ev.OccurredAt = server, timestamppb.New(ts)
		return ev
	}
	if err = s.AppendActivity(ctx, stamped(activityServer, at), stamped(activityServer, at), stamped(other, at), stamped(activityServer, at.Add(-time.Second))); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if s, err = Open(ctx, dir, 1); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	server := &Server{ID: activityServer, State: daemonv1.ServerState_SERVER_STATE_OFFLINE}
	if err = s.CommitActivity(ctx, server, nil, &daemonv1.ServerStateChanged{ServerId: activityServer, State: daemonv1.ServerState_SERVER_STATE_OFFLINE, OccurredAt: timestamppb.Now()}, stamped(activityServer, at)); err != nil {
		t.Fatal(err)
	}
	b := batch(t, s)
	var got []time.Duration
	for _, ev := range b.GetEvents() {
		d := ev.GetOccurredAt().AsTime().Sub(at)
		if ev.GetServerId() == other {
			if d != 0 {
				t.Fatalf("another server's time moved by %v", d)
			}
			continue
		}
		got = append(got, d)
	}
	if want := []time.Duration{0, time.Microsecond, 2 * time.Microsecond, 3 * time.Microsecond}; !slices.Equal(got, want) {
		t.Fatalf("times relative to the first: %v, want %v", got, want)
	}
}

// Review T1: one event stamped far in the future does not pin the server's
// later events to that future: the last time counts at most clockLead ahead,
// so the next event lands within the panel's MaxNodeLead and order holds
// from there on.
func TestActivityClockIgnoresFarFutureEvent(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	ctx := context.Background()
	stamped := func(ts time.Time) *daemonv1.ActivityEvent {
		ev := activityEvent(1)
		ev.OccurredAt = timestamppb.New(ts)
		return ev
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := s.AppendActivity(ctx, stamped(now.AddDate(1, 0, 0)), stamped(now), stamped(now)); err != nil {
		t.Fatal(err)
	}
	limit := time.Now().Add(clockLead + time.Millisecond)
	b := batch(t, s)
	if len(b.GetEvents()) != 3 {
		t.Fatal(len(b.GetEvents()))
	}
	second, third := b.GetEvents()[1].GetOccurredAt().AsTime(), b.GetEvents()[2].GetOccurredAt().AsTime()
	if second.Before(now) || second.After(limit) {
		t.Fatalf("pinned to the future event: %v (now %v)", second, now)
	}
	if third.Sub(second) != time.Microsecond {
		t.Fatalf("order after the clamp: %v then %v", second, third)
	}
}

// AC-13: the buffer survives a restart; a new enrollment epoch starts a new
// sequence space (D37).
// AC: SPEC-0008 AC-13
func TestActivityBufferSurvivesRestartAndResetsOnEpoch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx := context.Background()
	s, err := Open(ctx, dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	appendN(t, s, 7)
	_ = batch(t, s)
	if err = s.AckActivity(ctx, 1, 3, 0); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if s, err = Open(ctx, dir, 1); err != nil {
		t.Fatal(err)
	}
	if b := batch(t, s); b.GetFirstSeq() != 4 || len(b.GetEvents()) != 4 {
		t.Fatal("unacknowledged events lost across restart")
	}
	_ = s.Close()
	if s, err = Open(ctx, dir, 2); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if c := cursor(t, s); c.Seq != 0 || c.Buffered != 0 {
		t.Fatalf("epoch change kept %+v", c)
	}
	appendN(t, s, 1)
	if b := batch(t, s); b.GetEpoch() != 2 || b.GetFirstSeq() != 1 {
		t.Fatal("new epoch does not start at 1")
	}
}

func openStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
