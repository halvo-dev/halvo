// Package connlimit is the one connection cap of SPEC-0014 D3 (D-SYS-12,
// S-08, S-09) for the panel's and the daemon's listeners: Accept hands out
// at most Cap open connections; a connection over the cap waits up to Wait
// for a slot (bounded by Overflow waiting connections) and is then passed
// to Reject; one client (IPv4 address or IPv6 /64) holds at most PerKey
// connections, and with InProgress or Identified its new connection takes the
// place of one that it left open; while the cap is full, connections without traffic for
// IdleUnderPressure are closed to make room. Temporary accept errors
// (EMFILE, …) never reach the consumer. The callers only choose the shares
// of RLIMIT_NOFILE (RaiseNoFile) and the options.
package connlimit

import (
	"container/list"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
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
	// keptPerUser is how many connections of one client address the requests of
	// one user keep at most (Identified).
	keptPerUser = 16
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
	// inProgress: the handler tells which connections stay for their requests
	// (InProgress, Identified).
	inProgress atomic.Bool
	keysMu     sync.Mutex
	keys       map[string]*client
	transient  atomic.Uint64
	// idle > 0 tracks the handed-out connections for reapIdle.
	idle     time.Duration
	openMu   sync.Mutex
	open     map[*conn]struct{}
	lastReap time.Time
	reaped   atomic.Uint64
	// displaced counts the connections that made room for a new one of their
	// client.
	displaced atomic.Uint64
	unsent    func(net.Conn) uint64 // unsent; tests replace it
}

type accepted struct {
	conn net.Conn
	err  error
}

