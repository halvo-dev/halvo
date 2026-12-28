package activity

import (
	"context"
	"log/slog"
	"sync"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
)

// Sink durably buffers events and journals the open SFTP aggregates
// (internal/daemon/store, D9, D10, D60).
type Sink interface {
	AppendActivity(context.Context, ...*daemonv1.ActivityEvent) error
	AggregateActivity(context.Context, []store.ActivityOp, store.BuildActivity) error
	FlushActivityAggregates(context.Context, time.Time, store.BuildActivity) error
	DropActivity(context.Context, uint64) error
}

var _ Sink = (*store.Store)(nil)

// Timing (D10, D60).
const (
	// Window is the SFTP aggregation window: one event per user, server,
	// client IP, event name and minute.
	Window = time.Minute
	// FlushInterval is how often Run closes ended windows.
	FlushInterval = 5 * time.Second
	// GroupCommitDelay and GroupCommitOps bound one group commit of SFTP
	// operations: a group is written at most GroupCommitDelay after its
	// first operation, or at once when it holds GroupCommitOps (review R3).
	// MaxPendingOps bounds the uncommitted backlog: at the bound the SFTP
	// caller commits synchronously (backpressure).
	GroupCommitDelay = 100 * time.Millisecond
	GroupCommitOps   = 256
	MaxPendingOps    = 4096
	// AppendTimeout bounds one journal write. Writes run on a
	// daemon-owned context: the caller's cancellation (a client
	// disconnect, a revocation) never drops an event whose operation
	// already took effect (D60).
	AppendTimeout = 10 * time.Second
	// DropLogInterval bounds the warnings of SFTP group commits that timed
	// out or were dropped to one per interval (TASK-0275).
	DropLogInterval = time.Minute
)

// Recorder records node activity. Every method is safe on a nil Recorder
// (activity disabled) and never fails the operation it describes: an event
// that cannot be built or buffered is logged by name and error only.
type Recorder struct {
	Sink   Sink
	Logger *slog.Logger
	// Now is injectable for deterministic tests; nil uses time.Now.
	Now func() time.Time

	mu       sync.Mutex
	pending  []store.ActivityOp
	wake     chan struct{}
	commitMu sync.Mutex // orders group commits

	// Guarded by mu (TASK-0275): stalled is set while the last group
	// commit timed out; dropped holds the aggregate keys of operations lost
	// since the buffer last counted them, unrecorded their number; loss
	// accumulates the throttled warning.
	stalled    bool
	dropped    map[dropKey]struct{}
	unrecorded uint64
	loss       lossLog
}

// dropKey is the aggregate an SFTP operation would have reached.
type dropKey struct {
	name, server, user, ip string
	minute                 int64
}

// lossLog accumulates the SFTP operations requeued or dropped since the
// last warning.
type lossLog struct {
	last              time.Time
	event             string
	requeued, dropped int
	err               error
}

func (r *Recorder) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Recorder) logger() *slog.Logger {
	if r.Logger == nil {
		return slog.Default()
	}
	return r.Logger
}

// detached is the daemon-owned context of one journal write: the caller's
// values without its cancellation, bounded by AppendTimeout.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), AppendTimeout)
}

func (r *Recorder) append(ctx context.Context, events ...*daemonv1.ActivityEvent) {
	if len(events) == 0 || r.Sink == nil {
		return
	}
	ctx, cancel := detached(ctx)
	defer cancel()
	if err := r.Sink.AppendActivity(ctx, events...); err != nil {
		// Never the properties: only the event name and the error.
		r.logger().Warn("activity not buffered", "event", events[0].GetEvent(), "events", len(events), "error", err.Error())
	}
}

func (r *Recorder) refused(name gen.Name, err error) {
	r.logger().Warn("activity event refused", "event", string(name), "error", err.Error())
}

// Files records one File API request (D10: one event per request) with the
// paths it affected, in request order.
func (r *Recorder) Files(ctx context.Context, name gen.Name, serverID, userID, ip string, paths []string) {
	if r == nil || len(paths) == 0 {
		return
	}
	ev, err := PathEvent(name, Meta{ServerID: serverID, UserID: userID, IP: ip, OccurredAt: r.now()}, int64(len(paths)), paths)
	if err != nil {
		r.refused(name, err)
		return
	}
	r.append(ctx, ev)
}

