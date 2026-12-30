package slots

import (
	"context"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Budget is like Places for bodies of very different sizes: it counts their
// bytes and not the bodies (S-07). One name never has more than a small part of
// it (S-09).
type Budget struct {
	perName, ofPanel int64
	wait             time.Duration
	queue            int

	mu      sync.Mutex
	used    int64
	names   map[string]*share
	waiting []*claim // the oldest first
}

type share struct {
	used    int64
	waiting int
}

type claim struct {
	name    string
	size    int64
	granted chan struct{} // closed when it has its bytes
}

// NewBudget returns a budget of ofPanel bytes of which one name has at most
// perName. A call waits up to wait for its bytes, and at most queue calls of
// one name wait: the next one is told at once to come back.
func NewBudget(perName, ofPanel int64, wait time.Duration, queue int) *Budget {
	return &Budget{perName: perName, ofPanel: ofPanel, wait: wait, queue: queue, names: map[string]*share{}}
}

// Names is the number of names that have bytes or wait for some.
func (b *Budget) Names() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.names)
}

// Take waits until size bytes are free for name. What is larger than the part
// of a name takes all of that part.
func (b *Budget) Take(ctx context.Context, name string, size int64) (leave func(), err error) {
	c := &claim{name: name, size: min(size, b.perName), granted: make(chan struct{})}
	if !b.enter(c) {
		return nil, problem.RateLimited(b.wait)
	}
	timer := time.NewTimer(b.wait)
	defer timer.Stop()
	select {
	case <-c.granted:
		return sync.OnceFunc(func() { b.leave(c) }), nil
	case <-ctx.Done():
		err = context.Cause(ctx)
	case <-timer.C:
		err = problem.RateLimited(b.wait)
	}
	b.leave(c)
	return nil, err
}

// enter gives c its bytes or lets it wait; false if too many of its name wait.
func (b *Budget) enter(c *claim) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.names[c.name]
	if s == nil {
		s = &share{}
		b.names[c.name] = s
	}
	if b.grant(c) {
		return true
	}
	if s.waiting >= b.queue {
		b.forget(c.name)
		return false
	}
	s.waiting++
	b.waiting = append(b.waiting, c)
	return true
}

// grant gives c its bytes if they are free.
func (b *Budget) grant(c *claim) bool {
	s := b.names[c.name]
	if s.used+c.size > b.perName || b.used+c.size > b.ofPanel {
		return false
	}
	s.used += c.size
	b.used += c.size
	close(c.granted)
	return true
}

// leave ends c, also one that still waits, and gives what is free now to those
// that wait. Who needs more than that holds nobody back.
func (b *Budget) leave(c *claim) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.names[c.name]
	if i := slices.Index(b.waiting, c); i >= 0 {
		b.waiting = slices.Delete(b.waiting, i, i+1)
		s.waiting--
	} else {
		s.used -= c.size
		b.used -= c.size
	}
	b.forget(c.name)
	b.waiting = slices.DeleteFunc(b.waiting, func(next *claim) bool {
		if !b.grant(next) {
			return false
		}
		b.names[next.name].waiting--
		return true
	})
}

func (b *Budget) forget(name string) {
	if s := b.names[name]; s.used == 0 && s.waiting == 0 {
		delete(b.names, name)
	}
}

// Body returns from as a body of up to size bytes that name sends.
func (b *Budget) Body(ctx context.Context, name string, size int64, from io.Reader) *Body {
	return &Body{from: from, take: func() (func(), error) { return b.Take(ctx, name, size) }, free: FreeBody}
}
