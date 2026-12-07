package activity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/proto"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Time bounds of node events (D40): occurred_at must lie within
// [received_at - MaxNodeLag, received_at + MaxNodeLead].
const (
	MaxNodeLag  = 7 * 24 * time.Hour
	MaxNodeLead = 5 * time.Minute
	maxSeq      = 1 << 62 // the inbox cursor is a bigint
)

// Reasons a batch is refused as a whole (D51): nothing is applied, the
// refusal is counted and the ACK is the committed cursor.
var (
	ErrBatchInvalid = errors.New("activity: invalid batch")
	ErrBatchGap     = errors.New("activity: unproven gap")
	ErrBatchEpoch   = errors.New("activity: old epoch")
)

// QuarantineAfter is how many deliveries of one node event may fail with
// a retryable error before the event is rejected (TASK-0068 R3): a failure
// that recurs on every resend (an outbox writer or a statement that fails
// for this event's content without a data-class SQLSTATE) would otherwise
// hold the node's whole activity stream. With the daemon's resend hold
// (15 s after an ACK below its batch) that is about a minute.
const QuarantineAfter = 5

// RetryError is a retryable failure of the node event Seq (D9, D60): the
// batch rolls back and the caller answers Ack, the committed cursor, so
// the daemon resends after its hold and the stream stays up (TASK-0068
// R3). Failures counts this event's failed deliveries so far.
type RetryError struct {
	Seq      uint64
	Failures int
	Ack      *daemonv1.ActivityAck
	Err      error
}

func (e *RetryError) Error() string {
	return fmt.Sprintf("activity: node event %d failed (%d of %d): %v", e.Seq, e.Failures, QuarantineAfter, e.Err)
}

func (e *RetryError) Unwrap() error { return e.Err }

// Ingest applies the activity batches of nodes (D9, D37, D40, D51).
type Ingest struct {
	Recorder *Recorder
	Clock    clock.Clock
	Logger   *slog.Logger
	// Setting reads activity.retention_days (events older than the
	// retention are terminal rejects, D40).
	Setting IntSetting

	// stuck holds, per node, the one event whose retryable failure
	// recurs (R3). It is a bounded backoff counter, not domain state: a
	// restart only restarts the count.
	mu    sync.Mutex
	stuck map[string]stuckEvent
}

type stuckEvent struct {
	epoch    int64
	seq      uint64
	failures int
}

// noteFailure counts a failed delivery of event seq of nodeID and returns
// the count. A connection or cancellation failure is not the event's
// doing and is not counted.
func (g *Ingest) noteFailure(nodeID string, epoch int64, seq uint64, err error) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.stuck[nodeID]
	if s.epoch != epoch || s.seq != seq {
		s = stuckEvent{epoch: epoch, seq: seq}
	}
	if countable(err) {
		s.failures++
	}
	if g.stuck == nil {
		g.stuck = map[string]stuckEvent{}
	}
	g.stuck[nodeID] = s
	return s.failures
}

// quarantined reports whether event seq of nodeID failed QuarantineAfter
// times; it forgets a node's entry once its cursor passed the event.
func (g *Ingest) quarantined(nodeID string, epoch int64, lastSeq int64, seq uint64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.stuck[nodeID]
	if !ok {
		return false
	}
	if s.epoch != epoch || seqInt(s.seq) <= lastSeq {
		delete(g.stuck, nodeID)
		return false
	}
	return s.seq == seq && s.failures >= QuarantineAfter
}

// countable reports whether a retryable failure is attributable to the
// event itself and could recur on every resend (D65, review M1): an
// outbox writer's refusal of this event, or a database error outside the
// transient classes. Lost connections, cancellations, timeouts and the
// database's transient SQLSTATE classes (08 connection, 25 transaction
// state such as a read-only standby after a failover, 40 serialization and
// deadlock, 53 resources, 55 lock not available, 57 operator intervention
// and statement timeouts, 58 system, XX internal) are never counted: a
// sustained database problem must not drop valid events.
func countable(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch {
		case len(pg.Code) < 2:
			return false
		case slices.Contains([]string{"08", "25", "40", "53", "55", "57", "58", "XX"}, pg.Code[:2]):
			return false
		}
		return true
	}
	var netErr net.Error
	var connectErr *pgconn.ConnectError
	return !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) &&
		!errors.As(err, &netErr) && !errors.As(err, &connectErr) && !pgconn.Timeout(err)
}

