package safehttp

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const peerURL = "https://node2.example:8443"

// upTo sends a GET for path with the bound limit and reads the response.
func upTo(ctx context.Context, p *Peer, path string, limit int64) (n int64, status int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, peerURL+path, nil)
	if err != nil {
		return 0, 0, err
	}
	resp, err := p.DoUpTo(req, limit)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	n, err = io.Copy(io.Discard, resp.Body)
	return n, resp.StatusCode, err
}

// A response up to the bound of the caller arrives whole. One that announces
// more is refused before the caller has a status, any other one ends in an
// error: at the bound, where the connection breaks off, or with the context.
//
// Task: TASK-0698 AC-01 (S-07)
func TestAttackPeerLargeResponses(t *testing.T) {
	const limit = 3 << 20
	content := make([]byte, limit+1)
	started := make(chan struct{}, 1)
	var seen *http.Request
	e := newPeerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		name, size, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		n, _ := strconv.Atoi(size)
		switch name {
		case "length":
			w.Header().Set("Content-Length", size)
			_, _ = w.Write(content[:n])
		case "none":
			_ = http.NewResponseController(w).Flush()
			_, _ = w.Write(content[:n])
		case "cut":
			w.Header().Set("Content-Length", size)
			_, _ = w.Write(content[:n/2])
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		case "cut-none":
			_, _ = w.Write(content[:n/2])
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		case "gzip":
			w.Header().Set("Content-Encoding", "gzip")
		case "endless":
			_, _ = w.Write(content[:n])
			_ = http.NewResponseController(w).Flush()
			started <- struct{}{}
			<-r.Context().Done()
			panic(http.ErrAbortHandler) // no regular end that the client could still read
		case "redirect":
			http.Redirect(w, r, peerURL+"/length/1", http.StatusTemporaryRedirect)
		}
	}))
	p := e.peer(t, peerURL, e.key.pin)

	for _, path := range []string{"/length/", "/none/"} {
		if n, status, err := upTo(t.Context(), p, path+strconv.Itoa(limit), limit); n != limit || status != http.StatusOK || err != nil {
			t.Errorf("%s: %d bytes, status %d, %v", path, n, status, err)
		}
	}
	if seen.ProtoMajor != 1 || seen.Header.Get("Accept-Encoding") != "" {
		t.Errorf("sent over %s with %v", seen.Proto, seen.Header)
	}
	if n, status, err := upTo(t.Context(), p, "/length/"+strconv.Itoa(limit+1), limit); !errors.Is(err, ErrResponseTooLarge) || status != 0 || n != 0 {
		t.Errorf("an announced byte too much: %d bytes, status %d, %v", n, status, err)
	}
	if n, _, err := upTo(t.Context(), p, "/none/"+strconv.Itoa(limit+1), limit); !errors.Is(err, ErrResponseTooLarge) || n != limit {
		t.Errorf("a byte too much without a length: %d bytes, %v", n, err)
	}
	for _, path := range []string{"/cut/2000", "/cut-none/2000"} {
		if n, _, err := upTo(t.Context(), p, path, limit); !errors.Is(err, io.ErrUnexpectedEOF) || n != 1000 {
			t.Errorf("%s: %d bytes, %v", path, n, err)
		}
	}
	if _, status, err := upTo(t.Context(), p, "/gzip/0", limit); !errors.Is(err, ErrEncodedResponse) || status != 0 {
		t.Errorf("a compressed response: status %d, %v", status, err)
	}
	hits := e.stats.hits.Load()
	if _, status, err := upTo(t.Context(), p, "/redirect/", limit); !errors.Is(err, ErrRedirect) || status != 0 || e.stats.hits.Load() != hits+1 {
		t.Errorf("a redirect: status %d, %v after %d requests", status, err, e.stats.hits.Load()-hits)
	}

	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-started; cancel() }()
	if n, _, err := upTo(ctx, p, "/endless/1000", limit); !errors.Is(err, context.Canceled) || n > 1000 {
		t.Errorf("a response without an end: %d bytes, %v", n, err)
	}

	// The bound is the caller's, up to a ceiling, and never missing.
	hits = e.stats.hits.Load()
	for _, wrong := range []int64{0, -1, MaxPeerResponseBytes + 1} {
		if _, _, err := upTo(t.Context(), p, "/length/1", wrong); !errors.Is(err, ErrInvalidPeerLimit) {
			t.Errorf("the limit %d: %v", wrong, err)
		}
	}
	for _, target := range []string{"https://node2.example:8444/", "http://node2.example:8443/", "https://node3.example:8443/", "https://10.0.0.5:8443/"} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if resp, err := p.DoUpTo(req, limit); !errors.Is(err, ErrWrongAuthority) {
			if err == nil {
				_ = resp.Body.Close()
			}
			t.Errorf("%s: %v", target, err)
		}
	}
	if _, _, err := upTo(t.Context(), e.peer(t, peerURL, newPeerKey(t).pin), "/length/1", limit); !errors.Is(err, ErrPeerKeyMismatch) {
		t.Errorf("another key: %v", err)
	}
	if n := e.stats.hits.Load(); n != hits {
		t.Errorf("%d requests arrived", n-hits)
	}
	var zero Peer
	for _, none := range []*Peer{nil, &zero} {
		if _, _, err := upTo(t.Context(), none, "/length/1", limit); err == nil {
			t.Error("a zero peer sent a request")
		}
		if conn, err := none.DialWebSocket(t.Context(), "/", nil, 1); err == nil {
			_ = conn.CloseNow()
			t.Error("a zero peer opened a WebSocket")
		}
	}
}

