//go:build linux || darwin

package sftp

import (
	"sync"
	"time"
)

const (
	readResponseBytes = 32<<10 + 13
	maxResponseBytes  = 60 << 10
	requestOverhead   = 4096
	// A NAME packet with the text of a link (at most 4096 bytes) twice.
	readlinkResponseBytes = 2*4096 + 256
)

type flightUsage struct {
	bytes    int64
	requests int
}
type flightPressure uint8

const (
	flightReady flightPressure = iota
	flightLocal
	flightIP
	flightNode
)

type flightHolder struct {
	lastRelease time.Time
	retiring    bool
}

type flightTicket struct {
	ss       *session
	bytes    int64
	requests int
	ready    chan struct{}
	granted  bool
}

// Each admitted session owns a floor, unavailable to every other session.
// Only usage ABOVE that floor consumes shared node/IP credits. Session slots
// and credits survive cancellation until RequestServer.Serve has returned.
type inflightBudget struct {
	mu                       sync.Mutex
	session, floor, ip, node flightUsage // node/ip limit shared excess only
	used, shared             flightUsage
	ips                      map[string]flightUsage
	holders                  map[*session]flightHolder
	lastRetirement           time.Time       // serialize retirements to one per node per stall period
	queue                    []*flightTicket // FIFO for shared node admission; floors bypass it
}

func newInflightBudget(l Limits) *inflightBudget {
	node := flightUsage{l.InflightNodeBytes, l.InflightRequestsPerNode}
	ip := flightUsage{min(l.InflightIPBytes, node.bytes/2), min(l.InflightRequestsPerIP, max(node.requests/2, 1))}
	ss := flightUsage{l.InflightSessionBytes, l.InflightRequestsPerSession}
	floor := flightUsage{min(l.InflightSessionFloorBytes, ss.bytes), min(l.InflightSessionFloorRequests, ss.requests)}
	return &inflightBudget{session: ss, floor: floor, ip: ip, node: node, ips: make(map[string]flightUsage), holders: make(map[*session]flightHolder)}
}

func (b *inflightBudget) excess(u flightUsage) flightUsage {
	return flightUsage{max(u.bytes-b.floor.bytes, 0), max(u.requests-b.floor.requests, 0)}
}

func (b *inflightBudget) delta(ss *session, n int64, r int) flightUsage {
	before := b.excess(ss.flight)
	after := b.excess(flightUsage{ss.flight.bytes + n, ss.flight.requests + r})
	return flightUsage{after.bytes - before.bytes, after.requests - before.requests}
}

func room(used, limit, add flightUsage) bool {
	return add.bytes <= limit.bytes-used.bytes && add.requests <= limit.requests-used.requests
}

func (b *inflightBudget) pressure(ss *session, n int64, r int) flightPressure {
	if !room(ss.flight, b.session, flightUsage{n, r}) {
		return flightLocal
	}
	delta := b.delta(ss, n, r)
	if !room(b.ips[ss.ipKey], b.ip, delta) {
		return flightIP
	}
	if !room(b.shared, b.node, delta) {
		return flightNode
	}
	return flightReady
}

func (b *inflightBudget) grant(ss *session, n int64, r int) {
	delta := b.delta(ss, n, r)
	holder := b.holders[ss]
	if b.excess(ss.flight) == (flightUsage{}) {
		holder.lastRelease = time.Now()
	}
	b.holders[ss] = holder
	ss.flight.bytes += n
	ss.flight.requests += r
	b.used.bytes += n
	b.used.requests += r
	b.shared.bytes += delta.bytes
	b.shared.requests += delta.requests
	ip := b.ips[ss.ipKey]
	ip.bytes += delta.bytes
	ip.requests += delta.requests
	if ip != (flightUsage{}) {
		b.ips[ss.ipKey] = ip
	}
}

// pumpLocked wakes ONLY granted ticket owners. Local/IP-blocked tickets
// cannot block other IPs. Once a node ticket is blocked, later excess
// tickets cannot jump it, even if smaller; floor admissions always proceed.
func (b *inflightBudget) pumpLocked() {
	nodeBlocked := false
	pending := b.queue[:0]
	for _, w := range b.queue {
		if w.ss.flightDone || w.ss.ctx.Err() != nil {
			close(w.ready)
			continue
		}
		delta := b.delta(w.ss, w.bytes, w.requests)
		p := b.pressure(w.ss, w.bytes, w.requests)
		floor := delta == (flightUsage{})
		if p == flightNode {
			nodeBlocked = true
		}
		if p == flightReady && (floor || !nodeBlocked) {
			b.grant(w.ss, w.bytes, w.requests)
			w.granted = true
			close(w.ready)
		} else {
			pending = append(pending, w)
		}
	}
	clear(b.queue[len(pending):])
	b.queue = pending
}

func (b *inflightBudget) removeLocked(w *flightTicket) {
	for i, q := range b.queue {
		if q == w {
			copy(b.queue[i:], b.queue[i+1:])
			b.queue[len(b.queue)-1] = nil
			b.queue = b.queue[:len(b.queue)-1]
			return
		}
	}
}

func (b *inflightBudget) reserve(ss *session, n int64) error { return b.acquire(ss, n, 1) }
func (b *inflightBudget) grow(ss *session, n int64) error    { return b.acquire(ss, n, 0) }

