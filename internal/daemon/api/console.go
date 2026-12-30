// Package api exposes only the browser data path, never inbound control RPCs.
package api

import (
	"container/list"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/install"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/connlimit"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

type ConsoleBackend interface {
	Pipeline(string) (*console.Pipeline, bool)
	Input(context.Context, string, string) error
}

// consoleEvents is how many activity events of a socket can wait for the disk
// before the socket waits, too: twice the commands it takes at once.
const consoleEvents = 16

type Console struct {
	Verifier *tokens.DataPathVerifier
	Backend  ConsoleBackend
	Origin   string
	Origins  *OriginSet
	// Authority closes console sessions on revocation (SPEC-0003 § 6.5,
	// error session_revoked, close 4401). The console keeps the M1 behavior
	// otherwise: it is not refused when the state is not fresh (D27 (4)).
	// Nil keeps M1 behavior entirely.
	Authority Authorizer
	// Activity records each accepted command line as
	// server:console.command with its length only (SPEC-0008 D9, D39).
	// Nil records nothing.
	Activity *activity.Recorder
	// Logger is the default logger if nil.
	Logger *slog.Logger
	// InstallLogDir and Installs serve the install stream (SPEC-0014 D60).
	InstallLogDir  string
	Installs       *install.Stream
	Now            func() time.Time
	mu             sync.Mutex
	pre, blocks    map[string]int // without a token, by address and by its network
	users, servers map[string]int // with one
	oldest         list.List
	preTotal       int
}

// The limits of the consoles of a node (S-08). An address counts only until
// the token is there, then the user of the token does: the panel opens the
// consoles of all its users from one address (SPEC-0016 D28), and none of them
// may take the places of the others (S-09).
//
// One more connection without a token than an address, its network or the node
// has places for ends the oldest one there, and is not refused itself: a game
// server on the host of the panel has the same address, and would otherwise
// keep the panel out with connections that it leaves open. To do that it now
// has to open them faster than a client shows its token.
const (
	consolesPerAddress = 8 // without a token
	consolesPerBlock   = 32
	consolesWaiting    = 256
	consolesPerUser    = 32 // with one
	consolesPerServer  = 16
)

func NewConsole(verifier *tokens.DataPathVerifier, backend ConsoleBackend, origin string) *Console {
	return &Console{Verifier: verifier, Backend: backend, Origin: origin, Now: time.Now, pre: map[string]int{}, blocks: map[string]int{}, users: map[string]int{}, servers: map[string]int{}}
}

func (c *Console) logger() *slog.Logger {
	if c.Logger == nil {
		return slog.Default()
	}
	return c.Logger
}

func (c *Console) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /api/servers/{server_id}/console", c)
	return mux
}

type consoleSlot struct {
	ip, block, server       string
	user                    string // of the token
	authenticated, released bool
	element                 *list.Element
	evict                   func()
}

func addressBlock(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		if prefix, e := netip.ParsePrefix(ip); e == nil {
			addr = prefix.Addr()
		} else {
			return ip
		}
	}
	addr = addr.Unmap()
	bits := 24
	if addr.Is6() {
		bits = 48
	}
	return netip.PrefixFrom(addr, bits).Masked().String()
}

func (c *Console) removePre(slot *consoleSlot) {
	decrement(c.pre, slot.ip)
	decrement(c.blocks, slot.block)
	c.preTotal--
	c.oldest.Remove(slot.element)
	slot.element = nil
}
func (c *Console) releaseSlot(slot *consoleSlot) {
	if slot.released {
		return
	}
	slot.released = true
	if slot.authenticated {
		decrement(c.users, slot.user)
		decrement(c.servers, slot.server)
	} else {
		c.removePre(slot)
	}
}

// makeRoom ends the oldest connection without a token that matches.
func (c *Console) makeRoom(matches func(*consoleSlot) bool) {
	for e := c.oldest.Front(); e != nil; e = e.Next() {
		if victim := e.Value.(*consoleSlot); matches(victim) {
			c.releaseSlot(victim)
			if victim.evict != nil {
				victim.evict()
			}
			return
		}
	}
}