// ConsoleCommand records one WebSocket command line, accepted at the time at,
// by its byte length only (D9, D39). The caller gives the time, because it may
// store the event later (TASK-0686).
func (r *Recorder) ConsoleCommand(ctx context.Context, at time.Time, serverID, userID, ip string, length int) {
	if r == nil {
		return
	}
	ev, err := ConsoleCommand(Meta{ServerID: serverID, UserID: userID, IP: ip, OccurredAt: at}, length)
	if err != nil {
		r.refused(gen.ServerConsoleCommand, err)
		return
	}
	r.append(ctx, ev)
}

// CrashEvent builds server:crashed (D-LIFE-09, D39, D54) for the caller to
// journal with the offline transition, or nil when activity is disabled or
// the event is refused.
func (r *Recorder) CrashEvent(serverID string, exitCode int32, reason string, bufferedLines int, decision string) *daemonv1.ActivityEvent {
	if r == nil || r.Sink == nil {
		return nil
	}
	ev, err := Crashed(Meta{ServerID: serverID, OccurredAt: r.now()}, exitCode, reason, bufferedLines, decision)
	if err != nil {
		r.refused(gen.ServerCrashed, err)
		return nil
	}
	return ev
}

// Crashed buffers server:crashed on its own (CrashEvent journals it with
// the state change instead).
func (r *Recorder) Crashed(ctx context.Context, serverID string, exitCode int32, reason string, bufferedLines int, decision string) {
	if ev := r.CrashEvent(serverID, exitCode, reason, bufferedLines, decision); ev != nil {
		r.append(ctx, ev)
	}
}

