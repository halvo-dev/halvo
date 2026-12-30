package api

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/install"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

type backend struct {
	pipeline *console.Pipeline
	offline  bool
}

func (b *backend) Pipeline(string) (*console.Pipeline, bool) { return b.pipeline, true }
func (b *backend) Input(_ context.Context, _ string, line string) error {
	if b.offline {
		return runtime.Failure("server_not_running")
	}
	b.pipeline.Line("echo: " + line)
	return nil
}

// In-memory HTTP/1 transport keeps WebSocket deadlines inside the synctest
// bubble. No wall-clock sleeps or external network are involved.
type memoryListener struct {
	connections chan net.Conn
	done        chan struct{}
	once        sync.Once
}

func (l *memoryListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.connections:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *memoryListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *memoryListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080} }

type addressedConn struct {
	net.Conn
	remote net.IP
}

func (c addressedConn) RemoteAddr() net.Addr {
	ip := c.remote
	if ip == nil {
		ip = net.IPv4(127, 0, 0, 1)
	}
	return &net.TCPAddr{IP: ip, Port: 12345}
}
func (c addressedConn) LocalAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}
}

type socketHarness struct {
	handler        *Console
	httpClient     *http.Client
	server         *http.Server
	listener       *memoryListener
	done           chan struct{}
	serverID       string
	backend        *backend
	signer         *tokens.DataPathSigner
	nodeID, userID string
}

func socketServer(t *testing.T, verifier *tokens.DataPathVerifier, serverID string) *socketHarness {
	t.Helper()
	b := &backend{pipeline: console.NewPipeline(nil)}
	handler := NewConsole(verifier, b, "https://panel.example")
	listener := &memoryListener{connections: make(chan net.Conn), done: make(chan struct{})}
	s := &http.Server{Handler: handler.Handler(), ReadHeaderTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Serve(listener) }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		client, server := net.Pipe()
		select {
		case listener.connections <- addressedConn{Conn: server}:
			return client, nil
		case <-ctx.Done():
			_ = client.Close()
			_ = server.Close()
			return nil, ctx.Err()
		}
	}}
	return &socketHarness{handler: handler, httpClient: &http.Client{Transport: transport}, server: s, listener: listener, done: done, serverID: serverID, backend: b}
}
func newSocketHarness(t *testing.T) *socketHarness {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	node := ids.New(ids.Node)
	verifier, err := tokens.NewDataPathVerifier(node, tokens.KeySet{"current": pub}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := socketServer(t, verifier, ids.New(ids.Server))
	h.signer, err = tokens.NewDataPathSigner("current", secret.FromBytes(key))
	if err != nil {
		t.Fatal(err)
	}
	h.nodeID = node
	h.userID = ids.New(ids.User)
	return h
}
func (h *socketHarness) close() {
	_ = h.server.Close()
	_ = h.listener.Close()
	h.httpClient.CloseIdleConnections()
	<-h.done
}
func (h *socketHarness) dial(t *testing.T) *websocket.Conn {
	t.Helper()
	conn, response, err := websocket.Dial(context.Background(), "ws://127.0.0.1:8080/api/servers/"+h.serverID+"/console", &websocket.DialOptions{HTTPClient: h.httpClient, HTTPHeader: http.Header{"Origin": []string{h.handler.Origin}}})
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return conn
}
func (h *socketHarness) token(t *testing.T, perms []string) secret.Secret {
	t.Helper()
	token, _, err := h.signer.Sign(tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: h.serverID, Scope: tokens.ScopeConsole, Perms: perms, AuthVersion: 1, GrantGeneration: 1}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return token
}
func send(t *testing.T, c *websocket.Conn, m ws.ClientMessage) {
	t.Helper()
	b, err := ws.EncodeClientMessage(m)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Write(context.Background(), websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
}
func read(t *testing.T, c *websocket.Conn) ws.ServerMessage {
	t.Helper()
	_, b, err := c.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m, err := ws.DecodeServerMessage(b)
	if err != nil {
		t.Fatal(err)
	}
	return m
}
func auth(t *testing.T, h *socketHarness, c *websocket.Conn, perms []string) {
	t.Helper()
	send(t, c, ws.ClientAuth{Token: h.token(t, perms).Reveal()})
	if _, ok := read(t, c).(ws.ServerAuthOK); !ok {
		t.Fatal("missing auth_ok")
	}
	if _, ok := read(t, c).(ws.ServerStatus); !ok {
		t.Fatal("missing status")
	}
	// SPEC-0014 D2: the console attach state follows the status.
	if m, ok := read(t, c).(ws.ServerConsoleState); !ok || !m.State.Valid() {
		t.Fatal("missing console_state", m)
	}
}

// SPEC-0014 D2, D57 (AC-05): console_state is sent on connect and on every
// change of the attach state; stats samples reach every console client.
// AC: SPEC-0014 AC-05
func TestConsoleStateAndStats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		h.backend.pipeline.ConsoleState(true)
		c := h.dial(t)
		defer func() { _ = c.CloseNow() }()
		send(t, c, ws.ClientAuth{Token: h.token(t, nil).Reveal()})
		if _, ok := read(t, c).(ws.ServerAuthOK); !ok {
			t.Fatal("missing auth_ok")
		}
		if _, ok := read(t, c).(ws.ServerStatus); !ok {
			t.Fatal("missing status")
		}
		if m, ok := read(t, c).(ws.ServerConsoleState); !ok || m.State != ws.ServerConsoleStateStateDetached {
			t.Fatal("console_state on connect", m)
		}
		h.backend.pipeline.ConsoleState(false)
		if m, ok := read(t, c).(ws.ServerConsoleState); !ok || m.State != ws.ServerConsoleStateStateAttached {
			t.Fatal("console_state on change", m)
		}
		sample := ws.ServerStats{SampledAt: "2026-11-26T12:00:00Z", CpuUsagePermille: 1500, MemoryCurrentBytes: 1 << 20, MemoryMaxBytes: 2 << 20, NetworkRxBytes: 10, NetworkTxBytes: 20, DiskUsedBytes: 30, DiskState: ws.ServerStatsDiskStateOk}
		h.backend.pipeline.Stats(sample)
		if m, ok := read(t, c).(ws.ServerStats); !ok || m != sample {
			t.Fatal("stats", m)
		}
	})
}

