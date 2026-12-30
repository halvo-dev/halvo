package connlimit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/shared/httpserver"
)

const address = "192.0.2.1"

// identified is a server behind a listener with Identified, for one address
// with its share. The path of a request says who sends it: /node, /user/<id> or
// anything else for nobody. It takes the identity, reads the body and answers
// "ok" when the body has ended.
type identified struct {
	t        *testing.T
	inner    *pipeListener
	listener *Listener
}

func inIdentified(t *testing.T, share int, handler http.Handler, test func(*testing.T, identified)) {
	t.Helper()
	inServer(t, share, handler, (*Listener).Identified, test)
}

// inServer is inIdentified with another way to wrap the handler.
func inServer(t *testing.T, share int, handler http.Handler, in func(*Listener, http.Handler) http.Handler, test func(*testing.T, identified)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		inner := newPipeListener()
		l := New(inner, Options{Cap: 1000, PerKey: share, Reject: ServiceUnavailable(nil), RejectOverKey: true})
		srv, err := httpserver.New(httpserver.Config{Handler: in(l, handler), Dev: true, Logger: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		served := make(chan error, 1)
		go func() { served <- srv.Serve(l) }()
		defer func() {
			_ = srv.Close()
			if err := <-served; !errors.Is(err, http.ErrServerClosed) {
				t.Error(err)
			}
			synctest.Sleep(time.Minute) // closing connections linger
		}()
		test(t, identified{t, inner, l})
	})
}

var byPath = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	open := true
	if r.URL.Path == "/node" {
		open = KeepForNode(r.Context())
	} else if user, ok := strings.CutPrefix(r.URL.Path, "/user/"); ok {
		open = KeepForUser(r.Context(), user)
	}
	if !open {
		panic(http.ErrAbortHandler)
	}
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return
	}
	_, _ = io.WriteString(w, "ok")
})

// send opens a connection and sends text on it.
func (s identified) send(text string) net.Conn {
	s.t.Helper()
	c := s.inner.dialFrom(address)
	s.t.Cleanup(func() { _ = c.Close() })
	if text != "" {
		if _, err := io.WriteString(c, text); err != nil {
			s.t.Fatal(err)
		}
	}
	synctest.Wait()
	return c
}

// slow is a request whose body does not end.
func slow(path string) string {
	return "POST " + path + " HTTP/1.1\r\nHost: panel\r\nContent-Length: 2\r\n\r\n1"
}

// flood opens as many connections as the address may have, and one more.
func (s identified) flood() {
	s.t.Helper()
	for range s.listener.PerKey() + 1 {
		s.send("")
	}
}

// finish sends the end of a slow request and reports whether it has its answer.
func finish(c net.Conn) bool {
	if _, err := io.WriteString(c, "2"); err != nil {
		return false
	}
	synctest.Wait()
	b := make([]byte, 512)
	n, _ := c.Read(b)
	return strings.HasPrefix(string(b[:n]), "HTTP/1.1 200 OK")
}

func open(conns []net.Conn) (n int) {
	for _, c := range conns {
		if !ended(c) {
			n++
		}
	}
	return n
}

// want compares what the listener keeps for the users of the address.
func (s identified) want(what string, shared int, users map[string]int) {
	s.t.Helper()
	synctest.Wait()
	s.listener.keysMu.Lock()
	defer s.listener.keysMu.Unlock()
	owner := s.listener.keys[address]
	if owner == nil { // it has no connection
		owner = &client{}
	}
	if owner.shared != shared || fmt.Sprint(owner.users) != fmt.Sprint(users) {
		s.t.Errorf("%s: %d connections kept, by user %v; want %d, %v", what, owner.shared, owner.users, shared, users)
	}
}

