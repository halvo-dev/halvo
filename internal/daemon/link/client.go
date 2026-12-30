// Package link implements the outbound, authenticated NodeLink control channel.
package link

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
	"github.com/halvo/halvo/internal/shared/version"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Resource report bounds (SPEC-0004 § 12, § Limits).
const (
	ReportInterval = 30 * time.Second
	MaxReportBytes = 64 << 10
)

type Backend interface {
	HelloSnapshot(context.Context) (*daemonv1.HelloRequest, error)
	Submit(context.Context, *daemonv1.Command) (*daemonv1.ConnectRequest, error)
	Reports(context.Context) ([]*daemonv1.ConnectRequest, error)
}

type Client struct {
	// Connected runs after authenticated Hello and stream establishment;
	// Disconnected when that session ends (SPEC-0012 D16: the self-update's
	// reconnect heartbeat).
	Connected    func(context.Context)
	Disconnected func()
	safe         *safehttp.Client
	unary        daemonv1connect.NodeLinkClient
	stream       daemonv1connect.NodeLinkClient
	signer       *tokens.NodeAssertionSigner
	state        enroll.State
	Store        *store.Store
	Backend      Backend
	// Jitter is injectable for deterministic reconnect tests.
	Jitter func(time.Duration) time.Duration
	// Logger receives link and command lifecycle records; nil uses slog.Default.
	Logger *slog.Logger
	// UsernsRemap is reported as SystemInfo.userns_remap (SPEC-0002 D29).
	UsernsRemap bool
	// Revocations is the node's revocation state (SPEC-0003 § 6): Hello
	// sends its processed cursor and applies the missed entries before the
	// state counts as fresh. Nil disables revocation handling (M1 tests).
	Revocations *revocation.Authority
	// Sftp is reported as HelloRequest.sftp; nil means SFTP is disabled.
	Sftp *daemonv1.SftpInfo
	// SPEC-0004: System replaces enroll.System with every host fact and the
	// node checks; HelloExtra adds AppliedResources and MigrationStatus;
	// Settings receives the node settings of Hello and GetServer (D48);
	// Report builds one ResourceReport (D15), sent every ReportInterval.
	System        func() *daemonv1.SystemInfo
	HelloExtra    func(context.Context, *daemonv1.HelloRequest) error
	Settings      func(context.Context, *daemonv1.NodeSettings)
	HelloSettings func(context.Context, *daemonv1.NodeSettings) error
	Report        func(context.Context) *daemonv1.ResourceReport
	// DataSPKI returns the SHA-256 of the current data-path certificate's
	// SubjectPublicKeyInfo (SPEC-0011 D40), reported in every Hello; nil or
	// empty without a data-path certificate (never a transfer target). A
	// certificate change calls Reconnect, which sends a new Hello.
	DataSPKI func() []byte
	// NodeRuntime builds the node's NodeRuntimeReport (SPEC-0014 D37,
	// D59), sent after every connect and whenever NodeRuntimeChanged
	// receives; nil sends none (a v1.9 panel refuses the frame).
	NodeRuntime        func(context.Context) *daemonv1.NodeRuntimeReport
	NodeRuntimeChanged <-chan struct{}
	// ServerRuntime returns the ServerRuntimeReport of every known server
	// (all, after every connect) or of the servers changed since the last
	// call, sent whenever ServerRuntimeChanged receives (SPEC-0014 D37);
	// nil sends none (a v1.9 panel refuses the frame).
	ServerRuntime        func(all bool) []*daemonv1.ServerRuntimeReport
	ServerRuntimeChanged <-chan struct{}
	// Operations runs the commands that concern the node and none of its
	// servers (TASK-0581); nil refuses them like any unknown command.
	Operations *NodeOperations

	taken *taken

	contract      atomic.Pointer[string] // see Contract; another pointer in each session
	lastContract  string                 // of the last session; only for session
	sessionMu     sync.Mutex
	cancelSession context.CancelCauseFunc
	lastContact   time.Time // guarded by sessionMu
}