// Outcome is what one batch did.
type Outcome struct {
	Ack *daemonv1.ActivityAck
	// Refused is the reason the batch was refused as a whole, or nil.
	Refused             error
	Applied, Duplicates int
	Dropped             uint64
}

// ValidateBatch is the stateless check of a whole batch (D37, D51, §
// Limits): epoch set, 1 to 500 events of contiguous seqs from first_seq >= 1,
// pruned_through < first_seq, at most 256 KiB protobuf.
func ValidateBatch(b *daemonv1.ActivityBatch) error {
	n := len(b.GetEvents())
	switch {
	case b.GetEpoch() == 0 || b.GetEpoch() > maxSeq:
		return fmt.Errorf("%w: epoch", ErrBatchInvalid)
	case n == 0 || n > genactivity.MaxBatchEvents:
		return fmt.Errorf("%w: event count", ErrBatchInvalid)
	case proto.Size(b) > genactivity.MaxBatchBytes:
		return fmt.Errorf("%w: size", ErrBatchInvalid)
	case b.GetFirstSeq() < 1 || b.GetFirstSeq() > maxSeq-uint64(n):
		return fmt.Errorf("%w: first_seq", ErrBatchInvalid)
	case b.GetPrunedThrough() >= b.GetFirstSeq():
		return fmt.Errorf("%w: pruned_through", ErrBatchInvalid)
	}
	for i, e := range b.GetEvents() {
		if e == nil || e.GetSeq() != b.GetFirstSeq()+uint64(i) {
			return fmt.Errorf("%w: sequence not contiguous", ErrBatchInvalid)
		}
	}
	return nil
}

