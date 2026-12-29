//go:build linux || darwin

package sftp

import (
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// framer sits between the SSH channel and pkg/sftp (D41). It reads each
// packet's 4-byte length prefix and refuses one above MaxPacket before
// pkg/sftp allocates anything; a packet must arrive completely within
// PacketTimeout of its first byte. Before it reads the next packet it waits
// while the session's own buffered write data is at its limit
// (backpressure, see budgets); a session that stays there BufferStall
// without progress is closed. Payload admission first credits the request
// and raw bytes, then reads one type byte and credits its maximal response.
// Credits survive cancellation until the RequestServer workers drain.
//
// It also serializes every OPEN and OPENDIR (TASK-0022 review B1):
// pkg/sftp v1.13.12 publishes a new handle (a predictable counter) before it
// finishes setting the request up, so a READ or WRITE on that handle from
// another worker races with the setup, whether it was sent after the OPEN
// or before it. An OPEN is therefore delivered only after every earlier
// packet was answered, and no later packet is delivered until the OPEN was
// answered. pkg/sftp answers every packet exactly once and in arrival order,
// so packets and responses are counted; request IDs, which a client may
// reuse, are not relied on. The cost is one pipeline drain per OPEN; bulk
// reads and writes on open handles are not affected.
//
// The end of the input waits in the same way (TASK-0683): it reaches
// pkg/sftp only after every packet was answered. pkg/sftp stops its response
// goroutine once its input has ended and the handlers are done, whether or
// not their responses were written, so the last ones could be dropped, or
// written after the exit status and the end of the channel.
type framer struct {
	ss  *session
	ch  ssh.Channel
	buf []byte // the current packet, length prefix included; fixed capacity
	pos int

	mu            sync.Mutex
	packets       uint64        // packets delivered to pkg/sftp
	responses     uint64        // responses pkg/sftp wrote
	openAt        uint64        // packet number of the pending OPEN/OPENDIR
	openDone      chan struct{} // closed once that packet was answered
	drainAt       uint64        // responses needed before an OPEN or the end of the input is delivered
	drained       chan struct{} // closed once they were written
	resp          [5]byte       // length and type of the response being written
	respLen       int
	respLeft      int64       // bytes of the current response still to skip
	credits       []int64     // one per packet, in arrival order (request IDs may repeat)
	writeTimer    *time.Timer // reused across responses; guarded by mu
	writeDeadline time.Time
	writing       bool
}

func newFramer(ss *session, ch ssh.Channel) *framer {
	f := &framer{ss: ss, ch: ch, buf: make([]byte, 0, 4+ss.srv.lim.MaxPacket)}
	f.writeTimer = time.AfterFunc(time.Hour, f.outputStalled)
	f.writeTimer.Stop()
	return f
}

func (f *framer) outputStalled() {
	f.mu.Lock()
	stalled := f.writing && !time.Now().Before(f.writeDeadline)
	f.mu.Unlock()
	if stalled {
		f.ss.close(errBufferStall)
	}
}

func (f *framer) stopOutputTimer() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writing = false
	f.writeTimer.Stop()
}

// Write passes pkg/sftp's responses through and watches for the response to
// a pending OPEN or OPENDIR.
//
// It runs on pkg/sftp's response goroutine: a panic here (the response
// accounting in watch) closes only this session (T-D03, TASK-0336).
func (f *framer) Write(p []byte) (n int, err error) {
	defer func() {
		if r := recover(); r != nil {
			f.ss.recovered("framer.write", r)
			f.ss.close(errPanic)
			n, err = 0, errPanic
		}
	}()
	// A blocked SSH send must not pin credits beyond the stall deadline.
	f.mu.Lock()
	f.writing = true
	f.writeDeadline = time.Now().Add(f.ss.srv.lim.BufferStall)
	f.writeTimer.Reset(f.ss.srv.lim.BufferStall)
	f.mu.Unlock()
	n, err = f.ch.Write(p)
	f.stopOutputTimer()
	f.watch(p[:n]) // only bytes actually accepted by the SSH channel count
	if err != nil || n != len(p) {
		f.ss.close(errClientClosed)
		if err == nil {
			err = io.ErrShortWrite
		}
	}
	return n, err
}

func (f *framer) watch(p []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ss.srv.testHook("framer.watch")
	for len(p) > 0 {
		if f.respLeft > 0 {
			skip := min(int64(len(p)), f.respLeft)
			f.respLeft -= skip
			p = p[skip:]
			if f.respLeft == 0 {
				f.answeredLocked()
			}
			continue
		}
		take := min(len(p), len(f.resp)-f.respLen)
		copy(f.resp[f.respLen:], p[:take])
		f.respLen += take
		p = p[take:]
		if f.respLen < len(f.resp) {
			return
		}
		length := int64(binary.BigEndian.Uint32(f.resp[:4]))
		f.respLen, f.respLeft = 0, max(length-1, 0)
		if f.respLeft == 0 {
			f.answeredLocked()
		}
	}
}