// echo accepts a WebSocket and sends every message back.
func echo(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(-1)
	for {
		kind, message, err := conn.Read(r.Context())
		if err != nil || conn.Write(r.Context(), kind, message) != nil {
			return
		}
	}
}

// A WebSocket has the rules of every other request: only the pinned key, only
// the address and the port of the peer, no redirect, and nothing is sent
// before the key is checked.
//
// Task: TASK-0698 AC-02 (S-07, T-A08)
func TestAttackPeerWebSocket(t *testing.T) {
	const limit = 100_000
	var seen *http.Request
	var elsewhere string
	e := newPeerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		switch r.URL.Path {
		case "/console":
			echo(w, r)
		case "/redirect":
			http.Redirect(w, r, elsewhere, http.StatusTemporaryRedirect)
		case "/busy":
			http.Error(w, "rate_limited", http.StatusTooManyRequests)
		case "/other-protocol":
			w.Header().Set("Connection", "Upgrade")
			w.Header().Set("Upgrade", "h2c")
			w.WriteHeader(http.StatusSwitchingProtocols)
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close() // the client reads on for 3 seconds
			}
		case "/hang":
			<-r.Context().Done()
		}
	}))
	p := e.peer(t, peerURL, e.key.pin)

	ctx, cancel := context.WithCancel(t.Context())
	conn, err := p.DialWebSocket(ctx, "/console?a=b", http.Header{"Origin": {"https://panel.example"}}, limit)
	if err != nil {
		t.Fatal(err)
	}
	cancel() // it bounds the handshake only
	if seen.Header.Get("Origin") != "https://panel.example" || seen.Host != "node2.example:8443" || seen.URL.RawQuery != "a=b" || seen.Header.Get("Sec-WebSocket-Extensions") != "" {
		t.Errorf("the handshake is %s %s with %v", seen.Host, seen.URL, seen.Header)
	}
	for _, size := range []int{1, limit} {
		if err := conn.Write(t.Context(), websocket.MessageText, []byte(strings.Repeat("a", size))); err != nil {
			t.Fatal(err)
		}
		if _, got, err := conn.Read(t.Context()); err != nil || len(got) != size {
			t.Fatalf("%d of %d bytes: %v", len(got), size, err)
		}
	}
	if err := conn.Write(t.Context(), websocket.MessageText, []byte(strings.Repeat("a", limit+1))); err != nil {
		t.Fatal(err)
	}
	if _, got, err := conn.Read(t.Context()); !errors.Is(err, websocket.ErrMessageTooBig) {
		t.Errorf("a message beyond the limit: %d bytes, %v", len(got), err)
	}
	_ = conn.CloseNow()

	dial := func(p *Peer, path string, limit int64) error {
		conn, err := p.DialWebSocket(t.Context(), path, nil, limit)
		if err == nil {
			_ = conn.CloseNow()
		}
		return err
	}
	// Another key, and the key of the peer at another address, get no byte.
	hits := e.stats.hits.Load()
	if err := dial(e.peer(t, peerURL, newPeerKey(t).pin), "/console", limit); !errors.Is(err, ErrPeerKeyMismatch) {
		t.Errorf("another key: %v", err)
	}
	other, otherStats := peerServer(t, newPeerKey(t).cert, nil)
	e.dialer.route("10.0.0.6:8443", other.Listener.Addr().String())
	e.resolver.set("node2.example", "10.0.0.6")
	if err := dial(p, "/console", limit); err != nil {
		t.Errorf("another DNS answer moved the client: %v", err)
	}
	if err := dial(e.peer(t, peerURL, e.key.pin), "/console", limit); !errors.Is(err, ErrPeerKeyMismatch) {
		t.Errorf("another server at the address: %v", err)
	}
	for _, path := range []string{"@127.0.0.1/console", ".evil.example/console", "", "console", "0/console"} {
		if err := dial(p, path, limit); !errors.Is(err, ErrWrongAuthority) {
			t.Errorf("the path %q: %v", path, err)
		}
	}
	for _, wrong := range []int64{0, -1, MaxPeerMessageBytes + 1} {
		if err := dial(p, "/console", wrong); !errors.Is(err, ErrInvalidPeerLimit) {
			t.Errorf("the limit %d: %v", wrong, err)
		}
	}
	if n := e.stats.hits.Load(); n != hits+1 {
		t.Errorf("%d handshakes arrived, want 1", n-hits)
	}

	// A redirect during the upgrade, also to the peer itself.
	for _, to := range []string{peerURL + "/console", "/console", "https://10.0.0.6:8443/console", "wss://node2.example:8443/console", "http://127.0.0.1/console"} {
		hits := e.stats.hits.Load()
		elsewhere = to
		if err := dial(p, "/redirect", limit); !errors.Is(err, ErrRedirect) || e.stats.hits.Load() != hits+1 {
			t.Errorf("a redirect to %s: %v after %d requests", to, err, e.stats.hits.Load()-hits)
		}
	}
	if otherStats.hits.Load() != 0 {
		t.Error("the other server got a request")
	}
	for _, dialed := range e.dialer.dials() {
		if dialed != "10.0.0.5:8443" && dialed != "10.0.0.6:8443" {
			t.Errorf("dialed %s", dialed)
		}
	}

	var refused *HandshakeError
	if err := dial(p, "/busy", limit); !errors.As(err, &refused) || refused.Status != http.StatusTooManyRequests {
		t.Errorf("a refusal: %v", err)
	}
	if err := dial(p, "/other-protocol", limit); err == nil {
		t.Error("another protocol was taken for a WebSocket")
	}
	ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := p.DialWebSocket(ctx, "/hang", nil, limit); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a handshake without an end: %v", err)
	}
}

