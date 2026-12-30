package api

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"

	"github.com/coder/websocket"

	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// The panel opens the consoles of all users from its one address (SPEC-0016
// D28). A user has as many as before, and with all of them open the others
// still get theirs.
//
// Task: TASK-0530 (S-08, S-09)
func TestAttackConsolesOfOneUser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		const panel = "203.0.113.5"
		greedy, other := ids.New(ids.User), ids.New(ids.User)
		var open []func()
		enter := func(ip, user string) (authed func(string) bool, ok bool) {
			t.Helper()
			authed, release := h.handler.acquire(ip, ids.New(ids.Server))
			if !authed(user) {
				release()
				return nil, false
			}
			open = append(open, release)
			return authed, true
		}
		for i := range 32 {
			if _, ok := enter(panel, greedy); !ok {
				t.Fatalf("console %d of a user is refused", i+1)
			}
		}
		if _, ok := enter("198.51.100.7", greedy); ok {
			t.Error("a user has more consoles with a second address")
		}
		if _, ok := enter(panel, other); !ok {
			t.Error("one user took the places of another")
		}
		for _, release := range open {
			release()
			release()
		}
		if c := h.handler; len(c.pre)+len(c.blocks)+len(c.users)+len(c.servers)+c.preTotal != 0 {
			t.Errorf("places left over: %v %v %v %v %d", c.pre, c.blocks, c.users, c.servers, c.preTotal)
		}

		// A new token can be of another user; the connection then counts for
		// that one, if there is a place.
		moving, _ := enter(panel, other)
		for range 32 {
			enter(panel, greedy)
		}
		if moving(greedy) {
			t.Error("a new token goes around the limit of its user")
		}
		third := ids.New(ids.User)
		if !moving(third) || h.handler.users[third] != 1 || h.handler.users[other] != 0 {
			t.Errorf("counted: %v", h.handler.users)
		}
	})
}

// The same over the socket: the user is the one of the token, and a refused
// connection learns why.
//
// Task: TASK-0530 (S-09)
func TestAttackConsolesCountForTheTokensUser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		dial := func(user string) (*websocket.Conn, ws.ServerMessage) {
			t.Helper()
			server := ids.New(ids.Server)
			token, _, err := h.signer.Sign(tokens.DataPathRequest{NodeID: h.nodeID, UserID: user, ServerID: server, Scope: tokens.ScopeConsole, AuthVersion: 1, GrantGeneration: 1}, h.handler.Now())
			if err != nil {
				t.Fatal(err)
			}
			conn, res, err := websocket.Dial(context.Background(), "ws://127.0.0.1:8080/api/servers/"+server+"/console", &websocket.DialOptions{HTTPClient: h.httpClient, HTTPHeader: http.Header{"Origin": {h.handler.Origin}}})
			if res != nil && res.Body != nil {
				_ = res.Body.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.CloseNow() })
			send(t, conn, ws.ClientAuth{Token: token.Reveal()})
			return conn, read(t, conn)
		}
		accepted := func(m ws.ServerMessage) bool { _, ok := m.(ws.ServerAuthOK); return ok }
		greedy := ids.New(ids.User)
		for i := range 32 {
			if _, m := dial(greedy); !accepted(m) {
				t.Fatalf("console %d: %+v", i+1, m)
			}
		}
		conn, m := dial(greedy)
		if e, ok := m.(ws.ServerError); !ok || e.Code != ws.ServerErrorCodeRateLimited {
			t.Fatalf("console 33 of a user: %+v", m)
		}
		if _, _, err := conn.Read(context.Background()); websocket.CloseStatus(err) != 4429 {
			t.Errorf("closed with %v", err)
		}
		if _, m := dial(ids.New(ids.User)); !accepted(m) {
			t.Errorf("another user: %+v", m)
		}
	})
}

// A game server on the host of the panel reaches the nodes from the address of
// the panel. The connections that it leaves open there, without a token, do not
// keep out the consoles of the panel, and none that has shown a token ends.
//
// Task: TASK-0530 (S-08, S-09)
func TestAttackNeighbourOfThePanel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		open := h.dial(t)
		defer func() { _ = open.CloseNow() }()
		auth(t, h, open, nil)
		var idle []*websocket.Conn
		for range 3 * consolesPerAddress {
			conn := h.dial(t)
			defer func() { _ = conn.CloseNow() }()
			idle = append(idle, conn)
		}
		console := h.dial(t)
		defer func() { _ = console.CloseNow() }()
		auth(t, h, console, nil)

		ended := 0
		for _, conn := range idle[:2*consolesPerAddress+1] {
			if _, _, err := conn.Read(t.Context()); websocket.CloseStatus(err) == 4408 {
				ended++
			}
		}
		h.handler.mu.Lock()
		waiting, authenticated := h.handler.preTotal, h.handler.servers[h.serverID]
		h.handler.mu.Unlock()
		if ended != 2*consolesPerAddress+1 || waiting != consolesPerAddress-1 || authenticated != 2 {
			t.Errorf("%d connections ended, %d wait and %d have shown a token", ended, waiting, authenticated)
		}
	})
}