// SFTP adds one completed SFTP operation to the next group commit into its
// per-minute aggregate (D10, D60, review R3). The group is written by Run
// within GroupCommitDelay, at once at GroupCommitOps, synchronously at
// MaxPendingOps, and by Sync, FlushEnded and Close. An aggregate becomes
// an event once its minute ended. A daemon crash loses at most the
// uncommitted group, never a buffered event. While the journal is stalled
// (the last group commit timed out) and MaxPendingOps are pending, the
// operation is dropped and counted instead of blocking the caller
// (TASK-0275, see Sync).
func (r *Recorder) SFTP(name gen.Name, serverID, userID, ip, path string) {
	if r == nil || r.Sink == nil {
		return
	}
	if !IsPathEvent(name) {
		r.refused(name, errNotPathEvent)
		return
	}
	op := store.ActivityOp{Name: string(name), ServerID: serverID, UserID: userID, IP: ip, At: r.now(), Sample: Sample(path)}
	r.mu.Lock()
	if r.wake == nil {
		r.wake = make(chan struct{}, 1)
	}
	wake := r.wake
	if r.stalled && len(r.pending) >= MaxPendingOps {
		r.dropLocked([]store.ActivityOp{op}, nil)
		r.mu.Unlock()
		return
	}
	r.pending = append(r.pending, op)
	n := len(r.pending)
	r.mu.Unlock()
	if n >= MaxPendingOps {
		r.Sync(context.Background())
		return
	}
	if n == 1 || n >= GroupCommitOps {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (r *Recorder) wakeup() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.wake == nil {
		r.wake = make(chan struct{}, 1)
	}
	return r.wake
}

// Sync commits the pending SFTP operations as one group.
//
// A group that outlasts AppendTimeout (a slow or stalled disk) is not
// dropped (TASK-0275): its transaction rolled back, so it is split into two
// halves, committed in order. When a half times out again, its operations
// and every later one go back in front of the pending operations, the
// recorder counts as stalled until a group commit succeeds, and the next
// Sync tries again (Run's within FlushInterval). The backlog stays within
// MaxPendingOps: beyond it the newest operations are dropped, and while
// stalled SFTP drops them without blocking its caller. Operations a commit
// refused for any other reason are dropped as before. Every drop is
// counted in the buffer's dropped total, as one event per aggregate key it
// would have reached, which the panel receives with the next batch; the
// count is retried until the journal takes it. Requeues and drops are
// logged at most once per DropLogInterval.
func (r *Recorder) Sync(ctx context.Context) {
	if r == nil || r.Sink == nil {
		return
	}
	r.commitMu.Lock()
	defer r.commitMu.Unlock()
	r.mu.Lock()
	ops := r.pending
	r.pending = nil
	r.mu.Unlock()
	var (
		left     []store.ActivityOp
		timedOut bool
		err      error
	)
	if len(ops) > 0 {
		left, timedOut, err = r.commit(ctx, ops, true)
	}
	r.mu.Lock()
	switch {
	case len(ops) == 0:
	case len(left) == 0:
		r.stalled = false
	case timedOut:
		r.stalled = true
		r.requeueLocked(left, err)
	default:
		r.dropLocked(left, err)
	}
	r.mu.Unlock()
	r.recordDrops(ctx)
	r.logLoss(false)
}

// recordDrops counts the dropped events in the buffer. While the journal
// cannot take the count it stays with the recorder for the next Sync.
func (r *Recorder) recordDrops(ctx context.Context) {
	r.mu.Lock()
	n := r.unrecorded
	r.mu.Unlock()
	if n == 0 {
		return
	}
	wctx, cancel := detached(ctx)
	defer cancel()
	if r.Sink.DropActivity(wctx, n) != nil {
		return
	}
	r.mu.Lock()
	r.unrecorded -= n
	if r.unrecorded == 0 {
		r.dropped = nil
	}
	r.mu.Unlock()
}

// commit writes ops as one group. On a timeout it splits the group once
// (split) and returns the operations from the first half that failed on,
// in order, with whether that failure was a timeout.
func (r *Recorder) commit(ctx context.Context, ops []store.ActivityOp, split bool) (left []store.ActivityOp, timedOut bool, err error) {
	wctx, cancel := detached(ctx)
	err = r.Sink.AggregateActivity(wctx, ops, r.build)
	// The driver may report an interrupted statement rather than the
	// context's error: the expired write context is what marks a timeout.
	timedOut = err != nil && wctx.Err() != nil
	cancel()
	if err == nil {
		return nil, false, nil
	}
	if !timedOut || !split || len(ops) < 2 {
		return ops, timedOut, err
	}
	half := len(ops) / 2
	if left, timedOut, err = r.commit(ctx, ops[:half], false); len(left) > 0 {
		return append(left, ops[half:]...), timedOut, err
	}
	return r.commit(ctx, ops[half:], false)
}

// requeueLocked puts ops back in front of the pending operations and drops
// the newest beyond MaxPendingOps.
func (r *Recorder) requeueLocked(ops []store.ActivityOp, err error) {
	all := append(ops[:len(ops):len(ops)], r.pending...)
	var over []store.ActivityOp
	if len(all) > MaxPendingOps {
		all, over = all[:MaxPendingOps], all[MaxPendingOps:]
	}
	r.pending = all
	r.loss.note(ops[0].Name, err)
	r.loss.requeued += len(ops) - len(over)
	if len(over) > 0 {
		r.dropLocked(over, err)
	}
}

// dropLocked counts lost operations as one dropped event per aggregate key
// not yet counted. The key set is bounded like the backlog; beyond it every
// operation counts.
func (r *Recorder) dropLocked(ops []store.ActivityOp, err error) {
	if r.dropped == nil {
		r.dropped = map[dropKey]struct{}{}
	}
	for _, op := range ops {
		k := dropKey{op.Name, op.ServerID, op.UserID, op.IP, op.At.Unix() / 60}
		if _, ok := r.dropped[k]; ok {
			continue
		}
		if len(r.dropped) < MaxPendingOps {
			r.dropped[k] = struct{}{}
		}
		r.unrecorded++
	}
	r.loss.note(ops[0].Name, err)
	r.loss.dropped += len(ops)
}

func (l *lossLog) note(event string, err error) {
	if l.event == "" {
		l.event = event
	}
	if err != nil {
		l.err = err
	}
}

// logLoss emits the accumulated requeues and drops, at most once per
// DropLogInterval unless forced. Never the paths: the event name, counts
// and error only.
func (r *Recorder) logLoss(force bool) {
	r.mu.Lock()
	l := r.loss
	now := r.now()
	if (l.requeued == 0 && l.dropped == 0) || (!force && !l.last.IsZero() && now.Sub(l.last) < DropLogInterval) {
		r.mu.Unlock()
		return
	}
	r.loss = lossLog{last: now}
	r.mu.Unlock()
	msg := "activity group commit delayed"
	if l.dropped > 0 {
		msg = "activity not buffered"
	}
	reason := ""
	if l.err != nil {
		reason = l.err.Error()
	}
	r.logger().Warn(msg, "event", l.event, "requeued", l.requeued, "dropped", l.dropped, "error", reason)
}

func (r *Recorder) pendingOps() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pending)
}

