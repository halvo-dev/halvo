package datapath

import (
	"context"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// slots bounds the calls that run at the same time, for each name on its own:
// a key, a user or a node that is busy never holds back another one (S-09).
type slots struct {
	limit int

	mu    sync.Mutex
	names map[string]*slot
}

type slot struct {
	free  chan struct{}
	users int // that hold or wait for one of name
}

func newSlots(limit int) *slots { return &slots{limit: limit, names: map[string]*slot{}} }

// take waits up to slotWait for a free slot of name; then the caller is told
// to come back.
func (s *slots) take(ctx context.Context, name string) (release func(), err error) {
	s.mu.Lock()
	entry := s.names[name]
	if entry == nil {
		entry = &slot{free: make(chan struct{}, s.limit)}
		s.names[name] = entry
	}
	entry.users++
	s.mu.Unlock()

	wait := time.NewTimer(slotWait)
	defer wait.Stop()
	select {
	case entry.free <- struct{}{}:
		return sync.OnceFunc(func() {
			<-entry.free
			s.leave(name, entry)
		}), nil
	case <-ctx.Done():
		s.leave(name, entry)
		return nil, context.Cause(ctx)
	case <-wait.C:
		s.leave(name, entry)
		return nil, problem.RateLimited(slotWait)
	}
}

func (s *slots) leave(name string, entry *slot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry.users--; entry.users == 0 {
		delete(s.names, name)
	}
}
