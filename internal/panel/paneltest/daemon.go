package paneltest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// ContractVersion is the NodeLink contract version of the fake daemon, that of
// the panel. A test of an older daemon sets Daemon.Contract.
const ContractVersion = "v1.13"

// System is the SystemInfo the fake daemon reports by default: 256 GiB RAM
// (room for 100 servers of the SPEC-0001 tests under the memory admission),
// four physical cores without SMT and every SPEC-0004 fact set (a v1.3
// Hello rejects UNSPECIFIED enums).
func System() *daemonv1.SystemInfo {
	cores := make([]*daemonv1.CpuCore, 0, 4)
	for i := range uint32(4) {
		cores = append(cores, &daemonv1.CpuCore{Index: i, LogicalCpus: []uint32{i}})
	}
	return &daemonv1.SystemInfo{
		Os: "linux", Arch: "amd64", CpuCount: 4, MemoryBytes: 256 << 30,
		DiskQuotaMode:        daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_PROJECT_QUOTA,
		UserlandProxy:        daemonv1.UserlandProxy_USERLAND_PROXY_DISABLED,
		TransparentHugePages: daemonv1.ThpMode_THP_MODE_MADVISE,
		CpuCores:             cores, CpuBurstSupported: true,
		// SPEC-0005 D3, D40: the data-path port of the fake daemon's public
		// URL range and no IPv6 on the Halvo network.
		ApiPort: 8443,
		Checks:  []*daemonv1.NodeCheck{{Id: daemonv1.NodeCheckId_NODE_CHECK_ID_MEMORY, Status: daemonv1.CheckStatus_CHECK_STATUS_OK}},
	}
}

// Daemon is a fake daemon on the generated Connect client. It signs a fresh
// node assertion for every call with the panel's injected clock.
type Daemon struct {
	P      *Panel
	NodeID string
	Key    ed25519.PrivateKey
	Epoch  uint64
	// Assertion, if set, replaces the fresh assertion (negative tests).
	Assertion func() string
	// NoSendLimit drops the client's own 1 MiB send limit, to test that the
	// panel enforces it.
	NoSendLimit bool
	// SystemInfo, if set, replaces System() in Hello.
	SystemInfo *daemonv1.SystemInfo
	// SPKI is HelloRequest.data_tls_spki_sha256 (SPEC-0011 D40); nil sends
	// none (the node is then never a transfer target).
	SPKI []byte
	// Contract, if set, replaces ContractVersion in Hello (SPEC-0012 D41: an
	// older daemon).
	Contract string
}

func (d *Daemon) contract() string {
	if d.Contract != "" {
		return d.Contract
	}
	return ContractVersion
}

func (d *Daemon) system() *daemonv1.SystemInfo {
	if d.SystemInfo != nil {
		return d.SystemInfo
	}
	return System()
}

// EnrollClient returns an EnrollLink client.
func (p *Panel) EnrollClient() daemonv1connect.EnrollLinkClient {
	return daemonv1connect.NewEnrollLinkClient(connect.NewClient(connecthttp.NewTransport(p.H2C, p.URL, httpserver.StreamOptions()...)))
}

// CreateNode creates a node through the infra service and returns its ID and
// enrollment token.
func (p *Panel) CreateNode(name string) (nodeID string, token secret.Secret) {
	p.T.Helper()
	node, enr, err := p.App.Infra.CreateNode(context.Background(), name, "http://127.0.0.1:"+fmt.Sprint(18000+len(name)))
	if err != nil {
		p.T.Fatal(err)
	}
	return node.ID, enr.Token
}

// EnrollWith enrolls a fresh key with token.
func (p *Panel) EnrollWith(token secret.Secret) (*Daemon, *daemonv1.EnrollResponse, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	res, err := p.EnrollClient().Enroll(context.Background(), &daemonv1.EnrollRequest{
		EnrollmentToken: token.Reveal(), NodePublicKey: key.Public().(ed25519.PublicKey), //nolint:forcetypeassert // ed25519 API
		Version: "test", ContractVersion: ContractVersion,
		System: System(),
	})
	if err != nil {
		return nil, nil, err
	}
	return &Daemon{P: p, NodeID: res.GetNodeId(), Key: key, Epoch: res.GetEnrollmentEpoch()}, res, nil
}

// EnrollNode creates and enrolls a node.
func (p *Panel) EnrollNode(name string) *Daemon {
	p.T.Helper()
	_, tok := p.CreateNode(name)
	d, _, err := p.EnrollWith(tok)
	if err != nil {
		p.T.Fatal(err)
	}
	return d
}

