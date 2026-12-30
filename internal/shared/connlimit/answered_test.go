package connlimit

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/shared/httpserver"
)

// chunks is the part of a large answer that the server sends at once.
const chunks = 3 * 32 << 10

// large answers with chunks and a tail that net/http holds back until the
// handler has returned. returned is closed then. The path says who sends the
// request (byPath); with ?length the answer has a Content-Length.
func large(tail int, returned chan struct{}) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(returned)
		if user, ok := strings.CutPrefix(r.URL.Path, "/user/"); ok {
			KeepForUser(r.Context(), user)
		}
		if r.URL.RawQuery == "length" {
			w.Header().Set("Content-Length", fmt.Sprint(chunks+tail))
		}
		b := make([]byte, 32<<10)
		for range chunks / len(b) {
			_, _ = w.Write(b)
		}
		_, _ = w.Write(b[:tail])
	})
}

// transport is a client at the address.
func (s identified) transport(http2 bool) *http.Transport {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(!http2)
	protocols.SetUnencryptedHTTP2(http2)
	t := &http.Transport{Protocols: protocols, DialContext: func(context.Context, string, string) (net.Conn, error) { return s.inner.dialFrom(address), nil }}
	s.t.Cleanup(t.CloseIdleConnections)
	return t
}

// slowly reads body until done is closed, a little at a time, and returns how
// much it got.
func slowly(t *testing.T, body io.Reader, done <-chan struct{}) int {
	t.Helper()
	b := make([]byte, 512)
	for got := 0; ; {
		synctest.Wait()
		select {
		case <-done:
			return got
		default:
		}
		n, err := body.Read(b)
		got += n
		if err != nil {
			t.Fatalf("after %d bytes: %v", got, err)
		}
	}
}

// A client takes a large answer slowly. The handler has returned, and the
// server still has the last bytes, when the address of the client opens as many
// connections as it may have. The client gets the whole answer, whatever its
// form, if the request keeps its connection; a user pays with a place until
// then. Nobody without an identity keeps one in this way.
//
// Task: TASK-0726 AC-02, TASK-0738 AC-02, AC-03 (S-08, S-09)
func TestAttackEndOfASlowAnswer(t *testing.T) {
	for _, form := range []struct {
		name, query string
		tail        int
		http2       bool
	}{
		{name: "with its length", query: "?length", tail: 2000},
		{name: "without its length", tail: 2000},
		{name: "HTTP/2", tail: heldBack, http2: true},
	} {
		for _, who := range []struct {
			name, path string
			in         func(*Listener, http.Handler) http.Handler
			whole      bool
			users      map[string]int
		}{
			{"in progress", "/", (*Listener).InProgress, true, map[string]int{}},
			{"in progress, of a user", "/user/a", (*Listener).InProgress, true, map[string]int{}},
			{"of a user", "/user/a", (*Listener).Identified, true, map[string]int{"a": 1}},
			{"of nobody", "/", (*Listener).Identified, false, map[string]int{}},
		} {
			t.Run(form.name+" "+who.name, func(t *testing.T) {
				returned := make(chan struct{})
				inServer(t, 8, large(form.tail, returned), who.in, func(t *testing.T, s identified) {
					transport := s.transport(form.http2)
					transport.ReadBufferSize = 16
					transport.HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerStream: 64 << 10}
					req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://panel"+who.path+form.query, nil)
					if err != nil {
						t.Fatal(err)
					}
					res, err := transport.RoundTrip(req)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = res.Body.Close() }()
					got := slowly(t, res.Body, returned)
					s.want("the end is with the server", len(who.users), who.users)
					s.flood()
					rest, err := io.Copy(io.Discard, res.Body)
					if whole := err == nil && got+int(rest) == chunks+form.tail; whole != who.whole {
						t.Errorf("the client has %d and then %d of %d bytes, %v", got, rest, chunks+form.tail, err)
					}
					synctest.Sleep(3 * lastLook)
					s.want("the client has everything", 0, map[string]int{})
				})
			})
		}
	}
}