// What a caller of DoUpTo and DialWebSocket may do is no change for the
// others: Do keeps its bound and refuses an upgrade, on the same Peer too,
// and no other client of the package got a way to ask for more.
//
// Task: TASK-0698 AC-04
func TestAttackPeerLimitsReachNoOtherCaller(t *testing.T) {
	e := newPeerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(2*MaxResponseBytes))
		_, _ = w.Write(make([]byte, 2*MaxResponseBytes))
	}))
	p := e.peer(t, peerURL, e.key.pin)
	for range 2 {
		if n, _, err := upTo(t.Context(), p, "/", MaxPeerResponseBytes); n != 2*MaxResponseBytes || err != nil {
			t.Fatalf("%d bytes, %v", n, err)
		}
		if body, err := peerSend(p, http.MethodGet, peerURL+"/", ""); !errors.Is(err, ErrResponseTooLarge) || len(body) != MaxResponseBytes {
			t.Fatalf("Do: %d bytes, %v", len(body), err)
		}
	}

	public, err := NewPublic(PublicConfig{Resolver: e.resolver, Dialer: e.dialer})
	if err != nil {
		t.Fatal(err)
	}
	authority, err := New(Config{Authority: peerURL, Resolver: e.resolver, Dialer: e.dialer})
	if err != nil {
		t.Fatal(err)
	}
	for name, client := range map[string]Doer{"public": public.Unary(), "authority": authority.Unary()} {
		g, ok := client.c.Transport.(*guard)
		if !ok || g.limit != MaxResponseBytes {
			t.Errorf("%s client: %+v", name, client.c.Transport)
		}
	}
	policy, err := NewPolicyClient(DialPolicy{}, PolicyClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if tr, ok := policy.Transport.(*httpsPolicyTransport); !ok || tr.limit != MaxResponseBytes {
		t.Errorf("policy client: %+v", policy.Transport)
	}
	upgrade, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, peerURL+"/", nil)
	upgrade.Header.Set("Upgrade", "websocket")
	dials := len(e.dialer.dials())
	for name, c := range map[string]doer{"peer": p, "peer up to": doerFunc(func(r *http.Request) (*http.Response, error) { return p.DoUpTo(r, 1) }),
		"policy": policy, "policy without options": NewClientWithPolicy(DialPolicy{})} {
		if err := peerDo(c, upgrade.Clone(t.Context())); !errors.Is(err, ErrWrongAuthority) {
			t.Errorf("%s: an upgrade: %v", name, err)
		}
	}
	if n := len(e.dialer.dials()); n != dials {
		t.Errorf("%d dials", n-dials)
	}

	var methods []string
	for m := range reflect.TypeFor[*Peer]().Methods() {
		methods = append(methods, m.Name)
	}
	if want := []string{"BaseURL", "CloseIdleConnections", "DialWebSocket", "Do", "DoUpTo"}; !slices.Equal(methods, want) {
		t.Errorf("a peer has the methods %v, want %v", methods, want)
	}
	if fields := reflect.VisibleFields(reflect.TypeFor[PolicyClientOptions]()); len(fields) != 4 {
		t.Errorf("the policy client has %d options", len(fields))
	}
	// Both transports of a peer have the same limits but for the protocol and
	// the wait for an answer, which only Do leaves to the request (TASK-0764).
	for tr, answer := range map[*http.Transport]time.Duration{p.transport: 0, p.large: ResponseHeaderTimeout} {
		if tr.Proxy != nil || tr.TLSHandshakeTimeout != TLSHandshakeTimeout || tr.ResponseHeaderTimeout != answer ||
			tr.MaxResponseHeaderBytes != MaxResponseHeaderBytes || tr.IdleConnTimeout != IdleConnTimeout || tr.TLSClientConfig.VerifyConnection == nil {
			t.Error("a transport has other limits")
		}
	}
	if !p.transport.Protocols.HTTP2() || p.transport.DisableCompression || p.large.Protocols.HTTP2() || p.large.Protocols.UnencryptedHTTP2() {
		t.Error("the protocols of a transport changed")
	}
}

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