// AC: SPEC-0001 AC-40
func TestAuthStatusBacklogLiveAndCommandValidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		h.backend.pipeline.Line("backlog")
		c := h.dial(t)
		defer func() { _ = c.CloseNow() }()
		auth(t, h, c, []string{tokens.PermConsoleCommand})
		if output, ok := read(t, c).(ws.ServerOutput); !ok || output.Lines[0] != "backlog" {
			t.Fatal("backlog ordering", output)
		}
		send(t, c, ws.ClientCommand{Line: "hello"})
		if output, ok := read(t, c).(ws.ServerOutput); !ok || output.Lines[0] != "echo: hello" {
			t.Fatal(output)
		}
		for _, line := range []string{`{"type":"command","line":"bad\nline"}`, `{"type":"command","line":"` + strings.Repeat("x", 2049) + `"}`} {
			if err := c.Write(context.Background(), websocket.MessageText, []byte(line)); err != nil {
				t.Fatal(err)
			}
			if e, ok := read(t, c).(ws.ServerError); !ok || e.Code != ws.ServerErrorCodeValidationFailed {
				t.Fatal(e)
			}
		}
		h.backend.offline = true
		send(t, c, ws.ClientCommand{Line: "hello"})
		if e, ok := read(t, c).(ws.ServerError); !ok || e.Code != ws.ServerErrorCodeServerNotRunning {
			t.Fatal(e)
		}
	})
}