// The end of an answer holds up a request only as long as the server may write,
// and not at all when the client has gone or the handler has given up. Then the
// place comes back, and the client sees that something is missing.
//
// Task: TASK-0726 AC-02, TASK-0738 AC-03 (S-03, S-08)
func TestEndOfAnAnswerThatNobodyTakes(t *testing.T) {
	const tail = 2000
	for _, tc := range []struct {
		name   string
		finish func(c net.Conn, stop func()) // after the handler has returned
		panics bool
		takes  time.Duration
	}{
		{name: "the write deadline", finish: func(net.Conn, func()) { synctest.Sleep(httpserver.WriteTimeout) }, takes: httpserver.WriteTimeout},
		{name: "an earlier deadline", finish: func(_ net.Conn, stop func()) { stop() }},
		{name: "the client has gone", finish: func(c net.Conn, _ func()) { _ = c.Close() }},
		{name: "a panic", panics: true, finish: func(net.Conn, func()) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			returned := make(chan struct{})
			answer := large(tail, returned)
			var stop func()
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				stop = func() { _ = http.NewResponseController(w).SetWriteDeadline(time.Now()) }
				answer.ServeHTTP(w, r)
				if tc.panics {
					panic(http.ErrAbortHandler)
				}
			})
			inServer(t, 8, handler, (*Listener).Identified, func(t *testing.T, s identified) {
				start := time.Now()
				c := s.send("GET /user/a?length HTTP/1.1\r\nHost: panel\r\n\r\n")
				res, err := http.ReadResponse(bufio.NewReaderSize(c, 16), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = res.Body.Close() }()
				got := slowly(t, res.Body, returned)
				if !tc.panics {
					s.want("the end is with the server", 1, map[string]int{"a": 1})
				}
				tc.finish(c, stop)
				s.want("afterwards", 0, map[string]int{})
				if took := time.Since(start); took != tc.takes {
					t.Errorf("the place comes back after %v, want %v", took, tc.takes)
				}
				synctest.Sleep(time.Second) // the server lingers
				rest, err := io.Copy(io.Discard, res.Body)
				if err == nil || got+int(rest) >= chunks+tail {
					t.Errorf("the client has %d and then %d of %d bytes, %v", got, rest, chunks+tail, err)
				}
			})
		})
	}
}

// Small answers that a client does not read do not keep its connection: the
// server does not wait for them, and anybody gets them.
//
// Task: TASK-0726 AC-01 (S-08, S-09)
func TestAttackAnswersNotRead(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, strings.Repeat("no", 500), http.StatusUnauthorized)
	})
	inServer(t, 8, handler, (*Listener).InProgress, func(t *testing.T, s identified) {
		var conns []net.Conn
		for range s.listener.PerKey() {
			c := s.inner.dialFrom(address)
			t.Cleanup(func() { _ = c.Close() })
			go func() { _, _ = io.WriteString(c, strings.Repeat("GET / HTTP/1.1\r\nHost: panel\r\n\r\n", 100)) }()
			synctest.Wait()
			conns = append(conns, c)
		}
		s.flood()
		if n := open(conns); n != 0 {
			t.Errorf("%d connections with answers that nobody reads stay", n)
		}
	})
}

// A connection that the handler has taken over, like the one of a console, has no
// answer whose end is with the server, however much went out on it.
//
// Task: TASK-0726 AC-02
func TestEndOfAConnectionTakenOver(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = c.Close() }()
		_, _ = c.Write(make([]byte, chunks))
	})
	in := func(l *Listener, next http.Handler) http.Handler {
		next = l.InProgress(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("the end of the request: %v", p)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
	inServer(t, 8, handler, in, func(t *testing.T, s identified) {
		c := s.send("GET / HTTP/1.1\r\nHost: panel\r\n\r\n")
		if n, err := io.Copy(io.Discard, c); n != chunks || err != nil {
			t.Errorf("%d of %d bytes, %v", n, chunks, err)
		}
		s.want("the console has ended", 0, map[string]int{})
	})
}

// A client sees the same answer with a listener as without one: also a small
// one, one without a body and the refusal of a body that is too large, after
// which the server closes the connection.
//
// Task: TASK-0726 AC-02
func TestAnswersStayTheSame(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 10))
			http.Error(w, fmt.Sprint(err), http.StatusRequestEntityTooLarge)
			return
		}
		var size, status int
		if _, err := fmt.Sscanf(r.URL.Path, "/%d/%d", &size, &status); err != nil {
			t.Error(err)
		}
		if r.URL.RawQuery == "length" {
			w.Header().Set("Content-Length", fmt.Sprint(size))
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, strings.Repeat("x", size))
	})
	type answer struct {
		status  int
		length  int64
		form    []string
		closed  bool // the connection, after the answer
		body    int
		failure error
	}
	answers := func(in func(*Listener, http.Handler) http.Handler, http2 bool) map[string]answer {
		all := map[string]answer{}
		inServer(t, 100, handler, in, func(t *testing.T, s identified) {
			transport := s.transport(http2)
			for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
				for _, path := range []string{"/0/200", "/2/200", "/2/200?length", "/2048/200", "/2049/200", "/4096/200", "/4097/200", "/4097/200?length", "/100000/200", "/100000/200?length", "/0/204", "/0/304", "/300/404"} {
					var body io.Reader
					if method == http.MethodPost { // too large
						body = strings.NewReader(path + strings.Repeat("x", 100))
					}
					req, err := http.NewRequestWithContext(t.Context(), method, "http://panel"+path, body)
					if err != nil {
						t.Fatal(err)
					}
					if method == http.MethodPost { // the server may be closing the connection
						transport = s.transport(http2)
					}
					res, err := transport.RoundTrip(req)
					if err != nil {
						t.Fatal(method, path, err)
					}
					b, err := io.ReadAll(res.Body)
					_ = res.Body.Close()
					all[method+" "+path] = answer{res.StatusCode, res.ContentLength, res.TransferEncoding, res.Close, len(b), err}
				}
			}
		})
		return all
	}
	for _, http2 := range []bool{false, true} {
		plain := answers(func(_ *Listener, next http.Handler) http.Handler { return next }, http2)
		for request, got := range answers((*Listener).InProgress, http2) {
			want := plain[request]
			if got.status != want.status || got.length != want.length || !slices.Equal(got.form, want.form) || got.closed != want.closed || got.body != want.body || !errors.Is(got.failure, want.failure) {
				t.Errorf("HTTP/2 %t, %s: %+v, want %+v", http2, request, got, want)
			}
		}
	}
}