// ApplyTx applies b of nodeID inside tx (the caller holds the node row and
// checked the enrollment epoch; lock order: node row, then the inbox row).
// The returned ACK may be sent only after tx commits (D37). A content
// problem of the batch is not an error: it is an Outcome with Refused set;
// an error means tx must be rolled back.
func (g *Ingest) ApplyTx(ctx context.Context, tx pgx.Tx, nodeID string, b *daemonv1.ActivityBatch) (Outcome, error) {
	now := g.Clock.Now()
	q := store.New(tx)
	valid := ValidateBatch(b)
	// Only a valid batch creates the cursor: a malformed one must not
	// establish an epoch that would refuse the node's real batches.
	epoch := int64(0)
	if valid == nil {
		epoch = seqInt(b.GetEpoch())
	}
	cur, err := g.lockInbox(ctx, q, nodeID, epoch, now)
	if err != nil {
		return Outcome{}, err
	}
	// R3: the ACK of a retryable failure is the committed cursor, in the
	// batch's epoch (a new epoch's cursor is committed only with its first
	// applied batch).
	retryAck := &daemonv1.ActivityAck{Epoch: b.GetEpoch()}
	if cur.found && cur.Epoch == epoch {
		retryAck.Seq = seqUint(cur.LastSeq)
	}
	refuse := func(reason error) (Outcome, error) {
		if cur.found {
			if err := q.RefuseInboxBatch(ctx, store.RefuseInboxBatchParams{NodeID: nodeID, Now: now}); err != nil {
				return Outcome{}, fmt.Errorf("activity: count refused batch: %w", err)
			}
		}
		ackEpoch := seqUint(cur.Epoch)
		if !cur.found {
			ackEpoch = b.GetEpoch()
		}
		return Outcome{Refused: reason, Ack: &daemonv1.ActivityAck{Epoch: ackEpoch, Seq: seqUint(cur.LastSeq)}}, nil
	}
	if valid != nil {
		return refuse(valid)
	}
	switch {
	case epoch < cur.Epoch:
		return refuse(ErrBatchEpoch)
	case epoch > cur.Epoch:
		// D37: a new epoch starts its cursor at 0.
		if err := q.ResetInbox(ctx, store.ResetInboxParams{NodeID: nodeID, Epoch: epoch, Now: now}); err != nil {
			return Outcome{}, fmt.Errorf("activity: reset inbox: %w", err)
		}
		cur.Epoch, cur.LastSeq = epoch, 0
	}
	next := seqUint(cur.LastSeq) + 1
	first := b.GetFirstSeq()
	var dropped uint64
	if first > next {
		// D51: only a gap the sender proves to have pruned is skipped.
		if b.GetPrunedThrough() < first-1 {
			return refuse(ErrBatchGap)
		}
		dropped = first - next
	}
	out := Outcome{Dropped: dropped}
	// F5: through tx, never a second pool connection while the inbox row
	// is locked.
	retention, err := g.retention(ctx, tx)
	if err != nil {
		return Outcome{}, err
	}
	var rejected []uint64
	for _, e := range b.GetEvents() {
		if e.GetSeq() < next {
			out.Duplicates++
			continue
		}
		if g.quarantined(nodeID, cur.Epoch, cur.LastSeq, e.GetSeq()) {
			// R3, D65: the event failed for its own reasons on each of its
			// last QuarantineAfter deliveries. It is tried once more in a
			// savepoint (the problem may have cleared) and rejected only if
			// that attempt fails for its own reasons too, so the node's later
			// events are not held.
			applied, err := g.lastAttempt(ctx, tx, nodeID, e, now, retention)
			switch {
			case err != nil:
				return Outcome{}, &RetryError{Seq: e.GetSeq(), Failures: QuarantineAfter, Ack: retryAck, Err: err}
			case applied:
				out.Applied++
			default:
				rejected = append(rejected, e.GetSeq())
				g.logger().WarnContext(ctx, "Node activity event rejected after repeated failures of its own", "node_id", nodeID, "seq", e.GetSeq(), "failures", QuarantineAfter+1)
			}
			continue
		}
		if err := g.applyEvent(ctx, tx, q, nodeID, e, now, retention); err != nil {
			if errors.Is(err, errDuplicate) {
				out.Duplicates++
				continue
			}
			if !errors.Is(err, errReject) {
				// Retryable (a lock or statement timeout, an outbox writer
				// failure): the batch rolls back and its ACK stays at the
				// committed cursor, so the daemon resends (D9, D60) after
				// its hold; the stream stays up (R3).
				return Outcome{}, &RetryError{Seq: e.GetSeq(), Failures: g.noteFailure(nodeID, cur.Epoch, e.GetSeq(), err), Ack: retryAck, Err: err}
			}
			rejected = append(rejected, e.GetSeq())
			g.logger().DebugContext(ctx, "Node activity event rejected", "node_id", nodeID, "seq", e.GetSeq(), "reason", err.Error())
			continue
		}
		out.Applied++
	}
	last := first + uint64(len(b.GetEvents())) - 1
	if last > seqUint(cur.LastSeq) {
		if err := q.AdvanceInbox(ctx, store.AdvanceInboxParams{
			NodeID: nodeID, Epoch: cur.Epoch, LastSeq: seqInt(last), DroppedAdd: seqInt(dropped), RejectedAdd: int64(len(rejected)), Now: now,
		}); err != nil {
			return Outcome{}, fmt.Errorf("activity: advance inbox: %w", err)
		}
		cur.LastSeq = seqInt(last)
	}
	if b.GetDropped() > 0 {
		g.logger().InfoContext(ctx, "Node pruned unsent activity events", "node_id", nodeID, "dropped", b.GetDropped())
	}
	out.Ack = &daemonv1.ActivityAck{Epoch: seqUint(cur.Epoch), Seq: seqUint(cur.LastSeq), RejectedSeqs: rejected}
	return out, nil
}

