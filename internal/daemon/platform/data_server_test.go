package platform

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/halvo/halvo/gen/datapath"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/api"
	"github.com/halvo/halvo/internal/daemon/connlimit"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// oneServer is a node with one server and one transfer to it.
type oneServer struct {
	pipeline              *console.Pipeline
	server, transfer, jti string
}

func (s *oneServer) Pipeline(string) (*console.Pipeline, bool)   { return s.pipeline, true }
func (s *oneServer) Input(context.Context, string, string) error { return nil }
func (s *oneServer) Claimed(id string) (server, jti string, ok bool) {
	return s.server, s.jti, id == s.transfer
}

func (s *oneServer) Receive(_ context.Context, _ string, body io.Reader, _ func()) error {
	_, err := io.Copy(io.Discard, body)
	return err
}

// A game server on the host of the panel, or of the node that sends a transfer,
// opens connections to this node and leaves them open. The panel gets a new
// console all the same, and neither its open one nor the transfer ends.
//
// Task: TASK-0726 AC-01, AC-02 (S-08, S-09)
func TestAttackNeighbourOfThePanelAndOfATransfer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			limit = 200
			from  = "203.0.113.7"
			panel = "https://panel.example"
		)
		pub, key, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		node, user := ids.New(ids.Node), ids.New(ids.User)
		verifier, err := tokens.NewDataPathVerifier(node, tokens.KeySet{"current": pub}, nil)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := tokens.NewDataPathSigner("current", secret.FromBytes(key))
		if err != nil {
			t.Fatal(err)
		}
		s := &oneServer{pipeline: console.NewPipeline(nil), server: ids.New(ids.Server), transfer: ids.New(ids.Transfer)}
		sign := func(scope tokens.Scope) (string, tokens.DataPathClaims) {
			token, claims, err := signer.Sign(tokens.DataPathRequest{NodeID: node, UserID: user, ServerID: s.server, Scope: scope, AuthVersion: 1, GrantGeneration: 1}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			return token.Reveal(), claims
		}
		transferToken, claims := sign(tokens.ScopeTransfer)
		s.jti = claims.ID

		h := newRemoteTest(t)
		h.start(daemonConfig(t, h.dir, nil, "--dev", "--listen=127.0.0.1:8443"), "v1.13", "node_a", 1)
		handler := api.RealIP(proxyConfig{h.remoteSettings}, slog.New(slog.DiscardHandler),
			api.Handler(api.NewConsole(verifier, s, panel), &api.Files{Verifier: verifier, Origin: panel, Transfers: s}))
		server, listener, err := h.dataServer(limit, nil, true, handler)
		if err != nil {
			t.Fatal(err)
		}
		served := make(chan error, 1)
		go func() { served <- server.Serve(listener) }()
		defer func() {
			_ = server.Close()
			if err := <-served; !errors.Is(err, http.ErrServerClosed) {
				t.Error(err)
			}
			synctest.Sleep(time.Minute) // closing connections linger
		}()
		dial := func() net.Conn {
			c, err := h.net.dialFrom(from, "127.0.0.1:8443")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			return c
		}
		transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return dial(), nil }}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport}

		// attach opens a console and returns what it receives.
		attach := func() <-chan ws.ServerMessage {
			t.Helper()
			c, res, err := websocket.Dial(t.Context(), "ws://127.0.0.1:8443/api/servers/"+s.server+"/console", &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Origin": {panel}}})
			if res != nil && res.Body != nil {
				_ = res.Body.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.CloseNow() })
			token, _ := sign(tokens.ScopeConsole)
			b, err := ws.EncodeClientMessage(ws.ClientAuth{Token: token})
			if err != nil {
				t.Fatal(err)
			}
			if err = c.Write(t.Context(), websocket.MessageText, b); err != nil {
				t.Fatal(err)
			}
			messages := make(chan ws.ServerMessage, 16)
			go func() {
				defer close(messages)
				for {
					_, b, err := c.Read(t.Context())
					if err != nil {
						return
					}
					if m, err := ws.DecodeServerMessage(b); err == nil {
						messages <- m
					}
				}
			}()
			if m, ok := (<-messages).(ws.ServerAuthOK); !ok {
				t.Fatalf("the console answers %v", m)
			}
			return messages
		}
		open := attach()
		body, w := io.Pipe()
		ep := datapath.PeerEndpoints()[0]
		req, err := http.NewRequestWithContext(t.Context(), ep.Method, "http://127.0.0.1:8443"+strings.ReplaceAll(ep.Path, "{transfer_id}", s.transfer), body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+transferToken)
		transferred := make(chan error, 1)
		go func() {
			res, err := client.Do(req)
			if err == nil {
				_ = res.Body.Close()
				if res.StatusCode != http.StatusNoContent {
					err = errors.New(res.Status)
				}
			}
			transferred <- err
		}()
		if _, err := io.WriteString(w, "the first half"); err != nil {
			t.Fatal(err)
		}

		share := connlimit.HTTPPerKey(limit)
		for range 2 { // before and after a pause of the panel
			for range 2 * share {
				dial()
			}
			synctest.Wait()
			if got := listener.Open(); got != share {
				t.Errorf("%d connections are open, want the share of %d", got, share)
			}
			attach()
			synctest.Sleep(connlimit.HTTPIdle + time.Second)
		}
		s.pipeline.Line("still here")
		synctest.Wait()
		var last ws.ServerMessage
		for len(open) > 0 {
			last = <-open
		}
		if m, ok := last.(ws.ServerOutput); !ok || len(m.Lines) != 1 || m.Lines[0] != "still here" {
			t.Errorf("the open console got %v last", last)
		}
		if _, err := io.WriteString(w, "the second half"); err != nil {
			t.Error(err)
		}
		_ = w.Close()
		if err := <-transferred; err != nil {
			t.Errorf("the transfer: %v", err)
		}
	})
}

