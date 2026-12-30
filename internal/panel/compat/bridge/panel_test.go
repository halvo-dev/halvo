package bridge_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/bridge"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// console is the node of a whole panel: it takes the tokens that the panel
// signs for the console of a server, and says that the server runs.
type console struct {
	verifier *tokens.DataPathVerifier
	server   string
	url      string
}

func (n *console) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	for first := true; ; first = false {
		_, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		m, _ := ws.DecodeClientMessage(data)
		token, _ := m.(ws.ClientAuth)
		if _, err := n.verifier.Verify(token.Token, tokens.ScopeConsole, n.server); err != nil {
			_ = conn.Close(4401, "invalid token")
			return
		}
		answers := []ws.ServerMessage{ws.ServerAuthOK{ExpiresAt: "2000-01-01T00:05:00Z", Perms: []ws.ServerAuthOKPermsItem{}}}
		if first {
			answers = append(answers, ws.ServerStatus{State: ws.ServerStatusStateRunning})
		}
		for _, m := range answers {
			data, err := ws.EncodeServerMessage(m)
			if err != nil || conn.Write(r.Context(), websocket.MessageText, data) != nil {
				return
			}
		}
	}
}

// Console is what the client of the panel for its nodes does.
func (n *console) Console(ctx context.Context, _ authz.Subject, _, _, _ string) (*websocket.Conn, error) {
	conn, res, err := websocket.Dial(ctx, n.url, nil)
	answerOf(res)
	return conn, err
}

