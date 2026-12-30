package bridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/bridge"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The world of these tests: a bridge between a client and the console of a
// node, both over pipes, with native services that remember what they were
// asked. Everything runs in a synctest bubble, so its time is the test's.

const (
	panelOrigin = "https://panel.example.com"
	nativeToken = "native-console-token"
)

type world struct {
	t       *testing.T
	bridge  *bridge.Bridge
	panel   *pipes
	node    *node
	native  *native
	tickets *tickets
	logs    *paneltest.Logs
	server  string // native ID
	uuid    string
	key     auth.APIKey
	clients []*client
}

// inWorld runs a test in a bubble and ends every connection after it.
func inWorld(t *testing.T, test func(*testing.T, *world)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		w := &world{t: t, logs: paneltest.NewLogs(), server: ids.New(ids.Server), tickets: &tickets{stored: map[bridge.Hash]bridge.Ticket{}}}
		w.key = auth.APIKey{ID: ids.New(ids.Key), Kind: auth.KeyAccount, Format: auth.FormatPterodactyl, User: auth.User{ID: ids.New(ids.User)}, AuthVersion: 1}
		w.native = &native{
			keys: map[string]auth.APIKey{w.key.ID: w.key}, on: true,
			server: servers.Server{ID: w.server, OwnerID: w.key.User.ID, NodeID: ids.New(ids.Node), InstallState: servers.InstallSucceeded, Limits: servers.Limits{MemoryMiB: 1024}},
			held:   []permissions.Permission{permissions.ServerDetailsRead, permissions.ServerConsoleRead, permissions.ServerConsoleCommand, permissions.ServerPowerStart, permissions.ServerPowerStop},
		}
		w.node = &node{state: ws.ServerStatusStateRunning, live: make(chan ws.ServerMessage), raw: make(chan func(context.Context, *websocket.Conn))}
		w.node.pipes = serve(w.node)
		w.native.node = w.node
		var err error
		w.bridge, err = bridge.New(bridge.Config{
			Logger: w.logs.Logger(), Clock: clock.System{}, Tickets: w.tickets, Keys: w.native, CheckKey: w.native.checkKey, Servers: w.native, Nodes: w.native,
			Authz: authz.New(w.native), Settings: w.native, PublicURL: func(context.Context) (*url.URL, error) { return url.Parse(panelOrigin + "/") },
			Maintenance: w.native.updating,
		})
		if err != nil {
			t.Fatal(err)
		}
		w.panel = serve(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { // as httpapi.GrantCache
			w.bridge.ServeHTTP(rw, r.WithContext(authz.WithGrantCache(r.Context())))
		}))
		defer func() {
			for _, c := range w.clients {
				_ = c.conn.CloseNow()
			}
			w.panel.close()
			w.node.pipes.close()
			synctest.Wait()
		}()
		test(t, w)
	})
}

// pass lets time go by.
func pass(d time.Duration) {
	<-time.After(d)
	synctest.Wait()
}

// ticket issues a ticket for a key.
func (w *world) ticket(key auth.APIKey) string {
	w.t.Helper()
	credentials, err := w.bridge.Issue(w.t.Context(), key, w.server)
	if err != nil {
		w.t.Fatal(err)
	}
	const start = "wss://panel.example.com/compat/ws/servers/"
	uuid, ok := strings.CutPrefix(credentials.Socket, start)
	if !ok || len(uuid) != 36 {
		w.t.Fatalf("socket %q", credentials.Socket)
	}
	w.uuid = uuid
	return credentials.Token.Reveal()
}

// another adds a key of a user.
func (w *world) another(userID string) auth.APIKey {
	key := w.key
	key.ID, key.User.ID = ids.New(ids.Key), userID
	w.native.set(func(n *native) { n.keys[key.ID] = key })
	return key
}

// client is a client of the bridge that keeps what it was sent.
type client struct {
	t    *testing.T
	conn *websocket.Conn

	mu     sync.Mutex
	frames []string // "event" or "event|argument"
	all    []string // every message as it came
	err    error
}

