package datapath_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"

	"github.com/halvo/halvo/gen/daemonapi"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The route says how much it takes; without that it is 1 MiB.
//
// Task: TASK-0698 AC-01, AC-04
func TestLimitOfACall(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	size := 0
	w.serve(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Length", strconv.Itoa(size))
		_, _ = rw.Write(make([]byte, size))
	})
	for _, tc := range []struct {
		limit int64
		size  int
		want  apierrors.Code
	}{
		{0, datapath.DefaultAnswer, ""}, {0, datapath.DefaultAnswer + 1, apierrors.FileTooLarge},
		{4 << 20, 4 << 20, ""}, {4 << 20, 4<<20 + 1, apierrors.FileTooLarge}, {10, 11, apierrors.FileTooLarge},
		{datapath.MaxAnswer, datapath.MaxAnswer, ""}, {datapath.MaxAnswer, datapath.MaxAnswer + 1, apierrors.FileTooLarge},
	} {
		size = tc.size
		answer, err := w.do(datapath.Call{Operation: "readContent", Limit: tc.limit})
		if tc.want != "" {
			if problem.CodeOf(err) != tc.want {
				t.Errorf("%d of %d bytes: %v", tc.size, tc.limit, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%d of %d bytes: %v", tc.size, tc.limit, err)
		}
		if n, err := io.Copy(io.Discard, answer); n != int64(tc.size) || err != nil || answer.Length != n {
			t.Errorf("%d of %d bytes: %d, %v", tc.size, tc.limit, n, err)
		}
		_ = answer.Close()
	}
}

// A list is read entry by entry. What is no whole list of the contract is an
// error, whatever was read before it.
//
// Task: TASK-0698 AC-01 (S-07)
func TestAttackEach(t *testing.T) {
	t.Parallel()
	entry := func(name string) string { return `{"name":"` + name + `","size":3}` }
	long := strings.Repeat(`\u0001`, 255)
	many := strings.Repeat(entry(long)+",", 4999) + entry(long)
	for name, tc := range map[string]struct {
		body  string
		names int
		ok    bool
	}{
		"empty":                {`{"entries":[],"path":"."}`, 0, true},
		"others around it":     {` { "path" : "." , "entries" : [ ` + entry("a") + ` , ` + entry("b") + ` ] , "truncated" : true , "usage":{"a":[1]} } ` + "\n", 2, true},
		"5000 longest names":   {`{"entries":[` + many + `],"path":"."}`, 5000, true},
		"nothing":              {``, 0, false},
		"another value":        {`[]`, 0, false},
		"no entries":           {`{"path":"."}`, 0, false},
		"null entries":         {`{"entries":null}`, 0, false},
		"an object of entries": {`{"entries":{}}`, 0, false},
		"an array around it":   {`["entries",[]]`, 0, false},
		"entries twice":        {`{"entries":[` + entry("a") + `],"entries":[]}`, 1, false},
		"a member twice":       {`{"entries":[],"path":".","path":"x"}`, 0, false},
		"a name twice":         {`{"entries":[{"name":"a","name":"b"}]}`, 0, false},
		"a wrong type":         {`{"entries":[` + entry("a") + `,{"name":1}]}`, 1, false},
		"no end of the array":  {`{"entries":[` + entry("a"), 1, false},
		"no end of the object": {`{"entries":[` + entry("a") + `]`, 1, false},
		"more behind it":       {`{"entries":[` + entry("a") + `]}{}`, 1, false},
		"no JSON":              {`{"entries":[` + entry("a") + ` x]}`, 1, false},
		"a deep entry":         {`{"entries":[{"name":"a","x":` + strings.Repeat("[", 40) + strings.Repeat("]", 40) + `}]}`, 0, false},
		"a large entry":        {`{"entries":[` + entry(strings.Repeat("a", 1<<20)) + `]}`, 0, false},
		"a large other member": {`{"path":"` + strings.Repeat("a", 1<<20) + `","entries":[]}`, 0, false},
		"a large name":         {`{"` + strings.Repeat("a", 1<<20) + `":1,"entries":[]}`, 0, false},
		"many other members":   {`{"entries":[]` + strings.Join(numbered(17), "") + `}`, 0, false},
		"spaces":               {`{"entries":[` + strings.Repeat(" ", 1<<20) + `]}`, 0, false},
		"spaces at the end":    {`{"entries":[]}` + strings.Repeat(" ", 1<<20), 0, false},
	} {
		body := &closed{Reader: strings.NewReader(tc.body)}
		names := 0
		others, err := datapath.Each(body, "entries", func(e daemonapi.Entry) error {
			if names++; e.Name == "" {
				t.Errorf("%s: %+v", name, e)
			}
			return nil
		})
		if (err == nil) != tc.ok || names != tc.names || !body.closed || err != nil && problem.CodeOf(err) != apierrors.Internal {
			t.Errorf("%s: %d entries, closed %v: %v", name, names, body.closed, err)
		}
		if name == "others around it" && fmt.Sprintf("%s", others) != `map[path:"." truncated:true usage:{"a":[1]}]` {
			t.Errorf("%s: %s", name, others)
		}
	}

	// The error of the source and of the user of the entries stay as they are.
	gone, stop := problem.New(apierrors.NodeOffline, ""), errors.New("stop")
	for _, start := range []string{"", `{"entries":`, `{"entries":[` + entry("a"), `{"entries":[` + entry("a") + `]`, `{"entries":[]}`} {
		_, err := datapath.Each(io.NopCloser(io.MultiReader(strings.NewReader(start), failing{gone})), "entries", func(daemonapi.Entry) error { return nil })
		if problem.CodeOf(err) != apierrors.NodeOffline {
			t.Errorf("gone after %q: %v", start, err)
		}
	}
	calls := 0
	if _, err := datapath.Each(io.NopCloser(strings.NewReader(`{"entries":[{},{}]}`)), "entries", func(daemonapi.Entry) error { calls++; return stop }); !errors.Is(err, stop) || calls != 1 {
		t.Errorf("%v after %d entries", err, calls)
	}
}

func numbered(n int) (out []string) {
	for i := range n {
		out = append(out, fmt.Sprintf(`,"m%d":1`, i))
	}
	return out
}

type closed struct {
	io.Reader
	closed bool
}

func (c *closed) Close() error { c.closed = true; return nil }

type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }

// 64 lists of 16 MiB at the same time need a few MiB together while they are
// read.
//
// Task: TASK-0698 AC-03
func TestAttackMemoryOfLists(t *testing.T) {
	const lists, most = 64, 32 << 20
	name, err := json.Marshal(strings.Repeat("\x01", 255))
	if err != nil {
		t.Fatal(err)
	}
	entry := []byte(`{"name":` + string(name) + `,"mode":"0644","size":1,"type":"file","addressable":true,"modified_at":"2026-12-28T00:00:00Z"},`)
	page := []byte(strings.Repeat(string(entry), 100))
	heap := func() uint64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := heap()
	var ready, done sync.WaitGroup
	rest := make(chan struct{})
	ready.Add(lists)
	total := datapath.MaxAnswer / len(page)
	for i := range lists {
		done.Go(func() {
			body := []io.Reader{strings.NewReader(`{"entries":[`)}
			for range total {
				body = append(body, &again{page: page})
			}
			seen := 0
			stop := errors.New("stop")
			_, err := datapath.Each(io.NopCloser(io.MultiReader(append(body, strings.NewReader(`{}]}`))...)), "entries", func(daemonapi.Entry) error {
				if seen++; seen == 200 {
					ready.Done()
					<-rest
				}
				if seen > 200 && i > 0 {
					return stop // one of them shows that the rest was still to come
				}
				return nil
			})
			if i == 0 && (err != nil || seen != total*100+1) || i > 0 && !errors.Is(err, stop) {
				t.Errorf("%d entries: %v", seen, err)
			}
		})
	}
	ready.Wait()
	during := heap()
	close(rest)
	done.Wait()
	t.Logf("%d lists: %.1f MiB more", lists, float64(int64(during)-int64(before))/(1<<20)) //nolint:gosec // sizes of a heap
	if during > before+most {
		t.Errorf("%d lists need %d MiB", lists, (during-before)>>20)
	}
}

// again reads a shared page once.
type again struct {
	page []byte
	at   int
}