// contact records a successful contact with the panel (Hello or a received
// frame); the offline bound is measured from the last one (D27 (3)).
func (c *Client) contact() {
	c.sessionMu.Lock()
	c.lastContact = time.Now()
	c.sessionMu.Unlock()
}

func (c *Client) lastContactAt() time.Time {
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	return c.lastContact
}

// errReconnect ends a session that Reconnect cancelled.
var errReconnect = errors.New("link: a new Hello is due")

// Reconnect ends the current NodeLink session; Run reconnects with a new
// Hello (a revocation gap older than 60 s, D42; another certificate or
// listener of the data path).
func (c *Client) Reconnect() {
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	if c.cancelSession != nil {
		c.cancelSession(errReconnect)
	}
}

func (c *Client) logger() *slog.Logger {
	if c.Logger == nil {
		return slog.Default()
	}
	return c.Logger
}

// New builds the NodeLink client of an enrolled node. A pinned panel
// certificate (enroll --fingerprint, TASK-0186) is the only trust anchor.
// Without a pin, the panel is verified against the system roots.
func New(state enroll.State, key secret.Secret, dev bool, store *store.Store) (*Client, error) {
	var roots *x509.CertPool
	if state.PanelCertificate != nil {
		roots = enroll.PinnedRoots(state.PanelCertificate)
	}
	safe, err := safehttp.New(safehttp.Config{Authority: state.Panel, Dev: dev, RootCAs: roots})
	if err != nil {
		return nil, err
	}
	signer, err := tokens.NewNodeAssertionSigner(state.NodeID, key)
	if err != nil {
		safe.CloseIdleConnections()
		return nil, err
	}
	options := httpserver.StreamOptions()
	return &Client{safe: safe, signer: signer, state: state, Store: store, taken: &taken{store: store}, unary: daemonv1connect.NewNodeLinkClient(connect.NewClient(connecthttp.NewTransport(safe.Unary(), safe.BaseURL(), options...))), stream: daemonv1connect.NewNodeLinkClient(connect.NewClient(connecthttp.NewTransport(safe.Stream(), safe.BaseURL(), options...))), Jitter: func(d time.Duration) time.Duration {
		var random [8]byte
		_, _ = rand.Read(random[:])
		if d <= 0 {
			return 0
		}
		// The random fraction is bounded before conversion to time.Duration.
		fraction := binary.BigEndian.Uint64(random[:]) & 1023
		return d/2 + (d/2)/1024*time.Duration(fraction)
	}}, nil
}
func (c *Client) Close() { c.safe.CloseIdleConnections() }

func (c *Client) authenticated(ctx context.Context) (context.Context, error) {
	assertion, _, err := c.signer.Sign(time.Now())
	if err != nil {
		return nil, err
	}
	ctx, info := connect.NewClientContext(ctx)
	info.RequestHeader().Set("Authorization", "Bearer "+assertion.Reveal())
	return ctx, nil
}

func (c *Client) GetSpec(ctx context.Context, id string) (*daemonv1.ServerSpec, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	ctx, err := c.authenticated(ctx)
	if err != nil {
		return nil, err
	}
	session := c.contract.Load()
	res, err := c.unary.GetServer(ctx, &daemonv1.GetServerRequest{ServerId: id})
	if err != nil {
		return nil, err
	}
	if res == nil || res.GetServer() == nil || res.GetServer().GetServerId() != id {
		return nil, runtime.Failure("validation_failed")
	}
	if err = c.taken.now(ctx); err != nil {
		return nil, err
	}
	if c.Settings != nil {
		settings := runtime.SupportedNodeSettings(res.GetNodeSettings())
		// GetServer needs no session. The panel answers by the version of the
		// last Hello that it accepted, so the version is only sure when the same
		// session was there before and after.
		if session != nil && session == c.contract.Load() {
			settings = withBlock(settings, *session)
		}
		c.Settings(ctx, settings)
	}
	return res.GetServer(), nil
}