// seqInt and seqUint convert between the wire's uint64 and the cursor's
// bigint; ValidateBatch bounds every value by maxSeq, so they never clamp.
func seqInt(u uint64) int64 {
	if u > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(u)
}

func seqUint(i int64) uint64 {
	if i < 0 {
		return 0
	}
	return uint64(i)
}

type inbox struct {
	store.LockInboxRow
	found bool
}

// lockInbox locks the node's cursor, creating it for the first valid batch.
func (g *Ingest) lockInbox(ctx context.Context, q *store.Queries, nodeID string, epoch int64, now time.Time) (inbox, error) {
	if epoch > 0 {
		if err := q.EnsureInbox(ctx, store.EnsureInboxParams{NodeID: nodeID, Epoch: epoch, Now: now}); err != nil {
			return inbox{}, fmt.Errorf("activity: inbox: %w", err)
		}
	}
	row, err := q.LockInbox(ctx, nodeID)
	if db.IsNoRows(err) {
		return inbox{}, nil
	}
	if err != nil {
		return inbox{}, fmt.Errorf("activity: lock inbox: %w", err)
	}
	return inbox{LockInboxRow: row, found: true}, nil
}

func (g *Ingest) retention(ctx context.Context, q db.DBTX) (time.Duration, error) {
	days := int64(90)
	if g.Setting != nil {
		var err error
		if days, err = g.Setting(ctx, q, gensettings.ActivityRetentionDays); err != nil {
			return 0, fmt.Errorf("activity: retention setting: %w", err)
		}
	}
	return time.Duration(days) * 24 * time.Hour, nil
}

func (g *Ingest) logger() *slog.Logger {
	if g.Logger == nil {
		return slog.Default()
	}
	return g.Logger
}

// lastAttempt applies a quarantined event once more inside a savepoint.
// applied reports success; a failure of the event's own (a reject, or a
// countable retryable error) returns applied false and a nil error, so the
// caller rejects it; a transient failure returns the error and the batch
// is retried as usual.
func (g *Ingest) lastAttempt(ctx context.Context, tx pgx.Tx, nodeID string, e *daemonv1.ActivityEvent, now time.Time, retention time.Duration) (bool, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("activity: savepoint: %w", err)
	}
	err = g.applyEvent(ctx, sp, store.New(sp), nodeID, e, now, retention)
	if err == nil || errors.Is(err, errDuplicate) {
		if err := sp.Commit(ctx); err != nil {
			return false, fmt.Errorf("activity: release savepoint: %w", err)
		}
		return true, nil // a duplicate is already stored: nothing to reject
	}
	if rbErr := sp.Rollback(ctx); rbErr != nil {
		return false, fmt.Errorf("activity: rollback savepoint: %w", rbErr)
	}
	if errors.Is(err, errReject) || countable(err) {
		return false, nil
	}
	return false, err
}

// errReject is a terminal per-event reject (D9: counted, listed in
// rejected_seqs, never resent). Only a validation failure of the event
// itself is terminal; every other error is retryable.
var errReject = errors.New("activity: event rejected")

func reject(reason string) error { return fmt.Errorf("%w: %s", errReject, reason) }

// errDuplicate marks a node event that is already stored under an older
// seq (replay after a daemon state restore); it is processed, not stored.
var errDuplicate = errors.New("activity: duplicate node event")

