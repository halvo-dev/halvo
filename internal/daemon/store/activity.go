package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Activity buffer bounds (SPEC-0008 D9, D51, D60, § Limits; S-07).
const (
	// ActivityLimit and ActivityMaxBytes bound the buffered node activity
	// events by count and by stored bytes (D60).
	ActivityLimit    = 100000
	ActivityMaxBytes = 64 << 20
	// MaxActivityBatch and MaxActivityBatchBytes bound one ActivityBatch.
	MaxActivityBatch      = gen.MaxBatchEvents
	MaxActivityBatchBytes = gen.MaxBatchBytes
	// MaxActivityAggregates bounds the open SFTP aggregates; at the bound
	// the oldest is closed early, never dropped (D10, S-07).
	MaxActivityAggregates = 4096
	// MaxActivitySamples is the sample bound of a path event, list(20, 512).
	MaxActivitySamples = 20
	// clockRetention keeps a server's last event time longer than the
	// panel's MaxNodeLag (7 days).
	clockRetention = 8 * 24 * time.Hour
	// clockLead is the panel's MaxNodeLead (D40, internal/panel/activity):
	// an event time further ahead is replaced by the receive time there.
	clockLead = 5 * time.Minute
	// maxActivitySeq keeps every sequence number a signed SQLite integer
	// with room to spare; a panel cursor beyond it is refused.
	maxActivitySeq = 1 << 62
)

// The activity buffer (D9, D37, D51, D60). Events get their sequence number
// when they are first put into a batch, not when they are buffered: until
// then pruning can remove any buffered event without leaving a gap in the
// sequence space, so one server's events are pruned only from that server's
// own share. Assigned events are the batch in flight and are never pruned.
//
// activity_state: seq is the last assigned seq, ack the last cumulatively
// acknowledged, dropped the total pruned and unreported the part not yet
// carried by an applied batch; count and bytes are the buffer's totals.
// activity_servers keeps the per-server totals for the fair share.
// activity_clock keeps each server's last event time (Unix µs): buffered
// events of one server get strictly increasing occurred_at, at least 1 µs
// apart, so the panel's identity dedup after a restore can never fold two
// distinct events (TASK-0068 re-check R1). Rows idle beyond the panel's
// MaxNodeLag are pruned at open; older times are adjusted by the panel.
// activity_aggregates are the open SFTP aggregates, group-committed by the
// recorder (at most activity.GroupCommitDelay or GroupCommitOps operations
// per transaction), so a disconnect never loses an operation that took
// effect and a daemon crash loses at most the last uncommitted group (D60,
// review R3). They are outside the buffer's byte bound: at most
// MaxActivityAggregates rows of at most 20 × 512-byte samples, about 40 MiB
// of state disk in the worst case (review N-d).
const activitySchema = `CREATE TABLE IF NOT EXISTS activity_state (id INTEGER PRIMARY KEY CHECK(id=1),epoch INTEGER NOT NULL,seq INTEGER NOT NULL,ack INTEGER NOT NULL,dropped INTEGER NOT NULL,unreported INTEGER NOT NULL,count INTEGER NOT NULL,bytes INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS activity_buffer (id INTEGER PRIMARY KEY AUTOINCREMENT,server TEXT NOT NULL,seq INTEGER UNIQUE,size INTEGER NOT NULL,data BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS activity_buffer_unassigned ON activity_buffer(server,id) WHERE seq IS NULL;
CREATE TABLE IF NOT EXISTS activity_servers (server TEXT PRIMARY KEY,count INTEGER NOT NULL,bytes INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS activity_clock (server TEXT PRIMARY KEY,last INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS activity_aggregates (opened INTEGER PRIMARY KEY AUTOINCREMENT,name TEXT NOT NULL,server TEXT NOT NULL,user TEXT NOT NULL,ip TEXT NOT NULL,minute INTEGER NOT NULL,first_at INTEGER NOT NULL,files INTEGER NOT NULL,samples BLOB NOT NULL,UNIQUE(name,server,user,ip,minute));`

