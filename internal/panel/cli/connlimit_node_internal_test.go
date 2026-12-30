package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/connlimit"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// front is the listener and the server of the panel p with a share of twenty
// connections for an address. It knows which connections the server has taken and
// closed (a client on macOS does not see every reset), and which ones have got a
// request to its body or, without one, to its end.
type front struct {
	t        *testing.T
	p        *paneltest.Panel
	addr     string
	listener *connlimit.Listener

	mu                     sync.Mutex
	taken, closed, reached map[string]bool // by the address of the client with its port
}

func newFront(t *testing.T, p *paneltest.Panel) *front {
	t.Helper()
	raw := loopback(t)
	f := &front{t: t, p: p, addr: raw.Addr().String(), taken: map[string]bool{}, closed: map[string]bool{}, reached: map[string]bool{}}
	srv, l, err := panelServer(below{raw, f}, 200, noProxy, httpserver.Config{Handler: f, Dev: true, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	f.listener = l
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(above{l, f}) }()
	t.Cleanup(func() { _ = srv.Close(); <-served })
	return f
}

// below is the listener below the one of the panel: its connections note when
// the server closes them.
type below struct {
	net.Listener
	f *front
}

func (b below) Accept() (net.Conn, error) {
	c, err := b.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return closing{c, b.f}, nil
}

type closing struct {
	net.Conn
	f *front
}

func (c closing) Close() error {
	err := c.Conn.Close()
	c.f.note(c.f.closed, c.RemoteAddr().String())
	return err
}

// above is the listener that the server gets: it notes what the server takes.
type above struct {
	net.Listener
	f *front
}

func (a above) Accept() (net.Conn, error) {
	c, err := a.Listener.Accept()
	if err != nil {
		return nil, err
	}
	a.f.note(a.f.taken, c.RemoteAddr().String())
	return c, nil
}

func (f *front) note(in map[string]bool, addr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	in[addr] = true
}

type bodyOf struct {
	io.ReadCloser
	read func()
}

func (b bodyOf) Read(p []byte) (int, error) {
	b.read()
	return b.ReadCloser.Read(p)
}

func (f *front) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reach := func() { f.note(f.reached, r.RemoteAddr) }
	defer reach()
	r.Body = bodyOf{r.Body, reach}
	f.p.App.Handler.ServeHTTP(w, r)
}

// fill opens as many connections as the address may have. Each sends the text
// that send returns, and the server has begun each request in it.
func (f *front) fill(send func(i int) string) (conns []net.Conn) {
	f.t.Helper()
	requests := 0
	for i := range f.listener.PerKey() {
		c, err := new(net.Dialer).DialContext(f.t.Context(), "tcp", f.addr)
		if err != nil {
			f.t.Fatal(err)
		}
		f.t.Cleanup(func() { _ = c.Close() })
		text := send(i)
		if strings.Contains(text, "\r\n\r\n") {
			requests++
		}
		_, _ = io.WriteString(c, text) // it may already have made room
		conns = append(conns, c)
	}
	paneltest.Eventually(f.t, 10*time.Second, "the server has taken all connections", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		taken, reached := 0, 0
		for _, c := range conns {
			if f.taken[c.LocalAddr().String()] {
				taken++
			}
			if f.reached[c.LocalAddr().String()] {
				reached++
			}
		}
		return taken == len(conns) && reached == requests
	})
	return conns
}

// open are those of the connections that the server has not closed.
func (f *front) open(conns []net.Conn) (stay []net.Conn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range conns {
		if !f.closed[c.LocalAddr().String()] {
			stay = append(stay, c)
		}
	}
	return stay
}