// applyEvent validates one node event and records it; the Recorder's
// savepoint leaves the batch's other events intact after a reject (split on
// reject, D-ACT-01).
func (g *Ingest) applyEvent(ctx context.Context, tx pgx.Tx, q *store.Queries, nodeID string, e *daemonv1.ActivityEvent, now time.Time, retention time.Duration) error {
	ev, err := nodeEvent(e)
	if err != nil {
		return err
	}
	if nodeScoped(ev.Name) {
		// SPEC-0014 D64: a node-scope event is bound to the node of the
		// authenticated stream, never to anything the event names (S-04):
		// the node is the actor and the only subject.
		ev.Actor = genactivity.Actor{Kind: genactivity.NodeActor, ID: nodeID}
		ev.Subjects = []genactivity.Subject{{Type: "node", ID: nodeID}}
		ev.IP = netip.Addr{} // IPs are stored for user actors only (D4)
	} else {
		// S-04: the server must be on this node; a user must be its owner, a
		// subuser or a root admin (the admin flag of D4).
		bind, err := q.NodeServerBinding(ctx, store.NodeServerBindingParams{ServerID: ev.ServerID, NodeID: nodeID, UserID: ev.Actor.ID})
		if db.IsNoRows(err) {
			return reject("server not on this node")
		}
		if err != nil {
			return fmt.Errorf("activity: binding: %w", err)
		}
		if ev.Actor.Kind == genactivity.UserActor {
			if !bind.UserAllowed {
				return reject("user has no access to the server")
			}
			ev.Actor.IsAdmin = bind.UserIsAdmin
		} else {
			ev.Actor = genactivity.Actor{Kind: genactivity.NodeActor, ID: nodeID}
			ev.IP = netip.Addr{} // IPs are stored for user actors only (D4)
		}
	}
	// D40: older than the retention is a terminal reject; outside the
	// window of the received time the panel's time is stored instead.
	ev.ReceivedAt = now
	switch {
	case ev.OccurredAt.Before(now.Add(-retention)):
		return reject("older than the retention")
	case ev.OccurredAt.Before(now.Add(-MaxNodeLag)) || ev.OccurredAt.After(now.Add(MaxNodeLead)):
		ev.OccurredAt, ev.ClockAdjusted = now, true
	}
	// Identity dedup (D9, D51): after a daemon state restore the daemon
	// restarts its sequence above the panel's ACK, so in-flight events can
	// arrive again under new seqs. An event with the node's own timestamp
	// and the same server, name, actor and properties is that event; an
	// event whose time the panel adjusted carries no node identity.
	// The catalog check runs first, so the lookup below only ever sees
	// values PostgreSQL accepts (a failed statement would abort tx).
	if _, _, err := g.Recorder.Prepare(ev); err != nil {
		return reject(err.Error())
	}
	if !ev.ClockAdjusted {
		dup, err := g.duplicate(ctx, q, ev)
		if err != nil {
			return err
		}
		if dup {
			return errDuplicate
		}
	}
	if err := g.Recorder.Record(ctx, tx, ev); err != nil {
		if errors.Is(err, ErrInvalidEvent) || dataCaused(err) {
			// The event's own content: the catalog check, or a value the
			// database refuses (class 22 data exception, class 23 integrity
			// such as a month without a partition; nodes never create
			// partitions, D40).
			return reject(err.Error())
		}
		return err
	}
	return nil
}

func (g *Ingest) duplicate(ctx context.Context, q *store.Queries, ev genactivity.Event) (bool, error) {
	props, err := genactivity.CanonicalJSON(ev.Properties)
	if err != nil {
		return false, fmt.Errorf("activity: duplicate check: %w", err)
	}
	var actor *string
	if ev.Actor.ID != "" {
		actor = &ev.Actor.ID
	}
	found, err := q.NodeEventExists(ctx, store.NodeEventExistsParams{
		OccurredAt: ev.OccurredAt.UTC().Truncate(time.Microsecond), ServerID: optional(ev.ServerID), Event: string(ev.Name),
		ActorKind: string(ev.Actor.Kind), ActorID: actor, Properties: props,
	})
	if err != nil {
		return false, fmt.Errorf("activity: duplicate check: %w", err)
	}
	return found, nil
}

// dataCaused reports a PostgreSQL error caused by the row's data (SQLSTATE
// classes 22 and 23); it would fail again on every resend.
func dataCaused(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (strings.HasPrefix(pg.Code, "22") || strings.HasPrefix(pg.Code, "23"))
}