// acquire takes a place for a connection without a token, if need be the one of
// an older connection. authed moves it to the user of a token that was checked;
// it is false when the user or the server has no place left.
func (c *Console) acquire(ip, server string, evict ...func()) (authed func(user string) bool, release func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	block := addressBlock(ip)
	switch { // one connection less of an address is also one less of its network
	case c.pre[ip] >= consolesPerAddress:
		c.makeRoom(func(s *consoleSlot) bool { return s.ip == ip })
	case c.blocks[block] >= consolesPerBlock:
		c.makeRoom(func(s *consoleSlot) bool { return s.block == block })
	case c.preTotal >= consolesWaiting:
		c.makeRoom(func(*consoleSlot) bool { return true })
	}
	slot := &consoleSlot{ip: ip, block: block, server: server}
	if len(evict) > 0 {
		slot.evict = evict[0]
	}
	slot.element = c.oldest.PushBack(slot)
	c.pre[ip]++
	c.blocks[block]++
	c.preTotal++
	authed = func(user string) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if slot.released {
			return false
		}
		if slot.authenticated && slot.user == user {
			return true
		}
		if c.users[user] >= consolesPerUser || (!slot.authenticated && c.servers[server] >= consolesPerServer) {
			return false
		}
		if slot.authenticated {
			decrement(c.users, slot.user)
		} else {
			c.removePre(slot)
			slot.authenticated = true
			c.servers[server]++
		}
		slot.user = user
		c.users[user]++
		return true
	}
	release = func() { c.mu.Lock(); defer c.mu.Unlock(); c.releaseSlot(slot) }
	return authed, release
}
func decrement(m map[string]int, key string) {
	m[key]--
	if m[key] == 0 {
		delete(m, key)
	}
}

func (c *Console) ServeHTTP(w http.ResponseWriter, r *http.Request) { c.serve(w, r, false) }

// InstallStream is the install output WebSocket of SPEC-0014 D60
// (GET /api/servers/{server_id}/install/stream): the console's transport,
// Origin rule, auth message, limits and revocation, with scope exactly
// install.read and only install_state and install_output.
func (c *Console) InstallStream() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { c.serve(w, r, true) })
}

