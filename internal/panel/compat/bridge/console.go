package bridge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/coder/websocket"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

const (
	// The permission is asked for again within watchInterval and watchTimeout
	// after it ended, as core.Watch does with the key.
	watchInterval = 2500 * time.Millisecond
	watchTimeout  = 2 * time.Second
	watchFailures = 4 // in a row without an answer before the connection ends

	redialPause   = time.Second
	renewBefore   = time.Minute // before the end of the console token
	actionTimeout = 20 * time.Second
	actionQueue   = commandBurst
)

// errFull refuses a connection beyond the limits of D29.
var errFull = errors.New("compat: too many consoles")

// console is the open console of a server on its node with the key that opened
// it.
type console struct {
	bridge   *Bridge
	key      auth.APIKey
	subject  authz.Subject
	client   auth.Client
	serverID string
	node     *websocket.Conn
	renewAt  time.Time // only watch uses it

	// ctx ends with the key, the permission, the node or the session; its
	// cause says which.
	ctx     context.Context //nolint:containedctx // the life of the connection, not a request
	stop    context.CancelCauseFunc
	release []func()

	messages chan ws.ServerMessage
	seen     chan servers.Server // the last answer of watch
	actions  chan action
	answers  chan result
	worked   chan struct{} // closed when work has ended

	// Once it is open only the session uses these.
	server servers.Server
	state  ws.ServerStatusState
	sample ws.ServerStats
	logs   backlog
}

// action is a message of the client that needs the native services.
type action struct{ event, arg string }

// result is the answer to an action; text says why it was refused.
type result struct{ event, text string }

// open opens the console of a server for a key: within the limits, if the key
// may read it now. It returns when the node has sent its backlog.
func (b *Bridge) open(ctx context.Context, key auth.APIKey, serverID string, client auth.Client) (_ *console, err error) {
	leave, ok := b.sockets.enter(key.ID, key.User.ID, serverID)
	if !ok {
		return nil, errFull
	}
	c := &console{
		bridge: b, key: key, client: client, serverID: serverID, state: ws.ServerStatusStateOffline,
		subject:  authz.NewKeySubject(key.User.ID, key.ID, authz.AccountKey, key.Scopes, key.User.RootAdmin),
		messages: make(chan ws.ServerMessage), seen: make(chan servers.Server, 1),
		actions: make(chan action, actionQueue), answers: make(chan result), worked: make(chan struct{}),
		release: []func(){leave},
	}
	// ctx has the deadline of the opening, the connection has none.
	held, release := b.watch.Hold(context.WithoutCancel(ctx), key)
	c.release = append(c.release, release)
	c.ctx, c.stop = context.WithCancelCause(held)
	opened := false
	defer func() {
		if opened {
			return
		}
		// Also after a panic, which the HTTP server recovers.
		if cause := context.Cause(c.ctx); cause != nil {
			err = cause
		}
		c.free()
	}()
	dial, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(c.ctx, func() { cancel(context.Cause(c.ctx)) })()

	if err := c.connect(c.as(dial)); err != nil {
		return nil, err
	}
	go c.receive()
	go c.watch()
	go c.work()
	opened = true
	return c, nil
}

// as is ctx with the key as the caller, as the API has it for a request, but
// without the grants that the request cached: those are of its start.
func (c *console) as(ctx context.Context) context.Context {
	ctx = auth.WithAPIKey(authz.WithoutGrantCache(ctx), c.key)
	ctx = authz.WithSubject(ctx, c.subject)
	return authz.WithClient(ctx, authz.Client{IP: c.client.IP, UserAgent: c.client.UserAgent})
}

// connect dials the node and reads until the backlog is there. The node
// answers one message after the other and sends the backlog as part of its
// answer to the first token: the answer to a second one marks the end.
func (c *console) connect(ctx context.Context) error {
	b := c.bridge
	server, err := b.access(ctx, c.subject, c.serverID)
	if err != nil {
		return err
	}
	c.server = server
	leave, ok := b.sockets.enterNode(c.key.User.ID, server.NodeID)
	if !ok {
		return errFull
	}
	c.release = append(c.release, leave)
	token, err := b.Servers.IssueConsoleToken(ctx, c.subject, server.ID)
	if problem.CodeOf(err) == apierrors.NotFound {
		return errRevoked
	}
	if err != nil {
		return err
	}
	origin, err := b.origin(ctx)
	if err != nil {
		return err
	}
	known, err := c.dial(ctx, origin)
	if err != nil {
		return err
	}
	defer known()
	c.renewAt = token.ExpiresAt.Add(-renewBefore)
	for range 2 {
		if err := c.authenticate(ctx, token); err != nil {
			return err
		}
	}
	for accepted := 0; accepted < 2; {
		m, err := c.read(ctx)
		if err != nil {
			return err
		}
		switch m := m.(type) {
		case ws.ServerAuthOK:
			known()
			accepted++
		case ws.ServerError:
			if m.Code == ws.ServerErrorCodeRateLimited { // the consoles of the user or of the server
				return errFull
			}
		case ws.ServerStatus:
			c.state = m.State
		case ws.ServerStats:
			c.sample = m
		case ws.ServerOutput:
			c.logs.add(m.Lines...)
		}
	}
	return nil
}