// 64 responses of 16 MiB that nobody reads on need a few MiB together, not
// their 1 GiB, and not the 4 MiB each that HTTP/2 would buffer.
//
// Task: TASK-0698 AC-03
func TestAttackPeerMemory(t *testing.T) {
	const calls, most = 64, 32 << 20
	content := make([]byte, 1<<20)
	e := newPeerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(MaxPeerResponseBytes))
		for range MaxPeerResponseBytes / len(content) {
			if _, err := w.Write(content); err != nil {
				return
			}
		}
	}))
	heap := func() uint64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := heap()
	var ready, done sync.WaitGroup
	rest := make(chan struct{})
	ready.Add(calls)
	for i := range calls {
		p := e.peer(t, peerURL, e.key.pin)
		done.Go(func() {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, peerURL+"/", nil)
			resp, err := p.DoUpTo(req, MaxPeerResponseBytes)
			if err != nil {
				t.Error(err)
				ready.Done()
				return
			}
			defer func() { _ = resp.Body.Close() }()
			_, err = io.ReadFull(resp.Body, make([]byte, 100_000))
			ready.Done()
			<-rest
			if i > 0 && err == nil {
				return // one of them shows that the rest was still to come
			}
			n, copyErr := io.Copy(io.Discard, resp.Body)
			if err != nil || copyErr != nil || n != MaxPeerResponseBytes-100_000 {
				t.Errorf("%d bytes: %v, %v", n, err, copyErr)
			}
		})
	}
	ready.Wait()
	during := heap()
	close(rest)
	done.Wait()
	t.Logf("%d calls: %.1f MiB more", calls, float64(int64(during)-int64(before))/(1<<20)) //nolint:gosec // sizes of a heap
	if during > before+most {
		t.Errorf("%d calls need %d MiB", calls, (during-before)>>20)
	}
}

