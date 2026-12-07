//go:build linux || darwin

package sftp

import (
	"encoding/binary"
	"io"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/ssh"
)

// raw is an SFTP channel driven packet by packet.
type raw struct {
	t      testing.TB
	client *ssh.Client
	ch     ssh.Channel
	closed chan struct{}
	id     uint32
}

func (h *harness) rawSFTP(ip string) *raw {
	h.t.Helper()
	c, err := h.connect(ip, clientConfig(h.username(), testPassword))
	if err != nil {
		h.t.Fatal(err)
	}
	ch, reqs, err := c.OpenChannel("session", nil)
	if err != nil {
		h.t.Fatal(err)
	}
	go ssh.DiscardRequests(reqs)
	ok, err := ch.SendRequest("subsystem", true, ssh.Marshal(struct{ Name string }{"sftp"}))
	if err != nil || !ok {
		h.t.Fatalf("subsystem: %v %v", ok, err)
	}
	r := &raw{t: h.t, client: c, ch: ch, closed: make(chan struct{})}
	go func() { _, _ = io.Copy(io.Discard, ch); close(r.closed) }() // drain responses
	h.t.Cleanup(func() { _ = c.Close() })
	r.packet(1, []byte{0, 0, 0, 3}) // SSH_FXP_INIT v3
	return r
}

func sftpString(s string) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(s))) //nolint:gosec // short test strings
	return append(b, s...)
}

// packet sends one framed packet of type typ.
func (r *raw) packet(typ byte, body []byte) {
	frame := binary.BigEndian.AppendUint32(nil, uint32(1+len(body))) //nolint:gosec // bounded test packets
	frame = append(frame, typ)
	frame = append(frame, body...)
	_, _ = r.ch.Write(frame)
}

// open sends SSH_FXP_OPEN (write, create, truncate) and returns the handle
// the server will assign ("1", "2", … per session).
func (r *raw) open(path string, handle string) string {
	r.id++
	body := binary.BigEndian.AppendUint32(nil, r.id)
	body = append(body, sftpString(path)...)
	body = binary.BigEndian.AppendUint32(body, 0x02|0x08|0x10) // WRITE|CREAT|TRUNC
	body = binary.BigEndian.AppendUint32(body, 0)              // no attrs
	r.packet(3, body)
	return handle
}

// write sends SSH_FXP_WRITE of n bytes at off.
func (r *raw) write(handle string, off uint64, n int) {
	r.id++
	body := binary.BigEndian.AppendUint32(nil, r.id)
	body = append(body, sftpString(handle)...)
	body = binary.BigEndian.AppendUint64(body, off)
	body = append(body, sftpString(string(make([]byte, n)))...)
	r.packet(6, body)
}

func (r *raw) isClosed() bool {
	select {
	case <-r.closed:
		return true
	default:
		return false
	}
}

// SPEC-0003 AC-17 (D41): a length prefix of 34 001 closes the session before
// pkg/sftp sees a byte of it; 34 000 is accepted.
// AC: SPEC-0003 AC-17
func TestFramingLengthCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		var delivered atomic.Int64
		h.srv.delivered = func(n int) { delivered.Add(int64(n)) }
		r := h.rawSFTP("192.0.2.40")
		synctest.Wait()
		h1 := r.open("/max.bin", "1")
		synctest.Wait()
		// A write packet of exactly 34 000 bytes: 1 type + 4 id + 4+1 handle + 8 offset + 4+n data.
		r.write(h1, 0, 34_000-1-4-5-8-4)
		synctest.Wait()
		before := delivered.Load()
		if r.isClosed() || before < 34_000 {
			t.Fatalf("34 000-byte packet refused (delivered %d)", before)
		}
		_, _ = r.ch.Write([]byte{0, 0, 0x84, 0xd1}) // 34 001
		_, _ = r.ch.Write(make([]byte, 64))
		synctest.Wait()
		if !r.isClosed() || h.sessions() != 0 {
			t.Fatal("oversized packet did not close the session")
		}
		if got := delivered.Load(); got != before {
			t.Fatalf("pkg/sftp saw %d bytes of the oversized packet", got-before)
		}
		if h.man.len() != 0 {
			t.Fatal("aborted write left a temp record")
		}
	})
}

// A packet must arrive completely within 30 s of its first byte.
func TestFramingPacketTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		r := h.rawSFTP("192.0.2.41")
		synctest.Wait()
		_, _ = r.ch.Write([]byte{0, 0}) // half a length prefix
		start := time.Now()
		<-r.closed
		if got := time.Since(start); got != 30*time.Second {
			t.Fatalf("partial packet closed after %v", got)
		}
		r2 := h.rawSFTP("192.0.2.41")
		synctest.Wait()
		_, _ = r2.ch.Write([]byte{0, 0, 0, 100, 1}) // header and 1 of 100 bytes
		synctest.Sleep(29 * time.Second)
		_, _ = r2.ch.Write(make([]byte, 50)) // progress does not extend the deadline
		start = time.Now()
		<-r2.closed
		if got := time.Since(start); got != time.Second {
			t.Fatalf("trickled packet closed %v after 29 s", got)
		}
	})
}

