//go:build linux || darwin

package sftp

import (
	"testing"
	"testing/synctest"
	"time"
)

// TASK-0022 re-review (B3 bypass): two sessions park data just below their
// own limit so that together they fill the node budget, and keep their
// windows alive by pushing 1 in-order byte every 40 s. Every parked chunk
// is bounded by its own age (30 s from parking), so the parkers are closed
// after 30 s whatever they push. A third session whose write had to wait
// for room writes it directly as soon as it became in-order, and stays.
func TestTrickleCannotHoldTheNodeBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const chunk = 16 << 10
		h := newHarness(t, 0, withLimits(func(l *Limits) {
			l.SessionBuffer, l.NodeBuffer, l.BufferFairShare = 4*chunk, 6*chunk, 1
		}))
		a1, a2 := h.rawSFTP("192.0.2.80"), h.rawSFTP("192.0.2.81")
		v := h.rawSFTP("192.0.2.82")
		synctest.Wait()
		h1, h2 := a1.open("/a1", "1"), a2.open("/a2", "1")
		synctest.Wait()
		for i := 1; i <= 3; i++ { // 3 of 4 chunks each, gap at [0, chunk)
			a1.write(h1, uint64(i*chunk), chunk)
			a2.write(h2, uint64(i*chunk), chunk)
		}
		synctest.Wait()
		if used, _ := h.buffered(); used != 6*chunk {
			t.Fatalf("node used %d, want the full %d", used, 6*chunk)
		}
		var next uint64
		trickle := func() {
			a1.write(h1, next, 1)
			a2.write(h2, next, 1)
			next++
		}
		synctest.Sleep(time.Second)
		hv := v.open("/v", "1")
		synctest.Wait()
		v.write(hv, chunk, chunk) // ahead: must wait, the node is full
		synctest.Wait()
		v.write(hv, 0, chunk) // in order: the waiting write is now in order too
		synctest.Wait()
		w := h.srv.writerFor(h.serverID, "v")
		if w == nil {
			t.Fatal("victim's write handle gone")
		}
		w.mu.Lock()
		got := w.next
		w.mu.Unlock()
		if got != 2*chunk || v.isClosed() {
			t.Fatalf("victim: next %d (want %d), closed %v: a waiting write that became in-order was not written", got, 2*chunk, v.isClosed())
		}
		synctest.Sleep(20 * time.Second) // 21 s: the parkers push in order
		trickle()
		synctest.Wait()
		if a1.isClosed() || a2.isClosed() {
			t.Fatal("parkers closed before 30 s")
		}
		synctest.Sleep(10 * time.Second) // 31 s since parking
		if !a1.isClosed() || !a2.isClosed() {
			t.Fatal("bypass: parkers that push in order keep their parked data beyond 30 s")
		}
		if used, _ := h.buffered(); used != 0 {
			t.Fatalf("node budget still held: %d", used)
		}
		for i := 0; i < 5; i++ { // 200 s more
			synctest.Sleep(40 * time.Second)
			v.write(hv, uint64(2*chunk+i), 1) // the victim keeps uploading in order
			synctest.Wait()
		}
		if v.isClosed() {
			t.Fatal("the victim was closed")
		}
	})
}