// SPEC-0013 D34: a console client that connects after a feature matched,
// or reconnects, gets one feature_detected per detected feature right after
// the backlog, before any live message; a read-only viewer gets it too.
func TestDetectedFeaturesFollowBacklog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		h.backend.pipeline.Features("c@t", []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureEula, ws.ServerFeatureDetectedFeatureGslToken})
		h.backend.pipeline.Line("Invalid server login token")
		h.backend.pipeline.Line("You need to agree to the EULA in order to run the server")
		for i := range 2 { // connect late, then reconnect
			c := h.dial(t)
			auth(t, h, c, nil)
			if output, ok := read(t, c).(ws.ServerOutput); !ok || len(output.Lines) != 2+i {
				t.Fatal("backlog first", output)
			}
			for _, want := range []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureGslToken, ws.ServerFeatureDetectedFeatureEula} {
				if m, ok := read(t, c).(ws.ServerFeatureDetected); !ok || m.Feature != want {
					t.Fatal("feature_detected after the backlog", m, want)
				}
			}
			h.backend.pipeline.Line("live")
			if output, ok := read(t, c).(ws.ServerOutput); !ok || output.Lines[0] != "live" {
				t.Fatal("live after the features", output)
			}
			_ = c.CloseNow()
			synctest.Wait()
		}
	})
}

// SPEC-0013 D35(2): the code of a Hytale sign-in is in the params of its
// event, live and after the backlog of a later connection.
// Task: TASK-0572 AC-01
// AC: SPEC-0013 AC-08
func TestHytaleCodeOverTheSocket(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		h.backend.pipeline.Features("c@t", []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureHytaleOauth})
		h.backend.pipeline.Line("https://oauth.accounts.hytale.com/oauth2/device/verify?user_code=ABCD-EFGH")
		c := h.dial(t)
		defer func() { _ = c.CloseNow() }()
		auth(t, h, c, nil)
		if output, ok := read(t, c).(ws.ServerOutput); !ok || len(output.Lines) != 1 {
			t.Fatal("backlog first", output)
		}
		if m, ok := read(t, c).(ws.ServerFeatureDetected); !ok || m.Feature != ws.ServerFeatureDetectedFeatureHytaleOauth || m.Params == nil || m.Params.UserCode != "ABCD-EFGH" {
			t.Fatalf("event %+v", m)
		}
	})
}

func crashReport(line string) *ws.ServerCrashReport {
	return &ws.ServerCrashReport{CrashedAt: "2026-12-27T12:00:00Z", ExitCode: 1, Reason: ws.ServerCrashReportReasonExited, RestartDecision: ws.ServerCrashReportRestartDecisionCrashLocked, Lines: []string{line}}
}

// SPEC-0017 D2: a console client gets the report of the server's last crash
// right after the backlog on every connect, and a new crash live. Reading the
// console is enough.
//
// Task: TASK-0557 AC-01
func TestTASK0557CrashReportFollowsBacklog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		h.backend.pipeline.Line("last words")
		h.backend.pipeline.CrashReport(crashReport("last words"))
		for range 2 { // connect, then reconnect
			c := h.dial(t)
			auth(t, h, c, nil)
			if output, ok := read(t, c).(ws.ServerOutput); !ok || output.Lines[0] != "last words" {
				t.Fatal("backlog first", output)
			}
			if m, ok := read(t, c).(ws.ServerCrashReport); !ok || m.ExitCode != 1 || len(m.Lines) != 1 || m.Lines[0] != "last words" {
				t.Fatal("crash_report after the backlog", m)
			}
			_ = c.CloseNow()
			synctest.Wait()
		}
		c := h.dial(t)
		defer func() { _ = c.CloseNow() }()
		auth(t, h, c, nil)
		read(t, c)
		read(t, c)
		next := crashReport("again")
		next.CrashedAt = "2026-12-27T12:01:00Z"
		h.backend.pipeline.CrashReport(next)
		if m, ok := read(t, c).(ws.ServerCrashReport); !ok || m.CrashedAt != next.CrashedAt {
			t.Fatal("live crash_report", m)
		}
	})
}

