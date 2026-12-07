// Package httpserver is the one HTTP server configuration of the panel and
// the daemon (SPEC-0001 § Limits, D9, D17).
//
// Server sets the connection limits: header size, ReadHeaderTimeout, a TLS
// handshake timeout, ReadTimeout and WriteTimeout as a backstop, and
// IdleTimeout. Routes then pick a class:
//
//   - REST wraps REST and unary Connect routes with a body limit and a total
//     deadline.
//   - Stream wraps the NodeLink Connect stream: no body limit and no total
//     deadline, but a rolling read deadline that every complete received
//     message renews, a rolling write deadline per write, and the per-message
//     limit that StreamOptions passes to Connect.
//   - Transfer wraps the File API content and download routes (SPEC-0003
//     D40): no body limit and no total deadline, a read deadline that every
//     read renews and a write deadline per write.
//
// Plain HTTP / HTTP/2 cleartext is served only in dev mode on a loopback
// listener (D9).
package httpserver

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"time"

	"connectrpc.com/connect/v2/connecthttp"
)

// Limits from SPEC-0001 § Limits.
const (
	MaxHeaderBytes      = 16 << 10
	ReadHeaderTimeout   = 5 * time.Second
	ReadTimeout         = 30 * time.Second
	WriteTimeout        = 30 * time.Second
	IdleTimeout         = 120 * time.Second
	TLSHandshakeTimeout = 10 * time.Second

	// DefaultBodyLimit and DefaultDeadline are the REST defaults; the login
	// route uses LoginBodyLimit.
	DefaultBodyLimit = 64 << 10
	LoginBodyLimit   = 8 << 10
	DefaultDeadline  = 30 * time.Second

	// StreamMessageLimit is the per-message limit of the NodeLink stream
	// (Connect read and send limit, both sides).
	StreamMessageLimit = 1 << 20
	// StreamReadDeadline is the rolling read deadline of a stream route:
	// the stream fails if no complete message arrives within it.
	StreamReadDeadline = 45 * time.Second
	// StreamWriteDeadline bounds each write on a stream route.
	StreamWriteDeadline = 45 * time.Second

	// TransferReadDeadline is the rolling read deadline of a transfer
	// route: a body read that delivers no byte within it fails (SPEC-0003
	// D40, § Limits).
	TransferReadDeadline = 30 * time.Second
	// TransferWriteDeadline bounds each write and flush on a transfer route.
	TransferWriteDeadline = 30 * time.Second
)

// Config configures a Server.
type Config struct {
	Handler http.Handler
	// TLSConfig enables TLS (production, D9). It must hold certificates.
	// Nil serves plain HTTP and HTTP/2 cleartext, which requires Dev and a
	// loopback listener.
	TLSConfig *tls.Config
	Dev       bool
	// Logger receives server errors (handshake failures, panics). Nil uses
	// slog.Default.
	Logger *slog.Logger
}

// Server is a configured *http.Server.
type Server struct {
	srv *http.Server
	tls *tls.Config
	dev bool
}

// New validates cfg and returns a Server.
func New(cfg Config) (*Server, error) {
	if cfg.Handler == nil {
		return nil, errors.New("httpserver: no handler")
	}
	if cfg.TLSConfig == nil && !cfg.Dev {
		return nil, errors.New("httpserver: plain HTTP is only allowed in dev mode")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	var tlsConfig *tls.Config
	if cfg.TLSConfig != nil {
		if len(cfg.TLSConfig.Certificates) == 0 && cfg.TLSConfig.GetCertificate == nil && cfg.TLSConfig.GetConfigForClient == nil {
			return nil, errors.New("httpserver: TLS config has no certificate")
		}
		tlsConfig = cfg.TLSConfig.Clone()
		if tlsConfig.MinVersion < tls.VersionTLS12 {
			tlsConfig.MinVersion = tls.VersionTLS12
		}
		tlsConfig.NextProtos = []string{"h2", "http/1.1"}
		protocols.SetHTTP2(true)
	} else {
		protocols.SetUnencryptedHTTP2(true)
	}
	return &Server{
		srv: &http.Server{
			Handler:           cfg.Handler,
			MaxHeaderBytes:    MaxHeaderBytes,
			ReadHeaderTimeout: ReadHeaderTimeout,
			ReadTimeout:       ReadTimeout,
			WriteTimeout:      WriteTimeout,
			IdleTimeout:       IdleTimeout,
			Protocols:         protocols,
			ErrorLog:          log.New(slogWriter{logger}, "", 0),
		},
		tls: tlsConfig,
		dev: cfg.Dev,
	}, nil
}

// Serve accepts connections on l until Shutdown or Close. With TLS, every
// handshake must finish within TLSHandshakeTimeout. Without TLS, l must be a
// loopback listener.
func (s *Server) Serve(l net.Listener) error {
	if s.tls == nil {
		if !loopbackAddr(l.Addr()) {
			_ = l.Close()
			return fmt.Errorf("httpserver: plain HTTP needs a loopback listener, not %s", l.Addr())
		}
		return s.srv.Serve(l)
	}
	return s.srv.Serve(newHandshakeListener(l, s.tls, TLSHandshakeTimeout, s.srv.ErrorLog))
}

// ListenAndServe listens on the TCP address addr and calls Serve.
func (s *Server) ListenAndServe(ctx context.Context, addr string) error {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return s.Serve(l)
}

// Shutdown stops the server gracefully.
func (s *Server) Shutdown(ctx context.Context) error { return s.srv.Shutdown(ctx) }

// Close stops the server immediately.
func (s *Server) Close() error { return s.srv.Close() }

func loopbackAddr(a net.Addr) bool {
	ap, err := netip.ParseAddrPort(a.String())
	return err == nil && ap.Addr().Unmap().IsLoopback()
}

// slogWriter forwards http.Server error lines to slog.
type slogWriter struct{ l *slog.Logger }

func (w slogWriter) Write(p []byte) (int, error) {
	msg := string(p)
	if n := len(msg); n > 0 && msg[n-1] == '\n' {
		msg = msg[:n-1]
	}
	w.l.Warn("http server", "error", msg)
	return len(p), nil
}

// StreamOptions returns the Connect options of a stream route: the
// per-message read and send limit. Use them on both sides (handler mount
// and client transport).
func StreamOptions() []connecthttp.Option {
	return []connecthttp.Option{
		connecthttp.WithReadMaxBytes(StreamMessageLimit),
		connecthttp.WithSendMaxBytes(StreamMessageLimit),
	}
}