func (a *again) Read(p []byte) (int, error) {
	n := copy(p, a.page[a.at:])
	if a.at += n; n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

// The console is reached with the rules of a call: only the node of the
// server while it is connected, by its key, without a redirect. The handshake
// has the origin of the panel and no credential, and counts as a call only
// until it is done.
//
// Task: TASK-0698 AC-02 (D28, S-02, T-A08)
func TestAttackConsole(t *testing.T) {
	t.Parallel()
	const origin = "https://panel.example"
	w := newWorld(t)
	var seen []*http.Request
	accept := func(rw http.ResponseWriter, r *http.Request) {
		seen = append(seen, r)
		conn, err := websocket.Accept(rw, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_, message, _ := conn.Read(r.Context())
		_ = conn.Write(r.Context(), websocket.MessageText, message)
	}
	node := w.serve(accept)
	pin := w.spki
	open := func(nodeID string) (*websocket.Conn, error) {
		ctx, subj := w.key(t.Context(), "key_1")
		return w.client.Console(ctx, subj, nodeID, w.server, origin)
	}
	conn, err := open(w.node.ID)
	if err != nil {
		t.Fatal(err)
	}
	if busy := w.client.Busy(); busy != [3]int{} {
		t.Errorf("an open console counts as a call: %v", busy)
	}
	if err := conn.Write(t.Context(), websocket.MessageText, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, message, err := conn.Read(t.Context()); string(message) != "hello" || err != nil {
		t.Errorf("%q, %v", message, err)
	}
	_ = conn.CloseNow()
	if r := seen[0]; len(seen) != 1 || r.URL.RequestURI() != "/api/servers/"+w.server+"/console" || r.Header.Get("Origin") != origin || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || len(w.tokens) != 0 {
		t.Errorf("%d handshakes, first %s with %v, %d tokens", len(seen), r.URL, r.Header, len(w.tokens))
	}

	refused := func(name, nodeID string, want apierrors.Code, handshakes int) {
		t.Helper()
		seen = nil
		conn, err := open(nodeID)
		if err == nil {
			_ = conn.CloseNow()
		}
		if problem.CodeOf(err) != want || len(seen) != handshakes {
			t.Errorf("%s: %v after %d handshakes", name, err, len(seen))
		}
		if busy := w.client.Busy(); busy != [3]int{} {
			t.Errorf("%s: busy %v", name, busy)
		}
	}
	if _, err := open(ids.New(ids.Node)); err == nil {
		t.Error("an unknown node has a console")
	}
	w.spki = make([]byte, 32)
	refused("another key", w.node.ID, apierrors.NodeOffline, 0)
	w.spki = nil
	refused("no key", w.node.ID, apierrors.NodeOffline, 0)
	w.spki = pin
	last := w.node.LastSeenAt
	w.node.LastSeenAt = nil
	refused("not connected", w.node.ID, apierrors.NodeOffline, 0)
	w.node.LastSeenAt = last
	for _, to := range []string{node.URL + "/api/servers/x/console", "/elsewhere"} {
		redirects := 0
		w.serve(func(rw http.ResponseWriter, r *http.Request) {
			redirects++
			http.Redirect(rw, r, to, http.StatusTemporaryRedirect)
		})
		refused("a redirect to "+to, w.node.ID, apierrors.NodeOffline, 0)
		if redirects != 1 {
			t.Errorf("%d requests after a redirect", redirects)
		}
	}
	for status, want := range map[int]apierrors.Code{
		http.StatusTooManyRequests: apierrors.RateLimited, http.StatusForbidden: apierrors.Internal, http.StatusUnauthorized: apierrors.Internal, http.StatusOK: apierrors.Internal,
	} {
		w.serve(func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(status) })
		refused("status "+strconv.Itoa(status), w.node.ID, want, 0)
	}
	if _, err := w.client.Console(context.Background(), authz.Subject{UserID: w.user}, w.node.ID, w.server, origin); err == nil {
		t.Error("a console without a key")
	}
}

// A refusal is a short problem: the panel reads 64 KiB of it, whatever the call
// may take, and a longer one gives no known reason.
//
// Task: TASK-0698 AC-01 (S-07)
func TestAttackLargeRefusal(t *testing.T) {
	t.Parallel()
	const most = 64 << 10
	problemOf := func(size int) string {
		const head, tail = `{"code":"validation_failed","errors":[],"detail":"`, `"}`
		return head + strings.Repeat("a", size-len(head)-len(tail)) + tail
	}
	for name, tc := range map[string]struct {
		body string
		want apierrors.Code
	}{
		"64 KiB":        {problemOf(most), apierrors.ValidationFailed},
		"a byte more":   {problemOf(most + 1), apierrors.Internal},
		"many problems": {`{"code":"validation_failed","errors":[` + strings.Repeat(`{},`, 5<<20) + `{}]}`, apierrors.Internal},
	} {
		w := newWorld(t)
		read := &counter{Reader: strings.NewReader(tc.body)}
		w.client.SetDial(func(context.Context, string, []byte) (datapath.Peer, error) {
			return slow{&atomic.Int64{}, func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusUnprocessableEntity, Header: http.Header{}, Body: io.NopCloser(read), ContentLength: int64(len(tc.body))}, nil
			}}, nil
		})
		_, err := w.do(datapath.Call{Operation: "readContent", Limit: datapath.MaxAnswer})
		if refused, ok := errors.AsType[*datapath.Refusal](err); problem.CodeOf(err) != tc.want || ok != (tc.want == apierrors.ValidationFailed) {
			t.Errorf("%s: %v, a refusal %v", name, err, refused)
		}
		if read.n > most {
			t.Errorf("%s: %d bytes are read", name, read.n)
		}
		if busy := w.client.Busy(); busy != [3]int{} {
			t.Errorf("%s: busy %v", name, busy)
		}
	}
}