// S-02: the install stream never carries the crash report, and its token opens
// no console. The negative tokens of the console are in
// TestAttackEveryNegativeTokenCloses4401WithoutOutput.
//
// Task: TASK-0557 AC-01
func TestTASK0557InstallStreamHasNoCrashReport(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	node, server := ids.New(ids.Node), ids.New(ids.Server)
	verifier, err := tokens.NewDataPathVerifier(node, tokens.KeySet{"current": pub}, nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := tokens.NewDataPathSigner("current", secret.FromBytes(key))
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := signer.Sign(tokens.DataPathRequest{NodeID: node, UserID: ids.New(ids.User), ServerID: server, Scope: tokens.ScopeInstallRead, AuthVersion: 1, GrantGeneration: 1}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b, stream := &backend{pipeline: console.NewPipeline(nil)}, &install.Stream{}
	b.pipeline.CrashReport(crashReport("private"))
	handler := NewConsole(verifier, b, panelOrigin)
	handler.InstallLogDir, handler.Installs = t.TempDir(), stream
	srv := httptest.NewServer(Handler(handler, nil))
	defer srv.Close()
	connect := func(path string) *websocket.Conn {
		c, res, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/servers/"+server+path, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{panelOrigin}}})
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
		send(t, c, ws.ClientAuth{Token: token.Reveal()})
		return c
	}
	c := connect("/install/stream")
	defer func() { _ = c.CloseNow() }()
	if _, ok := read(t, c).(ws.ServerAuthOK); !ok {
		t.Fatal("auth_ok")
	}
	if m, ok := read(t, c).(ws.ServerInstallState); !ok || m.State != ws.ServerInstallStateStateNone {
		t.Fatal("state none", m)
	}
	next := crashReport("private too")
	next.CrashedAt = "2026-12-27T12:01:00Z"
	b.pipeline.CrashReport(next)
	stream.Begin(server, ids.New(ids.Command))
	if m, ok := read(t, c).(ws.ServerInstallState); !ok || m.State != ws.ServerInstallStateStateRunning {
		t.Fatal("state running", m)
	}
	refused := connect("/console")
	defer func() { _ = refused.CloseNow() }()
	if m, ok := read(t, refused).(ws.ServerError); !ok || m.Code != ws.ServerErrorCodeTokenInvalid {
		t.Fatal("an install token opened the console", m)
	}
	if _, _, err = refused.Read(context.Background()); websocket.CloseStatus(err) != 4401 {
		t.Fatal("close", err)
	}
}

// AC: SPEC-0001 AC-40
func TestReadOnlyConsole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		c := h.dial(t)
		defer func() { _ = c.CloseNow() }()
		auth(t, h, c, nil)
		send(t, c, ws.ClientCommand{Line: "hello"})
		if e, ok := read(t, c).(ws.ServerError); !ok || e.Code != ws.ServerErrorCodeForbidden {
			t.Fatal(e)
		}
	})
}

// AC: SPEC-0001 AC-39
func TestAttackEveryNegativeTokenCloses4401WithoutOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fixture, err := tokens.NegativeCases(tokens.ScopeConsole)
		if err != nil {
			t.Fatal(err)
		}
		verifier, err := tokens.NewDataPathVerifier(fixture.NodeID, fixture.Keys, func() time.Time { return fixture.Now })
		if err != nil {
			t.Fatal(err)
		}
		h := socketServer(t, verifier, fixture.ServerID)
		defer h.close()
		h.backend.pipeline.Line("must remain private")
		h.backend.pipeline.CrashReport(crashReport("must remain private"))
		for _, negative := range fixture.Cases {
			func() {
				c := h.dial(t)
				defer func() { _ = c.CloseNow() }()
				b, err := json.Marshal(map[string]string{"type": "auth", "token": negative.Token.Reveal()})
				if err != nil {
					t.Fatal(err)
				}
				if err = c.Write(context.Background(), websocket.MessageText, b); err != nil {
					t.Fatal(err)
				}
				for {
					_, b, err := c.Read(context.Background())
					if err != nil {
						if websocket.CloseStatus(err) != 4401 {
							t.Fatalf("close %d", websocket.CloseStatus(err))
						}
						break
					}
					message, err := ws.DecodeServerMessage(b)
					if err != nil {
						t.Fatal(err)
					}
					if _, ok := message.(ws.ServerError); !ok {
						t.Fatalf("private frame before auth: %T", message)
					}
				}
				synctest.Wait()
			}()
		}
	})
}

