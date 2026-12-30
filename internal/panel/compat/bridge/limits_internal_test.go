package bridge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"
)

// The limits of D29 for a key, a user, a node and the panel, and that every
// place comes back. A user has several keys, but no more places with them.
//
// Task: TASK-0530 AC-02 (S-08, S-09)
func TestAttackSocketLimits(t *testing.T) {
	s := newSockets()
	var leave []func()
	enter := func(user, key, server int) bool {
		l, ok := s.enter(fmt.Sprint("key", user, "-", key), fmt.Sprint("user", user), fmt.Sprint("server", server))
		if ok {
			leave = append(leave, l)
		}
		return ok
	}
	count := func(what string, want int, more func(i int) bool) {
		t.Helper()
		n := 0
		for i := range 100 {
			for more(i) {
				if n++; n > maxSockets {
					t.Fatalf("%s: no limit", what)
				}
			}
		}
		if n != want {
			t.Errorf("%s: %d consoles, want %d", what, n, want)
		}
	}
	count("a key and a server", 5, func(int) bool { return enter(0, 0, 0) })
	count("a key", 45, func(i int) bool { return enter(0, 0, i) })
	count("another key of the user", 0, func(i int) bool { return enter(0, 1, i) })
	leave[0]()
	leave[0]()
	if !enter(0, 0, 0) || enter(0, 0, 1) {
		t.Error("one place is free after one connection ended twice")
	}
	for user := 1; user < 10; user++ {
		count("a user with 25 keys", 50, func(i int) bool { return enter(user, i%25, i/25) })
	}
	count("the panel", 0, func(i int) bool { return enter(10, 0, i) })
	for _, l := range leave {
		l()
	}
	if len(s.open) != 0 {
		t.Errorf("left over: %v", s.open)
	}
	count("a key", 50, func(i int) bool { return enter(10, 0, i) })

	node := func(user, node string) func(int) bool {
		return func(int) bool { _, ok := s.enterNode(user, node); return ok }
	}
	count("a user on a node", 16, node("user", "node"))
	count("another user on the node", 16, node("other", "node"))
	count("another node", 16, node("user", "other"))
}

// Consoles of a node that are opened wait for each other, in their order, and
// not for those of another node.
//
// Task: TASK-0530 AC-02 (S-08, S-09)
func TestAttackHandshakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHandshakes()
		var done []func()
		for i := range maxHandshakes {
			d, err := h.take(t.Context(), fmt.Sprint("user", i), "node")
			if err != nil {
				t.Fatal(err)
			}
			done = append(done, d)
		}
		var order []int
		var next func()
		for i := range 2 {
			go func() {
				d, err := h.take(t.Context(), fmt.Sprint("next", i), "node")
				if err != nil {
					t.Error(err)
				}
				order, next = append(order, i), d
			}()
			synctest.Wait()
		}
		short, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := h.take(short, "late", "node"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("no place for a second: %v", err)
		}
		other, err := h.take(t.Context(), "user0", "other")
		if err != nil {
			t.Error(err)
		}
		other()
		if len(order) != 0 {
			t.Fatalf("%d more than %d at once", len(order), maxHandshakes)
		}
		done[0]()
		done[0]()
		synctest.Wait()
		if !slices.Equal(order, []int{0}) {
			t.Fatalf("one place went to %v", order)
		}
		next()
		synctest.Wait()
		if !slices.Equal(order, []int{0, 1}) {
			t.Fatalf("the places went to %v", order)
		}
		for _, d := range append(done, next) {
			d()
		}
		if len(h.nodes.open)+len(h.users.open) != 0 {
			t.Errorf("left over: %v %v", h.nodes.open, h.users.open)
		}
	})
}

// A user has two of the six places of a node, and the consoles that wait for
// one of the two are not in the way of anybody else.
//
// Task: TASK-0530 AC-02 (S-09)
func TestAttackHandshakesOfOneUser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHandshakes()
		ctx, cancel := context.WithCancel(t.Context())
		var opened []func()
		for range maxPerNode {
			go func() {
				if d, err := h.take(ctx, "greedy", "node"); err == nil {
					opened = append(opened, d)
				}
			}()
			synctest.Wait()
		}
		if len(opened) != 2 {
			t.Errorf("one user has %d places", len(opened))
		}
		short, end := context.WithTimeout(t.Context(), time.Second)
		defer end()
		var others []func()
		for i := range maxHandshakes - 2 {
			d, err := h.take(short, fmt.Sprint("user", i), "node")
			if err != nil {
				t.Fatalf("user %d waits: %v", i, err)
			}
			others = append(others, d)
		}
		if d, err := h.take(short, "greedy", "other"); err != nil {
			t.Errorf("the user waits on another node: %v", err)
		} else {
			d()
		}
		opened[0]() // the next of the same user
		synctest.Wait()
		if len(opened) != 3 {
			t.Errorf("a free place was given %d times", len(opened)-2)
		}
		cancel()
		synctest.Wait()
		for _, d := range append(opened, others...) {
			d()
		}
		if len(h.nodes.open)+len(h.users.open) != 0 {
			t.Errorf("left over: %v %v", h.nodes.open, h.users.open)
		}
	})
}

// The backlog of a connection is bounded in lines and in bytes.
//
// Task: TASK-0530 AC-02 (S-07)
func TestAttackBacklog(t *testing.T) {
	var b backlog
	for i := range 1000 {
		b.add(fmt.Sprint(i))
	}
	if len(b.lines) != 150 || b.lines[0] != "850" || b.lines[149] != "999" {
		t.Errorf("%d lines from %s", len(b.lines), b.lines[0])
	}
	big := strings.Repeat("x", 60<<10)
	b = backlog{}
	b.add("before", big, big, "after")
	if len(b.lines) != 4 || b.bytes != len("before")+2*len(big)+len("after") {
		t.Errorf("%d lines, %d bytes", len(b.lines), b.bytes)
	}
	for range 100 {
		b.add(big)
	}
	if len(b.lines) != 2 || b.bytes != 2*len(big) || cap(b.lines) > 4*backlogLines {
		t.Errorf("%d lines, %d bytes, room for %d", len(b.lines), b.bytes, cap(b.lines))
	}
	b.add(strings.Repeat("y", 200<<10))
	if len(b.lines) != 0 || b.bytes != 0 {
		t.Errorf("a line beyond the limit: %d lines, %d bytes", len(b.lines), b.bytes)
	}
}

// Whatever a client sends is an event that the bridge knows, with text for an
// argument, or nothing.
//
// Task: TASK-0530 AC-02 (S-08)
func FuzzFrame(f *testing.F) {
	for _, seed := range []string{
		`{"event":"auth","args":["x"]}`, `{"event":"send logs","args":[null]}`, `{"event":"send stats"}`, `{"event":"set state","args":["kill","x"]}`,
		`{"event":"send command","args":["say \u00e9\u0000"]}`, `{"event":"send command","args":{}}`, `[[[[`, `{"event":"auth"}{"event":"auth"}`, "\xff", ``,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		got, ok := decodeFrame(data)
		if !ok {
			return
		}
		switch got.Event {
		case eventAuth, eventCommand, eventPower, eventSendLogs, eventSendStats:
		default:
			t.Fatalf("event %q", got.Event)
		}
		if len(data) > maxFrame || !utf8.ValidString(got.arg()) || len(got.arg()) > 3*len(data) {
			t.Fatalf("%d bytes became an argument of %d", len(data), len(got.arg()))
		}
	})
}
