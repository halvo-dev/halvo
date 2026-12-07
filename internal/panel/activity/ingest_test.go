package activity_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

type ingestWorld struct {
	t                     testing.TB
	p                     *paneltest.Panel
	d                     *paneltest.Daemon
	admin, owner, member  paneltest.User
	stranger              paneltest.User
	srv, foreign, adminCk string
	subID                 string
	seq                   int
}

func newIngestWorld(t testing.TB) *ingestWorld {
	t.Helper()
	return newIngestWorldOn(t, paneltest.Options{})
}

func newIngestWorldOn(t testing.TB, o paneltest.Options) *ingestWorld {
	t.Helper()
	p := paneltest.New(t, o)
	w := &ingestWorld{t: t, p: p}
	w.admin = p.CreateUser("root", true)
	w.adminCk = p.Login(w.admin)
	w.owner = p.CreateUser("owner", false)
	w.member = p.CreateUser("member", false)
	w.stranger = p.CreateUser("stranger", false)
	w.d = p.EnrollNode("node-a")
	w.d.MustHello(t)
	w.srv, _ = p.CreateServer(w.adminCk, w.d.NodeID, w.owner.ID)
	other := p.EnrollNode("node-b")
	other.MustHello(t)
	w.foreign, _ = p.CreateServer(w.adminCk, other.NodeID, w.owner.ID)
	w.subID = ids.New(ids.Subuser)
	if _, err := p.Pool.Exec(context.Background(), `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
		VALUES ($1, $2, $3, '{server.details.read}', now(), now())`, w.subID, w.srv, w.member.ID); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *ingestWorld) apply(m *daemonv1.ConnectRequest) *daemonv1.ActivityAck {
	w.t.Helper()
	ack, err := w.p.App.NodeLink.ProcessActivity(context.Background(), w.d.NodeID, enrollEpoch(w.d), m.GetActivityBatch())
	if err != nil {
		w.t.Fatalf("process: %v", err)
	}
	if ack == nil {
		w.t.Fatal("no ack")
	}
	return ack
}

// console returns n distinct console events: each has its own node
// timestamp, so the identity dedup never folds two of them.
func (w *ingestWorld) console(n int) []*daemonv1.ActivityEvent {
	out := make([]*daemonv1.ActivityEvent, n)
	for i := range out {
		w.seq++
		out[i] = paneltest.ConsoleActivity(w.srv, w.owner.ID, w.p.Clock.Now().Add(-time.Duration(w.seq)*time.Microsecond), int64(i+1))
	}
	return out
}

func (w *ingestWorld) nodeEvents() int {
	w.t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM activity.events WHERE reported_by_node`).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

type inboxRow struct{ epoch, lastSeq, dropped, rejected, refused int64 }

func (w *ingestWorld) inbox() inboxRow {
	w.t.Helper()
	var r inboxRow
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT epoch, last_seq, dropped, rejected, refused_batches FROM activity.node_inbox WHERE node_id = $1`, w.d.NodeID).
		Scan(&r.epoch, &r.lastSeq, &r.dropped, &r.rejected, &r.refused); err != nil {
		w.t.Fatal(err)
	}
	return r
}

func wantAck(t testing.TB, ack *daemonv1.ActivityAck, epoch, seq uint64, rejected ...uint64) {
	t.Helper()
	if ack.GetEpoch() != epoch || ack.GetSeq() != seq || !slices.Equal(ack.GetRejectedSeqs(), rejected) {
		t.Fatalf("ack %v, want epoch %d seq %d rejected %v", ack, epoch, seq, rejected)
	}
}