// With HTTP/2 a small answer stays the same, too, while a large one goes out on
// the same connection, and the handler can do with it what it can without a
// listener.
//
// Task: TASK-0726 AC-02
func TestSmallAnswerDuringALargeOne(t *testing.T) {
	var began, proceed chan struct{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/large" {
			_, _ = w.Write(make([]byte, chunks))
			return
		}
		close(began)
		<-proceed
		if _, ok := w.(http.Flusher); !ok {
			t.Error("the answer cannot be flushed")
		}
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute)); err != nil {
			t.Error("the write deadline:", err)
		}
		_, _ = io.WriteString(w, "ok")
	})
	inServer(t, 8, handler, (*Listener).InProgress, func(t *testing.T, s identified) {
		began, proceed = make(chan struct{}), make(chan struct{})
		transport := s.transport(true)
		// get returns the Content-Length.
		get := func(path string) (int64, error) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://panel"+path, nil)
			if err != nil {
				return 0, err
			}
			res, err := transport.RoundTrip(req)
			if err != nil {
				return 0, err
			}
			defer func() { _ = res.Body.Close() }()
			_, err = io.Copy(io.Discard, res.Body)
			return res.ContentLength, err
		}
		over := make(chan struct{})
		go func() {
			defer close(over)
			if n, err := get("/small"); err != nil || n != 2 {
				t.Errorf("the small answer: a length of %d, %v", n, err)
			}
		}()
		<-began
		if _, err := get("/large"); err != nil {
			t.Error("the large answer:", err)
		}
		close(proceed)
		<-over
		if n := s.listener.Open(); n != 1 {
			t.Errorf("%d connections, want one for both", n)
		}
	})
}

// A handler that has ended its own work, for example after a revocation, does
// not wait for the client.
//
// Task: TASK-0726 AC-02 (S-03)
func TestAnswerOfWorkThatHasEnded(t *testing.T) {
	returned := make(chan struct{})
	answer := large(2000, returned)
	took := time.Duration(-1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer.ServeHTTP(w, r)
		ctx, cancel := context.WithCancel(r.Context())
		cancel()
		start := time.Now()
		Answered(ctx, w)
		took = time.Since(start)
	})
	inServer(t, 8, handler, (*Listener).InProgress, func(t *testing.T, s identified) {
		res, err := http.ReadResponse(bufio.NewReaderSize(s.send("GET / HTTP/1.1\r\nHost: panel\r\n\r\n"), 16), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		slowly(t, res.Body, returned)
		synctest.Sleep(httpserver.WriteTimeout)
		if took != 0 {
			t.Errorf("the handler waited %v", took)
		}
	})
}

// A request that lets go of its connection goes on, but its connection waits
// from then on, and not before: the address gets a new one for it.
//
// Task: TASK-0726 AC-01, AC-02 (S-09)
func TestLetGo(t *testing.T) {
	LetGo(t.Context()) // nothing without a listener
	var proceed, over chan struct{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/refused" {
			_, _ = io.Copy(io.Discard, r.Body)
			return
		}
		defer close(over)
		<-proceed
		LetGo(r.Context())
		LetGo(r.Context()) // the second time changes nothing
		<-r.Context().Done()
	})
	inServer(t, 8, handler, (*Listener).InProgress, func(t *testing.T, s identified) {
		proceed, over = make(chan struct{}), make(chan struct{})
		other := s.send(slow("/"))
		c := s.send("GET /refused HTTP/1.1\r\nHost: panel\r\n\r\n")
		s.flood()
		if n := open([]net.Conn{c, other}); n != 2 {
			t.Fatalf("%d of the two requests go on", n)
		}
		close(proceed)
		synctest.Wait()
		if n := open([]net.Conn{c}); n != 1 {
			t.Error("the connection is closed without need")
		}
		s.listener.keysMu.Lock()
		waiting := s.listener.keys[address].waiting.Len()
		s.listener.keysMu.Unlock()
		if waiting != s.listener.PerKey()-1 {
			t.Errorf("%d connections wait, want all but the one of the other request", waiting)
		}
		s.flood()
		if n := open([]net.Conn{c}); n != 0 {
			t.Error("the connection does not make room")
		}
		<-over
		if !finish(other) {
			t.Error("the other request has no answer")
		}
	})
}
