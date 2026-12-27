package platform

import (
	"context"
	"errors"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// movingListener is the listener of a service whose address can change while it
// is served. Accept returns the connections of every socket it serves, so the
// one connlimit wrapper around it holds its caps over the previous and the new
// address together (S-08).
type movingListener struct {
	conns chan acceptedConn
	done  chan struct{}
	once  sync.Once
	addr  atomic.Pointer[net.TCPAddr]
	open  openConns
}

type acceptedConn struct {
	conn net.Conn
	err  error
}

func newMovingListener() *movingListener {
	return &movingListener{conns: make(chan acceptedConn), done: make(chan struct{})}
}

// openConns are the connections of a service. They outlive the address they came
// in on, because a session does not care about it, and end when the service is
// off and its last address closes.
type openConns struct {
	mu  sync.Mutex
	off bool
	all map[*openConn]struct{}
}

type openConn struct {
	net.Conn
	in *openConns
}

func (o *openConns) add(c net.Conn) net.Conn {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.off {
		_ = c.Close()
		return c
	}
	if o.all == nil {
		o.all = map[*openConn]struct{}{}
	}
	open := &openConn{Conn: c, in: o}
	o.all[open] = struct{}{}
	return open
}

// Close implements net.Conn.
func (c *openConn) Close() error {
	c.in.mu.Lock()
	delete(c.in.all, c)
	c.in.mu.Unlock()
	return c.Conn.Close()
}

// set turns the service on, or off with the end of every connection.
func (o *openConns) set(on bool) {
	o.mu.Lock()
	o.off = !on
	var end []*openConn
	if o.off {
		end = slices.Collect(maps.Keys(o.all))
	}
	o.mu.Unlock()
	for _, c := range end {
		_ = c.Close()
	}
}

// serve hands the connections of a socket out until the socket is closed.
func (l *movingListener) serve(socket net.Listener) {
	go func() {
		for {
			c, err := socket.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err == nil {
				c = l.open.add(c)
			}
			select {
			case l.conns <- acceptedConn{conn: c, err: err}:
			case <-l.done:
				if c != nil {
					_ = c.Close()
				}
				_ = socket.Close()
				return
			}
		}
	}()
}

// Accept implements net.Listener.
func (l *movingListener) Accept() (net.Conn, error) {
	select {
	case a := <-l.conns:
		return a.conn, a.err
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// Close implements net.Listener; the sockets belong to the service.
func (l *movingListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

// setAddr is the address of a listener that never was open.
func (l *movingListener) setAddr(address string) {
	if a, err := netip.ParseAddrPort(address); err == nil {
		l.addr.Store(net.TCPAddrFromAddrPort(a))
	}
}

// Addr implements net.Listener with the address of the moment. An HTTP server
// without TLS checks at its start that it is a loopback one.
func (l *movingListener) Addr() net.Addr {
	if a := l.addr.Load(); a != nil {
		return a
	}
	return &net.TCPAddr{}
}

// socket is one address a service accepts connections on.
type socket struct {
	net.Listener
	address string // as in the setting
	port    uint16
	closeAt time.Time // of a previous address
}

// listenFunc is net.ListenConfig.Listen; tests replace it.
type listenFunc func(ctx context.Context, network, address string) (net.Listener, error)

// service is the data path or SFTP with the sockets it accepts connections on.
type service struct {
	field    string
	listener *movingListener
	listen   listenFunc
	current  *socket   // nil: off or not open
	missing  string    // the setting while its address cannot be opened
	previous []*socket // still open, the oldest first
}

func newService(field string, listen listenFunc) *service {
	return &service{field: field, listener: newMovingListener(), listen: listen}
}

// address is the setting in use; "" is off.
func (s *service) address() string {
	if s.current == nil {
		return s.missing
	}
	return s.current.address
}

// port is the port of the service: that of its socket, or of its setting while
// it is not open.
func (s *service) port(setting string) uint16 {
	if s.current == nil {
		return listenPort(setting)
	}
	return s.current.port
}

func (s *service) sockets() []*socket {
	if s.current == nil {
		return s.previous
	}
	return append(slices.Clone(s.previous), s.current)
}

func (s *service) open(ctx context.Context, address string) (*socket, error) {
	l, err := s.listen(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	bound, err := netip.ParseAddrPort(l.Addr().String())
	if err != nil {
		_ = l.Close()
		return nil, err
	}
	return &socket{Listener: l, address: address, port: bound.Port()}, nil
}

// move is a prepared change of the address. Until commit the service uses its
// sockets as before, and undo takes it back.
type move struct {
	service *service
	next    *socket // nil: off
	reused  bool    // next is still open from before
	closed  []*socket
}

// prepare binds the new address of the service. nil is no change.
func (s *service) prepare(ctx context.Context, address string) (*move, error) {
	if address == s.address() {
		return nil, nil //nolint:nilnil // no change is not an error
	}
	m := &move{service: s}
	if address == "" {
		return m, nil
	}
	if i := slices.IndexFunc(s.previous, func(p *socket) bool { return p.address == address }); i >= 0 {
		m.next, m.reused = s.previous[i], true
		return m, nil
	}
	var err error
	m.next, err = s.open(ctx, address)
	if !errors.Is(err, syscall.EADDRINUSE) {
		return m, err
	}
	// The kernel does not bind an address of a port next to the wildcard of
	// the same port. If the service itself has the port, its socket makes way
	// for a moment.
	port := listenPort(address)
	for _, p := range s.sockets() {
		if p.port == port {
			_ = p.Close()
			m.closed = append(m.closed, p)
		}
	}
	if len(m.closed) == 0 {
		return m, err
	}
	if m.next, err = s.open(ctx, address); err != nil {
		return m, errors.Join(err, m.undo(ctx))
	}
	return m, nil
}

// errListenerLost is an address that could not be bound again. The daemon ends
// with it and binds its listeners at the next start.
var errListenerLost = errors.New("halvod: a listener was lost")

// undo takes the prepared change back.
func (m *move) undo(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if m.next != nil && !m.reused {
		_ = m.next.Close()
	}
	var lost error
	for _, p := range m.closed {
		again, err := m.service.open(ctx, p.address)
		if err != nil {
			if p == m.service.current {
				lost = errors.Join(errListenerLost, err)
			} else {
				m.service.previous = slices.DeleteFunc(m.service.previous, func(o *socket) bool { return o == p })
			}
			continue
		}
		p.Listener = again.Listener
		m.service.listener.serve(p.Listener)
	}
	return lost
}

// commit serves the new address. The previous one stays open until closeAt; the
// zero time closes it now.
func (m *move) commit(closeAt time.Time) {
	if m == nil {
		return
	}
	s, before := m.service, m.service.current
	s.previous = slices.DeleteFunc(s.previous, func(p *socket) bool { return p == m.next || slices.Contains(m.closed, p) })
	s.current, s.missing = m.next, ""
	if m.next != nil {
		if a, ok := m.next.Addr().(*net.TCPAddr); ok {
			s.listener.addr.Store(a)
		}
	}
	if m.next != nil && !m.reused {
		s.listener.serve(m.next.Listener)
	}
	switch {
	case before == nil || slices.Contains(m.closed, before):
	case closeAt.IsZero():
		_ = before.Close()
	default:
		before.closeAt = closeAt
		s.previous = append(s.previous, before)
	}
	s.listener.open.set(len(s.sockets()) > 0)
}

// closeOldest closes the previous address that is open the longest.
func (s *service) closeOldest() {
	_ = s.previous[0].Close()
	s.previous = slices.Delete(s.previous, 0, 1)
	s.listener.open.set(len(s.sockets()) > 0)
}

func (s *service) close() {
	for _, p := range s.sockets() {
		_ = p.Close()
	}
	_ = s.listener.Close()
}