func (s *Store) initializeActivity(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, activitySchema); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO activity_state VALUES (1,?,0,0,0,0,0,0)", s.epoch); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM activity_clock WHERE last<?", time.Now().Add(-clockRetention).UnixMicro()); err != nil {
		return err
	}
	var epoch uint64
	if err := s.db.QueryRowContext(ctx, "SELECT epoch FROM activity_state WHERE id=1").Scan(&epoch); err != nil {
		return err
	}
	if epoch > s.epoch {
		return errors.New("store: activity epoch moved backwards")
	}
	if epoch == s.epoch {
		return nil
	}
	// A new enrollment epoch starts a new sequence space (D37): the panel
	// starts a new inbox row at 0.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{"DELETE FROM activity_buffer", "DELETE FROM activity_servers", "DELETE FROM activity_aggregates"} {
		if _, err = tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE activity_state SET epoch=?,seq=0,ack=0,dropped=0,unreported=0,count=0,bytes=0 WHERE id=1", s.epoch); err != nil {
		return err
	}
	return tx.Commit()
}

// ActivityCursor is the durable state of the activity sequence space.
type ActivityCursor struct {
	Epoch                         uint64
	Seq, Ack, Dropped, Unreported uint64
	Buffered                      int
	Bytes                         int64
}

func encodeActivity(ev *daemonv1.ActivityEvent) ([]byte, error) {
	if ev == nil || !gen.WithinEventBudget(proto.Size(ev)) {
		return nil, runtime.Failure("validation_failed")
	}
	ev = proto.Clone(ev).(*daemonv1.ActivityEvent)
	ev.Seq = 0
	return proto.MarshalOptions{Deterministic: true}.Marshal(ev)
}