// A request of nobody does not keep its connection, however long it takes; one
// of a node or of a user does, and gets its answer.
//
// Task: TASK-0738 AC-02, AC-03
func TestAttackSlowRequestsOfNobody(t *testing.T) {
	inIdentified(t, 8, byPath, func(t *testing.T, s identified) {
		node, user := s.send(slow("/node")), s.send(slow("/user/a"))
		var nobody []net.Conn
		for range 6 {
			nobody = append(nobody, s.send(slow("/login")))
		}
		if got := open(nobody); got != 6 {
			t.Fatalf("%d of the slow requests are open", got)
		}
		s.send("")
		if !ended(nobody[0]) || open(nobody[1:]) != 5 {
			t.Error("the oldest request of nobody did not make room")
		}
		s.flood()
		if got := open(nobody); got != 0 {
			t.Errorf("%d slow requests of nobody are left", got)
		}
		if !finish(node) || !finish(user) {
			t.Error("the request of the node or of the user has no answer")
		}
		if got := s.listener.Rejected(); got != 0 {
			t.Errorf("%d connections were refused", got)
		}
		s.flood()
		if !ended(node) || !ended(user) {
			t.Error("a connection stays after its request")
		}
	})
}

// One user keeps at most 16 connections of an address and a quarter of its
// share, all users together half of it. The rest makes room, also for a node,
// and each request is served for as long as its connection is open.
//
// Task: TASK-0738 AC-02, AC-03
func TestAttackConnectionsOfUsers(t *testing.T) {
	for _, tc := range []struct{ share, one, all int }{{4, 1, 2}, {8, 2, 4}, {35, 8, 17}, {100, 16, 50}} {
		t.Run(fmt.Sprintf("share %d", tc.share), func(t *testing.T) {
			inIdentified(t, tc.share, byPath, func(t *testing.T, s identified) {
				var first []net.Conn
				for range tc.share {
					first = append(first, s.send(slow("/user/a")))
				}
				if got := open(first); got != tc.share {
					t.Fatalf("%d of %d requests are open", got, tc.share)
				}
				if last := first[tc.share-1]; !finish(last) {
					t.Error("a request beyond the bound has no answer")
				}
				s.flood()
				if got := open(first); got != tc.one || open(first[:tc.one]) != tc.one {
					t.Errorf("one user keeps %d connections, want the first %d", got, tc.one)
				}

				all := first
				for i := range tc.share {
					all = append(all, s.send(slow(fmt.Sprintf("/user/%d", i))))
				}
				s.flood()
				if got := open(all); got != tc.all {
					t.Errorf("all users keep %d connections, want %d", got, tc.all)
				}
				var nodes []net.Conn
				for range tc.share - tc.all {
					nodes = append(nodes, s.send(slow("/node")))
				}
				if got := s.listener.Rejected(); got != 0 {
					t.Errorf("%d connections were refused", got)
				}
				s.flood() // now a request keeps each connection
				if s.listener.Rejected() == 0 {
					t.Error("the address has more than its share")
				}
				if open(nodes) != len(nodes) || open(all) != tc.all {
					t.Errorf("%d of %d nodes and %d users are left", open(nodes), len(nodes), open(all))
				}
			})
		})
	}
}

// A user gets the place back however the request or its connection ends, and
// nothing of the user is left. A connection that is closed has no place even
// while its request still runs.
//
// Task: TASK-0738 AC-03
func TestPlacesOfUsersComeBack(t *testing.T) {
	var gone chan struct{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 2 { // the second time changes nothing
			if !KeepForUser(r.Context(), "a") {
				t.Error("the connection is closed")
			}
		}
		switch r.URL.Path {
		case "/panic":
			panic(http.ErrAbortHandler)
		case "/hijack", "/hijack/close":
			c, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = c.Close() }()
			if r.URL.Path == "/hijack/close" {
				_ = c.Close()
			}
			<-gone
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
	})
	inIdentified(t, 8, handler, func(t *testing.T, s identified) {
		one, none := map[string]int{"a": 1}, map[string]int{}
		get := func(path string) net.Conn {
			return s.send("POST " + path + " HTTP/1.1\r\nHost: panel\r\nContent-Length: 0\r\n\r\n")
		}
		for _, path := range []string{"/", "/panic"} {
			c := get(path)
			s.want(path, 0, none)
			_ = c.Close()
			s.want(path+" closed", 0, none)
		}
		for path, during := range map[string]map[string]int{"/hijack": one, "/hijack/close": none} {
			gone = make(chan struct{})
			get(path)
			s.want(path, len(during), during)
			close(gone)
			s.want(path+" has ended", 0, none)
		}

		c := s.send(slow("/"))
		s.want("a slow request", 1, one)
		if !finish(c) {
			t.Error("no answer")
		}
		s.want("after its end", 0, none)
		c = s.send(slow("/"))
		_ = c.Close()
		s.want("after the client has gone", 0, none)
		c = s.send(slow("/"))
		s.want("another slow request", 1, one)
		synctest.Sleep(httpserver.ReadTimeout + time.Second)
		if !ended(c) {
			t.Error("the slow request is still open")
		}
	})
}