// client is what one client key holds; keysMu guards it.
type client struct {
	key   string
	bound int
	conns int // open, waiting for a slot and being rejected
	// waiting are its handed-out connections (*conn) that no request keeps, the
	// one that has been waiting the longest first.
	waiting list.List
	// users has, for each user, how many of its open connections the requests of
	// this user keep, and shared how many the requests of all users keep: one
	// with requests of two users counts for both and once here.
	users  map[string]int
	shared int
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
	// waiting or an answer, unless InProgress or Identified finds one that can go
	// instead.
	// 0 is no bound.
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
		reject: o.Reject, ready: make(chan accepted), done: make(chan struct{}), perKey: o.PerKey, share: o.Share, keyReject: o.RejectOverKey, keys: map[string]*client{},
		idle: o.IdleUnderPressure, open: map[*conn]struct{}{}, unsent: unsent}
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
		owner, ok := l.claim(c)
		if !ok {
			l.rejected.Add(1)
			l.refuse(c)
			continue
		}
		k := &keyed{Conn: c, l: l, client: owner}
		select {
		case l.slots <- struct{}{}:
			l.deliverConn(k)
			continue
		default:
		}
		l.reapIdle()
		select {
		case l.waiting <- struct{}{}:
			go l.queue(k)
		default:
			l.rejected.Add(1)
			_ = k.Close()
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
func (l *Listener) queue(c *keyed) {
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

func (l *Listener) deliverConn(c *keyed) {
	lc := &conn{Conn: c, l: l, client: c.client}
	if l.idle > 0 {
		lc.touch()
		l.openMu.Lock()
		l.open[lc] = struct{}{}
		l.openMu.Unlock()
	}
	// The last step: from here on a new connection can take its place, and what
	// Close takes back has to be there.
	if lc.client != nil {
		l.keysMu.Lock()
		lc.wait()
		l.keysMu.Unlock()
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
// reapEvery. Their slots come back through Close. A connection stays when a
// request of somebody with an identity keeps it: a node sends nothing between
// two heartbeats, nor does a console without output.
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
		if c.spare() {
			l.reaped.Add(1)
			_ = c.Close()
		}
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

// Displaced counts the connections closed for a new one of their client.
func (l *Listener) Displaced() uint64 { return l.displaced.Load() }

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

// claim counts c against its client's bound. At the bound it closes connections
// of the client that wait, and reports false when there is none. The client is
// nil without a bound.
func (l *Listener) claim(c net.Conn) (*client, bool) {
	key, bound := "", l.perKey
	if bound > 0 && c.RemoteAddr() != nil {
		key = clientKey(c.RemoteAddr())
	}
	if key == "" {
		return nil, true
	}
	if l.share != nil {
		ip := clientAddr(c.RemoteAddr())
		if n := l.share(ip); n > bound {
			key, bound = "="+ip.String(), n
		}
	}
	for {
		owner, victim := l.count(key, bound)
		if victim == nil {
			return owner, owner != nil
		}
		l.displaced.Add(1)
		_ = victim.Close()
	}
}

// count adds a connection to a client below its bound. At the bound it returns
// the connection of the client that has been waiting the longest, or nothing.
func (l *Listener) count(key string, bound int) (*client, *conn) {
	l.keysMu.Lock()
	defer l.keysMu.Unlock()
	owner := l.keys[key]
	if owner == nil {
		owner = &client{key: key, users: map[string]int{}}
		l.keys[key] = owner
	}
	owner.bound = bound
	if owner.conns < bound {
		owner.conns++
		return owner, nil
	}
	if first := owner.waiting.Front(); first != nil && l.inProgress.Load() {
		victim, _ := first.Value.(*conn)
		victim.shut() // a request that comes in now is not served any more
		return nil, victim
	}
	return nil, nil
}

// InProgress wraps the handler of the HTTP server on l and turns on that a
// client at its bound gets a place for its new connection: the one of its
// connections that has been without a request for the longest is closed. It has
// not finished the TLS handshake or its first request, or it is kept alive after
// the last one. A connection stays as long as next serves a request on it: an
// upload, a download or a WebSocket, however slow.
//
// Without that a client keeps its neighbors behind the same address out with
// connections that it leaves open (S-09). To do so it now has to open its whole
// bound in the time that a neighbor needs to send a request, or to have that
// many requests served at a time, which next limits.
//
// What the server still does after next returned does not count: it reads the
// rest of the body and waits until the client takes the end of the answer. A
// client can draw out both for a request that was refused. The end of a large
// answer is the exception (Answered). A handler that goes on waiting for a
// client that it has refused calls LetGo.
//
// After the check of an identity, and of what this identity may have at a time,
// next calls KeepForNode or KeepForUser. Only then does the connection also stay
// when it is idle while the cap is full.
func (l *Listener) InProgress(next http.Handler) http.Handler { return l.handler(next, true) }

// Identified is InProgress for a server whose requests have to show who sends
// them: a request keeps its connection only from KeepForNode or KeepForUser on
// until it ends. Until then the connection waits like one without a request,
// and so it does the whole time when nobody calls them. A client address then
// cannot keep a node behind the same address out with requests that it draws
// out: it needs an identity for that, and the users of one address keep at most
// half of its bound.
//
// What InProgress says about the time after next returned applies here as well.
func (l *Listener) Identified(next http.Handler) http.Handler { return l.handler(next, false) }

// handler serves requests with next. keeps: from the start, for whoever it is.
func (l *Listener) handler(next http.Handler, keeps bool) http.Handler {
	l.inProgress.Store(true)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := r.Context().Value(http.LocalAddrContextKey).(localAddr)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		req := &request{conn: a.conn, sent: a.conn.out.sent.Load()}
		if r.ProtoMajor > 1 { // the connection has several answers at a time
			req.answer = newAnswer(w, r)
			w = req.answer
		}
		if keeps && !req.keep("", false) || !a.conn.stays() {
			panic(http.ErrAbortHandler) // nobody can get the answer any more
		}
		defer req.returned()
		ctx := context.WithValue(r.Context(), requestKey{}, req)
		next.ServeHTTP(w, r.WithContext(ctx))
		Answered(ctx, w)
	})
}

// LetGo ends what the request of ctx keeps, while its handler goes on: its
// connection waits from here on like one without a request. A handler calls it
// for a client without an identity that has lost its place, but may still get a
// proper end.
func LetGo(ctx context.Context) {
	if req, ok := ctx.Value(requestKey{}).(*request); ok {
		req.end()
	}
}

// KeepForNode keeps the connection of the request that ctx belongs to until the
// request ends. Call it for a node that has proven its identity, never for one
// that only names itself. False means that the connection has already made room
// for another one: end the request, nobody gets its answer. Without a listener
// it does nothing and reports true. With InProgress the request keeps its
// connection already, and from here on also an idle one while the cap is full.
func KeepForNode(ctx context.Context) bool { return keep(ctx, "") }

// KeepForUser is KeepForNode for a user whose session or key has been checked.
// The user is the account, whatever number of sessions and keys it has.
//
// Everybody with a server on a node may have an account. So the requests of one
// user keep at most keptPerUser connections of a client address, and not more
// than a quarter of its bound, and those of all users at most half of it. A
// request beyond that is served all the same; its connection only goes on
// waiting. The other half can always make room for a node.
//
// With InProgress these bounds are only for the end of a large answer
// (Answered). Until the handler has returned, the caller bounds the requests of
// a user.
func KeepForUser(ctx context.Context, user string) bool {
	if user == "" {
		return true // nobody has been identified
	}
	return keep(ctx, user)
}

// SeenNode reports whether a node has proven its identity on the connection of
// ctx before. It says nothing about who sends this request, whose identity still
// has to be checked: a reverse proxy can have requests of several clients on a
// connection.
func SeenNode(ctx context.Context) bool {
	req, ok := ctx.Value(requestKey{}).(*request)
	return ok && req.conn.node.Load()
}

func keep(ctx context.Context, user string) bool {
	req, ok := ctx.Value(requestKey{}).(*request)
	return !ok || req.keep(user, true)
}

type requestKey struct{}

// request is a request that InProgress or Identified serves.
type request struct {
	conn   *conn
	sent   uint64  // by conn before the request
	answer *answer // with HTTP/2
	// keysMu guards the rest.
	keeps      bool
	identified bool
	of         string // the user that has been identified; empty for a node
	user       string // whose place it has; empty for a node and with InProgress
}

// keep takes the connection out of the waiting ones, for a user only within the
// bounds. It reports false when the connection is closed. identified: somebody
// has proven an identity, and user is empty for a node.
func (r *request) keep(user string, identified bool) bool {
	c := r.conn
	c.l.keysMu.Lock()
	defer c.l.keysMu.Unlock()
	if c.closed {
		return false
	}
	if !r.keeps {
		if user != "" && !c.enter(user) {
			return true
		}
		r.keeps, r.user = true, user
		c.requests++
		c.leave()
	}
	if identified && !r.identified {
		r.identified, r.of = true, user
		c.identified++
		if user == "" {
			c.node.Store(true)
		}
	}
	return true
}

// end gives back what keep took.
func (r *request) end() {
	r.conn.l.keysMu.Lock()
	defer r.conn.l.keysMu.Unlock()
	r.endLocked()
}

func (r *request) endLocked() {
	c := r.conn
	if !r.keeps {
		return
	}
	r.keeps = false
	if r.user != "" {
		c.exit(r.user)
	}
	if r.identified {
		r.identified = false
		c.identified--
	}
	c.requests--
	c.wait()
}

// localAddr is the local address of a connection, which the HTTP server puts
// into the context of its requests, with the connection.
type localAddr struct {
	net.Addr
	conn *conn
}

// keyed releases its client count at the first Close, whether it was
// handed out, rejected or closed while waiting.
type keyed struct {
	net.Conn
	l      *Listener
	client *client
	once   sync.Once
}

func (c *keyed) Close() error {
	err := c.Conn.Close()
	if c.client != nil {
		c.once.Do(func() {
			c.l.keysMu.Lock()
			defer c.l.keysMu.Unlock()
			if c.client.conns--; c.client.conns <= 0 {
				delete(c.l.keys, c.client.key)
			}
		})
	}
	return err
}

// conn releases its slot once, at the first Close, and records its last
// traffic for reapIdle.
type conn struct {
	net.Conn
	l      *Listener
	client *client
	last   atomic.Int64
	out    output
	node   atomic.Bool // SeenNode
	once   sync.Once
	// keysMu guards the rest.
	requests   int            // those that keep c; HTTP/2 has several at a time
	identified int            // those of them of somebody with an identity
	users      map[string]int // those of them that have a place of a user, by user
	waiting    *list.Element  // in client.waiting; nil with a request that keeps c
	closed     bool
}

// wait puts c at the end of the waiting connections of its client if no request
// keeps it, with keysMu held.
func (c *conn) wait() {
	if c.requests == 0 && !c.closed {
		c.waiting = c.client.waiting.PushBack(c)
	}
}

// leave takes c out of them, with keysMu held.
func (c *conn) leave() {
	if c.waiting != nil {
		c.client.waiting.Remove(c.waiting)
		c.waiting = nil
	}
}

// enter counts a request of user on c. With HTTP/2 a proxy can have requests of
// several users on it. It reports false when the user or all users together keep
// as many connections as they may, with keysMu held.
func (c *conn) enter(user string) bool {
	if c.users[user] == 0 {
		if c.client.users[user] >= max(1, min(keptPerUser, c.client.bound/4)) || len(c.users) == 0 && c.client.shared >= c.client.bound/2 {
			return false
		}
		if len(c.users) == 0 {
			c.users = map[string]int{}
			c.client.shared++
		}
		c.client.users[user]++
	}
	c.users[user]++
	return true
}

// exit ends a request that enter counted, with keysMu held.
func (c *conn) exit(user string) {
	if c.closed {
		return // shut has given back all places
	}
	if c.users[user]--; c.users[user] == 0 {
		c.free(user)
	}
}

// free gives back the place of user on c, with keysMu held.
func (c *conn) free(user string) {
	delete(c.users, user)
	if len(c.users) == 0 {
		c.client.shared--
	}
	if c.client.users[user]--; c.client.users[user] == 0 {
		delete(c.client.users, user)
	}
}

// shut is the end of c for its client, with keysMu held: it waits no longer and
// has no places, also while a request on it still runs.
func (c *conn) shut() {
	c.closed = true
	c.leave()
	for user := range c.users {
		c.free(user)
	}
}

// spare shuts c if no request of somebody with an identity keeps it.
func (c *conn) spare() bool {
	c.l.keysMu.Lock()
	defer c.l.keysMu.Unlock()
	if c.identified > 0 {
		return false
	}
	c.shut()
	return true
}

// stays reports whether c is still open for a request.
func (c *conn) stays() bool {
	c.l.keysMu.Lock()
	defer c.l.keysMu.Unlock()
	return !c.closed
}

// LocalAddr implements net.Conn.
func (c *conn) LocalAddr() net.Addr {
	if c.client == nil || !c.l.inProgress.Load() {
		return c.Conn.LocalAddr()
	}
	return localAddr{Addr: c.Conn.LocalAddr(), conn: c}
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
	n, err := c.out.write(c.Conn, p)
	if n > 0 && c.l.idle > 0 {
		c.touch()
	}
	return n, err
}

func (c *conn) Close() error {
	if c.client != nil {
		c.l.keysMu.Lock()
		c.shut()
		c.l.keysMu.Unlock()
	}
	err := c.Conn.Close()
	c.once.Do(func() { c.l.release(c) })
	return err
}