// raw answers one connection with exactly these bytes and closes it properly,
// after a switch of protocols only when the client has gone.
func (e *peerEnv) raw(t *testing.T, answer string) *Peer {
	t.Helper()
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{e.key.cert}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if _, err := http.ReadRequest(bufio.NewReader(conn)); err == nil {
			_, _ = io.WriteString(conn, answer)
			if strings.HasPrefix(answer, "HTTP/1.1 101") {
				_, _ = io.Copy(io.Discard, conn)
			}
		}
	}()
	e.dialer.route("10.0.0.5:8443", l.Addr().String())
	return e.peer(t, peerURL, e.key.pin)
}

// A response that ends with its connection could be cut at any byte.
//
// Task: TASK-0698 AC-01
func TestAttackPeerResponseWithoutALength(t *testing.T) {
	const head = "HTTP/1.1 200 OK\r\n"
	for name, tc := range map[string]struct {
		answer string
		want   error
	}{
		"until the end": {head + "Connection: close\r\n\r\n12345", ErrUnframedResponse},
		"of HTTP/1.0":   {"HTTP/1.0 200 OK\r\n\r\n12345", ErrUnframedResponse},
		"a refusal":     {"HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n12345", ErrUnframedResponse},
		"a length":      {head + "Connection: close\r\nContent-Length: 5\r\n\r\n12345", nil},
		"chunks":        {head + "Transfer-Encoding: chunked\r\n\r\n5\r\n12345\r\n0\r\n\r\n", nil},
		"nothing":       {"HTTP/1.1 204 No Content\r\n\r\n", nil},
	} {
		n, _, err := upTo(t.Context(), newPeerEnv(t, nil).raw(t, tc.answer), "/", 10)
		if !errors.Is(err, tc.want) || err != nil && n != 0 || err == nil && n != 5 && name != "nothing" {
			t.Errorf("%s: %d bytes, %v", name, n, err)
		}
	}

	// Reading what follows a switch of protocols would not end with the
	// request.
	const switched = "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n"
	if n, status, err := upTo(t.Context(), newPeerEnv(t, nil).raw(t, switched), "/", 10); !errors.Is(err, ErrUnframedResponse) {
		t.Errorf("another protocol: %d bytes, status %d, %v", n, status, err)
	}
	if resp, err := peerSend(newPeerEnv(t, nil).raw(t, switched), http.MethodGet, peerURL+"/", ""); !errors.Is(err, ErrUnframedResponse) {
		t.Errorf("another protocol for Do: %v, %v", resp, err)
	}
}

// The error of a handshake has neither the path of the request nor more than a
// little of what the peer sent, and errors.Is still finds the reason.
//
// Task: TASK-0698 AC-02
func TestAttackPeerHandshakeError(t *testing.T) {
	long := strings.Repeat("TEXT-OF-THE-PEER", 3000)
	for name, answer := range map[string]string{
		"another protocol": "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + long + "\r\n\r\n",
		"a redirect":       "HTTP/1.1 307 Temporary Redirect\r\nLocation: https://evil.example/" + long + "\r\nContent-Length: 0\r\n\r\n",
		"no HTTP":          long,
	} {
		_, err := newPeerEnv(t, nil).raw(t, answer).DialWebSocket(t.Context(), "/secret-path", nil, 10)
		if err == nil || len(err.Error()) > 300 || strings.Contains(err.Error(), "secret-path") {
			t.Errorf("%s: %.400v", name, err)
		}
		if name == "a redirect" && (!errors.Is(err, ErrRedirect) || strings.Contains(err.Error(), "evil.example")) {
			t.Errorf("%s: %.400v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := newPeerEnv(t, nil).peer(t, peerURL, newPeerKey(t).pin).DialWebSocket(ctx, "/secret-path", nil, 10); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}

// CloseIdleConnections also ends the connections of DoUpTo.
//
// Task: TASK-0698 AC-01
func TestPeerClosesIdleConnectionsOfLargeResponses(t *testing.T) {
	clients := make(chan string, 1)
	e := newPeerEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clients <- r.RemoteAddr
		_, _ = io.WriteString(w, "ok")
	}))
	p := e.peer(t, peerURL, e.key.pin)
	from := func() string {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, peerURL+"/", nil)
		resp, err := p.DoUpTo(req, 100)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatal(err)
		}
		return <-clients
	}
	first := from()
	if again := from(); again != first {
		t.Fatalf("the connection is not kept: %s and %s", first, again)
	}
	p.CloseIdleConnections()
	if again := from(); again == first {
		t.Error("the idle connection stays open")
	}
}