func (r *Recorder) build(a store.ActivityAggregate) (*daemonv1.ActivityEvent, error) {
	name := gen.Name(a.Name)
	ev, err := PathEvent(name, Meta{ServerID: a.ServerID, UserID: a.UserID, IP: a.IP, OccurredAt: a.FirstAt}, a.Files, a.Samples)
	if err != nil {
		r.refused(name, err)
	}
	return ev, err
}

func (r *Recorder) flush(ctx context.Context, before time.Time) {
	if r == nil || r.Sink == nil {
		return
	}
	r.Sync(ctx)
	ctx, cancel := detached(ctx)
	defer cancel()
	if err := r.Sink.FlushActivityAggregates(ctx, before, r.build); err != nil {
		r.logger().Warn("activity aggregates not flushed", "error", err.Error())
	}
}

// FlushEnded closes every aggregate whose minute ended at or before now.
func (r *Recorder) FlushEnded(ctx context.Context, now time.Time) {
	if now.IsZero() {
		return
	}
	r.flush(ctx, now)
}

// Close closes every open aggregate (shutdown, tests). Operations a stalled
// journal still could not take are dropped, counted when possible, and
// logged at once (TASK-0275).
func (r *Recorder) Close(ctx context.Context) {
	if r == nil || r.Sink == nil {
		return
	}
	r.flush(ctx, time.Time{})
	r.commitMu.Lock()
	defer r.commitMu.Unlock()
	r.mu.Lock()
	if left := r.pending; len(left) > 0 {
		r.pending = nil
		r.dropLocked(left, nil)
	}
	r.mu.Unlock()
	r.recordDrops(ctx)
	r.logLoss(true)
}

// Run group-commits SFTP operations and closes ended windows every
// FlushInterval until ctx ends; the owner calls Close afterwards.
func (r *Recorder) Run(ctx context.Context) {
	if r == nil {
		return
	}
	ticker := time.NewTicker(FlushInterval)
	defer ticker.Stop()
	wake := r.wakeup()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.FlushEnded(ctx, r.now())
		case <-wake:
			if r.pendingOps() < GroupCommitOps {
				timer := time.NewTimer(GroupCommitDelay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				case <-wake: // GroupCommitOps reached
					timer.Stop()
				}
			}
			r.Sync(ctx)
		}
	}
}

// Copy records server:file.copy with the source and the copy's path, each
// cleaned and truncated to 512 bytes at a code point (SPEC-0014 D64).
func (r *Recorder) Copy(ctx context.Context, serverID, userID, ip, source, target string) {
	if r == nil {
		return
	}
	ev, err := build(gen.ServerFileCopy, Meta{ServerID: serverID, UserID: userID, IP: ip, OccurredAt: r.now()}, 1, []*daemonv1.ActivityProperty{
		{Key: "source", Value: &daemonv1.ActivityProperty_S{S: Sample(source)}},
		{Key: "target", Value: &daemonv1.ActivityProperty_S{S: Sample(target)}},
	})
	if err != nil {
		r.refused(gen.ServerFileCopy, err)
		return
	}
	r.append(ctx, ev)
}

// Pull records server:file.pull with the URL's host and path only, never
// its query, fragment or user info (SPEC-0014 D64, S-13), and the target
// directory.
func (r *Recorder) Pull(ctx context.Context, serverID, userID, ip, host, urlPath, directory string) {
	if r == nil {
		return
	}
	ev, err := build(gen.ServerFilePull, Meta{ServerID: serverID, UserID: userID, IP: ip, OccurredAt: r.now()}, 1, []*daemonv1.ActivityProperty{
		{Key: "directory", Value: &daemonv1.ActivityProperty_S{S: Sample(directory)}},
		{Key: "host", Value: &daemonv1.ActivityProperty_S{S: Truncate(Clean(host), 253)}},
		{Key: "path", Value: &daemonv1.ActivityProperty_S{S: Sample(urlPath)}},
	})
	if err != nil {
		r.refused(gen.ServerFilePull, err)
		return
	}
	r.append(ctx, ev)
}

// Maintenance records a node:maintenance.* event built by ImagePrune or
// Cleanup (actor system: no server, no user; SPEC-0014 D64).
func (r *Recorder) Maintenance(ctx context.Context, ev *daemonv1.ActivityEvent, err error) {
	if r == nil {
		return
	}
	if err != nil {
		r.refused(gen.Name(ev.GetEvent()), err)
		return
	}
	r.append(ctx, ev)
}