func TestSocketLimitsAndSlotRelease(t *testing.T) {
	for _, test := range []string{"auth timeout", "message size", "message rate", "malformed", "unknown field", "binary"} {
		t.Run(test, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newSocketHarness(t)
				defer h.close()
				c := h.dial(t)
				defer func() { _ = c.CloseNow() }()
				want := websocket.StatusCode(4400)
				switch test {
				case "auth timeout":
					want = 4408
				case "message size":
					want = 1009
					_ = c.Write(context.Background(), websocket.MessageText, []byte(strings.Repeat("x", (16<<10)+1)))
				case "message rate":
					want = 4429
					auth(t, h, c, nil)
					go func() {
						for i := 0; i < 20; i++ {
							if c.Write(context.Background(), websocket.MessageText, []byte(`{"type":"command","line":"x"}`)) != nil {
								return
							}
						}
					}()
				case "malformed":
					_ = c.Write(context.Background(), websocket.MessageText, []byte(`{"type":"unknown"}`))
				case "unknown field":
					_ = c.Write(context.Background(), websocket.MessageText, []byte(`{"type":"auth","token":"x","extra":true}`))
				case "binary":
					_ = c.Write(context.Background(), websocket.MessageBinary, []byte(`{}`))
				}
				for {
					_, _, err := c.Read(context.Background())
					if err != nil {
						if websocket.CloseStatus(err) != want {
							t.Fatalf("close %d, want %d", websocket.CloseStatus(err), want)
						}
						break
					}
				}
				synctest.Wait()
				h.handler.mu.Lock()
				if len(h.handler.pre) != 0 || len(h.handler.blocks) != 0 || len(h.handler.users) != 0 || len(h.handler.servers) != 0 {
					t.Error("closed socket leaked slots")
				}
				h.handler.mu.Unlock()
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		_, response, err := websocket.Dial(context.Background(), "ws://127.0.0.1:8080/api/servers/"+h.serverID+"/console", &websocket.DialOptions{HTTPClient: h.httpClient, HTTPHeader: http.Header{"Origin": []string{"https://attacker.example"}}})
		if err == nil || response == nil || response.StatusCode != 403 {
			t.Fatal("origin accepted", err)
		}
		if response != nil {
			_ = response.Body.Close()
		}
		var release []func()
		for i := 0; i < 16; i++ {
			authed, close := h.handler.acquire("same", h.serverID)
			if !authed(fmt.Sprint("user", i)) {
				t.Fatal(i)
			}
			release = append(release, close)
		}
		authed, close := h.handler.acquire("other", h.serverID)
		if authed("user of another address") {
			t.Fatal("17th authenticated server connection accepted")
		}
		close()
		for _, close := range release {
			close()
		}
	})
}