type dialOption func(*http.Request)

func from(ip string) dialOption { return func(r *http.Request) { r.Header.Set(fromHeader, ip) } }

func header(name, value string) dialOption {
	return func(r *http.Request) { r.Header.Set(name, value) }
}

// handshake is the answer to the request for a WebSocket.
type handshake struct {
	StatusCode int
	Header     http.Header
}

func answerOf(res *http.Response) *handshake {
	if res == nil {
		return nil
	}
	if res.Body != nil {
		_ = res.Body.Close()
	}
	return &handshake{res.StatusCode, res.Header}
}

// dial opens the bridge of the server. Until read runs the client takes
// nothing, like one that hangs.
func (w *world) dial(options ...dialOption) (*client, *handshake, error) {
	w.t.Helper()
	if w.uuid == "" {
		w.ticket(w.key)
	}
	r, _ := http.NewRequestWithContext(w.t.Context(), http.MethodGet, "/", nil)
	for _, option := range options {
		option(r)
	}
	conn, res, err := websocket.Dial(w.t.Context(), "ws://panel.example.com/compat/ws/servers/"+w.uuid, &websocket.DialOptions{HTTPClient: w.panel.client(r.Header.Get(fromHeader)), HTTPHeader: r.Header})
	answer := answerOf(res)
	if err != nil {
		return nil, answer, err
	}
	conn.SetReadLimit(4 << 20)
	c := &client{t: w.t, conn: conn}
	w.clients = append(w.clients, c)
	return c, answer, nil
}

func (w *world) connect(options ...dialOption) *client {
	w.t.Helper()
	c, _, err := w.dial(options...)
	if err != nil {
		w.t.Fatal(err)
	}
	go c.read()
	return c
}

// open connects and shows a ticket.
func (w *world) open(options ...dialOption) *client {
	w.t.Helper()
	c := w.connect(options...)
	c.send("auth", w.ticket(w.key))
	c.want("auth success", "status|running")
	return c
}

func (c *client) read() {
	for {
		_, data, err := c.conn.Read(context.Background())
		c.mu.Lock()
		if err != nil {
			c.err = err
			c.mu.Unlock()
			return
		}
		var f struct {
			Event string
			Args  []string
		}
		if err := json.Unmarshal(data, &f); err != nil {
			f.Event = "malformed: " + err.Error()
		}
		c.frames = append(c.frames, strings.Join(append([]string{f.Event}, f.Args...), "|"))
		c.all = append(c.all, string(data))
		c.mu.Unlock()
	}
}

// send sends an event and waits until everybody has done what follows from it.
func (c *client) send(event string, args ...string) {
	c.t.Helper()
	data, _ := json.Marshal(map[string]any{"event": event, "args": args})
	c.raw(string(data))
	synctest.Wait()
}

func (c *client) raw(text string) {
	c.t.Helper()
	if err := c.conn.Write(c.t.Context(), websocket.MessageText, []byte(text)); err != nil {
		c.t.Fatal(err)
	}
}

// take returns what came since the last call.
func (c *client) take() []string {
	synctest.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.frames
	c.frames = nil
	return out
}

// everything is every message of the connection as it came.
func (c *client) everything() []string {
	synctest.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.all)
}

func (c *client) want(frames ...string) {
	c.t.Helper()
	if got := c.take(); !slices.Equal(got, frames) {
		c.t.Fatalf("got %q, want %q", got, frames)
	}
}

// closed is the code with which the bridge closed the connection, or -1.
func (c *client) closed() websocket.StatusCode {
	synctest.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	return websocket.CloseStatus(c.err)
}

func (c *client) wantClosed(code websocket.StatusCode) {
	c.t.Helper()
	if got := c.closed(); got != code {
		c.t.Fatalf("closed with %d (%v), want %d", got, c.err, code)
	}
}

