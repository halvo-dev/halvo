package store

import (
	"context"
	"slices"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// TASK-0275 AC-02: the open aggregates are counted once per transaction;
// the bound within one group commit behaves exactly as with one commit per
// operation: a new aggregate at MaxActivityAggregates closes the oldest
// open one first, in opening order, including aggregates opened earlier in
// the same group; an existing aggregate is updated without closing any.
func TestActivityAggregateBoundWithinOneGroup(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 25, 10, 0, 5, 0, time.UTC)
	type result struct {
		open   int
		closed []string
	}
	run := func(t *testing.T, prefill int, groups ...[]ActivityOp) result {
		t.Helper()
		s := openStore(t)
		ctx := context.Background()
		var closed []string
		build := func(a ActivityAggregate) (*daemonv1.ActivityEvent, error) {
			closed = append(closed, a.UserID)
			return activityEvent(a.Files), nil
		}
		if prefill > 0 {
			if err := s.AggregateActivity(ctx, newAggregateOps("old", prefill, at), build); err != nil {
				t.Fatal(err)
			}
		}
		for _, g := range groups {
			if err := s.AggregateActivity(ctx, g, build); err != nil {
				t.Fatal(err)
			}
		}
		open, err := s.OpenActivityAggregates(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return result{open, closed}
	}
	existing := newAggregateOps("old", 1, at)[0] // usr_old_0, the oldest

	t.Run("exactly at the bound", func(t *testing.T) {
		t.Parallel()
		got := run(t, MaxActivityAggregates-3, newAggregateOps("new", 3, at))
		if got.open != MaxActivityAggregates || len(got.closed) != 0 {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("one over the bound", func(t *testing.T) {
		t.Parallel()
		got := run(t, MaxActivityAggregates-3, newAggregateOps("new", 4, at))
		if got.open != MaxActivityAggregates || !slices.Equal(got.closed, []string{"usr_old_0"}) {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("existing aggregates do not count", func(t *testing.T) {
		t.Parallel()
		// At the bound: the update of usr_old_0 closes nothing; then the
		// new aggregate closes usr_old_0, the oldest, with its update.
		g := append([]ActivityOp{existing}, newAggregateOps("new", 1, at)...)
		got := run(t, MaxActivityAggregates, g)
		if got.open != MaxActivityAggregates || !slices.Equal(got.closed, []string{"usr_old_0"}) {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a group larger than the bound closes its own oldest", func(t *testing.T) {
		t.Parallel()
		got := run(t, 0, newAggregateOps("new", MaxActivityAggregates+2, at))
		if got.open != MaxActivityAggregates || !slices.Equal(got.closed, []string{"usr_new_0", "usr_new_1"}) {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("same as one commit per operation", func(t *testing.T) {
		t.Parallel()
		ops := newAggregateOps("new", 5, at)
		var single [][]ActivityOp
		for _, op := range ops {
			single = append(single, []ActivityOp{op})
		}
		grouped := run(t, MaxActivityAggregates-2, ops)
		each := run(t, MaxActivityAggregates-2, single...)
		if grouped.open != each.open || !slices.Equal(grouped.closed, each.closed) || !slices.Equal(each.closed, []string{"usr_old_0", "usr_old_1", "usr_old_2"}) {
			t.Fatalf("grouped %+v, one by one %+v", grouped, each)
		}
	})
}

// TASK-0275 AC-03: events the recorder lost are counted as dropped and
// reported to the panel with the next batch.
func TestDropActivityIsReported(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	ctx := context.Background()
	if err := s.DropActivity(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.DropActivity(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if c := cursor(t, s); c.Dropped != 3 || c.Unreported != 3 || c.Buffered != 0 {
		t.Fatalf("cursor %+v", c)
	}
	appendN(t, s, 1)
	if b := batch(t, s); b.GetDropped() != 3 {
		t.Fatalf("batch carries %d dropped, want 3", b.GetDropped())
	}
}
