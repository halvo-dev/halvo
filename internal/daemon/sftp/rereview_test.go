//go:build linux || darwin

package sftp

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestInflightRetiresStalledSmallerHolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0, withLimits(tinyFlightLimits))
		b := h.srv.inflight
		large := flightSession(t, h, "large")
		small := flightSession(t, h, "small")
		other := flightSession(t, h, "other")
		for ss, n := range map[*session]int64{large: 5, small: 4, other: 2} {
			if err := b.reserve(ss, n); err != nil {
				t.Fatal(err)
			}
		}
		waiter := flightSession(t, h, "waiting")
		if err := b.reserve(waiter, 1); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- b.grow(waiter, 2) }()
		synctest.Wait()
		synctest.Sleep(20 * time.Second)
		b.release(large, 1, 0)
		synctest.Sleep(11 * time.Second)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if large.ctx.Err() != nil || small.ctx.Err() == nil || other.ctx.Err() != nil {
			t.Fatal("retired a progressing holder instead of the largest stalled holder")
		}
	})
}

func TestInflightProgressingHoldersSurviveWaitingSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0, withLimits(func(l *Limits) {
			tinyFlightLimits(l)
			l.InflightSessionBytes, l.InflightNodeBytes, l.InflightIPBytes = 128, 128, 64
		}))
		b := h.srv.inflight
		holders := []*session{flightSession(t, h, "a"), flightSession(t, h, "b")}
		for _, ss := range holders {
			if err := b.reserve(ss, 65); err != nil {
				t.Fatal(err)
			}
		}
		var waiters []*session
		var results []chan error
		for range 8 {
			ss := flightSession(t, h, "waiting")
			waiters = append(waiters, ss)
			done := make(chan error, 1)
			results = append(results, done)
			go func() { done <- b.reserve(ss, 33) }()
		}
		synctest.Wait()
		// Two stall intervals pass, but both holders keep completing bytes.
		for range 7 {
			synctest.Sleep(10 * time.Second)
			for _, ss := range holders {
				b.release(ss, 1, 0)
				if ss.ctx.Err() != nil {
					t.Fatal("progressing holder closed by unrelated waiters")
				}
			}
		}
		for i, ss := range waiters {
			if ss.ctx.Err() != nil {
				t.Fatal("shared pressure closed a waiting session")
			}
			ss.close(errClientClosed)
			if err := <-results[i]; err != nil && !errors.Is(err, errClientClosed) {
				t.Fatal(err)
			}
		}
	})
}

func TestInflightSimultaneousTimeoutRetirements(t *testing.T) {
	for _, draining := range []bool{false, true} {
		t.Run(map[bool]string{false: "immediate-release", true: "workers-draining"}[draining], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0, withLimits(tinyFlightLimits))
				b := h.srv.inflight
				holders := []*session{flightSession(t, h, "a"), flightSession(t, h, "b")}
				for _, ss := range holders {
					if err := b.reserve(ss, 5); err != nil {
						t.Fatal(err)
					}
					ss.mu.Lock()
					ss.serving = draining
					ss.mu.Unlock()
				}
				defer func() {
					for _, ss := range holders {
						ss.mu.Lock()
						ss.serving = false
						ss.mu.Unlock()
						ss.finishClose()
					}
				}()
				var waiters []*session
				var results []chan error
				for range 8 {
					ss := flightSession(t, h, "waiting")
					waiters = append(waiters, ss)
					done := make(chan error, 1)
					results = append(results, done)
					go func() { done <- b.reserve(ss, 2) }()
				}
				synctest.Wait()
				synctest.Sleep(31 * time.Second)
				if draining {
					// No further retirement even after the cooldown, until
					// the first selected holder releases its excess.
					synctest.Sleep(30 * time.Second)
				}
				closed := 0
				for _, ss := range holders {
					if ss.ctx.Err() != nil {
						closed++
					}
				}
				if closed != 1 {
					t.Fatalf("simultaneous timeouts retired %d holders", closed)
				}
				for i, ss := range waiters {
					ss.close(errClientClosed)
					if err := <-results[i]; err != nil && !errors.Is(err, errClientClosed) {
						t.Fatal(err)
					}
				}
			})
		})
	}
}

func TestInflightNoRetirementWithoutPressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0, withLimits(tinyFlightLimits))
		b := h.srv.inflight
		holder := flightSession(t, h, "holder")
		if err := b.reserve(holder, 5); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(31 * time.Second)
		waiter := flightSession(t, h, "waiter")
		b.mu.Lock()
		victim := b.offenderLocked(&flightTicket{ss: waiter, bytes: 1, requests: 1}, flightReady)
		b.mu.Unlock()
		if victim != nil {
			t.Fatal("retirement without pool pressure")
		}
	})
}

func TestInflightIPRetirementProgressAndDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0, withLimits(func(l *Limits) {
			tinyFlightLimits(l)
			l.InflightNodeBytes, l.InflightIPBytes = 16, 8
		}))
		b := h.srv.inflight
		large, small, other := flightSession(t, h, "same"), flightSession(t, h, "same"), flightSession(t, h, "same")
		for ss, n := range map[*session]int64{large: 5, small: 4, other: 2} {
			if err := b.reserve(ss, n); err != nil {
				t.Fatal(err)
			}
		}
		small.mu.Lock()
		small.serving = true
		small.mu.Unlock()
		defer func() {
			small.mu.Lock()
			small.serving = false
			small.mu.Unlock()
			small.finishClose()
		}()
		waiter := flightSession(t, h, "same")
		w := &flightTicket{ss: waiter, bytes: 3, requests: 1}
		synctest.Sleep(20 * time.Second)
		b.release(large, 1, 0)
		synctest.Sleep(11 * time.Second)
		b.mu.Lock()
		p := b.pressure(waiter, w.bytes, w.requests)
		victim := b.offenderLocked(w, p)
		b.mu.Unlock()
		if p != flightIP || victim != small {
			t.Fatal("IP pool selected a progressing holder")
		}
		victim.close(errBufferStall)
		synctest.Sleep(31 * time.Second)
		b.mu.Lock()
		victim = b.offenderLocked(w, b.pressure(waiter, w.bytes, w.requests))
		b.mu.Unlock()
		if victim != nil {
			t.Fatal("IP pool selected another holder while the first still drains")
		}
	})
}

func TestInflightNormalizedFloorEnvelope(t *testing.T) {
	for _, l := range []Limits{
		{},
		{SessionsPerNode: 1024},
		{SessionsPerNode: 3, InflightSessionFloorBytes: 100, InflightNodeBytes: 10, InflightSessionFloorRequests: 100, InflightRequestsPerNode: 10},
		{SessionsPerNode: 1 << 30, InflightSessionFloorBytes: 1 << 62, InflightSessionFloorRequests: 1 << 30},
		{SessionsPerNode: 1, InflightSessionBytes: 1, InflightRequestsPerSession: 1},
	} {
		n := l.normalized()
		if n.InflightSessionFloorBytes > n.InflightNodeBytes/int64(n.SessionsPerNode) || n.InflightSessionFloorRequests > n.InflightRequestsPerNode/n.SessionsPerNode {
			t.Fatalf("unbounded aggregate floor: %+v", n)
		}
		if n.InflightSessionFloorBytes > n.InflightSessionBytes || n.InflightSessionFloorRequests > n.InflightRequestsPerSession {
			t.Fatal("floor exceeds session cap")
		}
	}
	l := DefaultLimits()
	if l != l.normalized() {
		t.Fatal("defaults require normalization")
	}
	if packetCredit(32, maxResponseBytes) > l.InflightSessionFloorBytes {
		t.Fatal("ordinary READDIR no longer fits the guaranteed floor")
	}
}
