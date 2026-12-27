package nodelink

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// OutboundQueue is the per-node outbound command queue (SPEC-0001
// § Limits: full → the delivery job retries later).
const OutboundQueue = 1024

var (
	// ErrNotConnected means the node has no active Connect stream.
	ErrNotConnected = errors.New("nodelink: node not connected")
	// ErrQueueFull means the node's outbound queue is full.
	ErrQueueFull = errors.New("nodelink: outbound queue full")

	errReplaced   = errors.New("nodelink: stream replaced by a newer one")
	errReenrolled = errors.New("nodelink: node re-enrolled")
	// errShutdown closes the streams of a panel that is stopping
	// (TASK-0301): the nodes reconnect to the restarted panel.
	errShutdown = errors.New("nodelink: panel shutting down")
)

// Registry is the connection registry: which node has which active
// Connect stream in this process. It is the only process-local state of the
// panel (ADR-0026); a second instance later routes through another
// implementation of this interface.
type Registry interface {
	// Send queues a command for the node's active stream without blocking.
	Send(ctx context.Context, nodeID string, cmd *daemonv1.Command) error
	// SendEpoch queues only on the exact enrollment epoch, atomically with lookup.
	SendEpoch(ctx context.Context, nodeID string, epoch int64, cmd *daemonv1.Command) error
	// ConnectedEpoch reports whether the node has an active stream of the
	// exact enrollment epoch.
	ConnectedEpoch(nodeID string, epoch int64) bool
	// CloseNode closes every stream of the node (re-enrollment, D19).
	CloseNode(nodeID string)
	// Attach registers a new stream of node in epoch; an older stream of
	// the node is closed (one active stream per node).
	Attach(nodeID string, epoch int64) *Conn
	// Detach removes conn if it is still the node's active stream.
	Detach(conn *Conn)
	// Reports belong only to the current connection and its Hello session.
	SetUnsupportedNodeSettings(conn *Conn, session int64, fields []string)
	UnsupportedNodeSettings(nodeID string, epoch, session int64) ([]string, bool)
	// TakeBudget takes one inbound message from the node's budget
	// (InboundRate per second, burst InboundBurst) at now and reports
	// whether there was one. The budget is per node and survives stream
	// replacement and reconnects.
	TakeBudget(nodeID string, now time.Time) bool
}

// Conn is one attached Connect stream.
type Conn struct {
	NodeID string
	Epoch  int64

	// Protected by the registry lock. Nil until the first valid report.
	helloSession int64
	unsupported  []string

	out  chan *daemonv1.Command
	done chan struct{}
	once sync.Once
	err  error
}

func newConn(nodeID string, epoch int64) *Conn {
	return &Conn{NodeID: nodeID, Epoch: epoch, out: make(chan *daemonv1.Command, OutboundQueue), done: make(chan struct{})}
}

// Out delivers the queued commands.
func (c *Conn) Out() <-chan *daemonv1.Command { return c.out }

// Done is closed when the registry closed the stream.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err is why the registry closed the stream.
func (c *Conn) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

func (c *Conn) close(err error) {
	c.once.Do(func() {
		c.err = err
		close(c.done)
	})
}

// MemRegistry is the in-process Registry. Its inbound budgets are
// connection accounting of this process like the streams themselves; they
// are kept per node (bounded by the enrolled nodes) and start full after a
// panel restart.
type MemRegistry struct {
	mu      sync.Mutex
	conns   map[string]*Conn
	budgets map[string]*bucket
	closing bool
}

// NewMemRegistry returns an empty registry.
func NewMemRegistry() *MemRegistry {
	return &MemRegistry{conns: map[string]*Conn{}, budgets: map[string]*bucket{}}
}

// TakeBudget implements Registry.
func (r *MemRegistry) TakeBudget(nodeID string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.budgets[nodeID]
	if b == nil {
		b = &bucket{rate: InboundRate, burst: InboundBurst, tokens: InboundBurst, lastFill: now}
		r.budgets[nodeID] = b
	}
	return b.take(now)
}

