package nodelink_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/shared/connlimit"
	"github.com/halvo/halvo/internal/shared/connlimit/connlimittest"
)

// checking calls during when the time of an assertion is checked.
type checking struct {
	clock.Clock
	during func()
}

func (c checking) Now() time.Time {
	c.during()
	return c.Clock.Now()
}

type watchedBody struct {
	io.ReadCloser
	read func()
}

func (b watchedBody) Read(p []byte) (int, error) {
	b.read()
	return b.ReadCloser.Read(p)
}

// The connection of a node stays once its assertion has been verified, before
// the body is read. What an assertion only claims does not keep it, and a call
// whose connection has made room during the check goes no further.
//
// Task: TASK-0738 AC-02, AC-03 (S-04, S-09)
func TestAttackConnectionOfANode(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("a")
	for _, during := range []bool{false, true} {
		conn, reads, checks := connlimittest.New(t), 0, 0
		p.App.NodeLink.Clock = checking{p.Clock, func() {
			if checks++; during && conn.Stays() {
				t.Error("an assertion keeps the connection before it is verified")
			}
		}}
		srv := httptest.NewUnstartedServer(conn.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = watchedBody{r.Body, func() {
				if reads++; reads == 1 && !conn.Stays() {
					t.Error("the connection of the node made room")
				}
			}}
			p.App.Handler.ServeHTTP(w, r)
		})))
		srv.Config.Protocols = new(http.Protocols)
		srv.Config.Protocols.SetUnencryptedHTTP2(true)
		srv.Start()
		p.URL = srv.URL
		_, err := d.Hello(nil, nil)
		p.H2C.CloseIdleConnections()
		srv.Close() // the call has ended
		if (err != nil) != during || (reads == 0) != during || checks == 0 {
			t.Errorf("room was made during the check: %t, but Hello: %v, %d reads, %d checks", during, err, reads, checks)
		}
		if conn.Stays() {
			t.Error("the connection stays after the call")
		}
	}
}

// Enrollments whose body does not end use up the slots of their address for
// enrollments, not those for the assertion of a node behind it.
//
// Task: TASK-0738 AC-01 (S-08, S-09)
func TestAttackSlowEnrollments(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("a")
	_, token := p.CreateNode("b")
	reading := make(chan struct{}, nodelink.PreAuthPerIP+10)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = watchedBody{r.Body, sync.OnceFunc(func() { reading <- struct{}{} })}
		p.App.Handler.ServeHTTP(w, r)
	}))
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	defer srv.Close()
	defer p.H2C.CloseIdleConnections()
	for range nodelink.PreAuthPerIP {
		c, err := new(net.Dialer).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if _, err := io.WriteString(c, "POST /halvo.daemon.v1.EnrollLink/Enroll HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 9\r\n\r\n{"); err != nil {
			t.Fatal(err)
		}
		paneltest.Wait(t, reading)
	}
	p.URL = srv.URL
	if _, _, err := p.EnrollWith(token); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Errorf("one more enrollment: %v", err)
	}
	d.MustHello(t)
}

// A game server next to a node sends more calls with forged assertions than may
// wait, all the time, and names the node in them. The calls of the node wait and
// are served: on its connection first, and on a new one, too.
//
// Task: TASK-0738 AC-01 (S-08, S-09)
func TestAttackForgedAssertions(t *testing.T) {
	const waiting = 128
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("a")
	p.App.NodeLink.WaitForSlots(time.Minute)
	var lc net.ListenConfig
	inner, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := connlimit.New(inner, connlimit.Options{Cap: 100, PerKey: 50, RejectOverKey: true})
	h2 := new(http.Protocols)
	h2.SetUnencryptedHTTP2(true)
	srv := &http.Server{Handler: l.Identified(p.App.Handler), Protocols: h2, ReadHeaderTimeout: time.Minute}
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(l) }()
	defer func() { _ = srv.Close(); <-served }()
	p.URL = "http://" + l.Addr().String()
	client := func() *http.Client {
		transport := &http.Transport{Protocols: h2}
		t.Cleanup(transport.CloseIdleConnections)
		return &http.Client{Transport: transport}
	}
	known, fresh, attacker := client(), client(), client()
	p.H2C = known
	d.MustHello(t)
	// All forged calls use one connection. Without one that is open, each could
	// dial, and more than PerKey of them are refused as connections.
	first, err := http.NewRequestWithContext(t.Context(), http.MethodGet, p.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := attacker.Do(first)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()

	// The lookup of a key waits for the table, and so holds its slot.
	tx, err := p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), "LOCK TABLE infra.nodes IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	forged := (&paneltest.Daemon{P: p, NodeID: d.NodeID, Key: key, Epoch: d.Epoch}).SignAssertion()
	results := make(chan int, 1000)
	flood := func(n int) {
		for range n {
			go func() {
				req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, p.URL+"/halvo.daemon.v1.NodeLink/Hello", http.NoBody)
				req.Header.Set("Content-Type", "application/proto")
				req.Header.Set("Connect-Protocol-Version", "1")
				req.Header.Set("Authorization", "Bearer "+forged)
				res, err := attacker.Do(req)
				if err != nil {
					results <- 0
					return
				}
				_ = res.Body.Close()
				results <- res.StatusCode
			}()
		}
	}
	refused := func(n int) {
		t.Helper()
		for range n {
			select {
			case got := <-results:
				if got != http.StatusTooManyRequests {
					t.Fatalf("a forged call: %d", got)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("too few forged calls are refused")
			}
		}
	}
	flood(nodelink.PreAuthPerIP + waiting + 50)
	refused(50)
	hello := func(on *http.Client, wantKnown, wantOthers int) <-chan error {
		t.Helper()
		from := *d
		from.P = &paneltest.Panel{H2C: on, URL: p.URL, Clock: p.Clock}
		done := make(chan error, 1)
		go func() { _, err := from.Hello(nil, nil); done <- err }()
		paneltest.Eventually(t, 10*time.Second, "the call of the node waits", func() bool {
			known, others := p.App.NodeLink.WaitingCalls()
			return known == wantKnown && others == wantOthers
		})
		return done
	}
	onNew := hello(fresh, 0, waiting)
	refused(1) // a forged one has made room
	onKnown := hello(known, 1, waiting)
	flood(100)
	refused(100)

	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name, done := range map[string]<-chan error{"its connection": onKnown, "a new one": onNew} {
		if err := paneltest.Outcome(t, done); err != nil {
			t.Errorf("the node on %s: %v", name, err)
		}
	}
	for range nodelink.PreAuthPerIP + waiting - 1 {
		if got := <-results; got != http.StatusUnauthorized {
			t.Errorf("a forged call: %d", got)
		}
	}
}
