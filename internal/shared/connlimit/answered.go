package connlimit

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// heldBack is how much of a body net/http keeps at most until the handler has
	// returned: its write buffer, or a DATA frame of HTTP/2.
	heldBack = 4 << 10
	// firstLook and lastLook are the shortest and the longest time between two
	// looks at what a client still has to take (trail). Each one doubles it.
	firstLook = 10 * time.Millisecond
	lastLook  = 250 * time.Millisecond
	// writesToEnd is how many writes on a busy connection of HTTP/2 the end of an
	// answer has to wait for at most: the server takes the streams in turn, and
	// the last frame may still be in its buffer after its turn.
	writesToEnd = 8
	// noDeadline is how long a client may take the end of an answer when the
	// server may write without a deadline.
	noDeadline = 30 * time.Second
)

// Answered ends a large answer: it waits until the server has passed all of it
// on. InProgress and Identified call it when the handler has returned. Without
// it a slow client loses the last bytes of a download when its address needs the
// place.
//
// A handler that counts the requests of a user calls it itself, with its w,
// before the request counts no more. A client that does not take the end of its
// answers would otherwise keep connections that count for nobody. It waits as
// long as the write deadline of w allows, and not at all after the end of ctx.
//
// Then the operating system has the rest, or with HTTP/2 also a buffer of the
// server. Closing the connection now can still cost the client the rest: a
// socket that is closed answers what the client goes on sending, which are the
// window updates of HTTP/2, with a reset. So a request of somebody with an
// identity keeps its connection until the system of the client has everything
// (trail), for a user only within the bounds of KeepForUser, and until the write
// deadline at the latest.
//
// A small answer, which net/http still has as a whole, is left alone. A client
// that has read the answers before it gets it at once. For one that has not, the
// server would wait here, and anybody can get such answers, without a token.
// They also get their Content-Length only when the handler has returned.
func Answered(ctx context.Context, w http.ResponseWriter) {
	req, ok := ctx.Value(requestKey{}).(*request)
	if !ok || !req.large() || ctx.Err() != nil {
		return
	}
	if _, err := w.Write(nil); errors.Is(err, http.ErrHijacked) {
		return // the handler has sent everything itself, and a flush would panic
	}
	_ = http.NewResponseController(w).Flush() // net/http sees an error, too
}

// large reports whether the answer is larger than what net/http holds back: a
// part of it has gone out then.
func (r *request) large() bool {
	if r.answer != nil {
		return r.answer.size > heldBack
	}
	return r.conn.out.sent.Load()-r.sent >= heldBack
}

// returned is the end of the handler. What keep took comes back now, or when the
// client has the end of its answer.
func (r *request) returned() {
	if !r.large() || !r.stays() {
		r.end()
		return
	}
	begun := r.conn.out.begun.Load()
	t := &trail{request: r, until: r.deadline(), first: begun, begun: begun, wait: firstLook}
	time.AfterFunc(t.wait, t.look)
}

// stays reports whether the request goes on keeping its connection after its
// handler. Until then the caller of InProgress has bounded the requests of a
// user, from here on the listener does.
func (r *request) stays() bool {
	c := r.conn
	c.l.keysMu.Lock()
	defer c.l.keysMu.Unlock()
	if c.closed || !r.keeps || !r.identified {
		return false
	}
	if r.user != r.of {
		if !c.enter(r.of) {
			return false
		}
		r.user = r.of
	}
	return true
}

// deadline is the time until which the server may write the answer.
func (r *request) deadline() time.Time {
	of := &r.conn.out.deadline
	if r.answer != nil {
		of = &r.answer.deadline
	}
	if t := of.load(); !t.IsZero() {
		return t
	}
	return time.Now().Add(noDeadline)
}

// trail follows the end of an answer to its client, after the handler. The
// server does not say when it has written the end, and the operating system not
// when the client has it, so trail looks from time to time.
type trail struct {
	*request
	until time.Time
	wait  time.Duration // since the last look
	first uint64        // writes on the connection until the handler returned
	begun uint64        // and until the last look
	end   uint64        // of the answer, in bytes on the connection; 0 is not known yet
}

