package console

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/gen/ws"
)

// liveSampler counts the samples it gives out and how many are taken at once.
type liveSampler struct {
	calls, active, most atomic.Int64
	took                time.Duration
	none                bool
}

func (s *liveSampler) sample(context.Context) (ws.ServerStats, bool) {
	s.most.Store(max(s.most.Load(), s.active.Add(1)))
	defer s.active.Add(-1)
	n := s.calls.Add(1)
	if s.took > 0 {
		<-time.NewTimer(s.took).C
	}
	return ws.ServerStats{SampledAt: time.Now().UTC().Format(time.RFC3339Nano), NetworkRxBytes: n, DiskState: ws.ServerStatsDiskStateUnknown}, !s.none
}

// liveClient notes when every sample arrives, until it leaves.
func liveClient(p *Pipeline, start time.Time) (at func() []time.Duration, leave func()) {
	_, _, queue, unsubscribe := p.Subscribe()
	var got []time.Duration
	done := make(chan struct{})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case m := <-queue:
				if _, ok := m.(ws.ServerStats); ok {
					got = append(got, time.Since(start))
				}
			case <-done:
				return
			}
		}
	}()
	return func() []time.Duration { synctest.Wait(); return slices.Clone(got) }, func() { unsubscribe(); close(done); <-ended }
}

func seconds(n ...float64) (out []time.Duration) {
	for _, x := range n {
		out = append(out, time.Duration(x*float64(time.Second)))
	}
	return out
}

// The first sample is sent at once and the next ones every second; a slow
// sample moves the later ones instead of bringing two of them closer together.
// Task: TASK-0561 AC-01
func TestLiveStatsCadence(t *testing.T) {
	for _, c := range []struct {
		name string
		took time.Duration
		want []time.Duration
	}{
		{"fast", 0, seconds(0, 1, 2, 3)},
		{"slow", 500 * time.Millisecond, seconds(0.5, 2, 3.5)},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, s := NewPipeline(nil), &liveSampler{took: c.took}
				p.LiveStats(t.Context(), s.sample)
				p.Status(ws.ServerStatusStateRunning)
				at, leave := liveClient(p, time.Now())
				defer leave()
				synctest.Sleep(3500 * time.Millisecond)
				if got := at(); !slices.Equal(got, c.want) {
					t.Fatalf("samples at %v, want %v", got, c.want)
				}
			})
		})
	}
}

// One sampler serves every client of a server. It ends with the last client,
// and a client that comes back does not start a second one.
// Task: TASK-0561 AC-02
func TestLiveStatsOneSamplerPerServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, s := NewPipeline(nil), &liveSampler{took: 10 * time.Millisecond}
		p.LiveStats(t.Context(), s.sample)
		p.Status(ws.ServerStatusStateRunning)
		synctest.Sleep(10 * time.Second)
		if n := s.calls.Load(); n != 0 {
			t.Fatalf("%d samples without a client", n)
		}
		start := time.Now()
		var clients []func() []time.Duration
		var leave []func()
		for range 100 {
			at, l := liveClient(p, start)
			clients, leave = append(clients, at), append(leave, l)
		}
		synctest.Sleep(5 * time.Second)
		if n := s.calls.Load(); n != 5 {
			t.Fatalf("%d samples in 5 s for 100 clients", n)
		}
		for i, at := range clients {
			if got := at(); len(got) != 5 {
				t.Fatalf("client %d got samples at %v", i, got)
			}
		}
		// Everybody leaves and one is back before the sampler notices.
		for _, l := range leave {
			l()
		}
		_, back := liveClient(p, start)
		synctest.Sleep(5 * time.Second)
		if n := s.calls.Load(); n != 10 {
			t.Fatalf("%d samples after 10 s, want 10", n)
		}
		back()
		synctest.Sleep(time.Minute)
		if n := s.calls.Load(); n != 10 {
			t.Fatalf("%d samples after the last client left, want 10", n)
		}
		// The next client gets its first sample at once again.
		at, again := liveClient(p, time.Now())
		defer again()
		synctest.Sleep(1500 * time.Millisecond)
		if got := at(); !slices.Equal(got, seconds(0.01, 1.02)) {
			t.Fatalf("samples of the next client at %v", got)
		}
		if n := s.most.Load(); n != 1 {
			t.Fatalf("%d samples taken at the same time", n)
		}
	})
}

// An offline server is not sampled; a start reaches the clients that are
// already there. The end of the daemon ends the sampler.
// Task: TASK-0561 AC-01
func TestLiveStatsFollowsTheServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		p, s := NewPipeline(nil), &liveSampler{}
		p.LiveStats(ctx, s.sample)
		at, leave := liveClient(p, time.Now())
		defer leave()
		synctest.Sleep(5500 * time.Millisecond)
		if n := s.calls.Load(); n != 0 {
			t.Fatalf("%d samples of an offline server", n)
		}
		p.Status(ws.ServerStatusStateStarting)
		synctest.Sleep(2 * time.Second)
		p.Status(ws.ServerStatusStateOffline)
		synctest.Sleep(5 * time.Second)
		if got := at(); !slices.Equal(got, seconds(6, 7)) {
			t.Fatalf("samples at %v", got)
		}
		p.Status(ws.ServerStatusStateRunning)
		stop()
		synctest.Sleep(5 * time.Second)
		_, late := liveClient(p, time.Now())
		defer late()
		synctest.Sleep(5 * time.Second)
		if n := s.calls.Load(); n != 2 {
			t.Fatalf("%d samples, want none after the end", n)
		}
	})
}

// Without a sample nothing is sent, and the sampler goes on.
// Task: TASK-0561 AC-01
func TestLiveStatsWithoutASample(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, s := NewPipeline(nil), &liveSampler{none: true}
		p.LiveStats(t.Context(), s.sample)
		p.Status(ws.ServerStatusStateRunning)
		at, leave := liveClient(p, time.Now())
		defer leave()
		synctest.Sleep(2500 * time.Millisecond)
		if got := at(); len(got) != 0 || s.calls.Load() != 3 {
			t.Fatalf("samples at %v after %d tries", got, s.calls.Load())
		}
	})
}