// AppendActivity buffers events in one transaction (D9, D60). While the
// buffer is within its count and byte bounds every event is admitted. When
// it is full, the server furthest over its fair share (the bounds divided
// by the number of servers with buffered events, counting the new event's)
// loses its oldest event not yet in a batch; that may be the new event's
// own server. A server within its share is therefore never pruned for
// another server's events. A pruned or unadmitted event counts as dropped.
// Events over the D53 wire budget are refused before anything is written.
func (s *Store) AppendActivity(ctx context.Context, events ...*daemonv1.ActivityEvent) error {
	if len(events) == 0 {
		return nil
	}
	for _, ev := range events {
		if _, err := encodeActivity(ev); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, ev := range events {
		if err = appendActivityTx(ctx, tx, ev); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.notify()
	return nil
}

// appendActivityTx buffers one event: its occurred_at moves to at least
// 1 µs after its server's last event, then it is admitted under the bounds.
// The last event time counts at most clockLead into the future (review T1):
// one event stamped far ahead (a wrong clock at boot, an NTP step) never
// pins the server's later events to that future; strict order is given up
// only against such an event, which the panel stores clock-adjusted anyway.
// An event the adjustment pushes over the wire budget counts as dropped.
func appendActivityTx(ctx context.Context, tx *sql.Tx, ev *daemonv1.ActivityEvent) error {
	server := ev.GetServerId()
	at := ev.GetOccurredAt().AsTime().UnixMicro()
	var last int64
	if err := tx.QueryRowContext(ctx, "SELECT last FROM activity_clock WHERE server=?", server).Scan(&last); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	last = min(last, time.Now().Add(clockLead).UnixMicro())
	if at <= last {
		at = last + 1
		ev = proto.Clone(ev).(*daemonv1.ActivityEvent)
		ev.OccurredAt = timestamppb.New(time.UnixMicro(at).UTC())
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO activity_clock VALUES (?,?) ON CONFLICT(server) DO UPDATE SET last=excluded.last", server, at); err != nil {
		return err
	}
	blob, err := encodeActivity(ev)
	if err != nil {
		_, err = tx.ExecContext(ctx, "UPDATE activity_state SET dropped=dropped+1,unreported=unreported+1 WHERE id=1")
		return err
	}
	size := int64(len(blob))
	ok, err := admitActivity(ctx, tx, server, size)
	if err != nil {
		return err
	}
	if !ok {
		_, err = tx.ExecContext(ctx, "UPDATE activity_state SET dropped=dropped+1,unreported=unreported+1 WHERE id=1")
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO activity_buffer (server,seq,size,data) VALUES (?,NULL,?,?)", server, size, blob); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO activity_servers VALUES (?,1,?) ON CONFLICT(server) DO UPDATE SET count=count+1,bytes=bytes+excluded.bytes", server, size); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE activity_state SET count=count+1,bytes=bytes+? WHERE id=1", size)
	return err
}

// shares is the fair share of n servers. The byte share never falls below
// one maximal event.
func shares(n int64) (count, bytes int64) {
	n = max(n, 1)
	return ActivityLimit / n, max(ActivityMaxBytes/n, gen.MaxEventBytes)
}

// admitActivity makes room for one event of size bytes for server. It
// reports false when nothing may be pruned: the only candidates are events
// of the batch in flight, or another server's within its share while the
// new event's server has nothing left to give.
func admitActivity(ctx context.Context, tx *sql.Tx, server string, size int64) (bool, error) {
	for {
		var total, totalBytes, servers int64
		if err := tx.QueryRowContext(ctx, "SELECT count,bytes,(SELECT count(*) FROM activity_servers WHERE server!=?)+1 FROM activity_state WHERE id=1", server).Scan(&total, &totalBytes, &servers); err != nil {
			return false, err
		}
		countFull, bytesFull := total+1 > ActivityLimit, totalBytes+size > ActivityMaxBytes
		if !countFull && !bytesFull {
			return true, nil
		}
		column := "bytes"
		if countFull {
			column = "count"
		}
		// The victim is the server furthest over its share along the full
		// dimension among those over their share in either dimension; with
		// none over its share, the new event's server yields (review N-a).
		shareCount, shareBytes := shares(servers)
		victim := server
		err := tx.QueryRowContext(ctx, "SELECT server FROM activity_servers WHERE count>? OR bytes>? ORDER BY "+column+" DESC,server LIMIT 1", shareCount, shareBytes).Scan(&victim)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		pruned, err := pruneOldest(ctx, tx, victim)
		if err != nil {
			return false, err
		}
		if !pruned && victim != server {
			if pruned, err = pruneOldest(ctx, tx, server); err != nil {
				return false, err
			}
		}
		if !pruned {
			return false, nil
		}
	}
}

// pruneOldest drops the oldest event of server that is not in a batch.
func pruneOldest(ctx context.Context, tx *sql.Tx, server string) (bool, error) {
	var id, size int64
	err := tx.QueryRowContext(ctx, "SELECT id,size FROM activity_buffer WHERE server=? AND seq IS NULL ORDER BY id LIMIT 1", server).Scan(&id, &size)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, removeActivityRow(ctx, tx, id, server, size, true)
}

// removeActivityRow deletes one buffered event and its accounting; dropped
// counts it as pruned (D9).
func removeActivityRow(ctx context.Context, tx *sql.Tx, id int64, server string, size int64, dropped bool) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM activity_buffer WHERE id=?", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE activity_servers SET count=count-1,bytes=bytes-? WHERE server=?", size, server); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM activity_servers WHERE server=? AND count<=0", server); err != nil {
		return err
	}
	d := 0
	if dropped {
		d = 1
	}
	_, err := tx.ExecContext(ctx, "UPDATE activity_state SET count=count-1,bytes=bytes-?,dropped=dropped+?,unreported=unreported+? WHERE id=1", size, d, d)
	return err
}

// ActivityCursor returns the activity sequence state.
func (s *Store) ActivityCursor(ctx context.Context) (ActivityCursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := ActivityCursor{Epoch: s.epoch}
	err := s.db.QueryRowContext(ctx, "SELECT seq,ack,dropped,unreported,count,bytes FROM activity_state WHERE id=1").Scan(&c.Seq, &c.Ack, &c.Dropped, &c.Unreported, &c.Buffered, &c.Bytes)
	return c, err
}

