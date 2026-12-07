package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// newAggregateOps returns n operations that each open a new aggregate
// (distinct users), tagged so two calls never share a key.
func newAggregateOps(tag string, n int, at time.Time) []ActivityOp {
	ops := make([]ActivityOp, n)
	for i := range ops {
		ops[i] = ActivityOp{Name: string(gen.ServerSftpCreate), ServerID: activityServer, UserID: fmt.Sprintf("usr_%s_%d", tag, i), IP: "192.0.2.1", At: at, Sample: "dir/file"}
	}
	return ops
}

// BenchmarkAggregateActivity measures one group commit of n new aggregates
// (TASK-0275 AC-01): into an empty table ("empty") and into a table already
// at MaxActivityAggregates ("full"), where every new aggregate closes the
// oldest one into a buffered event first.
func BenchmarkAggregateActivity(b *testing.B) {
	at := time.Date(2026, 11, 25, 10, 0, 5, 0, time.UTC)
	build := func(a ActivityAggregate) (*daemonv1.ActivityEvent, error) { return activityEvent(a.Files), nil }
	for _, full := range []bool{false, true} {
		for _, n := range []int{1, 100, 4096} {
			state := "empty"
			if full {
				state = "full"
			}
			b.Run(fmt.Sprintf("%s/ops=%d", state, n), func(b *testing.B) {
				ctx := context.Background()
				for i := 0; b.Loop(); i++ {
					b.StopTimer()
					s, err := Open(ctx, b.TempDir(), 1)
					if err != nil {
						b.Fatal(err)
					}
					if full {
						if err = s.AggregateActivity(ctx, newAggregateOps("fill", MaxActivityAggregates, at), build); err != nil {
							b.Fatal(err)
						}
					}
					ops := newAggregateOps(fmt.Sprint(i), n, at)
					b.StartTimer()
					if err = s.AggregateActivity(ctx, ops, build); err != nil {
						b.Fatal(err)
					}
					b.StopTimer()
					_ = s.Close()
					b.StartTimer()
				}
			})
		}
	}
}
