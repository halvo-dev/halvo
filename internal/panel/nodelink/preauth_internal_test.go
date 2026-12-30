package nodelink

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

const nodeAddress = "192.0.2.1"

// waitingCalls sends calls that name a node, and notes which ones have got a
// slot, in this order, and which ones have been refused.
type waitingCalls struct {
	t *testing.T
	p *preAuth

	mu      sync.Mutex
	served  []string
	refused map[string]int
	slots   []func() // of the served ones
}

func newWaitingCalls(t *testing.T) *waitingCalls {
	return &waitingCalls{t: t, p: newPreAuth(PreAuthPerIP), refused: map[string]int{}}
}

func (c *waitingCalls) send(ctx context.Context, name string, from preAuthCaller) {
	go func() {
		release, ok := c.p.turn(ctx, nodeAddress, from)
		c.mu.Lock()
		defer c.mu.Unlock()
		if !ok {
			c.refused[name]++
			return
		}
		c.served, c.slots = append(c.served, name), append(c.slots, release)
	}()
	synctest.Wait()
}

// fill takes all slots.
func (c *waitingCalls) fill() {
	c.t.Helper()
	for range PreAuthPerIP {
		c.send(c.t.Context(), "slot", preAuthCaller{})
	}
	if got := c.turns(); got != "[]" {
		c.t.Fatalf("turns: %s", got)
	}
}

// free gives the slot of the call back that has had it for the longest.
func (c *waitingCalls) free() {
	c.t.Helper()
	c.mu.Lock()
	if len(c.slots) == 0 {
		c.t.Fatal("no call has a slot")
	}
	release := c.slots[0]
	c.slots = c.slots[1:]
	c.mu.Unlock()
	release()
	release() // the second time changes nothing
	synctest.Wait()
}

// turns are the calls that have got a slot after the ones of fill.
func (c *waitingCalls) turns() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprint(c.served[min(PreAuthPerIP, len(c.served)):])
}

func (c *waitingCalls) refusals() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprint(c.refused)[len("map"):]
}

// end gives all slots back. Nothing is left then.
func (c *waitingCalls) end() {
	c.t.Helper()
	for len(c.slots) > 0 {
		c.free()
	}
	c.p.mu.Lock()
	defer c.p.mu.Unlock()
	if len(c.p.lines) != 0 {
		c.t.Errorf("%d addresses are still counted", len(c.p.lines))
	}
}

// Calls wait for a slot in the order in which they came. Those on connections
// that a node has used come first, but every fourth slot is for the others while
// both wait.
//
// Task: TASK-0738 AC-01 (S-08, S-09)
func TestPreAuthTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newWaitingCalls(t)
		c.fill()
		for range 5 { // nobody else waits: this does not count
			c.send(t.Context(), "alone", preAuthCaller{conn: "n", known: true})
			c.free()
		}
		c.send(t.Context(), "first", preAuthCaller{conn: "a"})
		c.send(t.Context(), "second", preAuthCaller{conn: "b"})
		for i := range 8 {
			c.send(t.Context(), strconv.Itoa(i), preAuthCaller{conn: "n", known: true})
		}
		if _, ok := c.p.acquire(nodeAddress); ok {
			t.Error("a call that does not wait gets ahead of the others")
		}
		if release, ok := c.p.acquire("192.0.2.2"); !ok {
			t.Error("another address has no slot")
		} else {
			release()
		}
		const alone = "[alone alone alone alone alone"
		if got := c.turns(); got != alone+"]" {
			t.Errorf("turns while all slots are taken: %s", got)
		}
		for range 10 {
			c.free()
		}
		if got := c.turns(); got != alone+" 0 1 2 first 3 4 5 second 6 7]" {
			t.Errorf("turns: %s", got)
		}
		if got := c.refusals(); got != "[]" {
			t.Errorf("refused: %s", got)
		}
		c.end()
	})
}

