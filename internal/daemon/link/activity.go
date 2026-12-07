package link

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"connectrpc.com/connect/v2"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
)

// Activity delivery timing (SPEC-0008 D9, D37, D51).
const (
	// ActivityResendAfter resends an unacknowledged batch; the panel
	// skips the duplicates (D51).
	ActivityResendAfter = 60 * time.Second
	// ActivityRefusedHold is the resend delay of a batch whose ack did not
	// cover it (a refusal or a stale ack), so it is not resent hot.
	ActivityRefusedHold = 15 * time.Second
	// ActivityErrorHold delays the next attempt after a store error;
	// activity never ends the session (D60).
	ActivityErrorHold = 30 * time.Second
)

// errAckBeyondAssigned is an ActivityAck past every seq this daemon assigned.
var errAckBeyondAssigned = errors.New("link: activity ack beyond the last assigned seq")

// activityStore is the part of store.Store the delivery uses.
type activityStore interface {
	ActivityBatch(context.Context) (*daemonv1.ActivityBatch, int, error)
	ActivityCursor(context.Context) (store.ActivityCursor, error)
	AckActivity(ctx context.Context, epoch, seq, reported uint64) error
	RestartActivitySequence(ctx context.Context, epoch, seq uint64) error
}

var _ activityStore = (*store.Store)(nil)

// activityFlow sends at most one ActivityBatch at a time and the next one
// only after its ActivityAck (stop and wait): every batch starts after the
// committed cursor, so a refusal (ACK = the panel's last_seq) and a lost
// ACK both resend from last_seq + 1, and nothing is removed before the
// panel committed it. Reconnects start with a fresh flow from the durable
// acknowledgment.
type activityFlow struct {
	store activityStore
	log   *slog.Logger
	now   func() time.Time

	inflight  *sentBatch
	holdUntil time.Time
}

type sentBatch struct {
	first, last, dropped uint64
	at                   time.Time
}

func newActivityFlow(s activityStore, log *slog.Logger) *activityFlow {
	return &activityFlow{store: s, log: log, now: time.Now}
}

// next returns the batch to send now, or nil. Store errors and dropped
// rows are logged at node level and never end the session (D60).
func (f *activityFlow) next(ctx context.Context) *daemonv1.ConnectRequest {
	now := f.now()
	if f.inflight != nil && now.Sub(f.inflight.at) < ActivityResendAfter {
		return nil
	}
	if f.inflight == nil && now.Before(f.holdUntil) {
		return nil
	}
	batch, skipped, err := f.store.ActivityBatch(ctx)
	if skipped > 0 {
		f.log.Warn("unreadable activity events dropped", "dropped", skipped)
	}
	if err != nil {
		if ctx.Err() == nil {
			f.log.Warn("activity batch unavailable", "error", err.Error())
		}
		f.inflight, f.holdUntil = nil, now.Add(ActivityErrorHold)
		return nil
	}
	if batch == nil {
		f.inflight = nil
		return nil
	}
	f.inflight = &sentBatch{first: batch.GetFirstSeq(), last: batch.GetEvents()[len(batch.GetEvents())-1].GetSeq(), dropped: batch.GetDropped(), at: now}
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ActivityBatch{ActivityBatch: batch}}
}

// ack applies an ActivityAck (D37, D51, D60). The bound is the highest seq
// this daemon ever assigned (cursor.Seq), not the batch in flight: a seq is
// assigned only when it is put into a batch, so the panel can hold any seq
// up to cursor.Seq, also one a dropped row cut out of the resend (review
// R2) or one acknowledged after a reconnect.
//
//   - seq > cursor.Seq: beyond everything this daemon assigned; never
//     applied, the session ends (review F6). The daemon's state was restored
//     from an older copy (or the panel is wrong): the events of the batch in
//     flight lie below the panel's cursor and are removed as acknowledged,
//     and the sequence continues after it, so the reconnect never reuses a
//     seq the panel holds (review F9, N-c).
//   - cursor.Ack < seq <= cursor.Seq: applied, also with nothing in flight.
//   - seq <= cursor.Ack: a stale ack (a slow panel answering a resend) or a
//     refusal (ACK = the panel's last_seq); the two cannot be told apart.
//     The batch in flight stays in flight and is resent after
//     ActivityRefusedHold; the session never ends over it (review R1).
//
// An ack of another epoch ends the session like every other ack.
func (f *activityFlow) ack(ctx context.Context, a *daemonv1.ActivityAck) error {
	if a == nil || len(a.GetRejectedSeqs()) > store.MaxActivityBatch {
		return connect.NewError(connect.CodeInvalidArgument, "invalid activity ack")
	}
	cursor, err := f.store.ActivityCursor(ctx)
	if err != nil {
		return err
	}
	if a.GetEpoch() != cursor.Epoch {
		return ackError(f.store.AckActivity(ctx, a.GetEpoch(), a.GetSeq(), 0))
	}
	sent := f.inflight
	switch {
	case a.GetSeq() > cursor.Seq:
		f.inflight = nil
		if err = f.store.RestartActivitySequence(ctx, a.GetEpoch(), a.GetSeq()); err != nil {
			return ackError(err)
		}
		f.log.Warn("panel activity cursor is ahead of this daemon; sequence restarted after it", "acked_seq", a.GetSeq(), "last_assigned", cursor.Seq)
		return ackError(errAckBeyondAssigned)
	case a.GetSeq() <= cursor.Ack:
		if sent != nil && a.GetSeq() < sent.first {
			// Resend after the hold instead of ActivityResendAfter.
			if hold := f.now().Add(ActivityRefusedHold - ActivityResendAfter); sent.at.After(hold) {
				sent.at = hold
			}
			f.log.Info("activity ack below the batch in flight", "first_seq", sent.first, "acked_seq", a.GetSeq())
		}
		return nil
	}
	var reported uint64
	if sent != nil && a.GetSeq() >= sent.last {
		reported = sent.dropped
	}
	if err = f.store.AckActivity(ctx, a.GetEpoch(), a.GetSeq(), reported); err != nil {
		return ackError(err)
	}
	if n := len(a.GetRejectedSeqs()); n > 0 {
		// Terminal per-event rejects are acknowledged and never resent;
		// only their number is logged, never their content.
		f.log.Warn("panel rejected activity events", "rejected", n, "acked_seq", a.GetSeq())
	}
	// The next batch starts after the new cursor at once.
	f.inflight = nil
	return nil
}
