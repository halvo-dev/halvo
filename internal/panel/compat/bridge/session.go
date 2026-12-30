package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/coder/websocket"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/connlimit"
	"github.com/halvo/halvo/internal/shared/secret"
)

const (
	ticketTimeout  = 10 * time.Second // for the first ticket of a connection
	maxBadTickets  = 5
	openTimeout    = 15 * time.Second // until the node has sent its backlog
	writeTimeout   = 10 * time.Second // of a slow reader
	pingInterval   = 30 * time.Second
	expiringBefore = time.Minute // the client is told so long before the end
	expiredGrace   = time.Minute // for a new ticket after the end
	drainTimeout   = 20 * time.Second

	// cutRevoked is how long the client may take to read that its access
	// ended. With the 4.5 s until that is noticed it stays within the five
	// seconds of S-03, also for a client that reads nothing.
	cutRevoked = 400 * time.Millisecond
	cutOther   = 5 * time.Second
)

// phase is where a connection is in the life of its ticket.
type phase int

const (
	phaseWaiting  phase = iota // no ticket yet
	phaseOpen                  // events flow
	phaseExpiring              // events flow, the client was told to renew
	phaseExpired               // nothing flows until there is a new ticket
)

// session is one connection of a client. Only run touches its fields and
// writes to the client; the other goroutines send it what they have.
type session struct {
	*Bridge
	conn   *websocket.Conn
	server string // native ID, from the path
	client auth.Client
	visit  *visit

	ctx context.Context //nolint:containedctx // the life of the connection, not a request
	cut context.CancelFunc

	incoming chan received
	closing  chan struct{} // closed once run reads no more messages

	phase      phase
	until      time.Time // the end of the ticket
	timer      *time.Timer
	badTickets int
	frames     bucket
	commands   bucket
	console    *console // nil without a ticket
}

type received struct {
	kind websocket.MessageType
	data []byte
	err  error
}

func newSession(ctx context.Context, b *Bridge, conn *websocket.Conn, server string, client auth.Client, v *visit) *session {
	ctx, cut := context.WithCancel(ctx)
	now := b.Clock.Now()
	return &session{
		Bridge: b, conn: conn, server: server, client: client, visit: v, ctx: ctx, cut: cut,
		incoming: make(chan received), closing: make(chan struct{}), timer: time.NewTimer(ticketTimeout),
		frames: newBucket(frameRate, frameBurst, now), commands: newBucket(commandRate, commandBurst, now),
	}
}

// run serves the connection until it ends.
func (s *session) run() {
	defer s.cut()
	defer s.timer.Stop()
	defer func() { // also after a panic, which the HTTP server recovers
		_ = s.conn.CloseNow()
		if s.console != nil {
			s.console.close()
		}
	}()
	go s.receive()
	go s.ping()
	s.end(s.loop())
}

// ending is the end of a connection that the bridge decided.
type ending struct {
	code   websocket.StatusCode
	reason string
}

func (e ending) Error() string { return "compat: console closed: " + e.reason }

// errGone is a client that closed the connection or cannot be reached.
var errGone = errors.New("compat: the client is gone")

// end closes the connection. The client has cutOther to answer the close, or
// what is left of cutRevoked.
func (s *session) end(err error) {
	var e ending
	if !errors.As(err, &e) {
		_ = s.conn.CloseNow()
		return
	}
	late := time.AfterFunc(cutOther, s.cut)
	defer late.Stop()
	_ = s.conn.Close(e.code, e.reason)
}

// receive hands the messages of the client to the loop, one at a time. It reads
// on while the connection closes: that sees the answer to the close, and the
// end of s.ctx then ends the connection at once.
func (s *session) receive() {
	for {
		kind, data, err := s.conn.Read(s.ctx)
		select {
		case s.incoming <- received{kind, data, err}:
		case <-s.closing:
		}
		if err != nil {
			return
		}
	}
}

// ping ends a connection whose other side is gone without a word.
func (s *session) ping() {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
		ctx, cancel := context.WithTimeout(s.ctx, pingInterval)
		err := s.conn.Ping(ctx)
		cancel()
		if err != nil {
			s.cut()
			return
		}
	}
}