// proxy is one HTTP/2 connection of a reverse proxy.
type proxy struct {
	t         *testing.T
	transport *http.Transport
	conn      net.Conn
	dials     int
	results   chan error
}

func (s identified) proxy() *proxy {
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	p := &proxy{t: s.t, results: make(chan error, 100)}
	p.transport = &http.Transport{Protocols: protocols, DialContext: func(context.Context, string, string) (net.Conn, error) {
		p.dials++
		p.conn = s.inner.dialFrom(address)
		return p.conn, nil
	}}
	s.t.Cleanup(p.transport.CloseIdleConnections)
	return p
}

// get sends a request of a user.
func (p *proxy) get(user string) {
	p.t.Helper()
	req, err := http.NewRequestWithContext(p.t.Context(), http.MethodGet, "http://panel/"+user, nil)
	if err != nil {
		p.t.Fatal(err)
	}
	go func() {
		res, err := p.transport.RoundTrip(req)
		if err == nil {
			_ = res.Body.Close()
		}
		p.results <- err
	}()
	synctest.Wait()
}

// With HTTP/2 a reverse proxy has the requests of many users on one connection.
// It counts for each of them once, and stays until the last request ends. Where
// a request of one user keeps it, another user does not need a new place for it,
// and a panic ends only its own request.
//
// Task: TASK-0738 AC-03
func TestUsersOnOneConnection(t *testing.T) {
	var held map[string]chan struct{}
	handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		user := strings.TrimPrefix(r.URL.Path, "/")
		KeepForUser(r.Context(), user)
		if user == "panic" {
			panic(http.ErrAbortHandler)
		}
		<-held[user]
	})
	hold := func(users ...string) {
		held = map[string]chan struct{}{}
		for _, user := range users {
			held[user] = make(chan struct{})
		}
	}
	inIdentified(t, 4, handler, func(t *testing.T, s identified) {
		hold("a", "b", "c", "d")
		first, second, third := s.proxy(), s.proxy(), s.proxy()
		for _, user := range []string{"a", "a", "b", "a", "b"} {
			first.get(user)
		}
		s.want("five requests", 1, map[string]int{"a": 1, "b": 1})
		first.get("panic")
		if err := <-first.results; err == nil {
			t.Error("a request that broke off has an answer")
		}
		s.want("one broke off", 1, map[string]int{"a": 1, "b": 1})
		second.get("c")
		third.get("d")
		s.want("two of three connections", 2, map[string]int{"a": 1, "b": 1, "c": 1})
		first.get("d")
		s.want("on a connection that stays anyway", 2, map[string]int{"a": 1, "b": 1, "c": 1, "d": 1})
		s.flood()
		if err := <-third.results; err == nil {
			t.Error("the connection beyond the bound for all users did not make room")
		}
		s.want("the others stay", 2, map[string]int{"a": 1, "b": 1, "c": 1, "d": 1})
		close(held["a"])
		s.want("those of one user have ended", 2, map[string]int{"b": 1, "c": 1, "d": 1})
		_ = second.conn.Close() // its request still runs
		s.want("a proxy has gone", 1, map[string]int{"b": 1, "d": 1})
		close(held["b"])
		close(held["c"])
		s.want("one user is left", 1, map[string]int{"d": 1})
		s.flood()
		close(held["d"])
		s.want("all have ended", 0, map[string]int{})
		for range 6 { // of five and the one of d
			if err := <-first.results; err != nil {
				t.Error(err)
			}
		}
		if first.dials != 1 {
			t.Errorf("%d connections", first.dials)
		}
	})
}

