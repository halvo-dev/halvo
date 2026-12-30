// Package connlimittest is a connection of a client address that uses up its
// share, for the tests of handlers that call connlimit.KeepForNode or
// connlimit.KeepForUser. It needs no network and no time.
package connlimittest

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/connlimit"
)

// share is how many connections the address may have.
const share = 4

// Conn is a connection of the address.
type Conn struct {
	t        testing.TB
	inner    *pipes
	listener *connlimit.Listener
	client   net.Conn
	server   net.Conn
}

// New opens the first connection of the address.
func New(t testing.TB) *Conn {
	t.Helper()
	inner := &pipes{conns: make(chan net.Conn), done: make(chan struct{})}
	c := &Conn{t: t, inner: inner, listener: connlimit.New(inner, connlimit.Options{Cap: 10 * share, PerKey: share})}
	t.Cleanup(func() { _ = c.listener.Close() })
	c.client = c.dial()
	server, err := c.listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	c.server = server
	t.Cleanup(func() { _ = server.Close() })
	go func() { // the others stay open and send nothing
		for {
			conn, err := c.listener.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()
	return c
}

// Handler serves each request with next as if it came on c.
func (c *Conn) Handler(next http.Handler) http.Handler {
	next = c.listener.Identified(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, c.server.LocalAddr())))
	})
}

// Stays opens more new connections from the address than it may have, and
// reports whether c is still open. Only a request that keeps c saves it.
func (c *Conn) Stays() bool {
	for range share + 1 { // the listener has dealt with all but the last one
		c.dial()
	}
	_ = c.client.SetReadDeadline(time.Unix(1, 0)) // a long time ago: only look
	_, err := c.client.Read(make([]byte, 1))
	return !errors.Is(err, io.EOF)
}

func (c *Conn) dial() net.Conn {
	client, server := net.Pipe()
	c.t.Cleanup(func() { _ = client.Close() })
	c.inner.conns <- addressed{server}
	return client
}

// pipes is a listener for the server ends of pipes. A send on conns returns
// when the connection before it has been dealt with.
type pipes struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (p *pipes) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}

func (p *pipes) Close() error {
	p.once.Do(func() { close(p.done) })
	return nil
}

func (p *pipes) Addr() net.Addr { return &net.TCPAddr{} }

// addressed is a connection of the address.
type addressed struct{ net.Conn }

func (addressed) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 40000} }
