package safehttp

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/shared/httpserver"
)

// streamTarget is a transfer target on in-memory connections, so a whole
// request runs on the fake clock of a synctest bubble. It serves its handler
// the way a node serves the stream endpoint: TLS, HTTP/2 and the transfer
// route class.
type streamTarget struct {
	peer  *Peer
	dials atomic.Int32
}

type memoryListener struct {
	conns chan net.Conn
	done  chan struct{}
}

func (l memoryListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l memoryListener) Close() error   { close(l.done); return nil }
func (l memoryListener) Addr() net.Addr { return remoteAddr("10.0.0.5:8443") }

func newStreamTarget(t *testing.T, h http.HandlerFunc) *streamTarget {
	t.Helper()
	key, l := newPeerKey(t), memoryListener{conns: make(chan net.Conn), done: make(chan struct{})}
	s, err := httpserver.New(httpserver.Config{Handler: httpserver.Transfer()(h), Logger: slog.New(slog.DiscardHandler),
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{key.cert}, MinVersion: tls.VersionTLS12}})
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- s.Serve(l) }()
	tg, r := &streamTarget{}, newResolver()
	r.set("node2.example", "10.0.0.5")
	tg.peer, err = newPinnedPeer(t.Context(), "https://node2.example:8443", key.pin, r, policyDialerFunc(func(_ context.Context, _, address string) (net.Conn, error) {
		tg.dials.Add(1)
		client, server := net.Pipe()
		l.conns <- server
		return &remoteConn{Conn: client, remote: remoteAddr(address)}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		tg.peer.CloseIdleConnections()
		// Returns only when no request is left on the target.
		if err := s.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	return tg
}

// stream sends a transfer stream and returns the status of the answer and how
// long the request took.
func (tg *streamTarget) stream(ctx context.Context) (int, time.Duration, error) {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://node2.example:8443/api/transfers/trf_1/stream", strings.NewReader(strings.Repeat("x", 1<<18)))
	if err != nil {
		return 0, 0, err
	}
	resp, err := tg.peer.Do(req)
	if err != nil {
		return 0, time.Since(start), err
	}
	return resp.StatusCode, time.Since(start), resp.Body.Close()
}

// A target that works for hours after the last byte does not end the request:
// the client has no limit of its own for the answer.
//
// Task: TASK-0764 AC-02
func TestPinnedPeerWaitsForALateAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const work = 2 * time.Hour
		tg := newStreamTarget(t, func(w http.ResponseWriter, r *http.Request) {
			if n, err := io.Copy(io.Discard, r.Body); n != 1<<18 || err != nil {
				t.Errorf("the target read %d bytes: %v", n, err)
			}
			select {
			case <-time.After(work):
				w.WriteHeader(http.StatusNoContent)
			case <-r.Context().Done():
				t.Error("the request ended while the target worked")
			}
		})
		ctx, cancel := context.WithTimeout(t.Context(), work+time.Minute)
		defer cancel()
		status, took, err := tg.stream(ctx)
		if err != nil || status != http.StatusNoContent || took != work {
			t.Fatalf("status %d after %v: %v, want the answer after %v", status, took, err, work)
		}
	})
}

// A target that takes the stream and never answers holds one connection until
// the request ends, and the request ends with its deadline or at once when it
// is canceled. The target sees the end at the same moment.
//
// Task: TASK-0764 AC-02, AC-03
func TestPinnedPeerWaitEndsWithTheRequest(t *testing.T) {
	const deadline, cancelAfter = 30 * time.Minute, 7 * time.Minute
	for name, tc := range map[string]struct {
		cancel bool
		after  time.Duration
		want   error
	}{
		"deadline": {after: deadline, want: context.DeadlineExceeded},
		"cancel":   {cancel: true, after: cancelAfter, want: context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ended := make(chan time.Time, 1)
				tg := newStreamTarget(t, func(_ http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					<-r.Context().Done()
					ended <- time.Now()
				})
				start := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), deadline)
				defer cancel()
				if tc.cancel {
					time.AfterFunc(cancelAfter, cancel)
				}
				if _, took, err := tg.stream(ctx); !errors.Is(err, tc.want) || took != tc.after {
					t.Fatalf("ended after %v: %v, want %v after %v", took, err, tc.want, tc.after)
				}
				if seen := (<-ended).Sub(start); seen != tc.after {
					t.Errorf("the target saw the end after %v, want %v", seen, tc.after)
				}
				if n := tg.dials.Load(); n != 1 {
					t.Errorf("%d connections, want 1", n)
				}
			})
		})
	}
}

// A target that accepts the connection and does not even start TLS is given
// up after the handshake timeout, as before, whatever the deadline is.
//
// Task: TASK-0764 AC-03
func TestPinnedPeerGivesUpASilentConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newResolver()
		r.set("node2.example", "10.0.0.5")
		var server net.Conn
		p, err := newPinnedPeer(t.Context(), "https://node2.example:8443", newPeerKey(t).pin, r, policyDialerFunc(func(_ context.Context, _, address string) (net.Conn, error) {
			var client net.Conn
			client, server = net.Pipe()
			go func() { _, _ = io.Copy(io.Discard, server) }()
			return &remoteConn{Conn: client, remote: remoteAddr(address)}, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
		defer cancel()
		_, took, err := (&streamTarget{peer: p}).stream(ctx)
		if err == nil || errors.Is(err, context.DeadlineExceeded) || took != TLSHandshakeTimeout {
			t.Fatalf("ended after %v: %v, want the handshake timeout of %v", took, err, TLSHandshakeTimeout)
		}
		_ = server.Close()
	})
}
