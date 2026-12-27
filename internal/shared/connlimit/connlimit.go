// Package connlimit is the one connection cap of SPEC-0014 D3 (D-SYS-12,
// S-08, S-09) for the panel's and the daemon's listeners: Accept hands out
// at most Cap open connections; a connection over the cap waits up to Wait
// for a slot (bounded by Overflow waiting connections) and is then passed
// to Reject; one client (IPv4 address or IPv6 /64) holds at most PerKey
// connections; while the cap is full, connections without traffic for
// IdleUnderPressure are closed to make room. Temporary accept errors
// (EMFILE, …) never reach the consumer. The callers only choose the shares
// of RLIMIT_NOFILE (RaiseNoFile) and the options.
package connlimit

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"
)

const (
	// rejectTimeout bounds answering one rejected connection (TLS
	// handshake and the 503).
	rejectTimeout = 2 * time.Second
	// reapEvery bounds the idle scans: a flood of connections over the cap
	// does not scan every slot each time.
	reapEvery = time.Second
)

// Listener wraps a listener with a connection cap.
type Listener struct {
	inner    net.Listener
	cap      int
	slots    chan struct{}
	waiting  chan struct{}
	wait     time.Duration
	reject   func(net.Conn)
	ready    chan accepted
	done     chan struct{}
	once     sync.Once
	rejected atomic.Uint64
	// perKey bounds the open, waiting and rejecting connections of one
	// client key (IPv4 address or IPv6 /64); 0 is no bound.
	perKey    int
	share     func(netip.Addr) int
	keyReject bool
	keysMu    sync.Mutex
	keys      map[string]int
	transient atomic.Uint64
	// idle > 0 tracks the handed-out connections for reapIdle.
	idle     time.Duration
	openMu   sync.Mutex
	open     map[*conn]struct{}
	lastReap time.Time
	reaped   atomic.Uint64
}

type accepted struct {
	conn net.Conn
	err  error
}

// Options configure a Listener.
type Options struct {
	// Cap is the number of open connections Accept hands out (≥ 1).
	Cap int
	// Wait is how long a connection over the cap waits for a slot; 0
	// rejects at once.
	Wait time.Duration
	// Overflow bounds the connections waiting or being rejected; beyond
	// it a connection is closed at once. 0 means max(1, Cap/100).
	Overflow int
	// Reject answers and closes a connection that got no slot; nil
	// closes it.
	Reject func(net.Conn)
	// PerKey bounds the connections of one client (IPv4 address or IPv6
	// /64, S-08): beyond it a new connection is closed at once, without
	// waiting or an answer. 0 is no bound.
	PerKey int
	// Share raises the bound of a client above PerKey: a trusted proxy
	// carries the connections of all its visitors. It is asked once for each
	// new connection, with the unmapped address. A larger answer counts this
	// address alone, apart from its IPv6 /64; any other one keeps PerKey. Nil
	// is PerKey for every client.
	Share func(client netip.Addr) int
	// RejectOverKey passes a connection beyond PerKey to Reject at once
	// (within the Overflow bound) instead of closing it silently: the
	// panel answers 503 so that a browser behind a busy NAT sees why.
	RejectOverKey bool
	// IdleUnderPressure: while the cap is full, handed-out connections
	// without traffic for this long (a stalled TLS handshake, an idle
	// keep-alive) are closed so that waiting connections get their slots.
	// 0 never closes a connection (SFTP sessions idle legitimately).
	IdleUnderPressure time.Duration
}

// New wraps inner. Close closes inner.
func New(inner net.Listener, o Options) *Listener {
	if o.Cap < 1 {
		o.Cap = 1
	}
	if o.Overflow < 1 {
		o.Overflow = max(1, o.Cap/100)
	}
	if o.Reject == nil {
		o.Reject = func(c net.Conn) { _ = c.Close() }
	}
	l := &Listener{inner: inner, cap: o.Cap, slots: make(chan struct{}, o.Cap), waiting: make(chan struct{}, o.Overflow), wait: o.Wait,
		reject: o.Reject, ready: make(chan accepted), done: make(chan struct{}), perKey: o.PerKey, share: o.Share, keyReject: o.RejectOverKey, keys: map[string]int{},
		idle: o.IdleUnderPressure, open: map[*conn]struct{}{}}
	go l.acceptLoop()
	return l
}