// SignAssertion returns a fresh node assertion at the panel clock's time.
func (d *Daemon) SignAssertion() string {
	s, err := tokens.NewNodeAssertionSigner(d.NodeID, secret.FromBytes(d.Key.Seed()))
	if err != nil {
		panic(err)
	}
	tok, _, err := s.Sign(d.P.Clock.Now())
	if err != nil {
		panic(err)
	}
	return tok.Reveal()
}

// Client returns a NodeLink client that adds the assertion to every call.
func (d *Daemon) Client() daemonv1connect.NodeLinkClient {
	auth := func(next connect.ClientFunc) connect.ClientFunc {
		return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
			if info, ok := connect.CallInfoForClientContext(ctx); ok {
				a := ""
				if d.Assertion != nil {
					a = d.Assertion()
				} else {
					a = d.SignAssertion()
				}
				if a != "" {
					info.RequestHeader().Set("Authorization", "Bearer "+a)
				}
			}
			return next(ctx, spec)
		}
	}
	opts := httpserver.StreamOptions()
	if d.NoSendLimit {
		opts = []connecthttp.Option{connecthttp.WithReadMaxBytes(httpserver.StreamMessageLimit)}
	}
	return daemonv1connect.NewNodeLinkClient(connect.NewClient(connecthttp.NewTransport(d.P.H2C, d.P.URL, opts...), auth))
}

// Hello sends a Hello of the daemon's epoch with obs and cmds.
func (d *Daemon) Hello(obs []*daemonv1.ServerObservation, cmds []*daemonv1.CommandStatus) (*daemonv1.HelloResponse, error) {
	return d.Client().Hello(context.Background(), &daemonv1.HelloRequest{
		SupportsPanelOrigins: true, Version: "test", ContractVersion: d.contract(), EnrollmentEpoch: d.Epoch, Servers: obs, Commands: cmds,
		System: d.system(), DataTlsSpkiSha256: d.SPKI,
	})
}

// HelloWith sends a Hello of the daemon's epoch with the SPEC-0003 fields:
// the SFTP listener (nil: disabled) and the processed revocation cursor.
func (d *Daemon) HelloWith(sftp *daemonv1.SftpInfo, cursor uint64) (*daemonv1.HelloResponse, error) {
	return d.Client().Hello(context.Background(), &daemonv1.HelloRequest{
		SupportsPanelOrigins: true, Version: "test", ContractVersion: d.contract(), EnrollmentEpoch: d.Epoch,
		System: d.system(), Sftp: sftp, RevocationCursor: cursor, DataTlsSpkiSha256: d.SPKI,
	})
}

// MustHello sends an empty Hello and fails on error.
func (d *Daemon) MustHello(t testing.TB) *daemonv1.HelloResponse {
	t.Helper()
	res, err := d.Hello(nil, nil)
	if err != nil {
		t.Fatalf("hello: %v", err)
	}
	return res
}

// Stream is an open Connect stream of the fake daemon.
type Stream struct {
	S      daemonv1connect.NodeLinkConnectClientStream
	cancel context.CancelFunc
	recv   chan recvResult
}

type recvResult struct {
	msg *daemonv1.ConnectResponse
	err error
}

// Connect opens the Connect stream; received messages are buffered.
func (d *Daemon) Connect(t testing.TB) *Stream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s, err := d.Client().Connect(ctx)
	if err != nil {
		cancel()
		t.Fatalf("connect: %v", err)
	}
	if err := s.SendHeaders(); err != nil {
		cancel()
		t.Fatalf("connect headers: %v", err)
	}
	st := &Stream{S: s, cancel: cancel, recv: make(chan recvResult, 4096)}
	go func() {
		for {
			m, err := s.Receive()
			st.recv <- recvResult{m, err}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(st.Close)
	return st
}

// Close ends the stream.
func (s *Stream) Close() {
	s.cancel()
	_ = s.S.Close()
}

// Send sends one message.
func (s *Stream) Send(m *daemonv1.ConnectRequest) error { return s.S.Send(m) }

// Next waits for the next message other than a heartbeat.
func (s *Stream) Next(t testing.TB) (*daemonv1.ConnectResponse, error) {
	t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case r := <-s.recv:
			if r.err != nil {
				return nil, r.err
			}
			if r.msg.GetHeartbeat() != nil {
				continue
			}
			return r.msg, nil
		case <-timeout:
			t.Fatal("stream: no message within 20 s")
			return nil, nil
		}
	}
}

