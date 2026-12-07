package api

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/install"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// SPEC-0014 D60 (AC-06): the install stream takes exactly install.read
// (console tokens close 4401), sends install_state and the backlog of the
// last install, then live lines without repeating the backlog.
// AC: SPEC-0014 AC-06
func TestInstallStreamScopeBacklogAndLive(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	node, server, user := ids.New(ids.Node), ids.New(ids.Server), ids.New(ids.User)
	verifier, err := tokens.NewDataPathVerifier(node, tokens.KeySet{"current": pub}, nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := tokens.NewDataPathSigner("current", secret.FromBytes(key))
	if err != nil {
		t.Fatal(err)
	}
	sign := func(scope tokens.Scope) string {
		tok, _, err := signer.Sign(tokens.DataPathRequest{NodeID: node, UserID: user, ServerID: server, Scope: scope, AuthVersion: 1, GrantGeneration: 1}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return tok.Reveal()
	}
	dir := t.TempDir()
	stream := &install.Stream{}
	console := NewConsole(verifier, nil, panelOrigin)
	console.InstallLogDir, console.Installs = dir, stream
	srv := httptest.NewServer(Handler(console, nil))
	defer srv.Close()
	dial := func() *websocket.Conn {
		c, res, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/servers/"+server+"/install/stream", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{panelOrigin}}})
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	// No log yet: state none.
	c := dial()
	send(t, c, ws.ClientAuth{Token: sign(tokens.ScopeInstallRead)})
	if _, ok := read(t, c).(ws.ServerAuthOK); !ok {
		t.Fatal("auth_ok")
	}
	if m, ok := read(t, c).(ws.ServerInstallState); !ok || m.State != ws.ServerInstallStateStateNone {
		t.Fatal("state none", m)
	}
	_ = c.CloseNow()
	// A console token closes 4401 before any message.
	c = dial()
	send(t, c, ws.ClientAuth{Token: sign(tokens.ScopeConsole)})
	if m, ok := read(t, c).(ws.ServerError); !ok || m.Code != ws.ServerErrorCodeTokenInvalid {
		t.Fatal("console token error", m)
	}
	if _, _, err = c.Read(context.Background()); websocket.CloseStatus(err) != 4401 {
		t.Fatal("console token", err)
	}
	// A running install: backlog then live lines past it.
	command := ids.New(ids.Command)
	path, _ := install.LogPath(dir, server, command)
	if err = os.WriteFile(path, []byte("[halvo] install attempt\nfirst\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stream.Begin(server, command)
	c = dial()
	defer func() { _ = c.CloseNow() }()
	send(t, c, ws.ClientAuth{Token: sign(tokens.ScopeInstallRead)})
	if _, ok := read(t, c).(ws.ServerAuthOK); !ok {
		t.Fatal("auth_ok")
	}
	if m, ok := read(t, c).(ws.ServerInstallState); !ok || m.State != ws.ServerInstallStateStateRunning {
		t.Fatal("state running", m)
	}
	if m, ok := read(t, c).(ws.ServerInstallOutput); !ok || len(m.Lines) != 2 || m.Lines[1] != "first" {
		t.Fatal("backlog", m)
	}
	stream.Line(server, command, "first", int64(len("[halvo] install attempt\nfirst\n"))) // already in the backlog
	stream.Line(server, command, "second", 100)
	if m, ok := read(t, c).(ws.ServerInstallOutput); !ok || len(m.Lines) != 1 || m.Lines[0] != "second" {
		t.Fatal("live line", m)
	}
	stream.Finish(server, command, true)
	if m, ok := read(t, c).(ws.ServerInstallState); !ok || m.State != ws.ServerInstallStateStateSucceeded {
		t.Fatal("state succeeded", m)
	}
}

// S-02 (T-D01): the install stream picks its scope from the URL, so it gets
// the generated negative table like every other data-path endpoint. Every
// NegativeCases token for install.read (every other scope and every AC-02
// rejection) closes 4401 with no frame other than error, while a running
// install with a private backlog and live lines exists; the control token is
// accepted, which proves the fixture is wired to this endpoint.
func TestS02NegativeTableInstallStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fixture, err := tokens.NegativeCases(tokens.ScopeInstallRead)
		if err != nil {
			t.Fatal(err)
		}
		verifier, err := tokens.NewDataPathVerifier(fixture.NodeID, fixture.Keys, func() time.Time { return fixture.Now })
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		stream := &install.Stream{}
		command := ids.New(ids.Command)
		path, err := install.LogPath(dir, fixture.ServerID, command)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, []byte("[halvo] install attempt\nmust remain private\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		stream.Begin(fixture.ServerID, command)
		handler := NewConsole(verifier, nil, panelOrigin)
		handler.InstallLogDir, handler.Installs = dir, stream
		listener := &memoryListener{connections: make(chan net.Conn), done: make(chan struct{})}
		s := &http.Server{Handler: Handler(handler, nil), ReadHeaderTimeout: 5 * time.Second}
		done := make(chan struct{})
		go func() { defer close(done); _ = s.Serve(listener) }()
		client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, server := net.Pipe()
			select {
			case listener.connections <- addressedConn{Conn: server}:
				return c, nil
			case <-ctx.Done():
				_ = c.Close()
				_ = server.Close()
				return nil, ctx.Err()
			}
		}}}
		defer func() {
			_ = s.Close()
			_ = listener.Close()
			client.CloseIdleConnections()
			<-done
		}()
		dial := func() *websocket.Conn {
			c, res, err := websocket.Dial(context.Background(), "ws://127.0.0.1:8080/api/servers/"+fixture.ServerID+"/install/stream", &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Origin": []string{panelOrigin}}})
			if res != nil && res.Body != nil {
				_ = res.Body.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			return c
		}
		authenticate := func(c *websocket.Conn, token string) {
			b, err := json.Marshal(map[string]string{"type": "auth", "token": token})
			if err != nil {
				t.Fatal(err)
			}
			if err = c.Write(context.Background(), websocket.MessageText, b); err != nil {
				t.Fatal(err)
			}
		}

		// Control: the valid install.read token sees the private backlog.
		c := dial()
		authenticate(c, fixture.Valid.Reveal())
		if _, ok := read(t, c).(ws.ServerAuthOK); !ok {
			t.Fatal("control token: auth_ok")
		}
		if m, ok := read(t, c).(ws.ServerInstallState); !ok || m.State != ws.ServerInstallStateStateRunning {
			t.Fatal("control token: state running", m)
		}
		if m, ok := read(t, c).(ws.ServerInstallOutput); !ok || len(m.Lines) != 2 || m.Lines[1] != "must remain private" {
			t.Fatal("control token: backlog", m)
		}
		_ = c.CloseNow()
		synctest.Wait()

		if len(fixture.Cases) == 0 {
			t.Fatal("empty negative corpus")
		}
		for _, negative := range fixture.Cases {
			func() {
				c := dial()
				defer func() { _ = c.CloseNow() }()
				authenticate(c, negative.Token.Reveal())
				frames := 0
				for {
					_, b, err := c.Read(context.Background())
					if err != nil {
						if status := websocket.CloseStatus(err); status != 4401 {
							t.Fatalf("%s: close %d, want 4401", negative.Name, status)
						}
						break
					}
					message, err := ws.DecodeServerMessage(b)
					if err != nil {
						t.Fatal(err)
					}
					e, ok := message.(ws.ServerError)
					if !ok {
						t.Fatalf("%s: private frame before auth: %T", negative.Name, message)
					}
					want := ws.ServerErrorCodeTokenInvalid
					if negative.Expired {
						want = ws.ServerErrorCodeTokenExpired
					}
					if e.Code != want {
						t.Fatalf("%s: error code %q, want %q", negative.Name, e.Code, want)
					}
					frames++
				}
				// An auth message that fails schema validation (an empty token)
				// closes without the error frame; nothing else may be sent.
				if frames > 1 {
					t.Fatalf("%s: %d error frames, want at most 1", negative.Name, frames)
				}
				// A live line after the refusal must not reach the socket either.
				stream.Line(fixture.ServerID, command, "live private", 1<<20)
				synctest.Wait()
			}()
		}
	})
}