// unavailable is the answer to an HTTP connection over the cap: a bare 503
// without a problem body (no catalog code fits a connection refusal; the
// request is never read).
const unavailable = "HTTP/1.1 503 Service Unavailable\r\nRetry-After: 1\r\nConnection: close\r\nContent-Length: 0\r\n\r\n"

// ServiceUnavailable is the Reject of an HTTP listener: it answers 503 and
// closes the connection. With tlsConfig the answer is sent over TLS as
// HTTP/1.1 (the listener sits below the TLS layer); nil answers in
// cleartext.
func ServiceUnavailable(tlsConfig *tls.Config) func(net.Conn) {
	var config *tls.Config
	if tlsConfig != nil {
		config = tlsConfig.Clone()
		config.NextProtos = []string{"http/1.1"}
	}
	return func(c net.Conn) {
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(rejectTimeout))
		if config != nil {
			ctx, cancel := context.WithTimeout(context.Background(), rejectTimeout)
			defer cancel()
			t := tls.Server(c, config)
			if t.HandshakeContext(ctx) != nil {
				return
			}
			_, _ = t.Write([]byte(unavailable))
			_ = t.CloseWrite()
			return
		}
		_, _ = c.Write([]byte(unavailable))
	}
}

// temporary reports an accept error the listener absorbs.
func temporary(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout() || errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) ||
		errors.Is(err, syscall.ENOBUFS) || errors.Is(err, syscall.ENOMEM)
}

func (l *Listener) acceptLoop() {
	retry := backoff.New(5*time.Millisecond, time.Second)
	for {
		c, err := l.inner.Accept()
		if err != nil {
			if temporary(err) {
				// Never handed to the consumer, whose accept loop may end
				// on any error (the SFTP server does, and with it halvod);
				// back off and accept again, so the loop never spins either.
				l.transient.Add(1)
				if !backoff.WaitChan(l.done, retry.Next()) {
					return
				}
				continue
			}
			l.deliver(accepted{err: err})
			return
		}
		retry.Reset()
		release, ok := l.claim(c)
		if !ok {
			l.rejected.Add(1)
			l.refuse(c)
			continue
		}
		c = &keyed{Conn: c, release: release}
		select {
		case l.slots <- struct{}{}:
			l.deliverConn(c)
			continue
		default:
		}
		l.reapIdle()
		select {
		case l.waiting <- struct{}{}:
			go l.queue(c)
		default:
			l.rejected.Add(1)
			_ = c.Close()
		}
	}
}

// refuse handles a connection beyond its client's share: Reject within the
// Overflow bound with RejectOverKey, else (and beyond the bound) Close.
func (l *Listener) refuse(c net.Conn) {
	if l.keyReject {
		select {
		case l.waiting <- struct{}{}:
			go func() {
				defer func() { <-l.waiting }()
				l.reject(c)
			}()
			return
		default:
		}
	}
	_ = c.Close()
}

// queue waits up to Wait for a slot, then rejects.
func (l *Listener) queue(c net.Conn) {
	defer func() { <-l.waiting }()
	if l.wait > 0 {
		t := time.NewTimer(l.wait)
		defer t.Stop()
		select {
		case l.slots <- struct{}{}:
			l.deliverConn(c)
			return
		case <-t.C:
		case <-l.done:
			_ = c.Close()
			return
		}
	}
	l.rejected.Add(1)
	l.reject(c)
}

func (l *Listener) deliverConn(c net.Conn) {
	lc := &conn{Conn: c, l: l}
	if l.idle > 0 {
		lc.touch()
		l.openMu.Lock()
		l.open[lc] = struct{}{}
		l.openMu.Unlock()
	}
	if !l.deliver(accepted{conn: lc}) {
		_ = lc.Close()
	}
}

func (l *Listener) deliver(a accepted) bool {
	select {
	case l.ready <- a:
		return true
	case <-l.done:
		return false
	}
}

func (l *Listener) release(c *conn) {
	if l.idle > 0 {
		l.openMu.Lock()
		delete(l.open, c)
		l.openMu.Unlock()
	}
	<-l.slots
}