// Somebody without a token opens consoles from the address of the panel, as
// fast as in a real flood, and does not answer when the node ends them. The
// calls of the panel are served all the same: a console that has lost its place
// makes room for them.
//
// Task: TASK-0726 AC-01 (S-08, S-09)
func TestAttackConsolesWithoutAToken(t *testing.T) {
	for _, every := range []time.Duration{50 * time.Millisecond, 5 * time.Millisecond} {
		t.Run(every.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const (
					limit = 200
					from  = "203.0.113.7"
					panel = "https://panel.example"
				)
				pub, _, err := ed25519.GenerateKey(nil)
				if err != nil {
					t.Fatal(err)
				}
				verifier, err := tokens.NewDataPathVerifier(ids.New(ids.Node), tokens.KeySet{"current": pub}, nil)
				if err != nil {
					t.Fatal(err)
				}
				s := &oneServer{pipeline: console.NewPipeline(nil), server: ids.New(ids.Server)}
				h := newRemoteTest(t)
				h.start(daemonConfig(t, h.dir, nil, "--dev", "--listen=127.0.0.1:8443"), "v1.13", "node_a", 1)
				server, listener, err := h.dataServer(limit, nil, true, api.RealIP(proxyConfig{h.remoteSettings}, slog.New(slog.DiscardHandler),
					api.Handler(api.NewConsole(verifier, s, panel), &api.Files{Verifier: verifier, Origin: panel, Transfers: s})))
				if err != nil {
					t.Fatal(err)
				}
				served := make(chan error, 1)
				go func() { served <- server.Serve(listener) }()
				defer func() {
					_ = server.Close()
					if err := <-served; !errors.Is(err, http.ErrServerClosed) {
						t.Error(err)
					}
					synctest.Sleep(time.Minute) // closing connections linger
				}()
				send := func(path, headers string) net.Conn {
					c, err := h.net.dialFrom(from, "127.0.0.1:8443")
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = c.Close() })
					go func() { _, _ = io.WriteString(c, "GET "+path+" HTTP/1.1\r\nHost: node\r\n"+headers+"\r\n") }()
					return c
				}
				calls := 0
				for start := time.Now(); time.Since(start) < 15*time.Second; synctest.Sleep(every) {
					open := send("/api/servers/"+s.server+"/console", "Origin: "+panel+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n")
					go func() { _, _ = io.Copy(io.Discard, open) }() // like the buffer of a socket
					if time.Since(start)%time.Second != 0 {
						continue
					}
					calls++
					c := send("/none", "")
					_ = c.SetDeadline(time.Now().Add(time.Second))
					res, err := http.ReadResponse(bufio.NewReader(c), nil)
					if err != nil {
						t.Errorf("call %d of the panel: %v", calls, err)
						continue
					}
					_ = res.Body.Close()
					if res.StatusCode != http.StatusNotFound {
						t.Errorf("call %d of the panel: %s", calls, res.Status)
					}
				}
				if calls != 15 || listener.Rejected() != 0 {
					t.Errorf("%d calls, %d connections were refused", calls, listener.Rejected())
				}
			})
		})
	}
}