// dial connects to the node. One with an older daemon refuses a connection
// while it has too many from the address of the panel, or from the network
// around it: nothing that the client did, so the bridge tries again until the
// time to open is over. A wait for a slot of the key or of the user that was in
// vain is final: what they do themselves is in the way. known gives back the
// place among the handshakes of the node; the pause between two tries keeps
// none.
func (c *console) dial(ctx context.Context, origin string) (known func(), err error) {
	var refused error // the last refusal of the node
	for {
		known, err = c.handshake(ctx, origin)
		var refusal *datapath.Refusal
		switch {
		case errors.As(err, &refusal):
			refused = err
		case err != nil && ctx.Err() != nil && refused != nil: // the time was over during another try
			return nil, refused
		default:
			return known, err
		}
		pause := time.NewTimer(redialPause)
		select {
		case <-pause.C:
		case <-ctx.Done():
			pause.Stop()
			return nil, refused
		}
	}
}

// handshake tries once to connect to the node, when it is the turn of the user.
func (c *console) handshake(ctx context.Context, origin string) (known func(), err error) {
	known, err = c.bridge.handshakes.take(ctx, c.subject.UserID, c.server.NodeID)
	if err != nil {
		return nil, err
	}
	defer func() {
		if c.node == nil {
			known()
		}
	}()
	c.node, err = c.bridge.Nodes.Console(ctx, c.subject, c.server.NodeID, c.server.ID, origin)
	return known, err
}

func (c *console) authenticate(ctx context.Context, token servers.ConsoleToken) error {
	data, err := ws.EncodeClientMessage(ws.ClientAuth{Token: token.Token.Reveal()})
	if err != nil {
		return errors.New("compat: a console token does not fit the protocol") // err could name it
	}
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return c.node.Write(ctx, websocket.MessageText, data)
}

// read returns the next message of the node, or nil for one of a type that
// this panel does not know. A console that the node ended because of a
// revocation is errRevoked.
func (c *console) read(ctx context.Context) (ws.ServerMessage, error) {
	_, in, err := c.node.Reader(ctx)
	if err != nil {
		return nil, fmt.Errorf("compat: console of a node: %w", err)
	}
	m, err := decodeMessage(in)
	// The next message comes after the end of this one, wherever that is.
	if _, err := io.Copy(io.Discard, in); err != nil {
		return nil, fmt.Errorf("compat: console of a node: %w", err)
	}
	if err != nil {
		c.bridge.Logger.LogAttrs(ctx, slog.LevelDebug, "compat console: a message of the node was passed over", slog.String("error", err.Error()))
		return nil, nil //nolint:nilnil // no message and no fault
	}
	if e, ok := m.(ws.ServerError); ok && e.Code == ws.ServerErrorCodeSessionRevoked {
		return nil, errRevoked
	}
	return m, nil
}

// receive hands the messages of the node to the session, one at a time: with a
// client that reads slowly the node waits, and nothing piles up here.
func (c *console) receive() {
	for {
		m, err := c.read(c.ctx)
		if err != nil {
			c.stop(err)
			return
		}
		if m == nil {
			continue
		}
		select {
		case c.messages <- m:
		case <-c.ctx.Done():
			return
		}
	}
}

// watch ends the console soon after its user may not read it any more (S-03),
// keeps the connection to the node authenticated and alive, and tells the
// session what it learned about the server.
func (c *console) watch() {
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	failures := 0
	for round := 1; ; round++ {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
		}
		ctx, cancel := context.WithTimeout(c.as(c.ctx), watchTimeout)
		server, err := c.bridge.access(ctx, c.subject, c.serverID)
		cancel()
		switch {
		case err == nil:
			failures = 0
			select {
			case <-c.seen: // the session has not taken the one before
			default:
			}
			c.seen <- server
		case errors.Is(err, errRevoked):
			c.stop(err)
			return
		default:
			if failures++; failures >= watchFailures {
				c.bridge.Logger.LogAttrs(c.ctx, slog.LevelError, "compat console ended: its permission cannot be checked", slog.String("error", err.Error()))
				c.stop(errRevoked)
				return
			}
			continue
		}
		if c.bridge.remaining(c.renewAt) <= 0 {
			c.renew()
		}
		if round%int(pingInterval/watchInterval) == 0 {
			go c.ping()
		}
	}
}