// NextIgnoringNodeSettings waits for the next message other than a heartbeat
// or an ApplyNodeSettings command. A panel with workers runs the node settings
// sweep (SPEC-0007 D67, D71) on River's schedule, so a connected node receives
// its pending settings revision at an arbitrary point relative to the test's
// own commands; tests that are not about settings read past it.
func (s *Stream) NextIgnoringNodeSettings(t testing.TB) (*daemonv1.ConnectResponse, error) {
	t.Helper()
	for {
		m, err := s.Next(t)
		if err != nil || m.GetCommand().GetApplyNodeSettings() == nil {
			return m, err
		}
	}
}

// Closed waits until the stream ends and returns its error.
func (s *Stream) Closed(t testing.TB) error {
	t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case r := <-s.recv:
			if r.err != nil {
				return r.err
			}
		case <-timeout:
			t.Fatal("stream: still open after 20 s")
			return nil
		}
	}
}

// NextActivityAck waits for the next ActivityAck, skipping heartbeats and
// every other message (SPEC-0008 D37).
func (s *Stream) NextActivityAck(t testing.TB) (*daemonv1.ActivityAck, error) {
	t.Helper()
	for {
		m, err := s.Next(t)
		if err != nil {
			return nil, err
		}
		if ack := m.GetActivityAck(); ack != nil {
			return ack, nil
		}
	}
}

// ActivityBatch returns an ActivityBatch message (SPEC-0008 D37, D51) of
// the given events, numbered from firstSeq.
func ActivityBatch(epoch, firstSeq, prunedThrough uint64, events ...*daemonv1.ActivityEvent) *daemonv1.ConnectRequest {
	for i, e := range events {
		e.Seq = firstSeq + uint64(i)
	}
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ActivityBatch{ActivityBatch: &daemonv1.ActivityBatch{
		Epoch: epoch, FirstSeq: firstSeq, PrunedThrough: prunedThrough, Events: events,
	}}}
}

// ConsoleActivity returns a node-reported server:console.command event
// (SPEC-0008 D9, D39: length and source only).
func ConsoleActivity(serverID, userID string, at time.Time, length int64) *daemonv1.ActivityEvent {
	return &daemonv1.ActivityEvent{Event: "server:console.command", ServerId: serverID, UserId: userID, OccurredAt: timestamppb.New(at), Count: 1,
		Properties: []*daemonv1.ActivityProperty{
			{Key: "length", Value: &daemonv1.ActivityProperty_I{I: length}},
			{Key: "source", Value: &daemonv1.ActivityProperty_S{S: "websocket"}},
		}}
}

// Heartbeat returns a heartbeat message.
func Heartbeat() *daemonv1.ConnectRequest {
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_Heartbeat{Heartbeat: &daemonv1.Heartbeat{SentAt: timestamppb.Now()}}}
}

// Event returns a ServerStateChanged message.
func Event(epoch, seq uint64, serverID string, st daemonv1.ServerState) *daemonv1.ConnectRequest {
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_StateChanged{StateChanged: &daemonv1.ServerStateChanged{
		Epoch: epoch, Seq: seq, ServerId: serverID, State: st, ObservedGeneration: 1, OccurredAt: timestamppb.Now(),
	}}}
}

// Accepted returns a CommandAccepted message.
func Accepted(cmdID string, deadline time.Time) *daemonv1.ConnectRequest {
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandAccepted{CommandAccepted: &daemonv1.CommandAccepted{
		CommandId: cmdID, ExecutionDeadline: timestamppb.New(deadline),
	}}}
}

// Result returns a CommandResult message; an empty code is success.
func Result(cmdID, code string) *daemonv1.ConnectRequest {
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: ResultMsg(cmdID, code)}}
}

// ResultMsg returns a CommandResult.
func ResultMsg(cmdID, code string) *daemonv1.CommandResult {
	r := &daemonv1.CommandResult{CommandId: cmdID, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, CompletedAt: timestamppb.Now()}
	if code != "" {
		r.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED
		r.ErrorCode = code
	}
	return r
}

// ErrorCode returns the catalog code of a NodeLink error's ErrorDetail.
func ErrorCode(err error) string {
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return ""
	}
	for _, d := range ce.Details() {
		m, uerr := connectproto.UnmarshalErrorDetail(d)
		if uerr != nil {
			continue
		}
		if ed, ok := m.(*daemonv1.ErrorDetail); ok {
			return ed.GetCode()
		}
	}
	return ""
}
