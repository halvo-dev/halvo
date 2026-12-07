package platform

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/server"
)

// DAEMON-05: a Docker inventory that never answers neither stops the
// sampler (each round ends at its deadline) nor delays the reserve stop of
// running unlimited-disk servers.
func TestStalledSamplerNeitherHangsNorBlocksReserve(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		var mu sync.Mutex
		var rounds []time.Duration
		start := time.Now()
		wg.Go(func() {
			sampleLoop(ctx, server.SampleInterval, sampleRoundTimeout, func(round context.Context) {
				<-round.Done() // the inventory call never returns on its own
				if errors.Is(round.Err(), context.DeadlineExceeded) {
					mu.Lock()
					rounds = append(rounds, time.Since(start))
					mu.Unlock()
				}
			})
		})
		var checks atomic.Int32
		stopped := make(chan string, 4)
		wg.Go(func() {
			reserveLoop(ctx, server.SampleInterval, reserveMonitor{
				check:     func() (bool, error) { return checks.Add(1) >= 2, nil },
				running:   func() []string { return []string{"unlimited-running", "limited-running"} },
				unlimited: func() []string { return []string{"unlimited-running", "unlimited-stopped"} },
				stop:      func(_ context.Context, id string) { stopped <- id },
			})
		})
		synctest.Sleep(2*server.SampleInterval + time.Second)
		synctest.Wait()
		if n := checks.Load(); n != 2 {
			t.Fatalf("reserve checked %d times in two intervals, want 2", n)
		}
		select {
		case id := <-stopped:
			if id != "unlimited-running" || time.Since(start) > 2*server.SampleInterval+time.Second {
				t.Fatalf("stopped %q", id)
			}
		default:
			t.Fatal("the tripped reserve stopped nothing while the sampler stalled")
		}
		if len(stopped) != 0 {
			t.Fatal("stopped more than the running unlimited server")
		}
		synctest.Sleep(2 * server.SampleInterval)
		cancel()
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		if len(rounds) < 3 {
			t.Fatalf("sampler rounds ended at %v, want one per interval", rounds)
		}
		for i, at := range rounds {
			if want := time.Duration(i+1)*server.SampleInterval + sampleRoundTimeout; at != want {
				t.Fatalf("round %d canceled at %v, want %v", i, at, want)
			}
		}
	})
}