// tickets is the store of the tickets in memory.
type tickets struct {
	mu     sync.Mutex
	stored map[bridge.Hash]bridge.Ticket
}

func (s *tickets) Issue(_ context.Context, hash bridge.Hash, t bridge.Ticket, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stored[hash] = t
	return nil
}

func (s *tickets) Use(_ context.Context, hash bridge.Hash, now time.Time) (bridge.Ticket, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.stored[hash]
	delete(s.stored, hash)
	return t, ok && now.Before(t.ExpiresAt), nil
}

// native are the native services.
type native struct {
	node *node

	mu       sync.Mutex
	on       bool // the settings of the bridge
	origins  []string
	keys     map[string]auth.APIKey
	denied   string // an address that no key allows
	server   servers.Server
	missing  bool // the subject may not see the server
	held     []permissions.Permission
	fault    error // of every read
	keyFault error // of the check of a key
	cached   bool  // a check could see the grants of an earlier one
	refuse   error // of every action
	noToken  error // instead of a console token
	did      []string
	hold     chan struct{} // an action waits for it
	updates  bool          // the panel updates itself
}

func (n *native) updating() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.updates
}

func (n *native) set(change func(*native)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	change(n)
}

func (n *native) actions() []string {
	synctest.Wait()
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.did
	n.did = nil
	return out
}

func (n *native) Open(context.Context) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.on, n.fault
}

func (n *native) Origins(context.Context) ([]string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.origins, nil
}

func (n *native) AdmitCompatKey(_ context.Context, keyID, userID string, in auth.KeyRequest) (auth.APIKey, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	key, ok := n.keys[keyID]
	switch {
	case in.Class != permissions.ClassClient:
		return auth.APIKey{}, auth.ErrKeyNotAllowed
	case !ok || key.User.ID != userID:
		return auth.APIKey{}, auth.ErrKeyInvalid
	case in.Client.IP.String() == n.denied:
		return auth.APIKey{}, auth.ErrKeyIPDenied
	}
	return key, nil
}

func (n *native) checkKey(_ context.Context, key auth.APIKey) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.keyFault != nil {
		return n.keyFault
	}
	if _, ok := n.keys[key.ID]; !ok {
		return auth.ErrKeyInvalid
	}
	return nil
}

// Grants are the permissions of every user on every server.
func (n *native) Grants(ctx context.Context, _ authz.Subject, _ authz.Resource) ([]permissions.Permission, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.cached = n.cached || authz.WithGrantCache(ctx) == ctx
	return slices.Clone(n.held), nil
}

func (n *native) Get(_ context.Context, _ authz.Subject, id string) (servers.Server, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case n.fault != nil:
		return servers.Server{}, n.fault
	case n.missing || id != n.server.ID:
		return servers.Server{}, problem.New(apierrors.NotFound, "")
	}
	return n.server, nil
}

func (n *native) IssueConsoleToken(context.Context, authz.Subject, string) (servers.ConsoleToken, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.noToken != nil {
		return servers.ConsoleToken{}, n.noToken
	}
	return servers.ConsoleToken{Token: secret.New(nativeToken), ExpiresAt: time.Now().Add(5 * time.Minute)}, nil
}

// act notes an action with who did it from where, as the activity log would.
func (n *native) act(ctx context.Context, subject authz.Subject, p permissions.Permission, what string) error {
	n.mu.Lock()
	hold := n.hold
	n.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.cached = n.cached || authz.WithGrantCache(ctx) == ctx
	if !slices.Contains(n.held, p) {
		return problem.New(apierrors.Forbidden, "")
	}
	if n.refuse != nil {
		return n.refuse
	}
	if what == "command " { // as the native service
		return problem.Validation(problem.Field("/line", apierrors.ValidationFailed))
	}
	key, ok := auth.APIKeyFrom(ctx)
	if !ok || subject.Key == nil || subject.Key.ID() != key.ID || authz.SubjectFrom(ctx).UserID != subject.UserID {
		return errors.New("the caller is not the key")
	}
	n.did = append(n.did, what+" from "+authz.ClientFrom(ctx).IP.String())
	return nil
}