// reapIdle closes the handed-out connections without traffic for
// IdleUnderPressure; it runs while the cap is full, at most once per
// reapEvery. Their slots come back through Close.
func (l *Listener) reapIdle() {
	if l.idle <= 0 {
		return
	}
	now := time.Now()
	cutoff := now.Add(-l.idle).UnixNano()
	var idle []*conn
	l.openMu.Lock()
	if now.Sub(l.lastReap) < reapEvery {
		l.openMu.Unlock()
		return
	}
	l.lastReap = now
	for c := range l.open {
		if c.last.Load() < cutoff {
			idle = append(idle, c)
		}
	}
	l.openMu.Unlock()
	for _, c := range idle {
		l.reaped.Add(1)
		_ = c.Close()
	}
}

// Accept returns the next connection within the cap.
func (l *Listener) Accept() (net.Conn, error) {
	select {
	case a := <-l.ready:
		return a.conn, a.err
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// Close closes the inner listener; open connections stay open.
func (l *Listener) Close() error {
	var err error
	l.once.Do(func() {
		close(l.done)
		err = l.inner.Close()
	})
	return err
}

// Addr is the inner listener's address.
func (l *Listener) Addr() net.Addr { return l.inner.Addr() }

// Cap is the number of open connections Accept hands out.
func (l *Listener) Cap() int { return l.cap }

// PerKey is the per-client bound (0: none).
func (l *Listener) PerKey() int { return l.perKey }

// Open is the number of handed-out connections not yet closed.
func (l *Listener) Open() int { return len(l.slots) }

// Rejected counts the connections answered or closed over the cap.
func (l *Listener) Rejected() uint64 { return l.rejected.Load() }

// Transient counts the temporary accept errors absorbed (EMFILE, …).
func (l *Listener) Transient() uint64 { return l.transient.Load() }

// Reaped counts the idle connections closed under pressure.
func (l *Listener) Reaped() uint64 { return l.reaped.Load() }

// clientAddr is the unmapped IP address of a remote address, invalid for a
// non-IP address.
func clientAddr(a net.Addr) netip.Addr {
	var ip netip.Addr
	switch addr := a.(type) {
	case *net.TCPAddr:
		ip, _ = netip.AddrFromSlice(addr.IP)
	default:
		if ap, err := netip.ParseAddrPort(a.String()); err == nil {
			ip = ap.Addr()
		}
	}
	return ip.Unmap()
}

// clientKey is the per-client key of a remote address: the IPv4 address or
// the IPv6 /64; "" for a non-IP address (no per-client bound).
func clientKey(a net.Addr) string {
	ip := clientAddr(a)
	switch {
	case ip.Is4():
		return ip.String()
	case ip.Is6():
		p, _ := ip.Prefix(64)
		return p.String()
	}
	return ""
}

// claim counts c against its client's bound; release undoes it once.
func (l *Listener) claim(c net.Conn) (func(), bool) {
	key, bound := "", l.perKey
	if bound > 0 && c.RemoteAddr() != nil {
		key = clientKey(c.RemoteAddr())
	}
	if key == "" {
		return func() {}, true
	}
	if l.share != nil {
		ip := clientAddr(c.RemoteAddr())
		if n := l.share(ip); n > bound {
			key, bound = "="+ip.String(), n
		}
	}
	l.keysMu.Lock()
	defer l.keysMu.Unlock()
	if l.keys[key] >= bound {
		return nil, false
	}
	l.keys[key]++
	var once sync.Once
	return func() {
		once.Do(func() {
			l.keysMu.Lock()
			defer l.keysMu.Unlock()
			if l.keys[key]--; l.keys[key] <= 0 {
				delete(l.keys, key)
			}
		})
	}, true
}

// keyed releases its client count at the first Close, whether it was
// handed out, rejected or closed while waiting.
type keyed struct {
	net.Conn
	release func()
}

func (c *keyed) Close() error {
	err := c.Conn.Close()
	c.release()
	return err
}

// conn releases its slot once, at the first Close, and records its last
// traffic for reapIdle.
type conn struct {
	net.Conn
	l    *Listener
	last atomic.Int64
	once sync.Once
}

func (c *conn) touch() { c.last.Store(time.Now().UnixNano()) }

func (c *conn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && c.l.idle > 0 {
		c.touch()
	}
	return n, err
}

func (c *conn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 && c.l.idle > 0 {
		c.touch()
	}
	return n, err
}

func (c *conn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { c.l.release(c) })
	return err
}