// A game server next to a node sends many more calls than have their turn. The
// ones of the node have theirs all the same: on a connection that it has used at
// once, and on a new one when the calls before it have had theirs. Behind a reverse
// proxy the others can also send theirs on a connection that a node has used.
//
// Task: TASK-0738 AC-01 (S-08, S-09)
func TestAttackPreAuthQueue(t *testing.T) {
	node := preAuthCaller{conn: "node", claim: "n"}
	const most = preAuthWaiting
	for name, tc := range map[string]struct {
		forged  func(i int) preAuthCaller
		waiting int // of them
		known   bool
		within  int // so many free slots the node has its turn
	}{
		"two connections": {waiting: most, within: most, forged: func(i int) preAuthCaller {
			return preAuthCaller{conn: strconv.Itoa(i % 2), claim: "x"}
		}},
		"two connections, the name of this node": {waiting: most, within: most, forged: func(i int) preAuthCaller {
			return preAuthCaller{conn: strconv.Itoa(i % 2), claim: node.claim}
		}},
		"two connections, always another name": {waiting: most, within: most, forged: func(i int) preAuthCaller {
			return preAuthCaller{conn: strconv.Itoa(i % 2), claim: strconv.Itoa(i)}
		}},
		"the connection of a proxy": {waiting: most, within: most, forged: func(int) preAuthCaller {
			return preAuthCaller{conn: node.conn, claim: "x"}
		}},
		"another connection of a proxy, which a node has used": {waiting: most, within: 4, forged: func(int) preAuthCaller {
			return preAuthCaller{conn: "used", claim: "x", known: true}
		}},
		"two connections of a proxy, one of which a node has used": {waiting: 2 * most, within: 4 * most, forged: func(i int) preAuthCaller {
			return preAuthCaller{conn: strconv.Itoa(i % 2), claim: "x", known: i%2 == 0}
		}},
		"always another connection and name, after a call of the node": {waiting: most, within: 1, known: true, forged: func(i int) preAuthCaller {
			return preAuthCaller{conn: strconv.Itoa(i), claim: strconv.Itoa(i)}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newWaitingCalls(t)
				i := 0
				flood := func(n int) {
					for range n {
						c.send(t.Context(), "forged", tc.forged(i))
						i++
					}
				}
				c.fill()
				flood(tc.waiting + 50)
				if got := c.refusals(); got != "[forged:50]" {
					t.Errorf("refused: %s", got)
				}
				from := node
				from.known = tc.known
				c.send(t.Context(), "node", from)
				before := 0
				for ; !strings.Contains(c.turns(), "node") && before <= tc.within; before++ {
					flood(10)
					c.free()
				}
				if before > tc.within {
					t.Errorf("the node has no turn among %d", tc.within)
				}
				if got := c.refusals(); strings.Contains(got, "node") {
					t.Errorf("refused: %s", got)
				}
				synctest.Sleep(preAuthWait) // for the others to be refused
				c.end()
			})
		})
	}
}

// When as many calls wait as may, a new one takes the place of one of those that
// have most: any of them, for nobody to know which one.
//
// Task: TASK-0738 AC-01 (S-09)
func TestPreAuthPlaces(t *testing.T) {
	calls := func(from ...string) (all []*preAuthCall) {
		for _, f := range from {
			conn, claim, _ := strings.Cut(f, " ")
			all = append(all, &preAuthCall{preAuthCaller: preAuthCaller{conn: conn, claim: claim}})
		}
		return all
	}
	for _, tc := range []struct {
		calls []*preAuthCall
		want  string
	}{
		{calls("a x"), "[a x]"},
		{calls("a x", "b x", "c y"), "[a x b x]"},
		{calls("a x", "b y", "c z"), "[a x b y c z]"},
		{calls("n n", "a n", "a n"), "[a n a n]"},
		{calls("a x", "a y", "b y", "b y", "c y", "c x", "a x"), "[a x a x]"},
	} {
		var got []string
		for _, c := range crowd(tc.calls) {
			got = append(got, c.conn+" "+c.claim)
		}
		if fmt.Sprint(got) != tc.want {
			t.Errorf("crowd: %v, want %s", got, tc.want)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		c := newWaitingCalls(t)
		c.p.pick = func(n int) int {
			if n != preAuthWaiting {
				t.Errorf("one of %d calls has to go, want one of %d", n, preAuthWaiting)
			}
			return 7
		}
		c.fill()
		for i := range preAuthWaiting + 1 {
			c.send(t.Context(), strconv.Itoa(i), preAuthCaller{conn: strconv.Itoa(i)})
		}
		if got := c.refusals(); got != "[7:1]" {
			t.Errorf("refused: %s", got)
		}
		synctest.Sleep(preAuthWait)
		c.end()
	})
}