// On a connection that has made room nobody is identified any more, and what
// comes in later is not served.
//
// Task: TASK-0738 AC-02
func TestIdentityOnAConnectionThatMadeRoom(t *testing.T) {
	for _, during := range []bool{true, false} {
		inner := newPipeListener()
		l := New(inner, Options{Cap: 2, PerKey: 1})
		defer func() { _ = l.Close() }()
		accepted := accept(t, l)
		client := inner.dialFrom(address)
		defer func() { _ = client.Close() }()
		c := <-accepted
		defer func() { _ = c.Close() }()
		makeRoom := func() {
			if _, victim := l.count(address, 1); victim != c {
				t.Errorf("%v makes room", victim)
			}
		}
		served := false
		handler := l.Identified(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			served = true
			makeRoom()
			if KeepForNode(r.Context()) || KeepForUser(r.Context(), "a") {
				t.Error("the connection stays")
			}
		}))
		r := httptest.NewRequestWithContext(context.WithValue(t.Context(), http.LocalAddrContextKey, c.LocalAddr()), http.MethodPost, "/", nil)
		if !during {
			makeRoom()
		}
		func() {
			defer func() {
				if e := recover(); (e == http.ErrAbortHandler) == during { //nolint:errorlint // a recovered value
					t.Errorf("recovered %v", e)
				}
			}()
			handler.ServeHTTP(httptest.NewRecorder(), r)
		}()
		if served != during {
			t.Errorf("the request was served: %t", served)
		}
		if owner := l.keys[address]; owner == nil || len(owner.users) != 0 || owner.shared != 0 {
			t.Errorf("left: %+v", owner)
		}
	}
}

// Without Identified, and for a user without an ID, nothing changes.
//
// Task: TASK-0738 AC-03
func TestIdentityWithoutAConnection(t *testing.T) {
	if !KeepForNode(t.Context()) || !KeepForUser(t.Context(), "a") {
		t.Error("a request without a connection is refused")
	}
	inIdentified(t, 4, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if !KeepForUser(r.Context(), "") {
			t.Error("the request is refused")
		}
		_, _ = io.Copy(io.Discard, r.Body)
	}), func(t *testing.T, s identified) {
		c := s.send(slow("/"))
		s.want("no user", 0, map[string]int{})
		s.flood()
		if !ended(c) {
			t.Error("the request of nobody keeps its connection")
		}
	})

	// A server without a bound for an address does not count.
	l := New(newPipeListener(), Options{Cap: 1})
	defer func() { _ = l.Close() }()
	served := false
	l.Identified(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { served = KeepForNode(r.Context()) })).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if !served {
		t.Error("a request without a bound is not served")
	}
}

// Many requests at once on connections that make room leave nothing behind.
//
// Task: TASK-0738 AC-03
func TestIdentitiesAtOnce(t *testing.T) {
	inIdentified(t, 8, byPath, func(t *testing.T, s identified) {
		var all sync.WaitGroup
		for i := range 60 {
			all.Go(func() {
				c := s.inner.dialFrom(address)
				defer func() { _ = c.Close() }()
				path := []string{"/node", "/login", "/user/a", "/user/b", "/user/c"}[i%5]
				_, _ = io.WriteString(c, slow(path)+"2")
				_ = c.SetReadDeadline(time.Now().Add(time.Second))
				_, _ = io.Copy(io.Discard, c)
			})
		}
		all.Wait()
		synctest.Sleep(time.Minute)
		s.listener.keysMu.Lock()
		defer s.listener.keysMu.Unlock()
		if len(s.listener.keys) != 0 || s.listener.Open() != 0 {
			t.Errorf("%d clients and %d connections are left", len(s.listener.keys), s.listener.Open())
		}
	})
}