// AC-05 (D9, D28): batches over the v1.7 Connect stream are applied in
// order, stored with reported_by_node and acknowledged cumulatively after
// commit.
// AC: SPEC-0008 AC-05
func TestIngestOverTheStream(t *testing.T) {
	w := newIngestWorld(t)
	s := w.d.Connect(t)
	if err := s.Send(paneltest.ActivityBatch(1, 1, 0, w.console(3)...)); err != nil {
		t.Fatal(err)
	}
	ack, err := s.NextActivityAck(t)
	if err != nil {
		t.Fatal(err)
	}
	wantAck(t, ack, 1, 3)
	// The ACK follows the commit: the events are visible when it arrives.
	if n := w.nodeEvents(); n != 3 {
		t.Fatalf("%d events after the ack", n)
	}
	if err := s.Send(paneltest.ActivityBatch(1, 4, 0, w.console(2)...)); err != nil {
		t.Fatal(err)
	}
	if ack, err = s.NextActivityAck(t); err != nil {
		t.Fatal(err)
	}
	wantAck(t, ack, 1, 5)
	var props []byte
	var received, occurred time.Time
	var admin, adjusted bool
	var actor, server string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT properties, received_at, occurred_at, actor_is_admin, clock_adjusted, actor_id, server_id
		FROM activity.events WHERE reported_by_node ORDER BY id DESC LIMIT 1`).Scan(&props, &received, &occurred, &admin, &adjusted, &actor, &server); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(props, []byte(`{"length": 2, "source": "websocket"}`)) || admin || adjusted || actor != w.owner.ID || server != w.srv || !received.Equal(w.p.Clock.Now().Truncate(time.Microsecond)) {
		t.Fatalf("stored %s %v %v %v %v %s %s", props, received, occurred, admin, adjusted, actor, server)
	}
	// The stream stays up after a malformed batch (refused, acked with the
	// committed cursor).
	if err := s.Send(paneltest.ActivityBatch(1, 7, 0, w.console(1)...)); err != nil {
		t.Fatal(err)
	}
	if ack, err = s.NextActivityAck(t); err != nil {
		t.Fatal(err)
	}
	wantAck(t, ack, 1, 5)
}

// AC-05 (D9, S-04, D59): a rejected event does not stop the batch; other
// nodes' servers, non-node events, panel-only console sources, users
// without access to the server and malformed properties are rejected
// individually, counted and acknowledged.
// AC: SPEC-0008 AC-05
func TestIngestRejectsPerEvent(t *testing.T) {
	w := newIngestWorld(t)
	now := w.p.Clock.Now()
	good := func() *daemonv1.ActivityEvent { return paneltest.ConsoleActivity(w.srv, w.owner.ID, now, 4) }
	foreign := paneltest.ConsoleActivity(w.foreign, w.owner.ID, now, 4)
	power := good()
	power.Event = "server:power.start"
	power.Properties = []*daemonv1.ActivityProperty{{Key: "source", Value: &daemonv1.ActivityProperty_S{S: "api"}}}
	schedule := good()
	schedule.Properties[1].Value = &daemonv1.ActivityProperty_S{S: "schedule"}
	stranger := paneltest.ConsoleActivity(w.srv, w.stranger.ID, now, 4)
	extra := good()
	extra.Properties = append(extra.Properties, &daemonv1.ActivityProperty{Key: "line", Value: &daemonv1.ActivityProperty_S{S: "op me"}})
	dup := good()
	dup.Properties = append(dup.Properties, dup.Properties[0])
	nul := good()
	nul.Properties[1].Value = &daemonv1.ActivityProperty_S{S: "web\x00socket"}
	badIP := good()
	badIP.Ip = "fe80::1%eth0"
	unset := good()
	unset.Properties[0].Value = nil
	noTime := good()
	noTime.OccurredAt = nil
	member := paneltest.ConsoleActivity(w.srv, w.member.ID, now, 4)
	root := paneltest.ConsoleActivity(w.srv, w.admin.ID, now, 4)
	root.Ip = "2001:db8::7"
	crash := &daemonv1.ActivityEvent{Event: "server:crashed", ServerId: w.srv, OccurredAt: timestamppb.New(now), Ip: "192.0.2.1", Properties: []*daemonv1.ActivityProperty{
		{Key: "exit_code", Value: &daemonv1.ActivityProperty_I{I: 137}},
		{Key: "exit_reason", Value: &daemonv1.ActivityProperty_S{S: "oom_killed"}},
		{Key: "buffered_line_count", Value: &daemonv1.ActivityProperty_I{I: 12}},
	}}
	ack := w.apply(paneltest.ActivityBatch(1, 1, 0, good(), foreign, power, schedule, stranger, extra, dup, nul, badIP, unset, noTime, member, root, crash))
	wantAck(t, ack, 1, 14, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11)
	if n := w.nodeEvents(); n != 4 {
		t.Fatalf("%d events stored, want 4", n)
	}
	if r := w.inbox(); r.lastSeq != 14 || r.rejected != 10 {
		t.Fatalf("inbox %+v", r)
	}
	// D4: a root admin on the data path is an acting admin; the crash is the
	// node's and keeps no IP (IPs belong to user actors).
	rows, err := w.p.Pool.Query(context.Background(), `SELECT event, actor_kind, coalesce(actor_id, ''), actor_is_admin, coalesce(host(ip), '')
		FROM activity.events WHERE reported_by_node ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	type stored struct {
		Event, Kind, Actor string
		Admin              bool
		IP                 string
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[stored])
	if err != nil {
		t.Fatal(err)
	}
	want := []stored{
		{"server:console.command", "user", w.owner.ID, false, ""},
		{"server:console.command", "user", w.member.ID, false, ""},
		{"server:console.command", "user", w.admin.ID, true, "2001:db8::7"},
		{"server:crashed", "node", w.d.NodeID, false, ""},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("stored %+v\nwant %+v", got, want)
	}
	// Rejected seqs are processed: resending the batch adds nothing.
	ack = w.apply(paneltest.ActivityBatch(1, 1, 0, good(), foreign, power, schedule, stranger, extra, dup, nul, badIP, unset, noTime, member, root, crash))
	wantAck(t, ack, 1, 14)
	if n := w.nodeEvents(); n != 4 {
		t.Fatalf("%d events after the replay", n)
	}
}

