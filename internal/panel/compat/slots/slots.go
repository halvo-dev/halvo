// Package slots bounds what a user, a key or a node does at the same time.
package slots

import (
	"context"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Slots bounds the calls that run at the same time, for each name on its own:
// a key, a user or a node that is busy never holds back another one (S-09).
type Slots struct {
	limit int
	wait  time.Duration

	mu    sync.Mutex
	names map[string]*slot
}

type slot struct {
	free  chan struct{}
	users int // that hold or wait for one of name
}

// New returns slots of which each name has limit. A call waits up to wait for
// a free one.
func New(limit int, wait time.Duration) *Slots {
	return &Slots{limit: limit, wait: wait, names: map[string]*slot{}}
}

// Names is the number of names with a call that holds or waits for a slot.
func (s *Slots) Names() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.names)
}

// Take waits for a free slot of name; if there is none in time, the caller is
// told to come back.
func (s *Slots) Take(ctx context.Context, name string) (release func(), err error) {
	s.mu.Lock()
	entry := s.names[name]
	if entry == nil {
		entry = &slot{free: make(chan struct{}, s.limit)}
		s.names[name] = entry
	}
	entry.users++
	s.mu.Unlock()

	wait := time.NewTimer(s.wait)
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
		return nil, problem.RateLimited(s.wait)
	}
}

func (s *Slots) leave(name string, entry *slot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry.users--; entry.users == 0 {
		delete(s.names, name)
	}
}