// renew sends the node a new console token. Without one the node ends the
// connection when the old one does; until then every round tries again.
func (c *console) renew() {
	ctx, cancel := context.WithTimeout(c.as(c.ctx), watchTimeout)
	defer cancel()
	token, err := c.bridge.Servers.IssueConsoleToken(ctx, c.subject, c.serverID)
	if err == nil {
		err = c.authenticate(ctx, token)
	}
	if err != nil {
		c.bridge.Logger.LogAttrs(c.ctx, slog.LevelWarn, "compat console: no new console token", slog.String("error", err.Error()))
		return
	}
	c.renewAt = token.ExpiresAt.Add(-renewBefore)
}

func (c *console) ping() {
	ctx, cancel := context.WithTimeout(c.ctx, pingInterval)
	defer cancel()
	if err := c.node.Ping(ctx); err != nil {
		c.stop(fmt.Errorf("compat: a node does not answer: %w", err))
	}
}

// do queues an action. ok is false when the client is ahead of the native
// services. An argument that is too long for every action does not wait in
// memory: without one the native service refuses the action just the same.
func (c *console) do(a action) (ok bool) {
	if len(a.arg) > maxArgument {
		a.arg = ""
	}
	select {
	case c.actions <- a:
		return true
	default:
		return false
	}
}

// work carries out the actions of the client in their order.
func (c *console) work() {
	defer close(c.worked)
	for a := range c.actions {
		r := result{event: a.event}
		if err := c.perform(a); err != nil {
			r.text = c.refusal(a, err)
		}
		if c.ctx.Err() != nil {
			return
		}
		select {
		case c.answers <- r:
		case <-c.ctx.Done():
			return
		}
	}
}

// perform checks the key and carries out one action with the grants of now.
func (c *console) perform(a action) error {
	ctx, cancel := context.WithTimeout(c.as(c.ctx), actionTimeout)
	defer cancel()
	// The key first: the subject holds the root flag of the time when the
	// console was opened.
	if err := c.bridge.CheckKey(ctx, c.key); err != nil {
		if problem.CodeOf(err) != apierrors.Internal {
			c.stop(errRevoked)
		}
		return err
	}
	if c.bridge.Maintenance() && (a.event == eventCommand || a.event == eventPower) {
		return core.Updating()
	}
	var err error
	switch a.event {
	case eventCommand:
		err = c.bridge.Servers.SendConsole(ctx, c.subject, c.serverID, a.arg, nil)
	case eventPower:
		_, err = c.bridge.Servers.Power(ctx, c.subject, c.serverID, a.arg)
	default: // reads what the bridge has
		if _, err = c.bridge.access(ctx, c.subject, c.serverID); errors.Is(err, errRevoked) {
			c.stop(err)
		}
	}
	return err
}

// routes are the routes that do the same as an event; their texts explain a
// refusal.
var routes = map[string]string{eventCommand: "C22", eventPower: "C23"}

// refusal is the text of a refused action. The log gets the cause of a fault,
// never the line, which can hold a password.
func (c *console) refusal(a action, err error) string {
	if problem.CodeOf(err) == apierrors.Internal && c.ctx.Err() == nil {
		c.bridge.Logger.LogAttrs(c.ctx, slog.LevelError, "compat console: an action failed",
			slog.String("event", a.event), slog.String("server_id", c.serverID), slog.String("error", err.Error()))
	}
	return textOf(dialectOf(c.key), routes[a.event], err)
}

// textOf is an error in the words of the other panel.
func textOf(d compat.Dialect, route string, err error) string {
	answer, fault := compat.AnswerTo(d, problem.CodeOf(err), "", route, compat.ErrorValues{})
	if fault != nil {
		return "The console is not available."
	}
	return answer.Detail
}

func dialectOf(key auth.APIKey) compat.Dialect {
	if key.Format == auth.FormatPelican {
		return compat.Pelican
	}
	return compat.Pterodactyl
}

// close ends the console. The actions that the client has sent are still
// carried out, unless its access ended.
func (c *console) close() {
	close(c.actions)
	timeout := time.NewTimer(drainTimeout)
	defer timeout.Stop()
	for waiting := true; waiting; {
		select {
		case <-c.answers:
		case <-c.worked:
			waiting = false
		case <-timeout.C:
			waiting = false
		}
	}
	c.free()
}

// free gives back what the console holds.
func (c *console) free() {
	c.stop(context.Canceled)
	if c.node != nil {
		_ = c.node.CloseNow()
	}
	for _, release := range c.release {
		release()
	}
}

// The channels of a console, for a session that may have none yet.

func (c *console) ended() error {
	if c == nil {
		return nil
	}
	return context.Cause(c.ctx)
}

func (c *console) done() <-chan struct{} {
	if c == nil {
		return nil
	}
	return c.ctx.Done()
}

func (c *console) events() <-chan ws.ServerMessage {
	if c == nil {
		return nil
	}
	return c.messages
}

func (c *console) views() <-chan servers.Server {
	if c == nil {
		return nil
	}
	return c.seen
}

func (c *console) results() <-chan result {
	if c == nil {
		return nil
	}
	return c.answers
}