func (c *Client) Run(ctx context.Context) error {
	if c.Backend == nil {
		return errors.New("link: backend is required")
	}
	retry := backoff.New(time.Second, 30*time.Second)
	for {
		started := time.Now()
		err := c.session(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var refused helloRefusal
		refusedHello := errors.As(err, &refused)
		changed := c.pinChanged(err)
		if !refusedHello && !Transient(err) {
			if changed != "" {
				c.logger().Error(changed, "panel", c.state.Panel)
			} else {
				c.logger().Error("panel link failed permanently", "panel", c.state.Panel, "error", errorText(err))
			}
			return err
		}
		if time.Since(started) >= 15*time.Second {
			retry.Reset()
		}
		delay := c.Jitter(retry.Next())
		if changed != "" {
			c.logger().Error(changed, "panel", c.state.Panel, "retry_in", delay.String())
		} else if refusedHello {
			// The panel's verdict on the snapshot, not on this node: the node
			// stays up and retries, so it recovers once the panel accepts the
			// Hello again (TASK-0110 E2E).
			c.logger().Error("panel refused the Hello as invalid; the node stays offline until the panel accepts it", "panel", c.state.Panel, "error", errorText(err), "retry_in", delay.String())
		} else if errors.Is(err, errReconnect) {
			c.logger().Info("panel link reconnects with a new Hello", "panel", c.state.Panel, "retry_in", delay.String())
		} else {
			c.logger().Warn("panel link disconnected", "panel", c.state.Panel, "error", errorText(err), "retry_in", delay.String())
		}
		if !backoff.Wait(ctx, delay) {
			return ctx.Err()
		}
	}
}

// pinChanged describes a panel that presents another certificate than the
// pinned one (including a publicly trusted replacement, TASK-0186): the old and the new
// fingerprint and how to re-pin. "" for every other error. The node keeps
// retrying (a transport error), so a panel that returns to the pinned
// certificate reconnects by itself.
func (c *Client) pinChanged(err error) string {
	if c.state.PanelCertificate == nil {
		return ""
	}
	leaf := enroll.PresentedCertificate(err)
	if leaf == nil || leaf.Equal(c.state.PanelCertificate) {
		return ""
	}
	old := enroll.FormatFingerprint(enroll.CertificateFingerprint(c.state.PanelCertificate))
	presented := enroll.FormatFingerprint(enroll.CertificateFingerprint(leaf))
	return "the panel's certificate changed: this node pins SHA-256 " + old + ", the panel now presents " + presented +
		". If the panel's certificate was replaced on purpose, verify its new fingerprint through a trusted channel, create a new enrollment token on the node page and re-pin with: halvod enroll --force --panel " +
		c.state.Panel + " --fingerprint " + presented + " --token-file <file>, then restart halvod. Otherwise the connection may be intercepted."
}

// helloRefusal is the panel's InvalidArgument answer to Hello. It is not a
// reason to exit: Run keeps retrying with backoff. Authentication and
// permission refusals of Hello stay permanent.
type helloRefusal struct{ err error }

func (e helloRefusal) Error() string { return e.err.Error() }
func (e helloRefusal) Unwrap() error { return e.err }

// Transient retries transport errors, interrupted streams, stream rotation and
// replacement, panel-side faults and reconciliation gaps, but never
// authentication, policy, version, malformed-message or permission failures.
// A permanent error makes halvod exit, so a transport failure must never
// land here: a wrong retry costs one reconnect per backoff (at most 30 s),
// a wrong exit leaves the node offline.
func Transient(err error) bool {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, errReconnect) {
		return true
	}
	switch connect.CodeOf(err) {
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeCanceled, connect.CodeFailedPrecondition, connect.CodeResourceExhausted,
		connect.CodeAborted: // the panel replaced this node's stream
		return true
	case connect.CodeInternal, connect.CodeUnknown:
		// The panel's own internal error (a database outage, a restart) is
		// its fault, not this node's; a local one is transient only when the
		// transport broke under it. Local protocol violations (invalid
		// envelope flags, a bad error trailer) stay permanent.
		if ce, ok := errors.AsType[*connect.Error](err); ok && ce.IsRemote() {
			return true
		}
		return interrupted(err)
	default:
		return false
	}
}