// answeredLocked runs only after the entire ordered response was written,
// including DATA payloads that pkg/sftp sends in a separate Write call.
func (f *framer) answeredLocked() {
	if len(f.credits) > 0 {
		f.ss.srv.inflight.release(f.ss, f.credits[0], 1)
		copy(f.credits, f.credits[1:])
		f.credits = f.credits[:len(f.credits)-1]
	}
	f.responses++
	if f.openDone != nil && f.responses >= f.openAt {
		close(f.openDone)
		f.openDone = nil
	}
	if f.drained != nil && f.responses >= f.drainAt {
		close(f.drained)
		f.drained = nil
	}
}

func (f *framer) Close() error { return f.ch.Close() }

func (f *framer) Read(p []byte) (int, error) {
	if f.pos == len(f.buf) {
		f.mu.Lock()
		wait := f.openDone
		f.mu.Unlock()
		if wait != nil {
			// Test hook: the read loop waits here while an OPEN or OPENDIR
			// is on a worker (TASK-0426).
			f.ss.srv.testHook("frame.open")
			select {
			case <-wait:
			case <-f.ss.ctx.Done():
				return 0, io.EOF
			}
		}
		if err := f.next(); err != nil {
			// An incomplete packet was not delivered, so it is not waited for.
			f.waitAnswered()
			return 0, err
		}
		// Test hook on the request server's read loop (TASK-0336).
		f.ss.srv.testHook("frame")
		open := f.buf[4] == 3 || f.buf[4] == 11 // SSH_FXP_OPEN, SSH_FXP_OPENDIR
		if open && !f.waitAnswered() {
			return 0, io.EOF
		}
		f.mu.Lock()
		f.packets++
		if open {
			f.openAt, f.openDone = f.packets, make(chan struct{})
		}
		f.mu.Unlock()
	}
	n := copy(p, f.buf[f.pos:])
	f.pos += n
	if hook := f.ss.srv.delivered; hook != nil {
		hook(n)
	}
	return n, nil
}

// waitAnswered waits until every packet delivered to pkg/sftp has its whole
// response written, and reports false if the session ended first. It needs no
// limit of its own: a response that the client does not read closes the
// session after BufferStall (Write), and the idle timeout runs on.
func (f *framer) waitAnswered() bool {
	f.mu.Lock()
	if f.responses >= f.packets {
		f.mu.Unlock()
		return true
	}
	drained := make(chan struct{})
	f.drainAt, f.drained = f.packets, drained
	f.mu.Unlock()
	select {
	case <-drained:
		return true
	case <-f.ss.ctx.Done():
		return false
	}
}

// next reads one complete, bounded packet into buf.
func (f *framer) next() error {
	ss, lim := f.ss, f.ss.srv.lim
	if err := ss.srv.budgets.waitForRoom(ss); err != nil {
		ss.close(err)
		return err
	}
	f.buf, f.pos = f.buf[:4], 0
	if _, err := io.ReadFull(f.ch, f.buf[:1]); err != nil {
		return err
	}
	// The first byte arrived: the rest of the prefix has PacketTimeout.
	started := time.Now()
	timer := time.AfterFunc(lim.PacketTimeout, func() { ss.close(errPacketTimeout) })
	defer timer.Stop()
	if _, err := io.ReadFull(f.ch, f.buf[1:4]); err != nil {
		return err
	}
	length := binary.BigEndian.Uint32(f.buf[:4])
	if length == 0 || length > uint32(lim.MaxPacket) { //nolint:gosec // MaxPacket is a small positive limit
		ss.close(errPacketTooBig)
		return errPacketTooBig
	}
	// Credit raw bytes and one request before the bounded type byte; reserve
	// its actual maximal response before reading the rest. Never require a
	// small STAT to fit a hypothetical READDIR response. Wire deadlines
	// exclude our own admission waits.
	timer.Stop()
	remaining := lim.PacketTimeout - time.Since(started)
	credit := packetCredit(int64(length), 0)
	if err := ss.srv.inflight.reserve(ss, credit); err != nil {
		ss.close(err)
		return err
	}
	complete := false
	defer func() {
		if !complete {
			// An incomplete payload cannot produce an ordered response.
			// End the session before returning its outstanding credits.
			ss.close(errClientClosed)
		}
	}()
	timer.Reset(remaining)
	started = time.Now()
	f.buf = f.buf[:4+int(length)]
	if _, err := io.ReadFull(f.ch, f.buf[4:5]); err != nil {
		return err
	}
	refined := packetCredit(int64(length), responseLimit(f.buf[4], int64(length)))
	if f.buf[4] == 1 || f.buf[4] == 9 || f.buf[4] == 10 {
		// INIT extension pairs and SETSTAT attributes can expand many
		// empty wire strings into 32-byte entries (plus slice capacity).
		refined += 6 * (int64(length) + 4)
	}
	timer.Stop()
	remaining -= time.Since(started)
	if err := ss.srv.inflight.grow(ss, refined-credit); err != nil {
		ss.close(err)
		return err
	}
	timer.Reset(remaining)
	credit = refined
	if _, err := io.ReadFull(f.ch, f.buf[5:]); err != nil {
		return err
	}
	f.mu.Lock()
	f.credits = append(f.credits, credit)
	f.mu.Unlock()
	complete = true
	ss.touch()
	return nil
}