// loop handles what comes until there is a reason to end the connection.
func (s *session) loop() error {
	defer close(s.closing)
	for {
		// What the console still has is not for a client that lost its access.
		if err := s.console.ended(); err != nil {
			return s.lost(err)
		}
		var err error
		select {
		case <-s.ctx.Done():
			return errGone
		case <-s.visit.evicted:
			return ending{websocket.StatusTryAgainLater, "too many connections without a ticket"}
		case <-s.timer.C:
			err = s.due()
		case <-s.console.done():
			continue
		case in := <-s.incoming:
			err = s.message(in)
		case m := <-s.console.events():
			err = s.event(m)
		case server := <-s.console.views():
			err = s.changed(server)
		case result := <-s.console.results():
			err = s.finished(result)
		}
		if err != nil {
			return err
		}
	}
}

// lost ends a connection whose console ended.
func (s *session) lost(cause error) error {
	if errors.Is(cause, errRevoked) || errors.Is(cause, core.ErrKeyEnded) {
		if err := s.send(eventJWTError, argRevoked); err != nil {
			return err
		}
		return ending{websocket.StatusPolicyViolation, argRevoked}
	}
	if err := s.send(eventDaemonError, "The connection to the node was lost."); err != nil {
		return err
	}
	return ending{websocket.StatusTryAgainLater, "the connection to the node was lost"}
}

// due is the next step in the life of the ticket.
func (s *session) due() error {
	switch s.phase {
	case phaseOpen:
		s.phase = phaseExpiring
		s.timer.Reset(s.remaining(s.until))
		return s.send(eventExpiring)
	case phaseExpiring:
		s.phase = phaseExpired
		s.timer.Reset(expiredGrace)
		return s.send(eventExpired)
	case phaseExpired:
		return ending{websocket.StatusPolicyViolation, "the ticket expired"}
	default:
		return ending{websocket.StatusPolicyViolation, "no ticket"}
	}
}

// extend starts the life of a ticket.
func (s *session) extend(until time.Time) {
	s.phase, s.until = phaseOpen, until
	s.timer.Reset(s.remaining(until.Add(-expiringBefore)))
}

// flows reports whether the ticket lets events through.
func (s *session) flows() bool { return s.phase == phaseOpen || s.phase == phaseExpiring }

// message handles one message of the client.
func (s *session) message(in received) error {
	now := s.Clock.Now()
	switch {
	case in.err != nil:
		return errGone // a frame beyond maxFrame has closed the connection with 1009
	case !s.frames.allow(now):
		return ending{websocket.StatusPolicyViolation, "too many messages"}
	case in.kind != websocket.MessageText:
		return ending{websocket.StatusUnsupportedData, "expected JSON text"}
	}
	f, ok := decodeFrame(in.data)
	switch {
	case !ok:
		return nil
	case f.Event == eventAuth:
		return s.authenticate(secret.New(f.arg()))
	case s.phase == phaseWaiting:
		return s.send(eventJWTError, argTicket)
	case s.phase == phaseExpired:
		return s.send(eventExpired)
	case !s.commands.allow(now) || !s.console.do(action{f.Event, f.arg()}):
		return s.send(eventDaemonError, "Too many messages. The last one was not carried out.")
	}
	return nil
}

// authenticate opens the console with the first ticket. A later one for the
// same key and server extends the connection (D29). With a ticket the connection
// belongs to the user of the key and stays until it ends (TASK-0738).
func (s *session) authenticate(ticket secret.Secret) error {
	ctx, cancel := context.WithTimeout(s.ctx, openTimeout)
	defer cancel()
	key, until, err := s.redeem(ctx, ticket, s.server, s.client)
	if err == nil && s.console != nil && (key.ID != s.console.key.ID || key.User.ID != s.console.key.User.ID) {
		err = errTicket
	}
	switch {
	case errors.Is(err, errTicket):
		if s.badTickets++; s.badTickets >= maxBadTickets {
			return ending{websocket.StatusPolicyViolation, "too many tickets that open nothing"}
		}
		return s.send(eventJWTError, argTicket)
	case err != nil:
		return s.failed("use a ticket", err)
	}
	s.badTickets = 0
	if !connlimit.KeepForUser(ctx, key.User.ID) {
		return errGone
	}
	if s.console != nil {
		s.extend(until)
		return s.greet()
	}
	s.visit.leave()
	c, err := s.open(ctx, key, s.server, s.client)
	switch {
	case errors.Is(err, errRevoked), errors.Is(err, core.ErrKeyEnded):
		return s.lost(err)
	case errors.Is(err, errFull):
		if err := s.send(eventDaemonError, "Too many consoles are open."); err != nil {
			return err
		}
		return ending{websocket.StatusTryAgainLater, "too many connections"}
	case err != nil:
		if problem.CodeOf(err) == apierrors.Internal {
			s.log("open a console", key.ID, err)
		}
		if err := s.send(eventDaemonError, textOf(dialectOf(key), "", err)); err != nil {
			return err
		}
		return ending{websocket.StatusTryAgainLater, "the console cannot be opened"}
	}
	s.console = c
	// The end of the console ends a write to a client that does not read.
	context.AfterFunc(c.ctx, func() {
		limit := cutOther
		if cause := context.Cause(c.ctx); errors.Is(cause, errRevoked) || errors.Is(cause, core.ErrKeyEnded) {
			limit = cutRevoked
		}
		time.AfterFunc(limit, s.cut)
	})
	s.extend(until)
	return s.greet()
}