// The game servers of a node have its address. Whatever they do with the share
// of this address at the panel, with or without accounts, the daemon connects,
// and its stream and the requests of users go on when they do it again.
//
// Task: TASK-0738 AC-01, AC-02, AC-03 (S-08, S-09)
func TestAttackShareOfTheAddressOfANode(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("a")
	d.MustHello(t)
	request := func(method, path, extra, body string) string {
		return method + " " + path + " HTTP/1.1\r\nHost: " + p.PublicURL.Host + "\r\nContent-Type: application/json\r\n" + extra + "\r\n" + body
	}
	// slow is a change of the own name whose last byte does not come.
	slow := func(headers string) string {
		return request(http.MethodPatch, "/api/client/account", "Content-Length: 20\r\n"+headers, `{"first_name":"Ada"`)
	}
	var sessions []string
	for i := range 4 {
		sessions = append(sessions, "Cookie: __Host-halvo_session="+p.Login(p.CreateUser(fmt.Sprintf("user%d", i), false))+"\r\n")
	}
	owner, root := p.CreateUser("owner", false), p.CreateUser("root", true)
	server, _ := p.CreateServer(p.Login(root), d.NodeID, owner.ID)
	if _, err := p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline' WHERE id = $1`, server); err != nil {
		t.Fatal(err)
	}
	var identities []string // one account: a session and two keys
	cookie := p.SudoLogin(owner)
	for range 2 {
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/api-keys", Cookie: cookie, Body: map[string]any{"description": "slow"}})
		var key struct{ Key string }
		if err := json.Unmarshal(res.Body, &key); err != nil || key.Key == "" {
			t.Fatalf("create a key: %d %s", res.Status, res.Body)
		}
		identities = append(identities, "Authorization: Bearer "+key.Key+"\r\n")
	}
	identities = append(identities, "Cookie: __Host-halvo_session="+cookie+"\r\n")
	token := func(headers string) string {
		return request(http.MethodPost, "/api/client/servers/"+server+"/files-token", "Content-Length: 17\r\n"+headers, `{"access":"read"`)
	}
	seq := uint64(0)
	same := func(text string) func(int) string { return func(int) string { return text } }

	direct := p.URL
	for _, way := range []struct {
		name string
		send func(int) string
		kept int // requests of users that stay
	}{
		{name: "nothing sent", send: same("")},
		{name: "half a header", send: same("GET / HTTP/1.1\r\nHost: x\r\n")},
		{name: "idle after a request", send: same(request(http.MethodGet, "/", "", ""))},
		{name: "answers not read", send: same(strings.Repeat(request(http.MethodGet, "/api/client/account", "", ""), 100))},
		{name: "slow logins", send: same(request(http.MethodPost, "/api/client/auth/login", "Content-Length: 200\r\n", "{"))},
		{name: "slow enrollments", send: func(i int) string {
			if i >= nodelink.PreAuthPerIP {
				return "" // the next one would be refused
			}
			return request(http.MethodPost, "/halvo.daemon.v1.EnrollLink/Enroll", "Content-Length: 200\r\n", "{")
		}},
		{name: "slow with a cookie that is no session", send: same(slow("Cookie: __Host-halvo_session=no\r\n"))},
		{name: "slow with sessions of one user", send: same(slow(sessions[0])), kept: 5},
		{name: "slow with the keys and the session of one user", send: func(i int) string { return token(identities[i%3]) }, kept: 5},
		{name: "slow with sessions of many users", send: func(i int) string { return slow(sessions[i%4]) }, kept: 10},
	} {
		t.Run(way.name, func(t *testing.T) {
			f := newFront(t, p)
			h2 := new(http.Protocols)
			h2.SetUnencryptedHTTP2(true)
			node := &http.Transport{Protocols: h2}
			defer node.CloseIdleConnections()
			p.URL, p.H2C = "http://"+f.addr, &http.Client{Transport: node}
			defer func() { p.URL = direct }()

			held := f.fill(way.send)
			d.MustHello(t)
			stream := d.Connect(t)
			defer stream.Close()
			alive := func() {
				t.Helper()
				seq++
				if err := stream.Send(paneltest.ActivityBatch(d.Epoch, seq, 0, paneltest.ConsoleActivity(server, owner.ID, p.Clock.Now(), 1))); err != nil {
					t.Fatal(err)
				}
				if _, err := stream.NextActivityAck(t); err != nil {
					t.Fatalf("the stream of the node: %v", err)
				}
			}
			alive()
			for range 2 { // everything else makes room now
				f.fill(same(""))
			}
			alive()
			// The server closes a connection once nothing reads from it any more.
			paneltest.Eventually(t, 10*time.Second, "the other connections are closed", func() bool {
				return len(f.open(held)) <= way.kept
			})
			stay := f.open(held)
			if len(stay) != way.kept {
				t.Errorf("%d connections stay, want %d", len(stay), way.kept)
			}
			for _, c := range stay {
				_, _ = io.WriteString(c, "}") // the last byte of the body
				_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
				res, err := http.ReadResponse(bufio.NewReader(c), nil)
				if err != nil {
					t.Fatalf("a request that stays has no answer: %v", err)
				}
				_ = res.Body.Close()
				if res.StatusCode != http.StatusOK {
					t.Errorf("a request that stays: %d", res.StatusCode)
				}
			}
			if got := f.listener.Rejected(); got != 0 {
				t.Errorf("%d connections were refused", got)
			}
		})
	}
}