func (c *Console) serve(w http.ResponseWriter, r *http.Request, installMode bool) {
	if !allowedOrigin(c.Origins, c.Origin, r.Header.Get("Origin")) {
		http.Error(w, "cross_origin_rejected", http.StatusForbidden)
		return
	}
	id := r.PathValue("server_id")
	if !ids.Valid(ids.Server, id) {
		http.Error(w, "not_found", http.StatusNotFound)
		return
	}
	ip, err := limitKey(requestOrigin(r).Client)
	if err != nil {
		http.Error(w, "bad_request", http.StatusBadRequest)
		return
	}
	evicted := make(chan struct{})
	authed, release := c.acquire(ip, id, func() {
		// Whatever the console waits for now, the answer to a close frame
		// included, nobody counts it any more: so the listener may close it.
		connlimit.LetGo(r.Context())
		close(evicted)
	})
	defer release()
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{originPattern.Replace(r.Header.Get("Origin"))}, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(16 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	// The activity of accepted commands is stored in order, next to the loop
	// below: a slow disk must not stop the console (TASK-0686). No event is
	// lost; the handler ends after the last one is stored.
	events, stored := make(chan func(), consoleEvents), make(chan struct{})
	go func() {
		defer close(stored)
		for record := range events {
			record()
		}
	}()
	defer func() { close(events); <-stored }()
	incoming := make(chan received, 1)
	var wg sync.WaitGroup
	wg.Add(2)
	defer func() { cancel(); _ = conn.CloseNow(); wg.Wait() }()
	go func() {
		defer wg.Done()
		for {
			typ, b, err := conn.Read(ctx)
			select {
			case incoming <- received{typ: typ, data: b, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				pingCtx, stop := context.WithTimeout(ctx, 30*time.Second)
				err := conn.Ping(pingCtx)
				stop()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	authTimer := time.NewTimer(5 * time.Second)
	defer authTimer.Stop()
	var expiration *time.Timer
	defer func() {
		if expiration != nil {
			expiration.Stop()
		}
	}()
	var expiry <-chan time.Time
	var claims tokens.DataPathClaims
	var queue <-chan ws.ServerMessage
	var unsubscribe func()
	defer func() {
		if unsubscribe != nil {
			unsubscribe()
		}
	}()
	revoked := make(chan struct{})
	var revokeOnce sync.Once
	unregister := func() {}
	defer func() { unregister() }()
	bucket := console.NewBucket(10, 20, c.Now())
	commands := console.NewBucket(5, 8, c.Now())
	for {
		select {
		case <-ctx.Done():
			return
		case <-evicted:
			_ = conn.Close(4408, "pre-auth capacity reclaimed")
			return
		case <-authTimer.C:
			_ = conn.Close(4408, "authentication timeout")
			return
		case <-expiry:
			_ = write(ctx, conn, ws.ServerError{Code: ws.ServerErrorCodeTokenExpired, Message: "Token expired."})
			_ = conn.Close(4401, "token expired")
			return
		case <-revoked:
			_ = write(ctx, conn, ws.ServerError{Code: ws.ServerErrorCodeSessionRevoked, Message: "Session revoked."})
			_ = conn.Close(4401, "session revoked")
			return
		case message, open := <-queue:
			if !open {
				_ = conn.Close(websocket.StatusTryAgainLater, "console state overflow; reconnect")
				return
			}
			if err = write(ctx, conn, message); err != nil {
				return
			}
		case recv := <-incoming:
			if recv.err != nil {
				return
			}
			if !bucket.Allow(c.Now()) {
				_ = conn.Close(4429, "message rate exceeded")
				return
			}
			if recv.typ != websocket.MessageText {
				_ = conn.Close(4400, "expected JSON text")
				return
			}
			message, decodeErr := Decode(recv.data)
			if decodeErr != nil {
				var validation *ws.ValidationError
				if errors.As(decodeErr, &validation) && validation.Message == "command" && !claims.ExpiresAt.IsZero() {
					if err = write(ctx, conn, ws.ServerError{Code: ws.ServerErrorCodeValidationFailed, Message: "Invalid command line."}); err != nil {
						return
					}
					continue
				}
				if errors.As(decodeErr, &validation) && validation.Message == "auth" {
					_ = conn.Close(4401, "invalid token")
					return
				}
				_ = conn.Close(4400, "malformed message")
				return
			}
			switch m := message.(type) {
			case ws.ClientAuth:
				credential := secret.New(m.Token)
				scope := tokens.ScopeConsole
				if installMode {
					scope = tokens.ScopeInstallRead
				}
				verified, verifyErr := c.Verifier.Verify(credential.Reveal(), scope, id)
				if verifyErr != nil {
					code := ws.ServerErrorCodeTokenInvalid
					if errors.Is(verifyErr, tokens.ErrExpired) {
						code = ws.ServerErrorCodeTokenExpired
					}
					_ = write(ctx, conn, ws.ServerError{Code: code, Message: "Authentication failed."})
					_ = conn.Close(4401, "authentication failed")
					return
				}
				if c.Authority != nil {
					session := revocation.Session{UserID: verified.UserID, ServerID: verified.ServerID, AuthVersion: verified.AuthVersion, GrantGeneration: verified.GrantGeneration, IgnoreStale: true,
						Close: func(error) { revokeOnce.Do(func() { close(revoked) }) }}
					previous := unregister
					unregister = c.Authority.Register(session)
					previous()
					if c.Authority.Check(session) != nil {
						_ = write(ctx, conn, ws.ServerError{Code: ws.ServerErrorCodeSessionRevoked, Message: "Session revoked."})
						_ = conn.Close(4401, "session revoked")
						return
					}
				}
				claims = verified
				authTimer.Stop()
				if !authed(verified.UserID) {
					_ = write(ctx, conn, ws.ServerError{Code: ws.ServerErrorCodeRateLimited, Message: "Console connection limit reached."})
					_ = conn.Close(4429, "connection limit")
					return
				}
				connlimit.KeepForUser(r.Context(), verified.UserID)
				if expiration != nil {
					expiration.Stop()
				}
				expiration = time.NewTimer(max(0, verified.ExpiresAt.Add(tokens.DataPathLeeway).Sub(c.Now())))
				expiry = expiration.C
				perms := []ws.ServerAuthOKPermsItem{}
				if !installMode && claims.HasPerm(tokens.PermConsoleCommand) {
					perms = append(perms, ws.ServerAuthOKPermsItemConsoleCommand)
				}
				if err = write(ctx, conn, ws.ServerAuthOK{ExpiresAt: claims.ExpiresAt.Format(time.RFC3339), Perms: perms}); err != nil {
					return
				}
				if unsubscribe == nil && installMode {
					initial, live, closeSubscription, subErr := c.installSubscribe(ctx, id)
					if subErr != nil {
						_ = write(ctx, conn, ws.ServerError{Code: ws.ServerErrorCodeInternal, Message: "Install log unavailable."})
						_ = conn.Close(1011, "install log unavailable")
						return
					}
					unsubscribe, queue = closeSubscription, live
					for _, message := range initial {
						if err = write(ctx, conn, message); err != nil {
							return
						}
					}
				}
				if unsubscribe == nil {
					pipeline, exists := c.Backend.Pipeline(id)
					if !exists {
						_ = conn.Close(4410, "server no longer on this node")
						return
					}
					state, backlog, live, closeSubscription := pipeline.Subscribe()
					unsubscribe = closeSubscription
					queue = live
					if err = write(ctx, conn, ws.ServerStatus{State: state}); err != nil {
						return
					}
					// SPEC-0014 D2: the attach state on connect; changes
					// arrive through the live queue.
					if err = write(ctx, conn, pipeline.ConsoleStateMessage()); err != nil {
						return
					}
					for len(backlog) > 0 {
						n := min(256, len(backlog))
						if err = write(ctx, conn, ws.ServerOutput{Lines: backlog[:n]}); err != nil {
							return
						}
						backlog = backlog[n:]
					}
				}
			case ws.ClientCommand:
				if installMode {
					// The install stream takes only auth (D60).
					_ = conn.Close(4400, "unexpected message")
					return
				}
				if claims.ExpiresAt.IsZero() {
					_ = conn.Close(4401, "authentication required")
					return
				}
				if !c.Now().Before(claims.ExpiresAt.Add(tokens.DataPathLeeway)) {
					_ = write(ctx, conn, ws.ServerError{Code: ws.ServerErrorCodeTokenExpired, Message: "Token expired."})
					_ = conn.Close(4401, "token expired")
					return
				}
				code := ""
				var inputErr error
				if !claims.HasPerm(tokens.PermConsoleCommand) {
					code = "forbidden"
				} else if !commands.Allow(c.Now()) {
					code = "rate_limited"
				} else {
					commandCtx, stop := context.WithTimeout(ctx, 2*time.Second)
					inputErr = c.Backend.Input(commandCtx, id, m.Line)
					stop()
					if inputErr != nil {
						code = runtime.Code(inputErr)
					} else {
						at, user, length := c.Now(), claims.UserID, len(m.Line)
						events <- func() { c.Activity.ConsoleCommand(ctx, at, id, user, eventIP(r), length) }
					}
				}
				if code != "" {
					if !ws.ServerErrorCode(code).Valid() {
						code = "internal"
					}
					if code == "internal" { // never with the line: it can hold a password
						c.logger().Warn("console command failed", "server_id", id, "error", inputErr)
					}
					if err = write(ctx, conn, ws.ServerError{Code: ws.ServerErrorCode(code), Message: "Command rejected."}); err != nil {
						return
					}
				}
			}
		}
	}
}

type received struct {
	typ  websocket.MessageType
	data []byte
	err  error
}

// Decode is bounded independently of the WebSocket transport for fuzzing.
func Decode(data []byte) (ws.ClientMessage, error) {
	if len(data) > 16<<10 {
		return nil, ws.ErrMalformed
	}
	return ws.DecodeClientMessage(data)
}

func write(ctx context.Context, conn *websocket.Conn, message ws.ServerMessage) error {
	b, err := ws.EncodeServerMessage(message)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, b)
}