// AC: SPEC-0001 AC-42
func TestRefreshAndExactlyOneExpiryError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		c := h.dial(t)
		defer func() { _ = c.CloseNow() }()
		messages := make(chan ws.ServerMessage, 16)
		readErrors := make(chan error, 1)
		readerDone := make(chan struct{})
		go func() {
			defer close(readerDone)
			for {
				_, b, err := c.Read(context.Background())
				if err != nil {
					readErrors <- err
					return
				}
				message, err := ws.DecodeServerMessage(b)
				if err != nil {
					readErrors <- err
					return
				}
				messages <- message
			}
		}()
		defer func() { _ = c.CloseNow(); <-readerDone }()
		send(t, c, ws.ClientAuth{Token: h.token(t, nil).Reveal()})
		if _, ok := (<-messages).(ws.ServerAuthOK); !ok {
			t.Fatal("auth failed")
		}
		if _, ok := (<-messages).(ws.ServerStatus); !ok {
			t.Fatal("status missing")
		}
		if _, ok := (<-messages).(ws.ServerConsoleState); !ok {
			t.Fatal("console_state missing")
		}
		synctest.Sleep(8 * time.Minute)
		send(t, c, ws.ClientAuth{Token: h.token(t, nil).Reveal()})
		if _, ok := (<-messages).(ws.ServerAuthOK); !ok {
			t.Fatal("refresh rejected")
		}
		synctest.Sleep(3 * time.Minute)
		send(t, c, ws.ClientCommand{Line: "still alive"})
		if e, ok := (<-messages).(ws.ServerError); !ok || e.Code != ws.ServerErrorCodeForbidden {
			t.Fatal("expired at original expiry", e)
		}
		if e, ok := (<-messages).(ws.ServerError); !ok || e.Code != ws.ServerErrorCodeTokenExpired {
			t.Fatal("missing expiry", e)
		}
		err := <-readErrors
		if websocket.CloseStatus(err) != 4401 {
			t.Fatal("duplicate expiry or wrong close", err)
		}
	})
}

