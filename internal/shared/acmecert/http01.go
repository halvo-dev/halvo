package acmecert

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/shared/connlimit"
)

// Limits of the issuer's own HTTP-01 listener (SPEC-0017 D12, S-08, T-I05).
const (
	// HTTP01Window is the longest time one order may hold the listener
	// open, whatever the caller's context allows.
	HTTP01Window = 10 * time.Minute

	http01Timeout     = 5 * time.Second // request header, whole request, answer
	http01HeaderBytes = 8 << 10
	http01Conns       = 64
	http01PerClient   = 8
	// While all connections are taken, one without traffic for http01Idle
	// makes room, and up to http01Waiting new ones wait http01Wait for it:
	// idle connections cannot keep the CA out.
	http01Idle    = time.Second
	http01Wait    = 3 * time.Second
	http01Waiting = 8

	http01Prefix   = "/.well-known/acme-challenge/"
	http01MaxToken = 128
)

// ListenError reports that the address of Config.HTTPListen cannot be
// opened. The issuer opens it before it contacts the CA, so no order was
// placed.
type ListenError struct {
	Addr string
	Err  error
}

func (e *ListenError) Error() string {
	if e.Busy() {
		return "the HTTP-01 address " + e.Addr + " is in use by another program"
	}
	return "the HTTP-01 address " + e.Addr + " cannot be opened: " + e.Err.Error()
}

func (e *ListenError) Unwrap() error { return e.Err }

// Busy reports that another program listens on the address.
func (e *ListenError) Busy() bool { return errors.Is(e.Err, syscall.EADDRINUSE) }

// openHTTP01 opens the listener of Config.HTTPListen for one order. It is
// closed by stop, which returns once nothing listens any more and may be
// called twice, or when ctx ends. Without HTTPListen it does nothing.
func (i *Issuer) openHTTP01(ctx context.Context) (stop func(), err error) {
	if i.httpListen == "" {
		return func() {}, nil
	}
	inner, err := i.listen(ctx, "tcp", i.httpListen)
	if err != nil {
		return nil, &ListenError{Addr: i.httpListen, Err: err}
	}
	srv := &http.Server{
		Handler:           http.HandlerFunc(i.serveHTTP01),
		ReadHeaderTimeout: http01Timeout, ReadTimeout: http01Timeout, WriteTimeout: http01Timeout, IdleTimeout: http01Timeout,
		MaxHeaderBytes: http01HeaderBytes,
		// OPTIONS * gets the 404 of every other request.
		DisableGeneralOptionsHandler: true,
		// Anyone on the Internet can reach the listener: broken requests are
		// no news.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	srv.SetKeepAlivesEnabled(false) // one request per connection
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(connlimit.New(inner, connlimit.Options{Cap: http01Conns, PerKey: http01PerClient,
			Wait: http01Wait, Overflow: http01Waiting, IdleUnderPressure: http01Idle}))
	}()
	unhook := context.AfterFunc(ctx, func() { _ = srv.Close() })
	return sync.OnceFunc(func() {
		unhook()
		_ = srv.Close()
		<-done
	}), nil
}

// serveHTTP01 answers GET /.well-known/acme-challenge/<token> while the
// token's challenge is pending. Every other request gets 404, never a
// redirect.
func (i *Issuer) serveHTTP01(w http.ResponseWriter, r *http.Request) {
	// The escaped path: a token has no character that needs escaping.
	token, ok := strings.CutPrefix(r.URL.EscapedPath(), http01Prefix)
	if r.Method != http.MethodGet || !ok || !validToken(token) {
		http.NotFound(w, r)
		return
	}
	resp, ok := i.HTTP01Response(http01Prefix + token)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, resp)
}

// validToken reports whether s is a challenge token: base64url without
// padding (RFC 8555 section 8.3), at most http01MaxToken characters.
func validToken(s string) bool {
	if s == "" || len(s) > http01MaxToken {
		return false
	}
	for _, c := range []byte(s) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// listenTCP is Config.Listen's default.
func listenTCP(ctx context.Context, network, address string) (net.Listener, error) {
	var lc net.ListenConfig
	return lc.Listen(ctx, network, address)
}