// stat sends SSH_FXP_STAT for "/".
func (r *raw) stat() {
	r.id++
	r.packet(17, append(binary.BigEndian.AppendUint32(nil, r.id), sftpString("/")...))
}

func (h *harness) buffered() (used int64, perSession map[string]int64) {
	bg := h.srv.budgets
	bg.mu.Lock()
	defer bg.mu.Unlock()
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	perSession = map[string]int64{}
	for id, ss := range h.srv.sessions {
		perSession[id] = ss.buffered
	}
	return bg.used, perSession
}

// SPEC-0003 AC-17 (D41, TASK-0022 review B3): reorder data across 3 handles
// and 2 sessions counts against each session first and is backpressured at
// the session's own limit (its reader stops); together they fill the node
// budget, yet a third session's STAT is still served at once; a fourth
// session's parked write waits for room; at 30 s without progress the two
// parking sessions are closed and the waiting write gets its room.
// AC: SPEC-0003 AC-17
func TestBuffersBackpressureAcrossHandlesAndSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const chunk = 16 << 10
		h := newHarness(t, 0, withLimits(func(l *Limits) {
			l.SessionBuffer, l.NodeBuffer, l.BufferFairShare = 4*chunk, 8*chunk, 2
		}))
		var delivered atomic.Int64
		h.srv.delivered = func(n int) { delivered.Add(int64(n)) }
		a, b := h.rawSFTP("192.0.2.50"), h.rawSFTP("192.0.2.51")
		c, d := h.rawSFTP("192.0.2.52"), h.rawSFTP("192.0.2.53")
		synctest.Wait()
		ha1, ha2 := a.open("/a1", "1"), a.open("/a2", "2")
		hb1 := b.open("/b1", "1")
		hd1 := d.open("/d1", "1")
		synctest.Wait()
		// Every write is ahead of offset 0: it can only wait in the window.
		for i := 1; i <= 8; i++ {
			a.write(ha1, uint64(i*chunk), chunk)
			a.write(ha2, uint64(i*chunk), chunk)
			b.write(hb1, uint64(i*chunk), chunk)
		}
		synctest.Wait()
		used, per := h.buffered()
		if used != 8*chunk {
			t.Fatalf("node buffer %d, want exactly the %d budget", used, 8*chunk)
		}
		for id, v := range per {
			if v > 4*chunk {
				t.Fatalf("session %s holds %d above its %d limit", id, v, 4*chunk)
			}
		}
		// Backpressure: a's reader is stopped, nothing more of a is read.
		// The reader checks the limit before it starts the next packet. If
		// it read all of a's queued packets before a's workers reserved the
		// limit, it was already waiting for the next packet's first byte:
		// it takes exactly that one packet, then stops at the check. The
		// first probe settles which case happened, the second one proves
		// the stop.
		const writeFrame = 4 + 1 + 4 + (4 + 1) + 8 + 4 + chunk // length, type, id, handle "1", offset, data
		before := delivered.Load()
		a.write(ha1, 20*chunk, chunk)
		synctest.Wait()
		if got := delivered.Load() - before; got != 0 && got != writeFrame {
			t.Fatalf("a session at its limit read %d bytes, more than the one packet already awaited", got)
		}
		stuck := delivered.Load()
		a.write(ha1, 21*chunk, chunk)
		synctest.Wait()
		if delivered.Load() != stuck {
			t.Fatal("a session at its limit kept reading")
		}
		// The node budget is full, but a session without parked data is
		// served at once.
		c.stat()
		synctest.Wait()
		if delivered.Load() == stuck {
			t.Fatal("a session without parked data was blocked by the node budget")
		}
		// d parks one chunk 1 s later: it waits for room.
		synctest.Sleep(time.Second)
		d.write(hd1, chunk, chunk)
		synctest.Wait()
		if used, _ := h.buffered(); used != 8*chunk {
			t.Fatalf("node buffer %d while full", used)
		}
		synctest.Sleep(28 * time.Second) // 29 s after a and b filled their limits
		if a.isClosed() || b.isClosed() || c.isClosed() || d.isClosed() {
			t.Fatal("a session closed before 30 s")
		}
		synctest.Sleep(2 * time.Second) // 31 s
		if !a.isClosed() || !b.isClosed() {
			t.Fatal("sessions at their limit not closed after 30 s without progress")
		}
		if c.isClosed() || d.isClosed() {
			t.Fatal("an innocent session was closed")
		}
		if used, per := h.buffered(); used != chunk || len(per) != 2 {
			t.Fatalf("after 31 s: buffer %d (want d's chunk %d), sessions %v", used, chunk, per)
		}
		// d's chunk was parked at 30 s and its gap is never filled: 30 s
		// after parking d's session is closed and its budget freed.
		synctest.Sleep(28 * time.Second) // 59 s
		if used, _ := h.buffered(); used != chunk || d.isClosed() {
			t.Fatalf("d closed early: buffer %d, closed %v", used, d.isClosed())
		}
		synctest.Sleep(2 * time.Second) // 61 s
		if used, _ := h.buffered(); used != 0 || h.man.len() != 0 || !d.isClosed() {
			t.Fatalf("after 30 s parked: buffer %d, temp records %d, d closed %v", used, h.man.len(), d.isClosed())
		}
		if c.isClosed() {
			t.Fatal("an idle session was closed")
		}
	})
}