// budgets bound buffered (out-of-order) write data per session and per node
// (D41, TASK-0022 review B3). Parked bytes count against the session first:
// a session may hold at most min(SessionBuffer, NodeBuffer / BufferFairShare),
// so no single session can exhaust the node budget. Only a session at its own
// limit gets backpressure (its reader stops) and is closed when it stays
// there BufferStall without a release of its own. A session that parks
// nothing never waits for the node budget; a parked write that does not fit
// the node budget waits at most BufferStall, then its session is closed;
// every parked chunk may wait at most BufferStall from parking, then its
// session is closed, whatever in-order writes happen meanwhile.
type budgets struct {
	mu      sync.Mutex
	session int64 // per-session cap, already reduced to the fair share
	node    int64
	used    int64
	changed chan struct{} // closed and replaced on every release
}

func newBudgets(session, node int64, fairShare int) *budgets {
	if fairShare > 0 {
		session = min(session, node/int64(fairShare))
	}
	return &budgets{session: session, node: node, changed: make(chan struct{})}
}

func (b *budgets) notifyLocked() {
	close(b.changed)
	b.changed = make(chan struct{})
}

// tryReserve takes n bytes for ss if both budgets have room.
func (b *budgets) tryReserve(ss *session, n int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ss.budgetDone || ss.buffered+n > b.session || b.used+n > b.node {
		return false
	}
	ss.buffered += n
	b.used += n
	return true
}

// errNotNeeded ends a reservation wait whose write became in-order.
var errNotNeeded = errors.New("sftp: reservation no longer needed")

// reserve waits until n bytes fit both budgets, at most BufferStall
// (errBufferStall), until the session ends, or until done reports that the
// reservation is no longer needed (errNotNeeded); progress returns the
// channel that the handle closes at its next progress.
func (b *budgets) reserve(ss *session, n int64, progress func() <-chan struct{}, done func() bool) error {
	stall := time.NewTimer(ss.srv.lim.BufferStall)
	defer stall.Stop()
	for {
		b.mu.Lock()
		changed := b.changed
		b.mu.Unlock()
		moved := progress()
		if done() {
			return errNotNeeded
		}
		if b.tryReserve(ss, n) {
			return nil
		}
		select {
		case <-changed:
		case <-moved:
		case <-ss.ctx.Done():
			return errClientClosed
		case <-stall.C:
			if done() {
				return errNotNeeded
			}
			if b.tryReserve(ss, n) {
				return nil
			}
			return errBufferStall
		}
	}
}

// release returns n bytes of ss; after releaseSession it is a no-op.
func (b *budgets) release(ss *session, n int64) {
	if n <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if ss.budgetDone {
		return
	}
	ss.buffered -= n
	ss.released++
	b.used -= n
	b.notifyLocked()
}

// releaseSession returns everything ss still holds, including reservations
// a worker has taken but not yet stored, and ends the session's budget.
func (b *budgets) releaseSession(ss *session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ss.budgetDone = true
	if ss.buffered > 0 {
		b.used -= ss.buffered
		ss.buffered = 0
		b.notifyLocked()
	}
}

// waitForRoom blocks the reader only while ss is at its own limit, and
// closes the session (errBufferStall) when it stays there BufferStall
// without one of its own releases. The node budget never stops a reader.
func (b *budgets) waitForRoom(ss *session) error {
	var stall <-chan time.Time
	var released uint64
	for {
		b.mu.Lock()
		atLimit, changed := ss.buffered >= b.session, b.changed
		if stall != nil && ss.released != released {
			stall = nil // progress: a new BufferStall period starts
		}
		released = ss.released
		b.mu.Unlock()
		if !atLimit {
			return nil
		}
		if stall == nil {
			t := time.NewTimer(ss.srv.lim.BufferStall)
			defer t.Stop()
			stall = t.C
		}
		select {
		case <-changed:
		case <-ss.ctx.Done():
			return errClientClosed
		case <-stall:
			return errBufferStall
		}
	}
}
