package nodelink

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"sync"
	"time"
)

const (
	// PreAuthPerIP bounds concurrent unauthenticated requests per client IP
	// (SPEC-0001 § Limits), those of NodeLink and those of EnrollLink each.
	PreAuthPerIP = 16
	// preAuthWait is how long a call of NodeLink waits for one of these slots,
	// and preAuthWaiting how many calls of an address wait at a time, those on
	// connections that a node has used and all others each.
	preAuthWait    = time.Second
	preAuthWaiting = 128
	// preAuthAhead is how many calls of the first kind have their turn before one
	// of the others while both wait: every fourth slot is for the others.
	preAuthAhead = 3
)

// errNoSlot: a call has got no slot in time.
var errNoSlot = errors.New("nodelink: no pre-auth slot")

// preAuth limits concurrent unauthenticated requests per IP. The counts are
// in-flight request accounting of this process, like the connection
// registry, not domain state.
type preAuth struct {
	mu    sync.Mutex
	lines map[string]*preAuthLine
	limit int
	wait  time.Duration   // for a slot
	pick  func(n int) int // one of n, by chance
}

// preAuthLine is what one address has: slots, and calls that wait for one. When
// calls wait, all slots are taken.
type preAuthLine struct {
	taken         int
	known, others []*preAuthCall // the one that has been waiting the longest first
	ahead         int            // calls of known since the last one of others, while both waited
}

// next takes the call out that has its turn, nil if none waits.
func (l *preAuthLine) next() *preAuthCall {
	calls := &l.known
	switch {
	case len(l.others) == 0:
	case len(l.known) == 0 || l.ahead == preAuthAhead:
		calls, l.ahead = &l.others, 0
	default:
		l.ahead++
	}
	if len(*calls) == 0 {
		return nil
	}
	call := (*calls)[0]
	*calls = slices.Delete(*calls, 0, 1)
	return call
}

// preAuthCall is a call that waits.
type preAuthCall struct {
	preAuthCaller
	turn chan bool // true with the slot, false when another call has its place
}

// preAuthCaller says where a call comes from: its connection, and the node that
// it names, which nobody has proven. known: a node has proven its identity on this
// connection before.
type preAuthCaller struct {
	conn, claim string
	known       bool
}

func newPreAuth(limit int) *preAuth {
	return &preAuth{lines: map[string]*preAuthLine{}, limit: limit, wait: preAuthWait, pick: rand.IntN}
}

// acquire takes a slot for ip if one is free; release must be called on every
// path.
func (p *preAuth) acquire(ip string) (release func(), ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.takeLocked(ip)
}

func (p *preAuth) takeLocked(ip string) (release func(), ok bool) {
	l := p.lines[ip]
	if l == nil {
		l = &preAuthLine{}
		p.lines[ip] = l
	}
	if l.taken >= p.limit {
		return nil, false
	}
	l.taken++
	return p.release(ip, l), true
}

// release gives the slot to the next call, or back.
func (p *preAuth) release(ip string, l *preAuthLine) func() {
	return sync.OnceFunc(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if next := l.next(); next != nil {
			next.turn <- true
			return
		}
		if l.taken--; l.taken == 0 {
			delete(p.lines, ip)
		}
	})
}

// turn is acquire for a call that names a node: if no slot is free, it waits for
// one, for preAuthWait at most. A game server has the address of its node, and can
// send any number of such calls (S-09). They do not keep the node out:
//
//   - Calls on connections that a node has used come first. But every fourth slot
//     is for the others while both wait: a reverse proxy sends the calls of
//     everybody on its connections, also on one that a node has used.
//   - Those of a kind have their turn in the order in which they came. When as many
//     wait as may, a new one takes the place of another one, see crowd.
func (p *preAuth) turn(ctx context.Context, ip string, from preAuthCaller) (release func(), ok bool) {
	p.mu.Lock()
	if release, ok = p.takeLocked(ip); ok {
		p.mu.Unlock()
		return release, true
	}
	l := p.lines[ip]
	calls := &l.others
	if from.known {
		calls = &l.known
	}
	if len(*calls) >= preAuthWaiting {
		most := crowd(*calls)
		out := most[p.pick(len(most))]
		out.turn <- false
		*calls = slices.DeleteFunc(*calls, func(c *preAuthCall) bool { return c == out })
	}
	call := &preAuthCall{preAuthCaller: from, turn: make(chan bool, 1)}
	*calls = append(*calls, call)
	p.mu.Unlock()

	late := time.NewTimer(p.wait)
	defer late.Stop()
	select {
	case ok = <-call.turn:
	case <-ctx.Done():
		ok = p.leave(calls, call)
	case <-late.C:
		ok = p.leave(calls, call)
	}
	if !ok {
		return nil, false
	}
	return p.release(ip, l), true
}

// leave ends the wait of call. It reports true when its turn has come meanwhile.
func (p *preAuth) leave(calls *[]*preAuthCall, call *preAuthCall) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case ok := <-call.turn:
		return ok
	default:
	}
	*calls = slices.DeleteFunc(*calls, func(c *preAuthCall) bool { return c == call })
	return false
}

// crowd returns those of the calls that take most of the places: the ones of the
// connection that has most calls, and of these the ones that name the node which
// most of them name. The second part is for a reverse proxy, which has the calls of
// all nodes on its connections. What has the same number as another stays in, so
// that nobody can tell which call has to go.
//
// That can also be calls of a node, when more of them wait on one connection than
// of anybody else. The node keeps at least one of them as long as the others have
// calls on fewer than 127 connections.
func crowd(calls []*preAuthCall) []*preAuthCall {
	for _, of := range []func(*preAuthCall) string{
		func(c *preAuthCall) string { return c.conn },
		func(c *preAuthCall) string { return c.claim },
	} {
		number, most := map[string]int{}, 0
		for _, c := range calls {
			number[of(c)]++
			most = max(most, number[of(c)])
		}
		var left []*preAuthCall
		for _, c := range calls {
			if number[of(c)] == most {
				left = append(left, c)
			}
		}
		calls = left
	}
	return calls
}
