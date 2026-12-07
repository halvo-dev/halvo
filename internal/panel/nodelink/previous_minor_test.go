package nodelink_test

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"testing"

	"connectrpc.com/connect/v2"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0012 D41, AC-04 (TASK-0114 AC-5), SPEC-0014 D55/D56: a v1.9
// daemon says Hello, connects and is online; it knows every v1.9 command,
// so UpdateDaemon and the next command reach its stream in order; a v1.8
// Hello is refused and leaves the node offline.
// AC: SPEC-0012 AC-04
func TestPreviousMinorHelloAndConnect(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("root", true))
	d := p.EnrollNode("prev-minor")
	d.Contract = "v1.9"
	d.MustHello(t)
	status := func() string {
		var n struct {
			Status string `json:"status"`
		}
		p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + d.NodeID, Cookie: admin}).JSON(t, &n)
		return n.Status
	}
	if st := status(); st != "online" {
		t.Fatalf("v1.9 node: %s", st)
	}
	stream := d.Connect(t)
	if err := stream.Send(paneltest.Heartbeat()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	update := &daemonv1.Command{CommandId: "cmd-update", Action: &daemonv1.Command_UpdateDaemon{UpdateDaemon: &daemonv1.UpdateDaemon{
		RunId: "upd_00000000000000000000000000", Version: "1.2.0", Channel: daemonv1.ReleaseChannel_RELEASE_CHANNEL_STABLE}}}
	known := &daemonv1.Command{CommandId: "cmd-known", Action: &daemonv1.Command_CreateServer{CreateServer: &daemonv1.CreateServer{ServerId: "srv_00000000000000000000000000"}}}
	for _, cmd := range []*daemonv1.Command{update, known} {
		if err := sendWhenAttached(ctx, p, d.NodeID, cmd); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"cmd-update", "cmd-known"} {
		msg, err := stream.NextIgnoringNodeSettings(t)
		if err != nil {
			t.Fatal(err)
		}
		if got := msg.GetCommand().GetCommandId(); got != want {
			t.Fatalf("command on the v1.9 stream: %q, want %q (%v)", got, want, msg)
		}
	}

	// v1.8 is refused; the node is no longer online.
	d.Contract = "v1.8"
	_, err := d.Hello(nil, nil)
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || paneltest.ErrorCode(err) != "conflict" {
		t.Fatalf("v1.8 Hello: %v", err)
	}
	if _, err := p.Pool.Exec(ctx, "UPDATE infra.nodes SET contract_version = 'v1.8' WHERE id = $1", d.NodeID); err != nil {
		t.Fatal(err)
	}
	if st := status(); st != "offline" {
		t.Fatalf("v1.8 node: %s", st)
	}
}

// sendWhenAttached queues cmd once the stream is in the registry (the
// handler attaches it right after the stream opens).
func sendWhenAttached(ctx context.Context, p *paneltest.Panel, nodeID string, cmd *daemonv1.Command) error {
	var err error
	for range 1_000_000 {
		if err = p.App.Registry.Send(ctx, nodeID, cmd); !errors.Is(err, nodelink.ErrNotConnected) {
			return err
		}
		runtime.Gosched()
	}
	return err
}
