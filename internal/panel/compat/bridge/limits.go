package bridge

import (
	"container/list"
	"context"
	"net/netip"
	"sync"
	"time"
)

// The limits of D29 (S-08). They count the connections of this process, which
// holds them.
const (
	maxPerServer = 5   // per key and server
	maxPerNode   = 16  // per user and node, half of what the node gives a user
	maxPerUser   = 50  // per user with all their keys, so a key has no more either
	maxSockets   = 500 // per panel
	maxFrame     = 64 << 10

	// Connections without a ticket: per address (IPv6: /64) and in all. With
	// all of them taken the oldest makes room, so that nobody can lock the
	// others out.
	maxVisitsPerAddress = 10
	maxVisits           = 100

	// maxHandshakes is how many consoles of a node are opened at once; the
	// others wait. The node keeps eight connections from one address that have
	// shown no token yet, and every console comes from the address of the
	// panel. The two that are left are for connections that it has not
	// noticed the end of. A user has at most maxUserHandshakes of them, so
	// that one whose consoles open slowly does not hold up the others.
	maxHandshakes     = 6
	maxUserHandshakes = 2

	maxArgument = 4 << 10 // of an action; a console line has at most 1024 bytes

	commandRate  = 10 // messages with an effect, per second and socket
	commandBurst = 10
	frameRate    = 20 // all messages; beyond it the connection ends
	frameBurst   = 40
)

// sockets counts the open connections for each of their limits.
type sockets struct {
	mu   sync.Mutex
	open map[string]int // by limit.of
}

// limit is how many connections may have something in common.
type limit struct {
	of   string
	most int
}

func newSockets() *sockets { return &sockets{open: map[string]int{}} }

// enter takes a place for a connection of a key of a user to a server.
func (s *sockets) enter(keyID, userID, serverID string) (leave func(), ok bool) {
	return s.take(limit{"panel", maxSockets}, limit{"user " + userID, maxPerUser}, limit{"server " + keyID + " " + serverID, maxPerServer})
}

// enterNode takes the place of the same connection on the node of the server,
// which is known only later.
func (s *sockets) enterNode(userID, nodeID string) (leave func(), ok bool) {
	return s.take(limit{"node " + userID + " " + nodeID, maxPerNode})
}

// take takes a place of every limit or of none. leave gives them back.
func (s *sockets) take(limits ...limit) (leave func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range limits {
		if s.open[l.of] >= l.most {
			return nil, false
		}
	}
	for _, l := range limits {
		s.open[l.of]++
	}
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, l := range limits {
			decrement(s.open, l.of)
		}
	}), true
}

// handshakes bounds the consoles that are opened at the same time, for each
// node on its own: one that is slow holds back no other (S-09).
type handshakes struct{ users, nodes *lanes }

func newHandshakes() *handshakes {
	return &handshakes{users: newLanes(maxUserHandshakes), nodes: newLanes(maxHandshakes)}
}

// take waits for a place of a node, in the order of the calls. A user whose
// places are taken waits for one of them first and is not in the way of others
// meanwhile.
func (h *handshakes) take(ctx context.Context, userID, nodeID string) (done func(), err error) {
	leaveUser, err := h.users.take(ctx, userID+" "+nodeID)
	if err != nil {
		return nil, err
	}
	leaveNode, err := h.nodes.take(ctx, nodeID)
	if err != nil {
		leaveUser()
		return nil, err
	}
	return func() {
		leaveNode()
		leaveUser()
	}, nil
}

// lanes gives everyone who has a name in common a number of places.
type lanes struct {
	places int
	mu     sync.Mutex
	open   map[string]*lane
}

type lane struct {
	places chan struct{}
	users  int // that have a place or wait for one
}

func newLanes(places int) *lanes { return &lanes{places: places, open: map[string]*lane{}} }

// take waits for a place of name, in the order of the calls. done gives it
// back; it may be called more than once.
func (l *lanes) take(ctx context.Context, name string) (done func(), err error) {
	l.mu.Lock()
	entry := l.open[name]
	if entry == nil {
		entry = &lane{places: make(chan struct{}, l.places)}
		l.open[name] = entry
	}
	entry.users++
	l.mu.Unlock()
	leave := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if entry.users--; entry.users == 0 {
			delete(l.open, name)
		}
	}
	select {
	case entry.places <- struct{}{}:
		return sync.OnceFunc(func() {
			<-entry.places
			leave()
		}), nil
	case <-ctx.Done():
		leave()
		return nil, context.Cause(ctx)
	}
}

func decrement[K comparable](m map[K]int, key K) {
	if m[key]--; m[key] == 0 {
		delete(m, key)
	}
}

// lobby holds the connections that have shown no ticket yet.
type lobby struct {
	mu      sync.Mutex
	address map[netip.Prefix]int
	visits  *list.List // the oldest first
}

type visit struct {
	lobby   *lobby
	address netip.Prefix
	place   *list.Element // nil once it left
	// evicted is closed when a newer one takes the place.
	evicted chan struct{}
}

func newLobby() *lobby { return &lobby{address: map[netip.Prefix]int{}, visits: list.New()} }

func (l *lobby) enter(ip netip.Addr) (*visit, bool) {
	v := &visit{lobby: l, address: network(ip), evicted: make(chan struct{})}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.address[v.address] >= maxVisitsPerAddress {
		return nil, false
	}
	if l.visits.Len() >= maxVisits {
		oldest, _ := l.visits.Front().Value.(*visit)
		oldest.remove()
		close(oldest.evicted)
	}
	l.address[v.address]++
	v.place = l.visits.PushBack(v)
	return v, true
}

// leave gives the place back; it may be called more than once.
func (v *visit) leave() {
	v.lobby.mu.Lock()
	defer v.lobby.mu.Unlock()
	v.remove()
}

func (v *visit) remove() {
	if v.place != nil {
		v.lobby.visits.Remove(v.place)
		decrement(v.lobby.address, v.address)
		v.place = nil
	}
}

// network is what the connections of one client are counted by: the address
// with IPv4, its /64 network with IPv6.
func network(ip netip.Addr) netip.Prefix {
	ip = ip.Unmap()
	bits := 32
	if ip.Is6() {
		bits = 64
	}
	p, _ := ip.Prefix(bits)
	return p
}

// bucket is a token bucket of one connection.
type bucket struct {
	rate, burst, tokens float64
	last                time.Time
}

func newBucket(rate, burst float64, now time.Time) bucket {
	return bucket{rate: rate, burst: burst, tokens: burst, last: now}
}

func (b *bucket) allow(now time.Time) bool {
	if passed := now.Sub(b.last); passed > 0 {
		b.tokens, b.last = min(b.burst, b.tokens+passed.Seconds()*b.rate), now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