// greet tells a client that its ticket was accepted, and the state it may have
// missed.
func (s *session) greet() error {
	if err := s.send(eventAuthSuccess); err != nil {
		return err
	}
	return s.send(eventStatus, string(s.console.state))
}

// failed ends the connection after a fault of the panel.
func (s *session) failed(what string, err error) error {
	s.log(what, "", err)
	return ending{websocket.StatusInternalError, "internal error"}
}

func (s *session) log(what, keyID string, err error) {
	s.Logger.LogAttrs(context.WithoutCancel(s.ctx), slog.LevelWarn, "compat console: cannot "+what,
		slog.String("server_id", s.server), slog.String("key_id", keyID), slog.String("error", err.Error()))
}

// event passes on a message of the node.
func (s *session) event(m ws.ServerMessage) error {
	c := s.console
	switch m := m.(type) {
	case ws.ServerStatus:
		c.state = m.State
		if err := s.forward(eventStatus, string(m.State)); err != nil {
			return err
		}
		return s.stats()
	case ws.ServerOutput:
		c.logs.add(m.Lines...)
		return s.forward(eventConsoleOutput, m.Lines...)
	case ws.ServerStats:
		c.sample = m
		return s.stats()
	case ws.ServerInstallState:
		switch m.State {
		case ws.ServerInstallStateStateRunning:
			return s.forward(eventInstallStarted, "")
		case ws.ServerInstallStateStateSucceeded, ws.ServerInstallStateStateFailed:
			return s.forward(eventInstallCompleted, "")
		}
	case ws.ServerInstallOutput:
		if c.key.User.RootAdmin { // as on the other panels
			return s.forward(eventInstallOutput, m.Lines...)
		}
	case ws.ServerError:
		return s.forward(eventDaemonError, m.Message)
	}
	return nil // nothing the clients know
}

// changed takes the server as the panel knows it now. The node reports an
// install on a connection of its own, for administrators; here its start and
// its end show in the state of the server.
func (s *session) changed(server servers.Server) error {
	before := installing(s.console.server)
	s.console.server = server
	switch now := installing(server); {
	case now && !before:
		return s.forward(eventInstallStarted, "")
	case before && !now:
		return s.forward(eventInstallCompleted, "")
	}
	return nil
}

// forward sends one event per value, while the ticket lets events through.
func (s *session) forward(event string, values ...string) error {
	if !s.flows() {
		return nil
	}
	for _, value := range values {
		var args []string
		if value != "" || event == eventConsoleOutput || event == eventInstallOutput {
			args = []string{value}
		}
		if err := s.send(event, args...); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) stats() error {
	c := s.console
	var uptime, limit int64
	if applied := c.server.Applied; applied != nil && applied.ContainerStartedAt != nil {
		uptime = s.Clock.Now().Sub(*applied.ContainerStartedAt).Milliseconds()
	}
	limit = int64(c.server.Limits.MemoryMiB) << 20
	text, err := json.Marshal(statsOf(c.sample, c.state, limit, uptime))
	if err != nil {
		return s.failed("encode the stats", err)
	}
	return s.forward(eventStats, string(text))
}

// finished answers an action that the native service refused, or one that
// reads what the bridge has.
func (s *session) finished(r result) error {
	switch {
	case r.text != "":
		return s.forward(eventDaemonError, r.text)
	case r.event == eventSendLogs:
		return s.forward(eventConsoleOutput, s.console.logs.lines...)
	case r.event == eventSendStats:
		return s.stats()
	}
	return nil
}

// send writes one event with at most one argument. A client that does not take
// it in time is cut off.
func (s *session) send(event string, args ...string) error {
	ctx, cancel := context.WithTimeout(s.ctx, writeTimeout)
	defer cancel()
	if writeEvent(ctx, s.conn, event, args) != nil {
		return errGone
	}
	return nil
}