// TASK-0022 review B3: one session that parks out-of-order data can never
// exhaust the node budget (its share is capped at NodeBuffer /
// BufferFairShare), and never stops another session's packets.
func TestOneSessionCannotExhaustTheNodeBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const chunk = 16 << 10
		h := newHarness(t, 0, withLimits(func(l *Limits) {
			l.SessionBuffer, l.NodeBuffer = 8*chunk, 8*chunk // fair share 8 → 1 chunk per session
		}))
		var delivered atomic.Int64
		h.srv.delivered = func(n int) { delivered.Add(int64(n)) }
		a, b := h.rawSFTP("192.0.2.60"), h.rawSFTP("192.0.2.61")
		synctest.Wait()
		ha := a.open("/a", "1")
		synctest.Wait()
		for i := 1; i <= 4; i++ {
			a.write(ha, uint64(i*chunk), chunk) // ahead of offset 0, never filled
		}
		synctest.Wait()
		if used, _ := h.buffered(); used > chunk {
			t.Fatalf("one session holds %d of the node budget, above its fair share %d", used, chunk)
		}
		before := delivered.Load()
		b.stat()
		synctest.Wait()
		if delivered.Load() == before {
			t.Fatal("another session's STAT waited for the parking session")
		}
		synctest.Sleep(31 * time.Second)
		if !a.isClosed() || b.isClosed() {
			t.Fatalf("after 31 s: parker closed %v, other closed %v", a.isClosed(), b.isClosed())
		}
		if used, _ := h.buffered(); used != 0 {
			t.Fatalf("budget left %d", used)
		}
	})
}

// The review's shape: the node budget is smaller than one parked chunk
// beyond the session's share. The other session keeps working at once, the
// parking one is closed after 30 s, not after the 15 min idle timeout.
func TestParkedDataNeverStallsOtherSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const chunk = 16 << 10
		h := newHarness(t, 0, withLimits(func(l *Limits) {
			l.SessionBuffer, l.NodeBuffer = 8*chunk, 4*chunk
		}))
		var delivered atomic.Int64
		h.srv.delivered = func(n int) { delivered.Add(int64(n)) }
		a, b := h.rawSFTP("192.0.2.62"), h.rawSFTP("192.0.2.63")
		synctest.Wait()
		ha := a.open("/a", "1")
		synctest.Wait()
		for i := 1; i <= 4; i++ {
			a.write(ha, uint64(i*chunk), chunk)
		}
		synctest.Wait()
		for k := 0; k < 3; k++ {
			before := delivered.Load()
			b.stat()
			synctest.Wait()
			if delivered.Load() == before {
				t.Fatalf("STAT %d of the other session not read", k)
			}
		}
		synctest.Sleep(31 * time.Second)
		if !a.isClosed() || b.isClosed() {
			t.Fatalf("after 31 s: parker closed %v, other closed %v", a.isClosed(), b.isClosed())
		}
	})
}

// Draining the window releases the budget at once.
func TestBufferReleasedOnDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		r := h.rawSFTP("192.0.2.52")
		synctest.Wait()
		hd := r.open("/d", "1")
		synctest.Wait() // opens run on the sequential worker, writes on others
		for i := 5; i >= 1; i-- {
			r.write(hd, uint64(i*1000), 1000)
		}
		synctest.Wait()
		if h.srv.budgets.used != 5000 {
			t.Fatalf("buffered %d", h.srv.budgets.used)
		}
		r.write(hd, 0, 1000)
		synctest.Wait()
		if h.srv.budgets.used != 0 {
			t.Fatalf("after drain %d", h.srv.budgets.used)
		}
	})
}