// AC-05 (§ Limits): at most 500 events and 256 KiB per batch, at most
// 16 384 bytes protobuf per event.
// AC: SPEC-0008 AC-05
func TestIngestBatchBounds(t *testing.T) {
	w := newIngestWorld(t)
	// Before any valid batch there is no cursor: a refusal creates none.
	wantAck(t, w.apply(paneltest.ActivityBatch(7, 1, 0, w.console(501)...)), 7, 0)
	var cursors int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM activity.node_inbox`).Scan(&cursors); err != nil || cursors != 0 {
		t.Fatalf("a refused batch created a cursor: %d %v", cursors, err)
	}
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 1, 0, w.console(500)...)), 1, 500)
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 501, 0, w.console(501)...)), 1, 500)
	if r := w.inbox(); r.refused != 1 || r.lastSeq != 500 {
		t.Fatalf("inbox %+v", r)
	}
	big := make([]*daemonv1.ActivityEvent, 26)
	for i := range big {
		big[i] = sftpEvent(w.srv, w.owner.ID, w.p.Clock.Now().Add(-time.Duration(i+1)*time.Millisecond), strings.Repeat("a", 512))
	}
	over := paneltest.ActivityBatch(1, 501, 0, big...)
	if proto.Size(over.GetActivityBatch()) <= genactivity.MaxBatchBytes {
		t.Fatalf("batch of %d bytes is not over the bound", proto.Size(over.GetActivityBatch()))
	}
	wantAck(t, w.apply(over), 1, 500)
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 501, 0, big[:20]...)), 1, 520)
	// An event above the wire budget is a per-event reject.
	huge := sftpEvent(w.srv, w.owner.ID, w.p.Clock.Now(), strings.Repeat("a", 512))
	huge.Ip = strings.Repeat("1", 16384)
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 521, 0, huge)), 1, 521, 521)
	if n := w.nodeEvents(); n != 520 {
		t.Fatalf("%d events", n)
	}
}

func sftpEvent(server, user string, at time.Time, path string) *daemonv1.ActivityEvent {
	paths := make([]string, 20)
	for i := range paths {
		paths[i] = path
	}
	return &daemonv1.ActivityEvent{Event: "server:sftp.write", ServerId: server, UserId: user, OccurredAt: timestamppb.New(at), Count: 20,
		Properties: []*daemonv1.ActivityProperty{
			{Key: "file_count", Value: &daemonv1.ActivityProperty_I{I: 20}},
			{Key: "paths", Value: &daemonv1.ActivityProperty_List{List: &daemonv1.StringList{Values: paths}}},
			{Key: "samples_truncated", Value: &daemonv1.ActivityProperty_B{B: false}},
		}}
}

// AC-05, AC-17 (D37): an old epoch is refused with the current cursor; a
// new epoch starts a new cursor at 0.
// AC: SPEC-0008 AC-05
// AC: SPEC-0008 AC-17
func TestIngestEpochs(t *testing.T) {
	w := newIngestWorld(t)
	wantAck(t, w.apply(paneltest.ActivityBatch(2, 1, 0, w.console(3)...)), 2, 3)
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 4, 0, w.console(1)...)), 2, 3)
	if r := w.inbox(); r.refused != 1 || r.epoch != 2 {
		t.Fatalf("inbox %+v", r)
	}
	wantAck(t, w.apply(paneltest.ActivityBatch(3, 1, 0, w.console(2)...)), 3, 2)
	if r := w.inbox(); r.epoch != 3 || r.lastSeq != 2 || r.dropped != 0 {
		t.Fatalf("inbox after the new epoch %+v", r)
	}
	if n := w.nodeEvents(); n != 5 {
		t.Fatalf("%d events", n)
	}
	// A message of an older enrollment epoch closes nothing here but is
	// fenced: ProcessActivity with a stale enrollment epoch fails.
	if _, err := w.p.App.NodeLink.ProcessActivity(context.Background(), w.d.NodeID, enrollEpoch(w.d)+1, paneltest.ActivityBatch(3, 3, 0, w.console(1)...).GetActivityBatch()); err == nil {
		t.Fatal("a batch of another enrollment epoch was applied")
	}
}

// AC-17 (D37, D51): the gap rule, invalid batches, duplicates and lost
// ACKs before and after commit.
// AC: SPEC-0008 AC-17
func TestInboxGapRuleAndReplays(t *testing.T) {
	w := newIngestWorld(t)
	ctx := context.Background()
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 1, 0, w.console(100)...)), 1, 100)
	// last_seq = 100, first_seq = 150: pruned_through = 100 proves nothing.
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 150, 100, w.console(5)...)), 1, 100)
	if r := w.inbox(); r.refused != 1 || r.dropped != 0 {
		t.Fatalf("inbox %+v", r)
	}
	// pruned_through = 149 proves the whole gap: exactly 49 dropped.
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 150, 149, w.console(5)...)), 1, 154)
	if r := w.inbox(); r.dropped != 49 || r.lastSeq != 154 {
		t.Fatalf("inbox %+v", r)
	}
	// Invalid batches are refused as a whole.
	nonContiguous := paneltest.ActivityBatch(1, 155, 0, w.console(3)...)
	nonContiguous.GetActivityBatch().Events[2].Seq = 160
	for name, m := range map[string]*daemonv1.ConnectRequest{
		"non-contiguous":           nonContiguous,
		"pruned_through=first_seq": paneltest.ActivityBatch(1, 155, 155, w.console(1)...),
		"first_seq=0":              paneltest.ActivityBatch(1, 0, 0, w.console(1)...),
		"empty":                    paneltest.ActivityBatch(1, 155, 0),
		"epoch=0":                  paneltest.ActivityBatch(0, 155, 0, w.console(1)...),
	} {
		before := w.nodeEvents()
		if ack := w.apply(m); ack.GetSeq() != 154 || w.nodeEvents() != before {
			t.Fatalf("%s: %v", name, ack)
		}
	}
	// Lost ACK after commit: the replay overlaps; duplicates are skipped.
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 155, 0, w.console(5)...)), 1, 159)
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 155, 0, w.console(10)...)), 1, 164)
	// Lost ACK before commit: the transaction never committed, so the
	// replay applies the batch exactly once.
	batch := paneltest.ActivityBatch(1, 165, 0, w.console(3)...).GetActivityBatch()
	crash := errors.New("crash before commit")
	err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		if _, err := w.p.App.NodeLink.Activity.ApplyTx(ctx, tx, w.d.NodeID, batch); err != nil {
			return err
		}
		return crash
	})
	if !errors.Is(err, crash) {
		t.Fatal(err)
	}
	wantAck(t, w.apply(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ActivityBatch{ActivityBatch: batch}}), 1, 167)
	// The daemon pruned unacked events 168-180 (D51): proven, then dropped.
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 181, 180, w.console(2)...)), 1, 182)
	r := w.inbox()
	if r.dropped != 49+13 || r.lastSeq != 182 {
		t.Fatalf("inbox %+v", r)
	}
	if n := w.nodeEvents(); n != 100+5+5+5+3+2 {
		t.Fatalf("%d events, want no duplicates", n)
	}
	// A reject mid-batch is acknowledged and never resent.
	bad := w.console(3)
	bad[1].ServerId = w.foreign
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 183, 0, bad...)), 1, 185, 184)
}

// AC-18 (D40): node time bounds, replay after the retention and extreme
// timestamps; nodes never create partitions.
// AC: SPEC-0008 AC-18
func TestIngestTimeBounds(t *testing.T) {
	w := newIngestWorld(t)
	ctx := context.Background()
	partitions := func() int {
		var n int
		if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_inherits WHERE inhparent = 'activity.events'::regclass`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := partitions()
	now := w.p.Clock.Now()
	at := func(ts *timestamppb.Timestamp) *daemonv1.ActivityEvent {
		e := paneltest.ConsoleActivity(w.srv, w.owner.ID, now, 1)
		e.OccurredAt = ts
		return e
	}
	events := []*daemonv1.ActivityEvent{
		at(timestamppb.New(now.Add(-activity.MaxNodeLag + time.Minute))), // inside: kept
		at(timestamppb.New(now.Add(-activity.MaxNodeLag - time.Minute))), // too old: adjusted
		at(timestamppb.New(now.Add(activity.MaxNodeLead + time.Second))), // too new: adjusted
		at(timestamppb.New(now.AddDate(0, 0, -91))),                      // older than the retention: rejected
		at(timestamppb.New(time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC))),
		at(timestamppb.New(time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC))),
		at(&timestamppb.Timestamp{Seconds: 1 << 62}), // invalid
		at(&timestamppb.Timestamp{Seconds: 0, Nanos: -1}),
	}
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 1, 0, events...)), 1, 8, 4, 6, 7, 8)
	rows, err := w.p.Pool.Query(ctx, `SELECT occurred_at, clock_adjusted FROM activity.events WHERE reported_by_node ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	type stored struct {
		At       time.Time
		Adjusted bool
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[stored])
	if err != nil {
		t.Fatal(err)
	}
	recv := now.Truncate(time.Microsecond)
	want := []stored{{now.Add(-activity.MaxNodeLag + time.Minute).Truncate(time.Microsecond), false}, {recv, true}, {recv, true}, {recv, true}}
	if len(got) != len(want) {
		t.Fatalf("stored %+v", got)
	}
	for i := range got {
		if !got[i].At.Equal(want[i].At) || got[i].Adjusted != want[i].Adjusted {
			t.Fatalf("event %d: %+v, want %+v", i, got[i], want[i])
		}
	}
	// Replay after the retention: the first batch's events arrive again in a
	// new epoch as if 100 days later (the panel's clock cannot pass the
	// database's partition window); all are older than the retention.
	replay := []*daemonv1.ActivityEvent{at(timestamppb.New(now.AddDate(0, 0, -100))), at(timestamppb.New(now.AddDate(0, 0, -100).Add(time.Hour)))}
	wantAck(t, w.apply(paneltest.ActivityBatch(2, 1, 0, replay...)), 2, 2, 1, 2)
	if after := partitions(); after != before {
		t.Fatalf("node events created partitions: %d → %d", before, after)
	}
}

type fixtureFile struct {
	Fixtures []struct {
		Name           string          `json:"name"`
		Valid          bool            `json:"valid"`
		BudgetOnly     bool            `json:"budget_only"`
		CanonicalBytes int             `json:"canonical_bytes"`
		NodeEvent      json.RawMessage `json:"node_event"`
		Properties     json.RawMessage `json:"properties"`
		StoredEvent    json.RawMessage `json:"stored_event"`
	} `json:"fixtures"`
}

// AC-19, ingest part (D38, D53): every node fixture of
// contracts/activity-fixtures.yaml goes node -> PostgreSQL; the stored
// properties are byte-identical to the fixture's canonical encoding and the
// stored envelope equals stored_event (with the fixture's IDs, and the
// user agent and batch ID a node cannot send); the 12 289-byte and NUL
// fixtures are refused.
// AC: SPEC-0008 AC-19
func TestIngestFixtures(t *testing.T) {
	raw, err := os.ReadFile("../../../contracts/activity-fixtures.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var file fixtureFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	w := newIngestWorld(t)
	ctx := context.Background()
	seq := uint64(0)
	checked := 0
	for _, f := range file.Fixtures {
		if f.BudgetOnly {
			continue
		}
		var e daemonv1.ActivityEvent
		if err := protojson.Unmarshal(f.NodeEvent, &e); err != nil {
			t.Fatalf("%s: %v", f.Name, err)
		}
		fixtureServer, fixtureUser := e.GetServerId(), e.GetUserId()
		e.ServerId, e.UserId = w.srv, w.owner.ID
		w.p.Clock.Set(e.GetOccurredAt().AsTime())
		seq++
		ack := w.apply(paneltest.ActivityBatch(1, seq, 0, &e))
		if f.Valid != (len(ack.GetRejectedSeqs()) == 0) {
			t.Fatalf("%s: valid %v, ack %v", f.Name, f.Valid, ack)
		}
		if !f.Valid {
			continue
		}
		var props []byte
		var stored genactivity.Event
		var ip, ua, batch *string
		var received *time.Time
		var subjects []byte
		var actorKind string
		if err := w.p.Pool.QueryRow(ctx, `SELECT e.properties, e.event, e.occurred_at, e.received_at, e.clock_adjusted, e.actor_kind, e.actor_id, e.actor_is_admin,
			host(e.ip), e.user_agent, e.batch_id, e.server_id, e.reported_by_node,
			(SELECT jsonb_agg(jsonb_build_object('type', s.subject_type, 'id', s.subject_id) ORDER BY s.position) FROM activity.event_subjects s WHERE s.event_id = e.id AND s.occurred_at = e.occurred_at)
			FROM activity.events e WHERE e.reported_by_node ORDER BY e.id DESC LIMIT 1`).Scan(
			&props, &stored.Name, &stored.OccurredAt, &received, &stored.ClockAdjusted, &actorKind, &stored.Actor.ID, &stored.Actor.IsAdmin,
			&ip, &ua, &batch, &stored.ServerID, &stored.ReportedByNode, &subjects); err != nil {
			t.Fatalf("%s: %v", f.Name, err)
		}
		canonical := func(b []byte) []byte {
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.UseNumber()
			var v map[string]any
			if err := dec.Decode(&v); err != nil {
				t.Fatalf("%s: %v", f.Name, err)
			}
			out, err := genactivity.CanonicalJSON(v)
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		got, want := canonical(props), canonical(f.Properties)
		if !bytes.Equal(got, want) || len(got) != f.CanonicalBytes {
			t.Fatalf("%s: properties differ (%d vs %d bytes, fixture %d)", f.Name, len(got), len(want), f.CanonicalBytes)
		}
		if ua != nil || batch != nil {
			t.Fatalf("%s: a node set user_agent or batch_id", f.Name)
		}
		var envelope struct {
			UserAgent string `json:"user_agent"`
			BatchID   string `json:"batch_id"`
		}
		_ = json.Unmarshal(f.StoredEvent, &envelope)
		stored.Actor.Kind = genactivity.ActorKind(actorKind)
		stored.Actor.ID, stored.ServerID = fixtureUser, fixtureServer
		stored.Properties = map[string]any{}
		_ = json.Unmarshal(got, &stored.Properties)
		dec := json.NewDecoder(bytes.NewReader(got))
		dec.UseNumber()
		_ = dec.Decode(&stored.Properties)
		stored.UserAgent, stored.BatchID = envelope.UserAgent, envelope.BatchID
		if received != nil {
			stored.ReceivedAt = *received
		}
		var subs []genactivity.Subject
		_ = json.Unmarshal(subjects, &subs)
		for _, s := range subs {
			if s.Type == "server" {
				s.ID = fixtureServer
			}
			stored.Subjects = append(stored.Subjects, s)
		}
		if ip != nil {
			stored.IP = mustAddr(t, *ip)
		}
		env, err := genactivity.CanonicalEnvelope(stored)
		if err != nil {
			t.Fatal(err)
		}
		if wantEnv := canonical(f.StoredEvent); !bytes.Equal(env, wantEnv) {
			t.Fatalf("%s: stored envelope\n%.400s\nwant\n%.400s", f.Name, env, wantEnv)
		}
		checked++
	}
	if checked < 3 {
		t.Fatalf("only %d valid fixtures checked", checked)
	}
}

func mustAddr(t *testing.T, s string) netip.Addr {
	t.Helper()
	a, err := netip.ParseAddr(s)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func enrollEpoch(d *paneltest.Daemon) int64 {
	if d.Epoch > math.MaxInt64 {
		panic("epoch out of range")
	}
	return int64(d.Epoch)
}

// F4 (D9, D60): only a validation failure of the event is a terminal
// reject; a transient failure (here an outbox writer) rolls the batch back
// and keeps the ACK at the committed cursor, so the daemon resends and
// nothing is lost. TASK-0068 R3: the committed cursor is the answer, not a
// stream error, so the link stays up.
func TestIngestRetryableErrorKeepsTheAck(t *testing.T) {
	w := newIngestWorld(t)
	ctx := context.Background()
	failing := false
	// The webhooks kind belongs to TASK-0071's writer; a test kind fails here.
	if err := w.p.App.Recorder.RegisterOutbox(activity.OutboxKind("test-failing"), activity.OutboxFunc(func(context.Context, pgx.Tx, activity.Recorded) error {
		if failing {
			return errors.New("canceling statement due to lock timeout")
		}
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 1, 0, w.console(2)...)), 1, 2)
	failing = true
	batch := paneltest.ActivityBatch(1, 3, 0, w.console(3)...).GetActivityBatch()
	ack, err := w.p.App.NodeLink.ProcessActivity(ctx, w.d.NodeID, enrollEpoch(w.d), batch)
	if err != nil {
		t.Fatalf("a transient failure closed the stream: %v", err)
	}
	wantAck(t, ack, 1, 2) // the committed cursor: the daemon resends 3..5
	if r := w.inbox(); r.lastSeq != 2 || r.rejected != 0 || w.nodeEvents() != 2 {
		t.Fatalf("inbox %+v after a transient failure, %d events", r, w.nodeEvents())
	}
	// A validation failure in the same batch is still a terminal reject.
	failing = false
	batch.Events[1].ServerId = w.foreign
	wantAck(t, w.apply(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ActivityBatch{ActivityBatch: batch}}), 1, 5, 4)
	if n := w.nodeEvents(); n != 4 {
		t.Fatalf("%d events after the resend", n)
	}
}

// TASK-0073 restore note (D9, D51): after a daemon state restore the
// daemon restarts its sequence above the panel's ACK, so in-flight events
// arrive again under new seqs. The identity dedup stores them once; the
// batch is acknowledged and nothing is lost or rejected.
func TestIngestReplayAfterDaemonRestore(t *testing.T) {
	w := newIngestWorld(t)
	events := w.console(5)
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 1, 0, events...)), 1, 5)
	// The restored daemon still holds events 4 and 5 and renumbers them
	// from 6, followed by one new event.
	replay := []*daemonv1.ActivityEvent{
		proto.Clone(events[3]).(*daemonv1.ActivityEvent),
		proto.Clone(events[4]).(*daemonv1.ActivityEvent),
		w.console(1)[0],
	}
	b := paneltest.ActivityBatch(1, 6, 0, replay...).GetActivityBatch()
	var out activity.Outcome
	if err := db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
		var err error
		out, err = w.p.App.NodeLink.Activity.ApplyTx(context.Background(), tx, w.d.NodeID, b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantAck(t, out.Ack, 1, 8)
	if out.Applied != 1 || out.Duplicates != 2 || w.nodeEvents() != 6 {
		t.Fatalf("outcome %+v, %d events", out, w.nodeEvents())
	}
	// A genuinely new event with the same content but its own node time
	// is stored.
	again := proto.Clone(events[0]).(*daemonv1.ActivityEvent)
	again.OccurredAt = timestamppb.New(w.p.Clock.Now().Add(time.Second))
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 9, 0, again)), 1, 9)
	if n := w.nodeEvents(); n != 7 {
		t.Fatalf("%d events", n)
	}
}

// TASK-0068 R3: a retryable failure that recurs on every delivery of one
// event does not hold the node's stream forever: after QuarantineAfter
// failed deliveries the event is rejected on its next delivery and the
// rest of the batch is applied. A lost connection is not counted.
func TestIngestQuarantinesARecurringRetryableFailure(t *testing.T) {
	w := newIngestWorld(t)
	ctx := context.Background()
	events := w.console(3)
	poison := events[1]
	if err := w.p.App.Recorder.RegisterOutbox(activity.OutboxKind("test-poison"), activity.OutboxFunc(func(_ context.Context, _ pgx.Tx, ev activity.Recorded) error {
		if ev.Event.ReportedByNode && ev.Event.OccurredAt.Equal(poison.GetOccurredAt().AsTime().UTC().Truncate(time.Microsecond)) {
			return errors.New("writer refuses this event")
		}
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	batch := paneltest.ActivityBatch(1, 1, 0, events...)
	for i := 1; i <= activity.QuarantineAfter; i++ {
		ack, err := w.p.App.NodeLink.ProcessActivity(ctx, w.d.NodeID, enrollEpoch(w.d), batch.GetActivityBatch())
		if err != nil {
			t.Fatalf("delivery %d closed the stream: %v", i, err)
		}
		wantAck(t, ack, 1, 0)
		if n := w.nodeEvents(); n != 0 {
			t.Fatalf("delivery %d stored %d events of a rolled-back batch", i, n)
		}
	}
	// The next delivery rejects the poisoned event and applies the others.
	wantAck(t, w.apply(batch), 1, 3, 2)
	if r := w.inbox(); r.lastSeq != 3 || r.rejected != 1 || w.nodeEvents() != 2 {
		t.Fatalf("inbox %+v, %d events", r, w.nodeEvents())
	}
	// The count is per event: a later failure starts again from zero.
	failing := true
	if err := w.p.App.Recorder.RegisterOutbox(activity.OutboxKind("test-transient"), activity.OutboxFunc(func(context.Context, pgx.Tx, activity.Recorded) error {
		if failing {
			return context.DeadlineExceeded // not the event's doing: never counted
		}
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	next := paneltest.ActivityBatch(1, 4, 0, w.console(1)...)
	for range activity.QuarantineAfter + 2 {
		ack, err := w.p.App.NodeLink.ProcessActivity(ctx, w.d.NodeID, enrollEpoch(w.d), next.GetActivityBatch())
		if err != nil {
			t.Fatal(err)
		}
		wantAck(t, ack, 1, 3)
	}
	failing = false
	wantAck(t, w.apply(next), 1, 4)
	if n := w.nodeEvents(); n != 3 {
		t.Fatalf("%d events: an uncounted failure must never quarantine", n)
	}
}

// D65 (review M1): a database-side transient error (here 55P03 lock not
// available and 40001 serialization failure from a writer) is never
// counted towards the quarantine, however often it recurs: the event is
// applied once the database recovers. A failure of the event's own that
// clears before the quarantine delivery is applied by that last attempt.
func TestIngestQuarantineIgnoresDatabaseTransients(t *testing.T) {
	w := newIngestWorld(t)
	ctx := context.Background()
	var fail error
	if err := w.p.App.Recorder.RegisterOutbox(activity.OutboxKind("test-transient-db"), activity.OutboxFunc(func(context.Context, pgx.Tx, activity.Recorded) error {
		return fail
	})); err != nil {
		t.Fatal(err)
	}
	deliver := func(b *daemonv1.ConnectRequest, wantSeq uint64) {
		t.Helper()
		ack, err := w.p.App.NodeLink.ProcessActivity(ctx, w.d.NodeID, enrollEpoch(w.d), b.GetActivityBatch())
		if err != nil {
			t.Fatal(err)
		}
		wantAck(t, ack, 1, wantSeq)
	}
	first := paneltest.ActivityBatch(1, 1, 0, w.console(2)...)
	for i := range 3 * activity.QuarantineAfter {
		code := "55P03"
		if i%2 == 1 {
			code = "40001"
		}
		fail = &pgconn.PgError{Code: code, Message: "transient"}
		deliver(first, 0)
	}
	fail = nil
	wantAck(t, w.apply(first), 1, 2)
	if r := w.inbox(); r.rejected != 0 || w.nodeEvents() != 2 {
		t.Fatalf("inbox %+v, %d events: a transient was counted", r, w.nodeEvents())
	}
	// An error of the event's own reaches the quarantine, but the last
	// attempt succeeds once the cause is gone: nothing is rejected.
	second := paneltest.ActivityBatch(1, 3, 0, w.console(1)...)
	fail = errors.New("writer refuses this event")
	for range activity.QuarantineAfter {
		deliver(second, 2)
	}
	fail = nil
	wantAck(t, w.apply(second), 1, 3)
	if r := w.inbox(); r.rejected != 0 || w.nodeEvents() != 3 {
		t.Fatalf("inbox %+v, %d events: the last attempt was skipped", r, w.nodeEvents())
	}
}