// bucket is a token bucket on the caller's (injected) clock.
type bucket struct {
	rate     float64
	burst    float64
	tokens   float64
	lastFill time.Time
}

func (b *bucket) take(now time.Time) bool {
	if el := now.Sub(b.lastFill); el > 0 {
		b.tokens = min(b.burst, b.tokens+el.Seconds()*b.rate)
		b.lastFill = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// Attach implements Registry. After Shutdown the new stream is closed at
// once.
func (r *MemRegistry) Attach(nodeID string, epoch int64) *Conn {
	c := newConn(nodeID, epoch)
	r.mu.Lock()
	if r.closing {
		r.mu.Unlock()
		c.close(errShutdown)
		return c
	}
	old := r.conns[nodeID]
	r.conns[nodeID] = c
	r.mu.Unlock()
	if old != nil {
		old.close(errReplaced)
	}
	return c
}

// SetUnsupportedNodeSettings discards a late report from a replaced stream.
func (r *MemRegistry) SetUnsupportedNodeSettings(c *Conn, session int64, fields []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conns[c.NodeID] == c {
		c.helloSession = session
		c.unsupported = append([]string{}, fields...)
	}
}

// UnsupportedNodeSettings distinguishes unknown support from an empty list.
func (r *MemRegistry) UnsupportedNodeSettings(nodeID string, epoch, session int64) ([]string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.conns[nodeID]
	if c == nil || c.Epoch != epoch || c.helloSession != session || c.unsupported == nil {
		return nil, false
	}
	return slices.Clone(c.unsupported), true
}

// Detach implements Registry.
func (r *MemRegistry) Detach(c *Conn) {
	r.mu.Lock()
	if r.conns[c.NodeID] == c {
		delete(r.conns, c.NodeID)
	}
	r.mu.Unlock()
	c.close(nil)
}

// CloseNode implements Registry.
func (r *MemRegistry) CloseNode(nodeID string) {
	r.mu.Lock()
	c := r.conns[nodeID]
	delete(r.conns, nodeID)
	r.mu.Unlock()
	if c != nil {
		c.close(errReenrolled)
	}
}

// Shutdown closes every attached stream and every stream attached later
// (TASK-0301): a stopping panel ends its long-lived NodeLink streams at
// once instead of waiting for the HTTP server's shutdown deadline. Each
// stream's handler answers Unavailable, which the daemon retries with its
// reconnect backoff. It returns the number of streams it closed.
func (r *MemRegistry) Shutdown() int {
	r.mu.Lock()
	r.closing = true
	conns := make([]*Conn, 0, len(r.conns))
	for id, c := range r.conns {
		conns = append(conns, c)
		delete(r.conns, id)
	}
	r.mu.Unlock()
	for _, c := range conns {
		c.close(errShutdown)
	}
	return len(conns)
}

// Send implements Registry.
func (r *MemRegistry) Send(_ context.Context, nodeID string, cmd *daemonv1.Command) error {
	r.mu.Lock()
	c := r.conns[nodeID]
	r.mu.Unlock()
	if c == nil {
		return ErrNotConnected
	}
	select {
	case <-c.done:
		return ErrNotConnected
	default:
	}
	select {
	case c.out <- cmd:
		return nil
	default:
		return ErrQueueFull
	}
}

// SendEpoch pins management delivery to the stream observed by its outbox row.
// Replacing a connection between a DB check and this call cannot route an old
// command to the new enrollment's stream.
func (r *MemRegistry) SendEpoch(_ context.Context, node string, epoch int64, cmd *daemonv1.Command) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.conns[node]
	if c == nil || c.Epoch != epoch {
		return ErrNotConnected
	}
	select {
	case <-c.done:
		return ErrNotConnected
	default:
	}
	select {
	case c.out <- cmd:
		return nil
	default:
		return ErrQueueFull
	}
}

// ConnectedEpoch implements Registry.
func (r *MemRegistry) ConnectedEpoch(nodeID string, epoch int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.conns[nodeID]
	return c != nil && c.Epoch == epoch
}

// Connected reports whether the node has an active stream (tests).
func (r *MemRegistry) Connected(nodeID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conns[nodeID] != nil
}