// The bridge on the services of a whole panel: the checks of a ticket and of
// each message are the native ones, for the key and the grants of that moment.
//
// Task: TASK-0530 AC-02 (SPEC-0016 AC-09, S-01, S-03), negative case 1
func TestAttackBridgeOfAPanel(t *testing.T) {
	t.Parallel()
	const denied = "daemon error|This action is unauthorized."
	p := paneltest.New(t, paneltest.Options{})
	root, owner, member := p.CreateUser("root", true), p.CreateUser("owner", false), p.CreateUser("member", false)
	d := p.EnrollNode("console")
	d.MustHello(t)
	server, _ := p.CreateServer(p.Login(root), d.NodeID, owner.ID)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := p.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE servers.commands SET status = 'succeeded', completed_at = $1`, p.Clock.Now())
	exec(`UPDATE servers.servers SET provisioning = 'ready', install_state = 'succeeded', runtime_state = 'running' WHERE id = $1`, server)
	grant := func(list ...string) {
		t.Helper()
		exec(`DELETE FROM authz.subusers WHERE server_id = $1`, server)
		if len(list) > 0 {
			exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $5)`,
				ids.New(ids.Subuser), server, member.ID, list, p.Clock.Now())
		}
	}
	commands := func() string {
		t.Helper()
		var list []string
		if err := p.Pool.QueryRow(t.Context(), `SELECT coalesce(array_agg(action ORDER BY created_at, id), '{}') FROM servers.commands WHERE action <> 'create'`).Scan(&list); err != nil {
			t.Fatal(err)
		}
		return strings.Join(list, " ")
	}

	verifier, err := tokens.NewDataPathVerifier(d.NodeID, tokens.KeySet{p.Signing.KID: p.Signing.Public}, p.Clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	node := &console{verifier: verifier, server: server}
	daemon := httptest.NewServer(node)
	defer daemon.Close()
	node.url = daemon.URL
	store := &tickets{stored: map[bridge.Hash]bridge.Ticket{}}
	b, err := bridge.New(bridge.Config{
		Logger: p.Logs.Logger(), Clock: p.Clock, Tickets: store, Keys: p.App.Auth, CheckKey: core.KeyCheck(p.Pool, p.App.Auth, p.App.Settings, gensettings.CompatWebsocketEnabled), Servers: p.App.Servers, Nodes: node,
		Authz: p.App.Authz, Settings: bridge.PanelSettings{PanelSettings: core.PanelSettings{Service: p.App.Settings}},
		PublicURL: func(context.Context) (*url.URL, error) { return p.PublicURL, nil }, Maintenance: p.App.Updates.Maintenance,
	})
	if err != nil {
		t.Fatal(err)
	}
	var working sync.WaitGroup
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		working.Add(1)
		defer working.Done()
		b.ServeHTTP(w, r.WithContext(authz.WithGrantCache(r.Context())))
	}))
	defer panel.Close()

	// key is a key that a user has created, as the API sees it at a request.
	key := func(u paneltest.User, allowed ...string) auth.APIKey {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/api-keys", Cookie: p.SudoLogin(u),
			Body: map[string]any{"description": "console", "format": "pelican", "allowed_ips": append([]string{}, allowed...)}})
		var created struct{ Key string }
		res.JSON(t, &created)
		from := "127.0.0.1"
		if len(allowed) > 0 {
			from = allowed[0]
		}
		key, err := p.App.Auth.AuthenticateCompatKey(t.Context(), auth.KeyRequest{Presented: secret.New(created.Key), Client: auth.Client{IP: netip.MustParseAddr(from)}, Class: permissions.ClassClient})
		if err != nil {
			t.Fatalf("%d %s: %v", res.Status, res.Body, err)
		}
		return key
	}
	path := ""
	ticket := func(key auth.APIKey) string {
		t.Helper()
		credentials, err := b.Issue(t.Context(), key, server)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(credentials.Socket)
		if err != nil {
			t.Fatal(err)
		}
		path = u.Path
		return credentials.Token.Reveal()
	}
	send := func(c *websocket.Conn, event string, args ...string) {
		t.Helper()
		data, _ := json.Marshal(map[string]any{"event": event, "args": args})
		if err := c.Write(t.Context(), websocket.MessageText, data); err != nil {
			t.Fatal(err)
		}
	}
	want := func(c *websocket.Conn, frames ...string) {
		t.Helper()
		for _, frame := range frames {
			_, data, err := c.Read(t.Context())
			if err != nil {
				t.Fatalf("%v instead of %q", err, frame)
			}
			var f struct {
				Event string
				Args  []string
			}
			if err := json.Unmarshal(data, &f); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(append([]string{f.Event}, f.Args...), "|"); got != frame {
				t.Fatalf("got %q, want %q", got, frame)
			}
		}
	}
	connect := func() *websocket.Conn {
		t.Helper()
		conn, res, err := websocket.Dial(t.Context(), panel.URL+path, nil)
		answerOf(res)
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	opened := func(ticket string) *websocket.Conn {
		t.Helper()
		c := connect()
		send(c, "auth", ticket)
		want(c, "auth success", "status|running")
		return c
	}

	// A subuser: each message needs its own permission.
	grant("server.console.read", "server.power.start")
	theirs := key(member)
	c := opened(ticket(theirs))
	send(c, "set state", "kill")
	want(c, denied)
	send(c, "set state", "stop")
	want(c, denied)
	send(c, "send command", "say hunter2")
	want(c, denied)
	if got := commands(); got != "" {
		t.Errorf("commands %q without a permission", got)
	}
	// A permission that is given or taken while the console is open counts for
	// the next message.
	grant("server.console.read", "server.power.stop")
	send(c, "set state", "start")
	want(c, denied)
	send(c, "set state", "kill")
	send(c, "set state", "fly")
	want(c, "daemon error|Validation failed.")
	send(c, "send command", "say hunter2")
	want(c, denied) // the answer to the line, so the action before it is done
	if got := commands(); got != "kill" {
		t.Errorf("commands %q, want the one that was allowed", got)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.ServerPowerKill, activitytest.Server(server), activitytest.Actor(genactivity.APIKeyActor, theirs.ID))
	// The panel updates itself.
	updating := filepath.Join(p.App.Updates.Paths.PublicDir, updates.MaintenanceFile)
	if err := os.WriteFile(updating, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	send(c, "set state", "kill")
	want(c, "daemon error|Service Unavailable")
	if got := commands(); got != "kill" {
		t.Errorf("commands %q during an update", got)
	}
	if err := os.Remove(updating); err != nil {
		t.Fatal(err)
	}

	// A ticket is worth nothing once its key, its user or its address is not
	// what the panel takes for a request either.
	_ = c.CloseNow()
	for _, spoiled := range []struct {
		name  string
		key   auth.APIKey
		spoil func()
	}{
		{"an address that the key does not allow", key(owner, "192.0.2.77"), func() {}},
		{"a removed subuser", theirs, func() { grant() }},
		{"a deleted key", theirs, func() {
			grant("server.console.read")
			exec(`DELETE FROM auth.api_keys WHERE id = $1`, theirs.ID)
		}},
	} {
		token := ticket(spoiled.key)
		spoiled.spoil()
		c := connect()
		send(c, "auth", token)
		if _, data, err := c.Read(t.Context()); err != nil || !strings.HasPrefix(string(data), `{"event":"jwt error"`) {
			t.Errorf("%s: %s %v", spoiled.name, data, err)
		}
		_ = c.CloseNow()
	}

	// The owner of the server.
	c = opened(ticket(key(owner)))
	exec(`UPDATE servers.commands SET status = 'succeeded', completed_at = $1`, p.Clock.Now())
	exec(`UPDATE servers.servers SET runtime_state = 'offline' WHERE id = $1`, server)
	send(c, "send command", "say hunter2")
	want(c, "daemon error|Server must be online in order to send commands.")
	p.Clock.Advance(infra.OnlineWindow)
	send(c, "set state", "start")
	want(c, "daemon error|An unexpected error was encountered while processing this request, please try again.")
	_ = c.CloseNow()
	working.Wait() // nothing is left
	if logs := p.Logs.String(); strings.Contains(logs, "hunter2") {
		t.Error("the log has a line of the console")
	}
}