func (n *native) SendConsole(ctx context.Context, subject authz.Subject, _, line string, key *string) error {
	if key != nil {
		return errors.New("a console line has no idempotency key")
	}
	return n.act(ctx, subject, permissions.ServerConsoleCommand, "command "+line)
}

func (n *native) Power(ctx context.Context, subject authz.Subject, _, action string) (string, error) {
	p, ok := map[string]permissions.Permission{
		"start": permissions.ServerPowerStart, "stop": permissions.ServerPowerStop, "restart": permissions.ServerPowerRestart, "kill": permissions.ServerPowerStop,
	}[action]
	if !ok {
		return "", problem.Validation(problem.Field("/action", apierrors.ValidationFailed))
	}
	return "", n.act(ctx, subject, p, "power "+action)
}

func (n *native) Console(ctx context.Context, _ authz.Subject, nodeID, serverID, origin string) (*websocket.Conn, error) {
	n.mu.Lock()
	expected := n.server.NodeID
	n.mu.Unlock()
	if nodeID != expected || origin != panelOrigin {
		return nil, errors.New("dialed another node, or as somebody else")
	}
	if err := n.node.admit(); err != nil {
		return nil, err
	}
	conn, res, err := websocket.Dial(ctx, "ws://node.example.com/api/servers/"+serverID+"/console", &websocket.DialOptions{HTTPClient: n.node.pipes.client("")})
	answerOf(res)
	if conn != nil {
		conn.SetReadLimit(8 << 20)
	}
	return conn, err
}

// dials has something happen before a connection to a node.
type dials struct {
	*native
	before func(ctx context.Context, user, node string) error
}

func (d dials) Console(ctx context.Context, subject authz.Subject, nodeID, serverID, origin string) (*websocket.Conn, error) {
	if err := d.before(ctx, subject.UserID, nodeID); err != nil {
		return nil, err
	}
	return d.native.Console(ctx, subject, nodeID, serverID, origin)
}

// crashing has something happen before a key is checked.
type crashing struct {
	*native
	before func()
}

func (c crashing) AdmitCompatKey(ctx context.Context, keyID, userID string, in auth.KeyRequest) (auth.APIKey, error) {
	c.before()
	return c.native.AdmitCompatKey(ctx, keyID, userID, in)
}

// node is the console of a daemon: it answers the first token with the state
// and the backlog, and a later one with nothing but its acceptance.
type node struct {
	pipes *pipes
	live  chan ws.ServerMessage
	raw   chan func(context.Context, *websocket.Conn) // what one connection does

	mu      sync.Mutex
	state   ws.ServerStatusState
	backlog []string
	auths   int
	deaf    bool // reads nothing after the two tokens
	mute    bool // takes a token and says nothing
	conn    *websocket.Conn

	slow    time.Duration // before it accepts a first token
	full    bool          // takes no connection
	strange int           // connections that have shown no token yet
	refused int           // connections beyond eight of them, or while it is full
	perUser bool          // the next token is one too many for its user
	stuck   bool          // sends nothing after it accepted a token
}

// admit is what a node with an older daemon does with a connection from the
// address of the panel (internal/daemon/api): it takes eight without a token.
// A newer one ends the oldest of them, which would also be one of the bridge.
func (n *node) admit() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.full || n.strange >= 8 {
		n.refused++
		return &datapath.Refusal{Err: problem.RateLimited(5 * time.Second)}
	}
	n.strange++
	return nil
}

