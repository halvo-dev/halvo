// Package backoff is the one way to retry with an exponential delay and to
// wait between attempts (GA-12): the delay starts at Min, doubles after
// every attempt up to Max, and Reset starts over. Wait and WaitChan wait
// for a delay unless the context or the stop channel ends first; inside a
// testing/synctest bubble their timers run on the fake clock.
package backoff

import (
	"context"
	"time"
)

// Grow is the delay after d: twice d, at least lo and at most hi.
func Grow(d, lo, hi time.Duration) time.Duration {
	return min(hi, max(lo, 2*d))
}

// Backoff is an exponential delay sequence; the zero value is unusable,
// use New.
type Backoff struct {
	lo, hi time.Duration
	next   time.Duration
}

// New starts a sequence at lo that doubles up to hi.
func New(lo, hi time.Duration) *Backoff {
	return &Backoff{lo: lo, hi: max(lo, hi), next: lo}
}

// Next returns the current delay and doubles the following one.
func (b *Backoff) Next() time.Duration {
	d := b.next
	b.next = Grow(d, b.lo, b.hi)
	return d
}

// Reset starts the sequence over at its minimum.
func (b *Backoff) Reset() { b.next = b.lo }

// Wait waits d; it returns false at once when ctx ends first.
func Wait(ctx context.Context, d time.Duration) bool {
	return WaitChan(ctx.Done(), d)
}

// WaitChan waits d; it returns false at once when stop is closed first. A
// nil stop never ends the wait early.
func WaitChan(stop <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-stop:
		return false
	}
}
