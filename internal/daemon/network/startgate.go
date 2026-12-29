package network

import (
	"context"
	"sync"
	"time"
)

// StartWait bounds how long a container start waits while the halvo network is
// recreated. That takes a fraction of a second unless Docker hangs.
const StartWait = 30 * time.Second

// StartGate keeps container starts and the recreation of the halvo network apart
// (TASK-0675): a container that starts in between finds no network. The zero
// value is open.
type StartGate struct {
	mu     sync.Mutex
	starts int           // containers starting right now
	held   chan struct{} // closed when the recreation ends; nil without one
}

// Enter waits until no recreation is running, at most StartWait. The caller runs
// leave after its start.
func (g *StartGate) Enter(ctx context.Context) (leave func(), err error) {
	timeout := time.NewTimer(StartWait)
	defer timeout.Stop()
	for {
		g.mu.Lock()
		held := g.held
		if held == nil {
			g.starts++
			g.mu.Unlock()
			return g.leave, nil
		}
		g.mu.Unlock()
		select {
		case <-held:
		case <-timeout.C:
			return nil, ErrUnavailable
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (g *StartGate) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.starts--
}

// Hold closes the gate until release; ok is false while a container is starting.
func (g *StartGate) Hold() (release func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.starts > 0 || g.held != nil {
		return nil, false
	}
	held := make(chan struct{})
	g.held = held
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.held = nil
		close(held)
	}, true
}

// BeginStart lets a container of the halvo network start. It waits, at most
// StartWait, while the network is recreated and refuses like Require. The network
// stays as it is until end. Callers wait outside the time they give Docker, and
// without a lock that other servers need.
func (g *Guard) BeginStart(ctx context.Context) (end func(), err error) {
	end, err = g.starts.Enter(ctx)
	if err != nil {
		return nil, err
	}
	if err = g.Require(); err != nil {
		end()
		return nil, err
	}
	return end, nil
}
