package httpserver

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"net"
	"sync"
	"time"
)

// handshakeListener completes the TLS handshake of every accepted
// connection in its own goroutine, bounded by timeout, before http.Server
// sees it. http.Server would otherwise bound the handshake by the smallest
// of its read timeouts (ReadHeaderTimeout, 5 s) instead of the specified
// 10 s. A slow handshake never blocks the accept loop.
type handshakeListener struct {
	inner   net.Listener
	config  *tls.Config
	timeout time.Duration
	logger  *log.Logger

	conns chan *tls.Conn
	errs  chan error
	done  chan struct{}
	once  sync.Once
	ctx   context.Context
	stop  context.CancelFunc
}

func newHandshakeListener(inner net.Listener, config *tls.Config, timeout time.Duration, logger *log.Logger) *handshakeListener {
	ctx, stop := context.WithCancel(context.Background())
	l := &handshakeListener{
		inner: inner, config: config, timeout: timeout, logger: logger,
		conns: make(chan *tls.Conn), errs: make(chan error), done: make(chan struct{}),
		ctx: ctx, stop: stop,
	}
	go l.acceptLoop()
	return l
}

func (l *handshakeListener) acceptLoop() {
	for {
		c, err := l.inner.Accept()
		if err != nil {
			select {
			case l.errs <- err:
			case <-l.done:
				return
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go l.handshake(c)
	}
}

func (l *handshakeListener) handshake(raw net.Conn) {
	tc := tls.Server(raw, l.config)
	ctx, cancel := context.WithTimeout(l.ctx, l.timeout)
	defer cancel()
	_ = raw.SetDeadline(time.Now().Add(l.timeout))
	if err := tc.HandshakeContext(ctx); err != nil {
		l.logger.Printf("httpserver: TLS handshake from %s: %v", raw.RemoteAddr(), err)
		_ = raw.Close()
		return
	}
	_ = raw.SetDeadline(time.Time{})
	select {
	case l.conns <- tc:
	case <-l.done:
		_ = tc.Close()
	}
}

func (l *handshakeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case err := <-l.errs:
		return nil, err
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *handshakeListener) Close() error {
	var err error
	l.once.Do(func() {
		close(l.done)
		l.stop()
		err = l.inner.Close()
	})
	return err
}

func (l *handshakeListener) Addr() net.Addr { return l.inner.Addr() }