func FuzzWebSocketDecoder(f *testing.F) {
	f.Add([]byte(`{"type":"command","line":"hello"}`))
	f.Add([]byte(`{"type":"auth","token":"opaque"}`))
	f.Add([]byte(`{"type":"command","type":"auth"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		message, err := Decode(data)
		if err != nil {
			return
		}
		encoded, err := ws.EncodeClientMessage(message)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = Decode(encoded); err != nil && !errors.Is(err, ws.ErrMalformed) {
			t.Fatal(err)
		}
	})
}

func TestTokenlessSocketsDoNotExhaustVictimsAuthenticatedSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		next := net.IP{192, 0, 2, 0}
		h.httpClient.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			client, server := net.Pipe()
			next[3]++
			ip := append(net.IP{}, next...)
			select {
			case h.listener.connections <- addressedConn{Conn: server, remote: ip}:
				return client, nil
			case <-ctx.Done():
				_ = client.Close()
				_ = server.Close()
				return nil, ctx.Err()
			}
		}}
		for i := 0; i < 16; i++ {
			socket := h.dial(t)
			defer func() { _ = socket.CloseNow() }()
		}
		owner := h.dial(t)
		defer func() { _ = owner.CloseNow() }()
		auth(t, h, owner, nil)
		h.handler.mu.Lock()
		slots := h.handler.servers[h.serverID]
		h.handler.mu.Unlock()
		if slots != 1 {
			t.Fatal("pre-auth sockets occupied server slots", slots)
		}
	})
}

// Beyond a limit for connections without a token the oldest one makes room: the
// ninth of an address (IPv6: /64) ends one of that address, the 33rd of its
// network one of the network, the 257th of the node any. No other one ends.
//
// Task: TASK-0530 (S-08, S-09)
func TestPreAuthLimitsEndTheOldest(t *testing.T) {
	v6 := func(address string) string {
		key, err := limitKey(netip.MustParseAddr(address))
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	for name, tc := range map[string]struct {
		most  int
		of    func(i int) string // the address of connection i
		other string             // of an older connection, which stays
	}{
		"an address":      {8, func(int) string { return "192.0.2.1" }, "192.0.2.2"},
		"an IPv6 address": {8, func(i int) string { return v6(fmt.Sprintf("2001:db8::%x", i)) }, v6("2001:db8:0:1::1")},
		"a network":       {32, func(i int) string { return fmt.Sprintf("192.0.2.%d", i) }, "192.0.3.1"},
		"an IPv6 network": {32, func(i int) string { return v6(fmt.Sprintf("2001:db8:1:%x::1", i)) }, v6("2001:db8:2::1")},
		"the node":        {256, func(i int) string { return fmt.Sprintf("198.51.%d.1", i) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newSocketHarness(t)
			defer h.close()
			var ended []int
			enter := func(i int, ip string) func() {
				_, release := h.handler.acquire(ip, h.serverID, func() { ended = append(ended, i) })
				return release
			}
			var release []func()
			if tc.other != "" {
				release = append(release, enter(-1, tc.other))
			}
			for i := range tc.most {
				release = append(release, enter(i, tc.of(i)))
			}
			if len(ended) != 0 {
				t.Fatalf("ended %v within the limit", ended)
			}
			for i := tc.most; i < tc.most+2; i++ {
				release = append(release, enter(i, tc.of(i%256)))
			}
			if !slices.Equal(ended, []int{0, 1}) {
				t.Errorf("ended %v, want the first two", ended)
			}
			if c := h.handler; c.preTotal != len(release)-2 {
				t.Errorf("%d connections count, want %d", c.preTotal, len(release)-2)
			}
			for _, r := range release {
				r()
			}
			if c := h.handler; len(c.pre)+len(c.blocks)+c.preTotal+c.oldest.Len() != 0 {
				t.Errorf("places left over: %v %v %d %d", c.pre, c.blocks, c.preTotal, c.oldest.Len())
			}
		})
	}
}

func TestOwnerAuthenticatesWhileGlobalPreAuthCapIsSaturated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		next := 0
		h.httpClient.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			client, server := net.Pipe()
			ip := net.IP{198, 18, byte((next / 8) & 255), byte((next%8 + 1) & 255)}
			next++
			select {
			case h.listener.connections <- addressedConn{Conn: server, remote: ip}:
				return client, nil
			case <-ctx.Done():
				_ = client.Close()
				_ = server.Close()
				return nil, ctx.Err()
			}
		}}
		var first *websocket.Conn
		for range 256 {
			socket := h.dial(t)
			if first == nil {
				first = socket
			}
			defer func() { _ = socket.CloseNow() }()
		}
		owner := h.dial(t)
		defer func() { _ = owner.CloseNow() }()
		auth(t, h, owner, nil)
		_, _, err := first.Read(context.Background())
		if websocket.CloseStatus(err) != 4408 {
			t.Fatal("oldest pre-auth socket was not evicted", err)
		}
		synctest.Wait()
		h.handler.mu.Lock()
		defer h.handler.mu.Unlock()
		if h.handler.preTotal != 255 || h.handler.servers[h.serverID] != 1 {
			t.Fatal("slot accounting after eviction/authentication", h.handler.preTotal)
		}
	})
}

func TestConsoleCommandBudgetIsPerConnectionAndRefills(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		c := h.dial(t)
		defer func() { _ = c.CloseNow() }()
		auth(t, h, c, []string{tokens.PermConsoleCommand})
		for range 8 {
			send(t, c, ws.ClientCommand{Line: "hello"})
			if _, ok := read(t, c).(ws.ServerOutput); !ok {
				t.Fatal("command within burst was rejected")
			}
		}
		send(t, c, ws.ClientCommand{Line: "over budget"})
		if message, ok := read(t, c).(ws.ServerError); !ok || message.Code != ws.ServerErrorCodeRateLimited {
			t.Fatal("connection command budget was not enforced", message)
		}
		synctest.Sleep(200 * time.Millisecond)
		send(t, c, ws.ClientCommand{Line: "refilled"})
		if _, ok := read(t, c).(ws.ServerOutput); !ok {
			t.Fatal("connection command budget did not refill")
		}
	})
}
