package connlimit

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/shared/httpserver"
)

func selfSigned(t *testing.T) *tls.Config {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "halvo-test"}, NotBefore: time.Unix(0, 0), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
}

type addrConn struct {
	net.Conn
	remote net.Addr
}

func (c addrConn) RemoteAddr() net.Addr { return c.remote }

// node is a data path with TLS on a listener with room for limit connections.
type node struct {
	t        *testing.T
	inner    *pipeListener
	listener *Listener
}

const (
	shared = "192.0.2.10" // of the panel and a game server next to it
	proxy  = "192.0.2.20"
)

func newNode(t *testing.T, limit int, handler http.Handler) *node {
	t.Helper()
	config := selfSigned(t)
	n := &node{t: t, inner: newPipeListener()}
	n.listener = HTTP(n.inner, limit, config, func(peer netip.Addr) bool { return peer.String() == proxy })
	server, err := httpserver.New(httpserver.Config{Handler: n.listener.InProgress(handler), TLSConfig: config, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(n.listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
		synctest.Sleep(time.Minute) // closing connections linger
	})
	return n
}

func (n *node) dial(from string) net.Conn {
	client, server := net.Pipe()
	n.t.Cleanup(func() { _ = client.Close() })
	n.inner.conns <- addrConn{Conn: server, remote: &net.TCPAddr{IP: net.ParseIP(from), Port: 40000}}
	return client
}

// client connects anew for each request that finds no idle connection.
func (n *node) client(from string, http2 bool) *http.Client {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(!http2)
	protocols.SetHTTP2(http2)
	transport := &http.Transport{Protocols: protocols, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test certificate
		DialContext: func(context.Context, string, string) (net.Conn, error) { return n.dial(from), nil }}
	n.t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}
}

// get makes one request on a new connection that stays open after it.
func (n *node) get(from string, http2 bool) error {
	res, err := n.client(from, http2).Get("https://node.example.com/") //nolint:noctx // the client has a time limit
	if err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	return err
}

var hello = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") })

// A game server on the host of the panel, or of another node, has the address
// of its host at this node. With the whole share of that address in connections
// that it leaves open, it does not keep the panel or the other node out.
//
// Task: TASK-0726 AC-01 (S-08, S-09)
func TestAttackNeighbourLeavesItsConnectionsOpen(t *testing.T) {
	for name, open := range map[string]func(*node, string) error{
		"without a handshake": func(n *node, from string) error { n.dial(from); return nil },
		"after the handshake": func(n *node, from string) error {
			return tls.Client(n.dial(from), &tls.Config{InsecureSkipVerify: true}).Handshake() //nolint:gosec,noctx // test certificate; the clock is that of the test
		},
		"in the middle of a header": func(n *node, from string) error {
			c := tls.Client(n.dial(from), &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // test certificate
			_, err := io.WriteString(c, "GET / HTTP/1.1\r\n")
			return err
		},
		"idle after a request":         func(n *node, from string) error { return n.get(from, false) },
		"idle after a request, HTTP/2": func(n *node, from string) error { return n.get(from, true) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const limit = 200
				n := newNode(t, limit, hello)
				for from, share := range map[string]int{shared: HTTPPerKey(limit), proxy: HTTPPerProxy(limit)} {
					before := n.listener.Open()
					for i := range share {
						if err := open(n, from); err != nil {
							t.Fatalf("connection %d: %v", i, err)
						}
					}
					synctest.Wait()
					if got := n.listener.Open() - before; got != share {
						t.Fatalf("%d connections from %s are open, want %d", got, from, share)
					}
					for _, http2 := range []bool{false, true} {
						if err := n.get(from, http2); err != nil {
							t.Errorf("a request from %s (HTTP/2: %v): %v", from, http2, err)
						}
					}
					synctest.Wait()
					if got := n.listener.Open() - before; got != share {
						t.Errorf("%d connections from %s are open afterwards, want %d", got, from, share)
					}
				}
			})
		})
	}
}

// Requests of that address go on, however slow they are and however many
// connections a neighbor opens meanwhile.
//
// Task: TASK-0726 AC-02 (S-08, S-09)
func TestAttackNeighbourEndsNoRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit = 200
		more := make(chan struct{})
		mux := http.NewServeMux()
		mux.HandleFunc("PUT /", func(w http.ResponseWriter, r *http.Request) {
			n, err := io.Copy(io.Discard, r.Body)
			_, _ = fmt.Fprint(w, n, err)
		})
		mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "one ")
			_ = http.NewResponseController(w).Flush()
			<-more
			_, _ = io.WriteString(w, "two")
		})
		n := newNode(t, limit, mux)
		type exchange struct {
			body *io.PipeWriter // of an upload
			got  chan string
			want string
		}
		var open []exchange
		for _, http2 := range []bool{false, true} {
			start := func(method string, body io.Reader) chan string {
				client := n.client(shared, http2)
				client.Timeout = 0
				got := make(chan string, 1)
				go func() {
					req, _ := http.NewRequestWithContext(t.Context(), method, "https://node.example.com/", body)
					res, err := client.Do(req)
					if err != nil {
						got <- err.Error()
						return
					}
					defer func() { _ = res.Body.Close() }()
					b, err := io.ReadAll(res.Body)
					got <- fmt.Sprintf("%s, %v", b, err)
				}()
				return got
			}
			body, w := io.Pipe()
			open = append(open, exchange{w, start(http.MethodPut, body), "8 <nil>, <nil>"}, exchange{nil, start(http.MethodGet, nil), "one two, <nil>"})
			if _, err := io.WriteString(w, "12345"); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait() // for all four to be in progress
		for range 2 {   // before and after a long pause of the requests
			for range 2 * HTTPPerKey(limit) {
				n.dial(shared)
			}
			synctest.Wait()
			if got := n.listener.Open(); got != HTTPPerKey(limit) {
				t.Errorf("%d connections are open, want the share of %d", got, HTTPPerKey(limit))
			}
			synctest.Sleep(HTTPIdle + time.Second) // two of them are below the 30 s of a read
		}
		close(more)
		for i, e := range open {
			if e.body != nil {
				_, err := io.WriteString(e.body, "678")
				if closed := e.body.Close(); err != nil || closed != nil {
					t.Error(err, closed)
				}
			}
			if got := <-e.got; got != e.want {
				t.Errorf("request %d: %s, want %s", i, got, e.want)
			}
		}
	})
}

// As many requests as the address may have connections leave no room for
// another one: the share stays a bound.
//
// Task: TASK-0726 AC-03 (S-08)
func TestRequestsKeepTheirShare(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit = 200
		end := make(chan struct{})
		n := newNode(t, limit, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-end }))
		results := make(chan error, HTTPPerKey(limit))
		for range cap(results) {
			go func() { results <- n.get(shared, false) }()
		}
		synctest.Wait()
		if err := n.get(shared, false); err == nil || n.listener.Open() != cap(results) || n.listener.Displaced() != 0 {
			t.Errorf("one more request: %v; %d connections are open", err, n.listener.Open())
		}
		close(end)
		for range cap(results) {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		if err := n.get(shared, false); err != nil {
			t.Errorf("a request after them: %v", err)
		}
	})
}