func (n *node) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	n.mu.Lock()
	n.conn = conn
	n.mu.Unlock()
	met := sync.OnceFunc(func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.strange--
	})
	defer met()
	incoming := make(chan ws.ClientMessage)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		defer cancel()
		for read := 0; ; read++ {
			n.mu.Lock()
			deaf := n.deaf && read == 2
			n.mu.Unlock()
			if deaf {
				<-n.pipes.done
				return
			}
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			m, err := ws.DecodeClientMessage(data)
			if err != nil {
				return
			}
			select {
			case incoming <- m:
			case <-ctx.Done():
				return
			}
		}
	}()
	write := func(m ws.ServerMessage) {
		data, err := ws.EncodeServerMessage(m)
		if err != nil {
			panic(err)
		}
		_ = conn.Write(ctx, websocket.MessageText, data)
	}
	first, silent := true, false
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-n.live:
			write(m)
		case do := <-n.raw:
			do(ctx, conn)
		case m := <-incoming:
			token, ok := m.(ws.ClientAuth)
			if !ok || token.Token != nativeToken {
				_ = conn.Close(4401, "invalid token")
				return
			}
			n.mu.Lock()
			n.auths++
			state, lines, mute, stuck, slow, tooMany := n.state, n.backlog, n.mute, n.stuck, n.slow, n.perUser
			n.mu.Unlock()
			if first {
				<-time.After(slow)
			}
			met()
			if tooMany {
				write(ws.ServerError{Code: ws.ServerErrorCodeRateLimited, Message: "Console connection limit reached."})
				_ = conn.Close(4429, "connection limit")
				return
			}
			if mute || silent {
				continue
			}
			write(ws.ServerAuthOK{ExpiresAt: "2000-01-01T00:05:00Z", Perms: []ws.ServerAuthOKPermsItem{}})
			if silent = stuck; silent {
				continue
			}
			if !first {
				continue
			}
			first = false
			write(ws.ServerStatus{State: state})
			write(ws.ServerConsoleState{State: ws.ServerConsoleStateStateAttached})
			for part := range slices.Chunk(lines, ws.ServerOutputLinesMaxItems) {
				write(ws.ServerOutput{Lines: part})
			}
		}
	}
}

// shown is how many tokens the node was shown.
func (n *node) shown() int {
	synctest.Wait()
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.auths
}

// push sends a live message to one connection.
func (n *node) push(m ws.ServerMessage) {
	n.live <- m
	synctest.Wait()
}

// end closes the last connection.
func (n *node) end(code websocket.StatusCode) {
	n.mu.Lock()
	conn := n.conn
	n.mu.Unlock()
	_ = conn.Close(code, "over")
	synctest.Wait()
}

// pipes is an HTTP server without a network. The header fromHeader of a dial is
// the address of the client.
type pipes struct {
	server *http.Server
	conns  chan net.Conn
	done   chan struct{}
	alive  atomic.Int64
}

const fromHeader = "X-Test-From"

func serve(h http.Handler) *pipes {
	p := &pipes{conns: make(chan net.Conn), done: make(chan struct{})}
	p.server = &http.Server{Handler: h, ReadHeaderTimeout: time.Minute, ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = p.server.Serve(p) }()
	return p
}

func (p *pipes) Accept() (net.Conn, error) {
	select {
	case conn := <-p.conns:
		return conn, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}

func (p *pipes) Close() error   { return nil }
func (p *pipes) Addr() net.Addr { return &net.TCPAddr{} }

func (p *pipes) close() {
	close(p.done)
	_ = p.server.Close()
}

// open is the number of connections that the server has not closed.
func (p *pipes) open() int64 {
	synctest.Wait()
	return p.alive.Load()
}

type addressed struct {
	net.Conn
	peer   net.Addr
	closed func()
}

func (a *addressed) RemoteAddr() net.Addr { return a.peer }

func (a *addressed) Close() error {
	a.closed()
	return a.Conn.Close()
}

func (p *pipes) client(ip string) *http.Client {
	if ip == "" {
		ip = "192.0.2.1"
	}
	return &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		here, there := net.Pipe()
		select {
		case p.conns <- &addressed{there, &net.TCPAddr{IP: net.ParseIP(ip), Port: 40000}, sync.OnceFunc(func() { p.alive.Add(-1) })}:
			p.alive.Add(1)
			return here, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}}
}