// nodeEvent converts the wire form (§ Contract delta, D38) into a Recorder
// event marked reported_by_node; the Recorder runs the complete catalog
// check (node-allowed names, console source, exact property types, U+0000,
// budgets).
func nodeEvent(e *daemonv1.ActivityEvent) (genactivity.Event, error) {
	// D53: the wire bound is checked before properties are decoded.
	if !genactivity.WithinEventBudget(proto.Size(e)) {
		return genactivity.Event{}, reject("event exceeds the wire budget")
	}
	name := genactivity.Name(e.GetEvent())
	d, ok := genactivity.Describe(name)
	if !ok || d.TestOnly || !d.NodeAllowed {
		return genactivity.Event{}, reject("not a node event")
	}
	ev := genactivity.Event{Name: name, ReportedByNode: true}
	if nodeScoped(name) {
		// SPEC-0014 D64 (NodeLink v1.10): node-scope events carry neither a
		// server nor a user; one that names either is refused, never
		// re-bound (S-04).
		if e.GetServerId() != "" {
			return genactivity.Event{}, reject("server ID on a node-scope event")
		}
		if e.GetUserId() != "" {
			return genactivity.Event{}, reject("user ID on a node-scope event")
		}
	} else if !ids.Valid(ids.Server, e.GetServerId()) {
		return genactivity.Event{}, reject("server ID")
	} else {
		ev.ServerID = e.GetServerId()
	}
	if u := e.GetUserId(); u != "" {
		if !ids.Valid(ids.User, u) {
			return genactivity.Event{}, reject("user ID")
		}
		ev.Actor = genactivity.Actor{Kind: genactivity.UserActor, ID: u}
	} else {
		ev.Actor = genactivity.Actor{Kind: genactivity.NodeActor}
	}
	ts := e.GetOccurredAt()
	if ts == nil || !ts.IsValid() {
		return genactivity.Event{}, reject("occurred_at")
	}
	ev.OccurredAt = ts.AsTime()
	if s := e.GetIp(); s != "" {
		ip, err := netip.ParseAddr(s)
		if err != nil || ip.Zone() != "" || len(s) > genactivity.MaxIPBytes {
			return genactivity.Event{}, reject("ip")
		}
		ev.IP = ip
	}
	props, err := nodeProperties(e.GetProperties())
	if err != nil {
		return genactivity.Event{}, err
	}
	if nodeScoped(name) {
		// Counts and sizes (D64: counts only) are never negative; the
		// catalog check bounds the rest (exact keys and types, budgets).
		for k, v := range props {
			if n, isInt := v.(int64); isInt && n < 0 {
				return genactivity.Event{}, reject("negative count " + k)
			}
		}
	}
	ev.Properties = props
	return ev, nil
}

// nodeScoped reports the closed set of node-scope daemon events (SPEC-0014
// D24, D64; SPEC-0012 D54): they carry no server or user and are bound to the reporting
// node. The set lists generated catalog names; it is never derived from
// the untrusted event name.
func nodeScoped(name genactivity.Name) bool {
	switch name {
	case genactivity.NodeMaintenanceCleanup, genactivity.NodeMaintenanceImagePrune, genactivity.NodeRuntimeVulnerable:
		return true
	}
	return false
}

func nodeProperties(list []*daemonv1.ActivityProperty) (map[string]any, error) {
	if len(list) > genactivity.MaxPropertyKeys {
		return nil, reject("too many properties")
	}
	out := make(map[string]any, len(list))
	for _, p := range list {
		if p == nil {
			return nil, reject("property unset")
		}
		if _, dup := out[p.GetKey()]; dup {
			return nil, reject("duplicate property")
		}
		switch v := p.GetValue().(type) {
		case *daemonv1.ActivityProperty_S:
			out[p.GetKey()] = v.S
		case *daemonv1.ActivityProperty_I:
			out[p.GetKey()] = v.I
		case *daemonv1.ActivityProperty_B:
			out[p.GetKey()] = v.B
		case *daemonv1.ActivityProperty_List:
			values := v.List.GetValues()
			if values == nil {
				values = []string{}
			}
			out[p.GetKey()] = values
		default:
			return nil, reject("property value unset")
		}
	}
	return out, nil
}
