package platform

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Audit follow-up of TASK-0032, F15: a slow first tree does not delay the
// measurement of a later server that is above its quota; with every scan
// slot held by slow trees, a waiting server ends the round as unknown at
// the round deadline (fail closed) instead of waiting for the others.
func TestMeasureRoundIsBoundedPerServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slots := make(chan struct{}, maxScans)
		var mu sync.Mutex
		stopped := map[string]time.Duration{}
		unknown := map[string]bool{}
		start := time.Now()
		measure := func(ctx context.Context, id string) bool {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				mu.Lock()
				unknown[id] = true // the scanner's queue wait ended with the round
				mu.Unlock()
				return false
			}
			defer func() { <-slots }()
			switch id {
			case "slow-1", "slow-2", "slow-3":
				<-ctx.Done() // an adversarial tree uses the whole budget
				return false
			case "over":
				return true
			}
			return false
		}
		stop := func(id string) {
			mu.Lock()
			stopped[id] = time.Since(start)
			mu.Unlock()
		}
		measureRound(context.Background(), []string{"slow-1", "over", "ok"}, time.Minute, measure, stop)
		if d, ok := stopped["over"]; !ok || d >= time.Minute {
			t.Fatal("the server above its quota waited for the slow tree", stopped)
		}
		// Both scan slots are held by adversarial trees still scanning.
		slots <- struct{}{}
		slots <- struct{}{}
		start = time.Now()
		measureRound(context.Background(), []string{"late"}, time.Minute, measure, stop)
		if elapsed := time.Since(start); elapsed > time.Minute {
			t.Fatal("the round exceeded its deadline", elapsed)
		}
		if !unknown["late"] {
			t.Fatal("a server without a scan slot was not ended as unknown at the round deadline", unknown)
		}
	})
}