type counter struct {
	io.Reader
	n int
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.n += n
	return n, err
}

// The log says why a node could not be called, but neither which file the
// request was for nor more than a little of what the node sent.
//
// Task: TASK-0698 AC-01, AC-02 (S-13)
func TestAttackLogOfAFailedCall(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("TEXT-OF-THE-NODE", 3000)
	for name, handler := range map[string]http.HandlerFunc{
		"a redirect": func(rw http.ResponseWriter, r *http.Request) {
			http.Redirect(rw, r, "https://evil.example/"+text, http.StatusTemporaryRedirect)
		},
		"another protocol": func(rw http.ResponseWriter, _ *http.Request) {
			rw.Header().Set("Connection", "Upgrade")
			rw.Header().Set("Upgrade", "password=hunter2 "+text)
			rw.WriteHeader(http.StatusSwitchingProtocols)
		},
		"a broken connection": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	} {
		w := newWorld(t)
		w.serve(handler)
		// safehttp refuses a switch that a call did not ask for
		// (TestAttackPeerResponseWithoutALength), the peer of these tests not.
		if name != "another protocol" {
			if _, err := w.do(datapath.Call{Operation: "readContent", Query: url.Values{"path": {"tenants-file.txt"}}}); err == nil {
				t.Errorf("%s: no error", name)
			}
		}
		ctx, subj := w.key(t.Context(), "key_1")
		if conn, err := w.client.Console(ctx, subj, w.node.ID, w.server, "https://panel.example"); err == nil {
			_ = conn.CloseNow()
			t.Errorf("%s: a console", name)
		}
		logs := w.logs.String()
		if n := strings.Count(logs, "a node could not be called"); n == 0 || len(logs) > n*600 {
			t.Errorf("%s: %d bytes in %d lines", name, len(logs), n)
		}
		for _, secret := range []string{"tenants-file", "evil.example", "hunter2", w.server} {
			if strings.Contains(logs, secret) {
				t.Errorf("%s: the log has %q: %.900s", name, secret, logs)
			}
		}
	}
}

// Every call closes the connection to its node when it ends.
//
// Task: TASK-0698 AC-01, AC-02
func TestConnectionEndsWithTheCall(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var closed atomic.Int64
	w.client.SetDial(func(context.Context, string, []byte) (datapath.Peer, error) {
		return idle{slow{&atomic.Int64{}, func(*http.Request) (*http.Response, error) { return answerWith(http.StatusOK, "a"), nil }}, &closed}, nil
	})
	answer, err := w.do(datapath.Call{Operation: "readContent"})
	if err != nil || closed.Load() != 0 {
		t.Fatalf("%v, closed %d times before the end", err, closed.Load())
	}
	_ = answer.Close()
	if closed.Load() != 1 {
		t.Errorf("closed %d times after a call", closed.Load())
	}
	ctx, subj := w.key(t.Context(), "key_1")
	_, _ = w.client.Console(ctx, subj, w.node.ID, w.server, "https://panel.example")
	if closed.Load() != 2 {
		t.Errorf("closed %d times after a console", closed.Load())
	}
}

type idle struct {
	slow
	closed *atomic.Int64
}

func (i idle) CloseIdleConnections() { i.closed.Add(1) }