func (t *trail) look() {
	c := t.conn
	if t.end == 0 {
		// The server writes the end at once if it can. It has done so when
		// nothing was written since the last look, or enough for others. With
		// HTTP/2 the end goes through other goroutines, and without a free CPU
		// they can take a while: only a look after the longest time tells then.
		begun := c.out.begun.Load()
		quiet := begun == t.begun && c.out.running.Load() == 0 && (t.answer == nil || t.wait == lastLook)
		if quiet || begun-t.first > writesToEnd {
			t.end = c.out.sent.Load()
		}
		t.begun = begun
	}
	if t.end > 0 && c.out.sent.Load() >= t.end+c.l.unsent(c.Conn) || !time.Now().Before(t.until) || !c.stays() {
		t.request.end()
		return
	}
	t.wait = min(2*t.wait, lastLook)
	time.AfterFunc(t.wait, t.look)
}

// output is what the server writes on a connection.
type output struct {
	sent     atomic.Uint64 // bytes
	begun    atomic.Uint64 // writes
	running  atomic.Int64  // writes that have not returned
	deadline moment
}

func (o *output) write(c net.Conn, p []byte) (int, error) {
	o.running.Add(1)
	defer o.running.Add(-1)
	o.begun.Add(1)
	n, err := c.Write(p)
	o.sent.Add(uint64(n)) //nolint:gosec // a count is not negative
	return n, err
}

// SetWriteDeadline implements net.Conn. With HTTP/1 it bounds an answer.
func (c *conn) SetWriteDeadline(t time.Time) error {
	c.out.deadline.store(t)
	return c.Conn.SetWriteDeadline(t)
}

// unsent is how many bytes written to c the other side does not have yet, if the
// operating system tells.
func unsent(c net.Conn) uint64 {
	if k, ok := c.(*keyed); ok {
		c = k.Conn
	}
	s, ok := c.(syscall.Conn)
	if !ok {
		return 0
	}
	raw, err := s.SyscallConn()
	if err != nil {
		return 0
	}
	n := 0
	if raw.Control(func(fd uintptr) { n = sendQueue(int(fd)) }) != nil {
		return 0
	}
	return uint64(max(n, 0))
}

// moment is a time that several goroutines use. The zero time is none.
type moment struct{ nanos atomic.Int64 }

func (m *moment) store(t time.Time) {
	if t.IsZero() {
		m.nanos.Store(0)
		return
	}
	m.nanos.Store(t.UnixNano())
}

func (m *moment) load() time.Time {
	if n := m.nanos.Load(); n != 0 {
		return time.Unix(0, n)
	}
	return time.Time{}
}

// answer counts the bytes of an answer that the handler has written, and knows
// its write deadline. It is only for HTTP/2: with HTTP/1 net/http has to see its
// own writer to close the connection after a body that is too large.
type answer struct {
	http.ResponseWriter
	size     int64
	deadline moment
}

func newAnswer(w http.ResponseWriter, r *http.Request) *answer {
	a := &answer{ResponseWriter: w}
	if srv, ok := r.Context().Value(http.ServerContextKey).(*http.Server); ok && srv.WriteTimeout > 0 {
		a.deadline.store(time.Now().Add(srv.WriteTimeout))
	}
	return a
}

func (a *answer) Write(p []byte) (int, error) {
	n, err := a.ResponseWriter.Write(p)
	a.size += int64(n)
	return n, err
}

// SetWriteDeadline is for http.ResponseController.
func (a *answer) SetWriteDeadline(t time.Time) error {
	a.deadline.store(t)
	return http.NewResponseController(a.ResponseWriter).SetWriteDeadline(t)
}

// Flush implements http.Flusher, which Connect asks for.
func (a *answer) Flush() { _ = a.FlushError() }

// FlushError is Flush for http.ResponseController.
func (a *answer) FlushError() error { return http.NewResponseController(a.ResponseWriter).Flush() }

// Unwrap lets http.ResponseController reach everything else.
func (a *answer) Unwrap() http.ResponseWriter { return a.ResponseWriter }