// Waiters have private FIFO tickets rather than a broadcast channel. On
// aggregate pressure the largest stalled excess holder is retired; a caller within
// its floor is never timed out or closed because of other sessions.
func (b *inflightBudget) acquire(ss *session, n int64, r int) error {
	b.mu.Lock()
	if ss.flightDone || ss.ctx.Err() != nil {
		b.mu.Unlock()
		return errClientClosed
	}
	if (len(b.queue) == 0 || b.delta(ss, n, r) == (flightUsage{})) && b.pressure(ss, n, r) == flightReady {
		b.grant(ss, n, r)
		b.mu.Unlock()
		return nil
	}
	w := &flightTicket{ss: ss, bytes: n, requests: r, ready: make(chan struct{})}
	b.queue = append(b.queue, w)
	b.pumpLocked()
	b.mu.Unlock()
	timer := time.NewTimer(ss.srv.lim.BufferStall)
	defer timer.Stop()
	for {
		select {
		case <-w.ready:
			b.mu.Lock()
			granted := w.granted
			b.mu.Unlock()
			if granted {
				return nil
			}
			return errClientClosed
		case <-ss.ctx.Done():
			b.mu.Lock()
			if w.granted {
				b.mu.Unlock()
				return nil
			} // closeSession owns its credits
			b.removeLocked(w)
			b.pumpLocked()
			b.mu.Unlock()
			return errClientClosed
		case <-timer.C:
			b.mu.Lock()
			if w.granted {
				b.mu.Unlock()
				return nil
			}
			p := b.pressure(ss, n, r)
			blocker := w
			if p == flightReady {
				for _, head := range b.queue {
					if b.pressure(head.ss, head.bytes, head.requests) == flightNode {
						blocker = head
						p = flightNode
						break
					}
				}
			}
			if p == flightLocal {
				b.removeLocked(w)
				b.pumpLocked()
				b.mu.Unlock()
				return errBufferStall
			}
			// If pressure cleared, grant queued tickets without retiring anyone.
			if p == flightReady {
				b.pumpLocked()
			}
			victim := b.offenderLocked(blocker, p)
			b.mu.Unlock()
			if victim != nil {
				victim.close(errBufferStall)
			}
			timer.Reset(ss.srv.lim.BufferStall)
		}
	}
}

// Compare absolute excess in the exhausted dimension, never total usage:
// guaranteed floors are not contenders and cannot be selected.
func (b *inflightBudget) offenderLocked(w *flightTicket, p flightPressure) *session {
	if p != flightNode && p != flightIP {
		return nil
	}
	now := time.Now()
	stall := w.ss.srv.lim.BufferStall
	if now.Sub(b.lastRetirement) < stall {
		return nil
	}
	// Cancellation can leave workers holding credit. Do not fan out to
	// more holders while a selected holder still owns excess in this pool.
	for ss, holder := range b.holders {
		if holder.retiring && b.excess(ss.flight) != (flightUsage{}) && (p == flightNode || ss.ipKey == w.ss.ipKey) {
			return nil
		}
	}
	var victim *session
	var largest int64
	delta := b.delta(w.ss, w.bytes, w.requests)
	bytesFull := delta.bytes > b.node.bytes-b.shared.bytes
	if p == flightIP {
		bytesFull = delta.bytes > b.ip.bytes-b.ips[w.ss.ipKey].bytes
	}
	for ss, holder := range b.holders {
		if holder.retiring || ss.ctx.Err() != nil || now.Sub(holder.lastRelease) < stall || (p == flightIP && ss.ipKey != w.ss.ipKey) {
			continue
		}
		excess := b.excess(ss.flight)
		size := int64(excess.requests)
		if bytesFull {
			size = excess.bytes
		}
		if size > largest {
			victim, largest = ss, size
		}
	}
	if victim != nil {
		holder := b.holders[victim]
		holder.retiring = true
		b.holders[victim] = holder
		b.lastRetirement = now
	}
	return victim
}

func (b *inflightBudget) release(ss *session, n int64, r int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ss.flightDone {
		return
	}
	b.releaseLocked(ss, n, r)
	b.pumpLocked()
}

func (b *inflightBudget) releaseLocked(ss *session, n int64, r int) {
	if n > 0 || r > 0 {
		holder := b.holders[ss]
		holder.lastRelease = time.Now()
		b.holders[ss] = holder
	}
	before := b.excess(ss.flight)
	ss.flight.bytes -= n
	ss.flight.requests -= r
	after := b.excess(ss.flight)
	freed := flightUsage{before.bytes - after.bytes, before.requests - after.requests}
	b.used.bytes -= n
	b.used.requests -= r
	b.shared.bytes -= freed.bytes
	b.shared.requests -= freed.requests
	ip := b.ips[ss.ipKey]
	ip.bytes -= freed.bytes
	ip.requests -= freed.requests
	if ip == (flightUsage{}) {
		delete(b.ips, ss.ipKey)
	} else {
		b.ips[ss.ipKey] = ip
	}
	if ss.flight == (flightUsage{}) {
		delete(b.holders, ss)
	}
}

func (b *inflightBudget) closeSession(ss *session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ss.flightDone {
		return
	}
	b.releaseLocked(ss, ss.flight.bytes, ss.flight.requests)
	ss.flightDone = true
	b.pumpLocked()
}

func packetCredit(length int64, response int64) int64 {
	return 2*(length+4) + 2*response + requestOverhead
}

func responseLimit(typ byte, length int64) int64 {
	switch typ {
	case 1:
		return 1024 // fixed VERSION extensions
	case 5:
		return readResponseBytes
	case 12:
		return maxResponseBytes
	case 19:
		return readlinkResponseBytes
	case 6, 7, 8, 9, 10, 17:
		return 256
	default:
		return 2*length + 1024
	}
}
