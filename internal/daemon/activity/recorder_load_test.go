package activity

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// slowSink is a store behind a slow disk (TASK-0275): a group commit takes
// perOp per operation on the bubble's clock, or never finishes while
// stalled. A commit that outlasts its context fails without writing, as a
// rolled-back transaction does.
type slowSink struct {
	*store.Store
	mu      sync.Mutex
	perOp   time.Duration
	stalled bool
	groups  []int // sizes of the attempted group commits
}

func (s *slowSink) AggregateActivity(ctx context.Context, ops []store.ActivityOp, build store.BuildActivity) error {
	s.mu.Lock()
	s.groups = append(s.groups, len(ops))
	d := s.perOp * time.Duration(len(ops))
	if s.stalled {
		d = 2 * AppendTimeout
	}
	s.mu.Unlock()
	select {
	case <-time.After(d):
	case <-ctx.Done():
		return ctx.Err()
	}
	return s.Store.AggregateActivity(ctx, ops, build)
}

func (s *slowSink) DropActivity(ctx context.Context, n uint64) error {
	s.mu.Lock()
	stalled := s.stalled
	s.mu.Unlock()
	if stalled {
		<-ctx.Done()
		return ctx.Err()
	}
	return s.Store.DropActivity(ctx, n)
}

func (s *slowSink) set(stalled bool) {
	s.mu.Lock()
	s.stalled = stalled
	s.mu.Unlock()
}

func (s *slowSink) attempts() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.groups...)
}

func newSlowRecorder(t *testing.T, perOp time.Duration) (*Recorder, *slowSink, *memorySink, *clock, *bytes.Buffer) {
	t.Helper()
	r, mem, c, logs := newRecorder(t)
	slow := &slowSink{Store: mem.store, perOp: perOp}
	r.Sink = slow
	return r, slow, mem, c, logs
}

func cursorOf(t *testing.T, s *store.Store) store.ActivityCursor {
	t.Helper()
	c, err := s.ActivityCursor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TASK-0275 AC-03: a group commit that outlasts AppendTimeout is split in
// two halves instead of being dropped; nothing is lost or logged as lost.
func TestSFTPGroupCommitSplitsOnTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 4096 operations take 12.3 s, each half 6.1 s.
		r, slow, mem, _, logs := newSlowRecorder(t, 3*time.Millisecond)
		for range MaxPendingOps { // the last one commits synchronously
			r.SFTP(gen.ServerSftpCreate, ids.New(ids.Server), testUser, "", "dir")
		}
		if got := slow.attempts(); len(got) != 3 || got[0] != MaxPendingOps || got[1] != MaxPendingOps/2 || got[2] != MaxPendingOps/2 {
			t.Fatalf("group commits %v", got)
		}
		open, err := mem.store.OpenActivityAggregates(context.Background())
		if err != nil || open != MaxPendingOps || r.pendingOps() != 0 {
			t.Fatalf("open %d, pending %d, err %v", open, r.pendingOps(), err)
		}
		if c := cursorOf(t, mem.store); c.Dropped != 0 || logs.Len() != 0 {
			t.Fatalf("dropped %d, log: %s", c.Dropped, logs)
		}
	})
}

