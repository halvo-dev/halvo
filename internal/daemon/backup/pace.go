package backup

import (
	"context"
	"io"
	"sync"
	"time"
)

// Pace spreads the bytes of all backup downloads of one server over time, so
// they share the node's download limit instead of each getting it.
type Pace struct {
	mu   sync.Mutex
	next time.Time
	uses int // guarded by Service.mu
}

// paceSlack lets a caller run this far ahead, so many small writes share one
// timer.
const paceSlack = 10 * time.Millisecond

// Wait returns when n more bytes may be sent at limitKiB per second, or when
// ctx ends. Zero is unlimited.
func (p *Pace) Wait(ctx context.Context, n int, limitKiB uint64) error {
	if limitKiB == 0 {
		return ctx.Err()
	}
	p.mu.Lock()
	now := time.Now()
	if p.next.Before(now) {
		p.next = now
	}
	delay := p.next.Sub(now)
	p.next = p.next.Add(time.Duration(float64(n) / float64(limitKiB<<10) * float64(time.Second)))
	p.mu.Unlock()
	if delay < paceSlack {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// usePace returns the pace of a server; the returned function ends its use.
func (s *Service) usePace(server string) (*Pace, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.paces[server]
	if p == nil {
		p = &Pace{}
		s.paces[server] = p
	}
	p.uses++
	return p, sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if p.uses--; p.uses == 0 {
			delete(s.paces, server)
		}
	})
}

// pacedWriter sends the bytes of a streamed download at the server's pace.
type pacedWriter struct {
	io.Writer
	ctx      context.Context
	pace     *Pace
	limitKiB uint64
}

func (w pacedWriter) Write(p []byte) (int, error) {
	if err := w.pace.Wait(w.ctx, len(p), w.limitKiB); err != nil {
		return 0, err
	}
	return w.Writer.Write(p)
}