// The calls of a node on a new connection can be the ones that have most places. It
// keeps at least one of them, whatever chance says, as long as the others have
// fewer than 127 connections.
//
// Task: TASK-0738 AC-01 (S-09)
func TestPreAuthPlacesOfANode(t *testing.T) {
	for _, tc := range []struct{ others, calls, lost int }{{2, 5, 0}, {126, 1, 0}, {126, 5, 4}, {127, 1, 1}} {
		t.Run(fmt.Sprintf("%d calls and %d connections of others", tc.calls, tc.others), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newWaitingCalls(t)
				c.p.pick = func(int) int { // a call of the node if it can be one
					return max(0, slices.IndexFunc(crowd(c.p.lines[nodeAddress].others), func(c *preAuthCall) bool { return c.conn == "node" }))
				}
				c.fill()
				flood := func() {
					for i := range 2 * preAuthWaiting {
						c.send(t.Context(), "forged", preAuthCaller{conn: strconv.Itoa(i % tc.others), claim: "n"})
					}
				}
				flood()
				for range tc.calls {
					c.send(t.Context(), "node", preAuthCaller{conn: "node", claim: "n"})
				}
				flood()
				c.mu.Lock()
				lost := c.refused["node"]
				c.mu.Unlock()
				if lost != tc.lost {
					t.Errorf("the node has lost %d places, want %d", lost, tc.lost)
				}
				synctest.Sleep(preAuthWait)
				c.end()
			})
		})
	}
}

// A call does not wait for longer than a second, nor for a client that has gone,
// and leaves nothing behind.
//
// Task: TASK-0738 AC-01 (S-08)
func TestPreAuthWaitEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newWaitingCalls(t)
		c.fill()
		ctx, cancel := context.WithCancel(t.Context())
		c.send(ctx, "gone", preAuthCaller{})
		c.send(t.Context(), "late", preAuthCaller{})
		c.send(t.Context(), "late", preAuthCaller{known: true})
		cancel()
		synctest.Wait()
		if got := c.refusals(); got != "[gone:1]" {
			t.Errorf("refused: %s", got)
		}
		synctest.Sleep(preAuthWait - time.Millisecond)
		if got := c.refusals(); got != "[gone:1]" {
			t.Errorf("refused too early: %s", got)
		}
		synctest.Sleep(time.Millisecond)
		if got := c.refusals(); got != "[gone:1 late:2]" {
			t.Errorf("refused: %s", got)
		}
		c.send(t.Context(), "next", preAuthCaller{})
		c.free()
		if got := c.turns(); got != "[next]" {
			t.Errorf("turns: %s", got)
		}
		c.end()
	})
}

// A call whose turn comes just when its wait ends has the slot, and has to give it
// back.
//
// Task: TASK-0738 AC-01 (S-08)
func TestPreAuthTurnAtTheEnd(t *testing.T) {
	for _, turn := range []bool{false, true} {
		call := &preAuthCall{turn: make(chan bool, 1)}
		call.turn <- turn
		if got := newPreAuth(1).leave(&[]*preAuthCall{}, call); got != turn {
			t.Errorf("the call has the slot: %t, want %t", got, turn)
		}
	}
}

// Whatever happens at the same time, no slot is lost and none is given twice.
//
// Task: TASK-0738 AC-01 (S-08)
func TestPreAuthAtOnce(t *testing.T) {
	p := newPreAuth(4)
	var (
		wg      sync.WaitGroup
		running atomic.Int32
	)
	for i := range 1000 {
		wg.Go(func() {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if i%5 == 0 {
				go cancel()
			}
			release, ok := p.turn(ctx, nodeAddress, preAuthCaller{conn: strconv.Itoa(i % 7), known: i%3 == 0})
			if !ok {
				return
			}
			if n := running.Add(1); n > 4 {
				t.Errorf("%d calls have a slot", n)
			}
			running.Add(-1)
			release()
		})
	}
	wg.Wait()
	if len(p.lines) != 0 {
		t.Errorf("%d addresses are still counted", len(p.lines))
	}
}