// TASK-0275 AC-03: while the journal is stalled the group stays queued
// within MaxPendingOps, further operations are dropped without blocking
// the caller, the loss is logged once per DropLogInterval and counted in
// the buffer once the journal recovers; the queued group is then
// committed.
func TestSFTPStalledJournalRequeuesAndCountsDrops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, slow, mem, c, logs := newSlowRecorder(t, 0)
		slow.set(true)
		other := ids.New(ids.Server)
		// Two aggregate keys: testServer and other, alternating.
		for i := range MaxPendingOps {
			server := testServer
			if i%2 == 1 {
				server = other
			}
			r.SFTP(gen.ServerSftpWrite, server, testUser, "", "secret-name.txt")
		}
		if got := slow.attempts(); len(got) != 2 || got[0] != MaxPendingOps || got[1] != MaxPendingOps/2 {
			t.Fatalf("group commits %v", got)
		}
		if r.pendingOps() != MaxPendingOps {
			t.Fatalf("timed-out group not requeued: %d pending", r.pendingOps())
		}
		if n := strings.Count(logs.String(), "activity group commit delayed"); n != 1 || !strings.Contains(logs.String(), "requeued=4096") || !strings.Contains(logs.String(), "dropped=0") {
			t.Fatalf("log: %s", logs)
		}
		// At the bound a stalled recorder drops without a commit attempt
		// and without blocking: the bubble's clock does not move.
		before := time.Now()
		third := ids.New(ids.Server)
		for range 10 {
			r.SFTP(gen.ServerSftpWrite, third, testUser, "", "secret-name.txt")
		}
		if len(slow.attempts()) != 2 || !time.Now().Equal(before) || r.pendingOps() != MaxPendingOps {
			t.Fatalf("stalled bound blocked or committed: %v, %v, %d pending", slow.attempts(), time.Since(before), r.pendingOps())
		}
		// Another failing Sync within DropLogInterval logs nothing new.
		r.Sync(context.Background())
		if strings.Count(logs.String(), "level=WARN") != 1 {
			t.Fatalf("loss logged more than once per interval: %s", logs)
		}
		// After the interval the drops are logged, without paths.
		c.t = c.t.Add(DropLogInterval)
		r.Sync(context.Background())
		if strings.Count(logs.String(), "activity not buffered") != 1 || !strings.Contains(logs.String(), "dropped=10") || strings.Contains(logs.String(), "secret-name") {
			t.Fatalf("log: %s", logs)
		}
		// The journal recovers: the queued group is committed and the ten
		// dropped operations count as one dropped event (one key).
		slow.set(false)
		r.Sync(context.Background())
		if r.pendingOps() != 0 {
			t.Fatalf("%d pending after recovery", r.pendingOps())
		}
		r.Close(context.Background())
		events := mem.all()
		if len(events) != 2 {
			t.Fatalf("events %d", len(events))
		}
		var files int64
		for _, ev := range events {
			files += props(t, ev)["file_count"].(int64)
		}
		if files != MaxPendingOps {
			t.Fatalf("operations lost: %d of %d counted", files, MaxPendingOps)
		}
		if got := cursorOf(t, mem.store); got.Dropped != 1 {
			t.Fatalf("dropped %d, want 1", got.Dropped)
		}
		// The recorder is no longer stalled: the bound commits again.
		for range MaxPendingOps {
			r.SFTP(gen.ServerSftpWrite, third, testUser, "", "a")
		}
		if r.pendingOps() != 0 {
			t.Fatalf("%d pending", r.pendingOps())
		}
	})
}

// TASK-0275 AC-03: operations still queued when the recorder closes on a
// stalled journal are dropped and logged at once, even within
// DropLogInterval, and counted once the journal takes the count.
func TestCloseCountsOperationsAStalledJournalLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, slow, mem, _, logs := newSlowRecorder(t, 0)
		r.SFTP(gen.ServerSftpWrite, testServer, testUser, "", "a")
		r.Sync(context.Background()) // committed: not stalled yet
		slow.set(true)
		r.SFTP(gen.ServerSftpDelete, testServer, testUser, "", "b")
		r.SFTP(gen.ServerSftpDelete, testServer, testUser, "", "c")
		r.Sync(context.Background())
		if r.pendingOps() != 2 || !strings.Contains(logs.String(), "activity group commit delayed") {
			t.Fatalf("%d pending, log: %s", r.pendingOps(), logs)
		}
		r.Close(context.Background())
		if r.pendingOps() != 0 || !strings.Contains(logs.String(), "activity not buffered") || !strings.Contains(logs.String(), "event=server:sftp.delete") || !strings.Contains(logs.String(), "dropped=2") {
			t.Fatalf("pending %d, log: %s", r.pendingOps(), logs)
		}
		if got := cursorOf(t, mem.store); got.Dropped != 0 {
			t.Fatalf("count written to a stalled journal: %d", got.Dropped)
		}
		slow.set(false)
		r.Sync(context.Background())
		if got := cursorOf(t, mem.store); got.Dropped != 1 {
			t.Fatalf("dropped %d, want 1 (one aggregate key)", got.Dropped)
		}
	})
}
