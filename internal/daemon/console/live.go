package console

import (
	"context"
	"time"

	"github.com/halvo/halvo/gen/ws"
)

// LiveInterval is the cadence of the live stats (SPEC-0017 D7).
const LiveInterval = time.Second

// LiveSource takes one stats sample of the pipeline's server; false means that
// there is none now.
type LiveSource func(context.Context) (ws.ServerStats, bool)

// liveStats is the live sampler of a pipeline.
type liveStats struct {
	ctx     context.Context
	source  LiveSource
	running bool
}

// LiveStats samples source until ctx ends, while a client is attached and the
// server is not offline. The first client starts the only sampler of the
// pipeline, and every client gets its samples (SPEC-0017 D7). Call it before
// the first Subscribe.
func (p *Pipeline) LiveStats(ctx context.Context, source LiveSource) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.live = liveStats{ctx: ctx, source: source}
}

// startLive starts the sampler for the first client. Callers hold p.mu.
func (p *Pipeline) startLive() {
	if p.live.source == nil || p.live.running {
		return
	}
	p.live.running = true
	go p.sampleLive()
}

func (p *Pipeline) sampleLive() {
	// The pause starts after a sample is sent: a slow one never makes two of
	// them reach a client within one interval.
	pause := time.NewTimer(LiveInterval)
	defer pause.Stop()
	for {
		online, attached := p.liveState()
		if !attached {
			return
		}
		if online {
			if m, ok := p.live.source(p.live.ctx); ok {
				p.Stats(m)
			}
		}
		pause.Reset(LiveInterval)
		select {
		case <-pause.C:
		case <-p.live.ctx.Done():
		}
	}
}

// liveState reports whether the server can have a sample and whether anybody
// waits for one. Without a client the sampler has ended when it returns, so
// the next client starts a new one.
func (p *Pipeline) liveState() (online, attached bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.live.running = len(p.clients) > 0 && p.live.ctx.Err() == nil
	return p.state != ws.ServerStatusStateOffline, p.live.running
}
