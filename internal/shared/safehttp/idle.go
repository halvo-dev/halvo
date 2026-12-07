package safehttp

import (
	"net"
	"sync"
	"time"
)

// Traffic in either direction renews both deadlines, so a long upload does
// not expire merely because its response has not started yet.
type idleTunnel struct {
	mu          sync.Mutex
	connections []net.Conn
	idle        time.Duration
	expires     time.Time
	now         func() time.Time
}

func (t *idleTunnel) touch() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	deadline := t.now().Add(t.idle)
	if deadline.After(t.expires) {
		deadline = t.expires
	}
	for _, c := range t.connections {
		if e := c.SetDeadline(deadline); e != nil {
			return e
		}
	}
	return nil
}

type idleConnection struct {
	net.Conn
	tunnel *idleTunnel
}

func (c *idleConnection) Read(p []byte) (int, error) {
	if e := c.tunnel.touch(); e != nil {
		return 0, e
	}
	n, e := c.Conn.Read(p)
	if n > 0 {
		if x := c.tunnel.touch(); e == nil {
			e = x
		}
	}
	return n, e
}
func (c *idleConnection) Write(p []byte) (int, error) {
	if e := c.tunnel.touch(); e != nil {
		return 0, e
	}
	n, e := c.Conn.Write(p)
	if n > 0 {
		if x := c.tunnel.touch(); e == nil {
			e = x
		}
	}
	return n, e
}