type activityRow struct {
	id, size int64
	server   string
	seq      sql.NullInt64
	data     []byte
}

// ActivityBatch returns the next batch, or nil when nothing is buffered
// (D9, D51). Events already assigned to a batch are resent unchanged
// (same seqs, the panel skips duplicates); otherwise the oldest buffered
// events get the next contiguous seqs. A batch holds at most
// MaxActivityBatch events and MaxActivityBatchBytes protobuf, first_seq >= 1
// and pruned_through = first_seq - 1: everything below first_seq is
// acknowledged or was dropped before it got a seq, so the claim is always
// true. A buffered row that cannot be decoded is dropped and counted in
// skipped (D60), never failing the batch.
func (s *Store) ActivityBatch(ctx context.Context) (batch *daemonv1.ActivityBatch, skipped int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var last uint64
	if err = tx.QueryRowContext(ctx, "SELECT seq FROM activity_state WHERE id=1").Scan(&last); err != nil {
		return nil, 0, err
	}
	batch = &daemonv1.ActivityBatch{Epoch: s.epoch}
	// Events already in a batch are resent first; when there are none (or
	// all of them turned out unreadable), the oldest buffered events get
	// the next seqs.
	for _, assign := range []bool{false, true} {
		query := "SELECT id,server,seq,size,data FROM activity_buffer WHERE seq IS NOT NULL ORDER BY seq LIMIT ?"
		if assign {
			query = "SELECT id,server,seq,size,data FROM activity_buffer WHERE seq IS NULL ORDER BY id LIMIT ?"
		}
		rows, e := activityRows(ctx, tx, query)
		if e != nil {
			return nil, 0, e
		}
		n, e := fillActivityBatch(ctx, tx, batch, rows, assign, last)
		skipped += n
		if e != nil {
			return nil, 0, e
		}
		if len(batch.Events) > 0 {
			break
		}
	}
	if err = tx.QueryRowContext(ctx, "SELECT unreported FROM activity_state WHERE id=1").Scan(&batch.Dropped); err != nil {
		return nil, 0, err
	}
	if err = tx.Commit(); err != nil {
		return nil, 0, err
	}
	if len(batch.Events) == 0 {
		return nil, skipped, nil
	}
	batch.FirstSeq = batch.Events[0].GetSeq()
	batch.PrunedThrough = batch.FirstSeq - 1
	if proto.Size(batch) > MaxActivityBatchBytes {
		return nil, skipped, fmt.Errorf("store: inconsistent activity batch")
	}
	return batch, skipped, nil
}

// fillActivityBatch adds rows to batch within the batch bounds: assigned
// rows (resend) up to the first hole, or unassigned rows with the next
// seqs after last. Unreadable rows are dropped and counted.
func fillActivityBatch(ctx context.Context, tx *sql.Tx, batch *daemonv1.ActivityBatch, rows []activityRow, assign bool, last uint64) (skipped int, err error) {
	// Header fields at their largest varint size; events add tag + length + body.
	size := 4 * (1 + protowire.SizeVarint(^uint64(0)))
	next := last + 1
	for _, row := range rows {
		ev := new(daemonv1.ActivityEvent)
		if e := proto.Unmarshal(row.data, ev); e != nil || !gen.WithinEventBudget(proto.Size(ev)) {
			if err = removeActivityRow(ctx, tx, row.id, row.server, row.size, true); err != nil {
				return skipped, err
			}
			skipped++
			continue
		}
		seq := next
		if !assign {
			seq = uint64(row.seq.Int64) //nolint:gosec // assigned seqs are positive
			if len(batch.Events) > 0 && seq != batch.Events[len(batch.Events)-1].GetSeq()+1 {
				break // a dropped row left a hole: the next batch proves it
			}
		}
		ev.Seq = seq
		add := 1 + protowire.SizeBytes(proto.Size(ev))
		if len(batch.Events) > 0 && size+add > MaxActivityBatchBytes {
			break
		}
		if assign {
			if _, err = tx.ExecContext(ctx, "UPDATE activity_buffer SET seq=? WHERE id=?", seq, row.id); err != nil {
				return skipped, err
			}
			next++
		}
		size += add
		batch.Events = append(batch.Events, ev)
	}
	if assign && next > last+1 {
		_, err = tx.ExecContext(ctx, "UPDATE activity_state SET seq=? WHERE id=1", next-1)
	}
	return skipped, err
}