// interruptedMessages are the texts of transport failures whose types are
// unexported: net/http bundles HTTP/2, and connect reports a body read that
// broke mid-frame as an incomplete envelope.
var interruptedMessages = []string{
	"incomplete envelope",
	"stream error: ",                // HTTP/2 RST_STREAM
	"http2: server sent GOAWAY",     // HTTP/2 GOAWAY
	"http2: client connection lost", // HTTP/2 ping or read failure
	"http2: client connection force closed",
	"http2: stream closed",
	"transport connection broken", // HTTP/1.x
}

// interrupted reports whether a local error is a connection or stream that
// broke mid-flight: a TCP cut, a reset, a closed socket or an HTTP/2 reset.
func interrupted(err error) bool {
	for _, target := range []error{io.ErrUnexpectedEOF, syscall.ECONNRESET, syscall.EPIPE, syscall.ECONNABORTED, net.ErrClosed} {
		if errors.Is(err, target) {
			return true
		}
	}
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return true
	}
	text := err.Error()
	for _, message := range interruptedMessages {
		if strings.Contains(text, message) {
			return true
		}
	}
	return false
}

func (c *Client) session(ctx context.Context) (err error) {
	ctx, cancelSession := context.WithCancelCause(ctx)
	defer cancelSession(nil)
	defer func() {
		// The session fails wherever the cancellation finds it, with an error
		// that says nothing about the node or the panel.
		if err != nil && errors.Is(context.Cause(ctx), errReconnect) {
			err = fmt.Errorf("%w: %w", errReconnect, err)
		}
	}()
	c.sessionMu.Lock()
	c.cancelSession = cancelSession
	c.sessionMu.Unlock()
	defer c.contract.Store(nil)
	// Before the Hello: a GetServer answer that arrives meanwhile can be newer.
	settings, err := c.Store.NodeSettings(ctx)
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, "node settings not read").WithCause(err)
	}
	request, err := c.Backend.HelloSnapshot(ctx)
	if err != nil {
		return err
	}
	if c.Revocations != nil {
		request.RevocationCursor = c.Revocations.Cursor()
	}
	if c.Sftp != nil {
		request.Sftp = proto.Clone(c.Sftp).(*daemonv1.SftpInfo)
	}
	request.Version = version.Version
	request.SupportsPanelOrigins = true
	request.System = enroll.System()
	if c.System != nil {
		request.System = c.System()
	}
	request.System.UsernsRemap = c.UsernsRemap
	if c.HelloExtra != nil {
		if err = c.HelloExtra(ctx, request); err != nil {
			return err
		}
	}
	request.EnrollmentEpoch = c.state.Epoch
	if c.DataSPKI != nil {
		if spki := c.DataSPKI(); len(spki) == 32 {
			request.DataTlsSpkiSha256 = spki
		}
	}
	server.BoundHello(request)
	helloCtx, cancelHello := context.WithTimeout(ctx, 60*time.Second)
	defer cancelHello()
	hello, err := c.hello(helloCtx, request)
	if err != nil {
		if ce, ok := errors.AsType[*connect.Error](err); ok && ce.IsRemote() && ce.Code() == connect.CodeInvalidArgument {
			return helloRefusal{err}
		}
		return err
	}
	if hello == nil || hello.GetEnrollmentEpoch() != c.state.Epoch || hello.GetPanelOrigin() != c.state.PanelOrigin || len(hello.GetSigningKeys()) != 1 {
		return connect.NewError(connect.CodeUnauthenticated, "node_auth_failed")
	}
	for _, key := range hello.GetSigningKeys() {
		trusted, ok := c.state.SigningKeys[key.GetKid()]
		if !ok || !trusted.Equal(ed25519.PublicKey(key.GetPublicKey())) {
			return connect.NewError(connect.CodeUnauthenticated, "node_auth_failed")
		}
	}
	restored, err := c.restored(ctx, hello, settings.GetSettingsRevision())
	if err == nil && !restored {
		restored, err = c.forgetVersions(ctx, request)
	}
	if err != nil {
		return err
	}
	if _, err = c.Store.Resume(ctx, c.state.Epoch, hello.GetAckedEventSeq()); err != nil {
		return ackError(err)
	}
	contract := c.Contract()
	received := withBlock(hello.GetNodeSettings(), contract)
	if c.HelloSettings != nil {
		if err = c.HelloSettings(ctx, received); err != nil {
			// Settings gate starts independently; S-03 catch-up must continue.
			c.logger().Warn("Hello node settings not applied; continuing link", "error_code", runtime.Code(err))
		}
	} else if c.Settings != nil {
		c.Settings(ctx, received)
	}
	if c.Revocations != nil {
		if err = c.catchUp(ctx, request.GetRevocationCursor(), hello, restored); err != nil {
			return err
		}
		if err = c.Revocations.CaughtUp(ctx); err != nil {
			return connect.NewError(connect.CodeUnavailable, "revocation state not applied").WithCause(err)
		}
		c.contact()
		c.Revocations.HelloApplied()
		defer func() { c.Revocations.Disconnected(c.lastContactAt()) }()
	}
	c.logger().Info("panel link connected", "panel", c.state.Panel, "node_id", c.state.NodeID, "acked_event_seq", hello.GetAckedEventSeq())
	ctx, cancel := context.WithTimeout(ctx, 24*time.Hour)
	defer cancel()
	authCtx, err := c.authenticated(ctx)
	if err != nil {
		return err
	}
	stream, err := c.stream.Connect(authCtx)
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()
	// Open the stream on the wire now. Connect opens it lazily with the first
	// frame, but the panel can deliver commands only once its Connect handler
	// runs; without this, an online node gets no commands until the first
	// heartbeat (TestConnectStreamOpensBeforeTheFirstFrame).
	if err = stream.SendHeaders(); err != nil {
		return err
	}
	if c.Connected != nil {
		c.Connected(ctx)
	}
	if c.Disconnected != nil {
		defer c.Disconnected()
	}
	incoming := make(chan streamMessage, 1)
	outgoing := make(chan *daemonv1.ConnectRequest, 1024)
	sendErrors := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(2)
	defer func() { cancel(); _ = stream.Close(); wg.Wait() }()
	go func() {
		defer wg.Done()
		for {
			m, e := stream.Receive()
			select {
			case incoming <- streamMessage{message: m, err: e}:
			case <-ctx.Done():
				return
			}
			if e != nil {
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case message := <-outgoing:
				message, ok := toPanel(message, contract)
				if !ok {
					continue
				}
				if e := stream.Send(message); e != nil {
					select {
					case sendErrors <- e:
					default:
					}
					return
				}
			}
		}
	}()
	dispatch := &dispatcher{ctx: ctx, backend: c.Backend, log: c.logger(), send: func(message *daemonv1.ConnectRequest) {
		select {
		case outgoing <- message:
		case <-ctx.Done():
		default:
			select {
			case sendErrors <- connect.NewError(connect.CodeResourceExhausted, "outbound queue full"):
			default:
			}
		}
	}}
	defer func() { cancel(); dispatch.wg.Wait() }()
	// RevokeSessions has its own path: never queued behind power commands,
	// never refused, applied in coalesced batches (review B1).
	revocations := &revocationQueue{authority: c.Revocations, taken: c.taken, send: dispatch.send, log: c.logger(), reconnect: c.Reconnect, wake: make(chan struct{}, 1)}
	revocationsDone := make(chan struct{})
	go func() { defer close(revocationsDone); revocations.run(ctx) }()
	defer func() { cancel(); <-revocationsDone }()
	if c.Operations != nil {
		defer c.Operations.attach(&nodeStream{ctx: ctx, outgoing: outgoing})()
	}
	last := hello.GetAckedEventSeq()
	activity := newActivityFlow(c.Store, c.logger())
	sent := map[string]string{}
	var lastOperation uint64
	flush := func() error {
		// One bounded page per turn preserves heartbeat and incoming-ack service.
		events, e := c.Store.Events(ctx, last, 128)
		if e != nil {
			return e
		}
		for _, event := range events {
			select {
			case outgoing <- &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_StateChanged{StateChanged: event}}:
				last = event.GetSeq()
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if len(events) == 128 {
			select {
			case c.Store.Wake <- struct{}{}:
			default:
			}
		}
		operations, e := c.Store.OperationEvents(ctx, lastOperation, 128)
		if e != nil {
			return e
		}
		for _, event := range operations {
			select {
			case outgoing <- &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_OperationEvent{OperationEvent: event}}:
				lastOperation = event.GetSeq()
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if len(operations) == 128 {
			select {
			case c.Store.Wake <- struct{}{}:
			default:
			}
		}
		// SPEC-0008 D9: one ActivityBatch in flight, the next after its ack.
		if batch := activity.next(ctx); batch != nil {
			select {
			case outgoing <- batch:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		reports, e := c.Backend.Reports(ctx)
		if e != nil {
			return e
		}
		for _, report := range reports {
			id, phase := "", ""
			if a := report.GetCommandAccepted(); a != nil {
				id = a.GetCommandId()
				phase = "open"
			}
			if r := report.GetCommandResult(); r != nil {
				id = r.GetCommandId()
				phase = "done"
			}
			if id != "" && sent[id] == phase {
				continue
			}
			select {
			case outgoing <- report:
				sent[id] = phase
				dispatch.logOutcome(id, "", report)
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	c.taken.at(last)
	if err = c.taken.tell(ctx); err != nil {
		return err
	}
	if err = flush(); err != nil {
		return err
	}
	if err = c.sendNodeRuntime(ctx, outgoing); err != nil {
		return err
	}
	if err = c.sendServerRuntime(ctx, outgoing, true); err != nil {
		return err
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	report := time.NewTicker(ReportInterval)
	defer report.Stop()
	idle := time.NewTimer(45 * time.Second)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil
			}
			return ctx.Err()
		case err = <-sendErrors:
			if rotated(ctx) {
				return nil
			}
			return err
		case <-idle.C:
			return connect.NewError(connect.CodeDeadlineExceeded, "panel heartbeat timeout")
		case <-report.C:
			// D15: samples, not sequenced or acknowledged; dropped when the
			// queue is busy.
			if c.Report != nil {
				if r := c.Report(ctx); r != nil {
					r.Epoch = c.state.Epoch
					if proto.Size(r) <= MaxReportBytes {
						select {
						case outgoing <- &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: r}}:
						default:
						}
					}
				}
			}
		case <-heartbeat.C:
			// A spec: the start that asked for it has mostly sent its own event.
			err = c.taken.tell(ctx)
			if err == nil {
				err = flush()
			}
			if err != nil {
				if rotated(ctx) {
					return nil
				}
				return err
			}
			select {
			case outgoing <- &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_Heartbeat{Heartbeat: &daemonv1.Heartbeat{SentAt: timestamppb.Now()}}}:
			default:
				return connect.NewError(connect.CodeResourceExhausted, "outbound queue full")
			}
		case <-c.NodeRuntimeChanged:
			if err = c.sendNodeRuntime(ctx, outgoing); err != nil {
				return err
			}
		case <-c.ServerRuntimeChanged:
			if err = c.sendServerRuntime(ctx, outgoing, false); err != nil {
				return err
			}
		case <-c.Store.Wake:
			if err = flush(); err != nil {
				if rotated(ctx) {
					return nil
				}
				return err
			}
		case incoming := <-incoming:
			if incoming.err != nil {
				if rotated(ctx) {
					return nil
				}
				return incoming.err
			}
			if incoming.message == nil || proto.Size(incoming.message) > 1<<20 {
				return connect.NewError(connect.CodeInvalidArgument, "invalid frame")
			}
			idle.Reset(45 * time.Second)
			c.contact()
			switch msg := incoming.message.GetMsg().(type) {
			case *daemonv1.ConnectResponse_Command:
				if msg.Command == nil {
					return connect.NewError(connect.CodeInvalidArgument, "invalid command")
				}
				switch {
				case revocation.IsRevocation(msg.Command):
					revocations.push(msg.Command)
				case c.Operations != nil && c.Operations.submit(ctx, msg.Command, dispatch.send):
				default:
					dispatch.submit(commandFrom(msg.Command, contract))
				}
			case *daemonv1.ConnectResponse_EventAck:
				if msg.EventAck == nil {
					return connect.NewError(connect.CodeInvalidArgument, "invalid ack")
				}
				if err = c.Store.Ack(ctx, msg.EventAck.GetEpoch(), msg.EventAck.GetSeq()); err != nil {
					return ackError(err)
				}
			case *daemonv1.ConnectResponse_OperationEventAck:
				if msg.OperationEventAck == nil {
					return connect.NewError(connect.CodeInvalidArgument, "invalid operation ack")
				}
				back, e := c.Store.ResumeOperations(ctx, msg.OperationEventAck.GetEpoch(), msg.OperationEventAck.GetSeq())
				if e != nil {
					return ackError(e)
				}
				if back {
					c.logger().Warn("the panel was restored from an older database; the events of the operations go on from its last one", "acked_seq", msg.OperationEventAck.GetSeq())
					lastOperation = msg.OperationEventAck.GetSeq()
					if err = flush(); err != nil {
						if rotated(ctx) {
							return nil
						}
						return err
					}
				}
			case *daemonv1.ConnectResponse_ActivityAck:
				if err = activity.ack(ctx, msg.ActivityAck); err != nil {
					return err
				}
				if err = flush(); err != nil {
					if rotated(ctx) {
						return nil
					}
					return err
				}
			case *daemonv1.ConnectResponse_Heartbeat:
				if msg.Heartbeat == nil || msg.Heartbeat.GetSentAt() == nil || msg.Heartbeat.GetSentAt().CheckValid() != nil {
					return connect.NewError(connect.CodeInvalidArgument, "invalid heartbeat")
				}
			default:
				return connect.NewError(connect.CodeInvalidArgument, "unset frame")
			}
		}
	}
}

// Bounds of NodeRuntimeReport (node_link.proto, S-07).
const (
	maxOrphans            = 100
	maxLockedFields       = 64 // of v1.13; 16 names exist before it
	maxInterfaceAddresses = 64
)

// sendNodeRuntime queues one bounded NodeRuntimeReport sample.
func (c *Client) sendNodeRuntime(ctx context.Context, outgoing chan<- *daemonv1.ConnectRequest) error {
	if c.NodeRuntime == nil {
		return nil
	}
	r := c.NodeRuntime(ctx)
	if r == nil {
		return nil
	}
	if len(r.Orphans) > maxOrphans {
		r.Orphans = r.Orphans[:maxOrphans]
	}
	if len(r.LockedFields) > maxLockedFields {
		r.LockedFields = r.LockedFields[:maxLockedFields]
	}
	if len(r.InterfaceAddresses) > maxInterfaceAddresses {
		r.InterfaceAddresses = r.InterfaceAddresses[:maxInterfaceAddresses]
	}
	select {
	case outgoing <- &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: r}}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// sendServerRuntime queues the ServerRuntimeReports of every known server
// (all) or of the changed ones; a report with an over-long server ID is
// dropped (S-07, ≤ 30 bytes).
func (c *Client) sendServerRuntime(ctx context.Context, outgoing chan<- *daemonv1.ConnectRequest, all bool) error {
	if c.ServerRuntime == nil {
		return nil
	}
	for _, r := range c.ServerRuntime(all) {
		if r == nil || r.GetServerId() == "" || len(r.GetServerId()) > 30 {
			continue
		}
		select {
		case outgoing <- &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ServerRuntime{ServerRuntime: r}}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// rotated reports whether the session ended because its 24 h stream
// lifetime expired. The stream's own receive and send then fail with the same
// deadline; that is a rotation, not an error.
func rotated(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded)
}

func errorText(err error) string {
	if err == nil {
		return "stream ended"
	}
	return err.Error()
}

type streamMessage struct {
	message *daemonv1.ConnectResponse
	err     error
}

func ackError(err error) error {
	if errors.Is(err, runtime.Failure("node_auth_failed")) {
		return connect.NewError(connect.CodeUnauthenticated, "node_auth_failed")
	}
	return connect.NewError(connect.CodeFailedPrecondition, "invalid event acknowledgement").WithCause(err)
}