func activityRows(ctx context.Context, tx *sql.Tx, query string) ([]activityRow, error) {
	rows, err := tx.QueryContext(ctx, query, MaxActivityBatch)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []activityRow
	for rows.Next() {
		var r activityRow
		if err = rows.Scan(&r.id, &r.server, &r.seq, &r.size, &r.data); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AckActivity applies a cumulative ActivityAck (D37): events <= seq are
// removed. An ack at or below the current cursor changes nothing (a refused
// or duplicate batch); an ack beyond the last assigned seq or of another
// epoch is a protocol violation. reported is the dropped count carried by
// the batch this ack applied; it is subtracted from the unreported count.
func (s *Store) AckActivity(ctx context.Context, epoch, seq, reported uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch != s.epoch {
		return runtime.Failure("node_auth_failed")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var last, ack uint64
	if err = tx.QueryRowContext(ctx, "SELECT seq,ack FROM activity_state WHERE id=1").Scan(&last, &ack); err != nil {
		return err
	}
	if seq > last {
		return fmt.Errorf("store: activity ack exceeds last event")
	}
	if seq <= ack {
		return nil
	}
	done, err := ackedRows(ctx, tx, seq)
	if err != nil {
		return err
	}
	for _, a := range done {
		if err = removeActivityRow(ctx, tx, a.id, a.server, a.size, false); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE activity_state SET ack=?,unreported=unreported-min(unreported,?) WHERE id=1", seq, reported); err != nil {
		return err
	}
	return tx.Commit()
}

type ackedRow struct {
	id, size int64
	server   string
}

func ackedRows(ctx context.Context, tx *sql.Tx, seq uint64) ([]ackedRow, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id,server,size FROM activity_buffer WHERE seq IS NOT NULL AND seq<=?", seq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var done []ackedRow
	for rows.Next() {
		var a ackedRow
		if err = rows.Scan(&a.id, &a.server, &a.size); err != nil {
			return nil, err
		}
		done = append(done, a)
	}
	return done, rows.Err()
}

// RestartActivitySequence handles a panel cursor beyond every seq this
// daemon ever assigned in its epoch: the daemon's state was restored from
// an older copy (D60, review F9). Reusing the restored seqs would make the
// panel skip new events as duplicates, so the sequence continues after the
// panel's cursor. The events of the batch in flight carry seqs below that
// cursor from the history before the snapshot, which the panel already
// holds: they are removed as acknowledged, not sent twice (review N-c).
// Events not yet in a batch get the next seqs. seq must exceed the last
// assigned seq.
func (s *Store) RestartActivitySequence(ctx context.Context, epoch, seq uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch != s.epoch {
		return runtime.Failure("node_auth_failed")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var last uint64
	if err = tx.QueryRowContext(ctx, "SELECT seq FROM activity_state WHERE id=1").Scan(&last); err != nil {
		return err
	}
	if seq <= last || seq > maxActivitySeq {
		return fmt.Errorf("store: activity cursor %d cannot restart the sequence", seq)
	}
	acked, err := ackedRows(ctx, tx, last)
	if err != nil {
		return err
	}
	for _, a := range acked {
		if err = removeActivityRow(ctx, tx, a.id, a.server, a.size, false); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE activity_state SET seq=?,ack=? WHERE id=1", seq, seq); err != nil {
		return err
	}
	return tx.Commit()
}

// CommitActivity is Commit with one activity event in the same transaction
// (server:crashed after the offline transition, D60, review F7): the state
// change and its event are journaled together or not at all. An event
// that cannot be encoded never blocks the state change: it is committed
// without it (review N-b; the builder already checked the budget).
func (s *Store) CommitActivity(ctx context.Context, server *Server, commands []*Command, event *daemonv1.ServerStateChanged, activity *daemonv1.ActivityEvent) error {
	if _, err := encodeActivity(activity); err != nil {
		return s.Commit(ctx, server, commands, event)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.commitWith(ctx, server, commands, event, false, func(tx *sql.Tx) error {
		return appendActivityTx(ctx, tx, activity)
	}); err != nil {
		return err
	}
	s.notify()
	return nil
}

// ActivityOp is one completed SFTP operation for the per-minute
// aggregation (D10): the aggregate key and one sample path, already
// cleaned and truncated.
type ActivityOp struct {
	Name, ServerID, UserID, IP string
	At                         time.Time
	Sample                     string
}

// ActivityAggregate is one open or ended aggregate.
type ActivityAggregate struct {
	Name, ServerID, UserID, IP string
	FirstAt                    time.Time
	Files                      int64
	Samples                    []string
}

// BuildActivity turns an ended aggregate into its event. An error drops the
// aggregate (the builder logs it).
type BuildActivity func(ActivityAggregate) (*daemonv1.ActivityEvent, error)

func minuteOf(t time.Time) int64 { return t.Unix() / 60 }

type aggregateKey struct {
	name, server, user, ip string
	minute                 int64
}

// AggregateActivity journals a group of SFTP operations into their
// aggregates (name, server, user, ip, minute) in one transaction (D10, D60,
// review R3: the recorder group-commits, one fsync per group). A new
// aggregate at MaxActivityAggregates closes the oldest open one first.
// Once an aggregate holds MaxActivitySamples samples only its count
// changes. The open aggregates are counted once per transaction and the
// count is kept while the group is applied (TASK-0275): a count(*) per new
// aggregate made a group of 4096 quadratic.
func (s *Store) AggregateActivity(ctx context.Context, ops []ActivityOp, build BuildActivity) error {
	if len(ops) == 0 {
		return nil
	}
	type group struct {
		key     aggregateKey
		first   time.Time
		files   int64
		samples []string
	}
	var groups []*group
	index := map[aggregateKey]*group{}
	for _, op := range ops {
		k := aggregateKey{op.Name, op.ServerID, op.UserID, op.IP, minuteOf(op.At)}
		g := index[k]
		if g == nil {
			g = &group{key: k, first: op.At}
			index[k] = g
			groups = append(groups, g)
		}
		g.files++
		if op.At.Before(g.first) {
			g.first = op.At
		}
		if len(g.samples) < MaxActivitySamples {
			g.samples = append(g.samples, op.Sample)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var open int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM activity_aggregates").Scan(&open); err != nil {
		return err
	}
	find, err := tx.PrepareContext(ctx, "SELECT opened,samples FROM activity_aggregates WHERE name=? AND server=? AND user=? AND ip=? AND minute=?")
	if err != nil {
		return err
	}
	defer func() { _ = find.Close() }()
	insert, err := tx.PrepareContext(ctx, "INSERT INTO activity_aggregates (name,server,user,ip,minute,first_at,files,samples) VALUES (?,?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer func() { _ = insert.Close() }()
	for _, g := range groups {
		k := g.key
		var opened int64
		var samples []byte
		err = find.QueryRowContext(ctx, k.name, k.server, k.user, k.ip, k.minute).Scan(&opened, &samples)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if open >= MaxActivityAggregates {
				var closed int
				if closed, err = closeAggregates(ctx, tx, "SELECT opened,name,server,user,ip,first_at,files,samples FROM activity_aggregates ORDER BY opened LIMIT 1", nil, build); err != nil {
					return err
				}
				open -= closed
			}
			b, _ := json.Marshal(g.samples)
			if _, err = insert.ExecContext(ctx, k.name, k.server, k.user, k.ip, k.minute, g.first.UnixNano(), g.files, b); err != nil {
				return err
			}
			open++
		case err != nil:
			return err
		default:
			var list []string
			if json.Unmarshal(samples, &list) != nil {
				list = nil
			}
			if len(list) >= MaxActivitySamples {
				_, err = tx.ExecContext(ctx, "UPDATE activity_aggregates SET files=files+?,first_at=min(first_at,?) WHERE opened=?", g.files, g.first.UnixNano(), opened)
			} else {
				list = append(list, g.samples[:min(len(g.samples), MaxActivitySamples-len(list))]...)
				b, _ := json.Marshal(list)
				_, err = tx.ExecContext(ctx, "UPDATE activity_aggregates SET files=files+?,samples=?,first_at=min(first_at,?) WHERE opened=?", g.files, b, g.first.UnixNano(), opened)
			}
			if err != nil {
				return err
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.notify()
	return nil
}

// DropActivity counts n events the recorder lost before they reached the
// buffer (TASK-0275: SFTP operations beyond the recorder's bound while the
// journal could not be written). They are reported to the panel as dropped
// with the next batch, like pruned events.
func (s *Store) DropActivity(ctx context.Context, n uint64) error {
	if n == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.ExecContext(ctx, "UPDATE activity_state SET dropped=dropped+?,unreported=unreported+? WHERE id=1", n, n); err != nil {
		return err
	}
	s.notify()
	return nil
}

// FlushActivityAggregates closes every aggregate of a minute before
// before's minute (all aggregates when before is zero) into buffered events,
// in opening order, in one transaction.
func (s *Store) FlushActivityAggregates(ctx context.Context, before time.Time, build BuildActivity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	query, args := "SELECT opened,name,server,user,ip,first_at,files,samples FROM activity_aggregates ORDER BY opened", []any(nil)
	if !before.IsZero() {
		query, args = "SELECT opened,name,server,user,ip,first_at,files,samples FROM activity_aggregates WHERE minute<? ORDER BY opened", []any{minuteOf(before)}
	}
	if _, err = closeAggregates(ctx, tx, query, args, build); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.notify()
	return nil
}

type closingAggregate struct {
	opened int64
	agg    ActivityAggregate
}

func readAggregates(ctx context.Context, tx *sql.Tx, query string, args []any) ([]closingAggregate, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var all []closingAggregate
	for rows.Next() {
		var c closingAggregate
		var first int64
		var samples []byte
		if err = rows.Scan(&c.opened, &c.agg.Name, &c.agg.ServerID, &c.agg.UserID, &c.agg.IP, &first, &c.agg.Files, &samples); err != nil {
			return nil, err
		}
		c.agg.FirstAt = time.Unix(0, first).UTC()
		if json.Unmarshal(samples, &c.agg.Samples) != nil {
			c.agg.Samples = nil
		}
		all = append(all, c)
	}
	return all, rows.Err()
}

// OpenActivityAggregates returns the number of open aggregates.
func (s *Store) OpenActivityAggregates(ctx context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM activity_aggregates").Scan(&n)
	return n, err
}

// closeAggregates closes the aggregates query selects into buffered events
// and returns how many it removed.
func closeAggregates(ctx context.Context, tx *sql.Tx, query string, args []any, build BuildActivity) (int, error) {
	all, err := readAggregates(ctx, tx, query, args)
	if err != nil {
		return 0, err
	}
	for i, c := range all {
		if _, err = tx.ExecContext(ctx, "DELETE FROM activity_aggregates WHERE opened=?", c.opened); err != nil {
			return i, err
		}
		ev, e := build(c.agg)
		if e != nil {
			continue
		}
		if _, e = encodeActivity(ev); e != nil {
			continue
		}
		if err = appendActivityTx(ctx, tx, ev); err != nil {
			return i + 1, err
		}
	}
	return len(all), nil
}
