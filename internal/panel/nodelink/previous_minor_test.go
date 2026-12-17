package nodelink_test

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"slices"
	"testing"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0012 D41, AC-04 (TASK-0114 AC-5), TASK-0508: a v1.10
// daemon says Hello, connects and is online; it knows every v1.10 command,
// so UpdateDaemon and the next command reach its stream in order; a v1.9
// Hello is refused and leaves the node offline.
// AC: SPEC-0012 AC-04
func TestPreviousMinorHelloAndConnect(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("root", true))
	d := p.EnrollNode("prev-minor")
	d.Contract = "v1.10"
	d.MustHello(t)
	status := func() string {
		var n struct {
			Status string `json:"status"`
		}
		p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + d.NodeID, Cookie: admin}).JSON(t, &n)
		return n.Status
	}
	if st := status(); st != "online" {
		t.Fatalf("v1.10 node: %s", st)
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
			t.Fatalf("command on the v1.10 stream: %q, want %q (%v)", got, want, msg)
		}
	}

	// v1.9 is refused; its last accepted Hello is outside the window.
	d.Contract = "v1.9"
	_, err := d.Hello(nil, nil)
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || paneltest.ErrorCode(err) != "conflict" {
		t.Fatalf("v1.9 Hello: %v", err)
	}
	if _, err := p.Pool.Exec(ctx, "UPDATE infra.nodes SET contract_version = 'v1.9' WHERE id = $1", d.NodeID); err != nil {
		t.Fatal(err)
	}
	if st := status(); st != "offline" {
		t.Fatalf("v1.9 node: %s", st)
	}
}

type configuredSnapshot struct{ *nodesettings.Service }

func (s configuredSnapshot) WireSnapshotForEpoch(ctx context.Context, node string, epoch int64) (*daemonv1.NodeSettings, error) {
	settings, err := s.Service.WireSnapshotForEpoch(ctx, node, epoch)
	if err != nil {
		return nil, err
	}
	settings = proto.CloneOf(settings)
	settings.DnsServers = []string{"192.0.2.53"}
	settings.TmpfsSizeMib = 200
	settings.Pids = 512
	return settings, nil
}

func TestTASK0508PreviousMinorHelloWithUnappliedNodeSettings(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	p.App.NodeLink.NodeSettings = configuredSnapshot{p.App.NodeSettings}
	p.App.Servers.NodeSettingsSnapshot = p.App.NodeLink.NodeSettings.WireSnapshotForEpoch
	admin := p.Login(p.CreateUser("root", true))
	d := p.EnrollNode("prev-minor-settings")
	view := func() openapi.Node {
		t.Helper()
		var node openapi.Node
		p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + d.NodeID, Cookie: admin}).JSON(t, &node)
		if node.Settings == nil {
			t.Fatal("missing node settings")
		}
		return node
	}
	wantFields := func(want []openapi.UnappliedNodeSetting) {
		t.Helper()
		got := view().Settings.UnappliedFields
		if (got == nil) != (want == nil) || (got != nil && !slices.Equal(*got, want)) {
			t.Fatalf("unapplied_fields = %v, want %#v", got, want)
		}
	}
	check := func(version string, outdated bool) {
		t.Helper()
		d.Contract = version
		got := d.MustHello(t).GetNodeSettings()
		want, err := p.App.NodeLink.NodeSettings.WireSnapshotForEpoch(t.Context(), d.NodeID, int64(d.Epoch)) //nolint:gosec // test epoch is 1
		if err != nil {
			t.Fatal(err)
		}
		if outdated {
			want.DnsServers, want.TmpfsSizeMib, want.Pids = nil, 0, 0
		}
		if !proto.Equal(got, want) {
			t.Fatalf("node settings = %v, want %v", got, want)
		}
		node := view()
		if node.Status != "online" || node.Settings.NodeOutdated == nil || *node.Settings.NodeOutdated != outdated {
			t.Fatalf("%s node view = %+v, want online and node_outdated=%t", version, node, outdated)
		}
	}
	check("v1.10", true)
	wantFields([]openapi.UnappliedNodeSetting{
		{Field: "tmpfs_size_mib", Reason: "node_outdated"},
		{Field: "dns_servers", Reason: "node_outdated"},
	})
	server, _ := p.CreateServer(admin, d.NodeID, "")
	resp, err := d.Client().GetServer(t.Context(), &daemonv1.GetServerRequest{ServerId: server})
	if err != nil || len(resp.GetNodeSettings().GetDnsServers()) != 0 || resp.GetServer().GetLimits().GetPids() != 512 {
		t.Fatalf("v1.10 GetServer = %v, %v", resp, err)
	}
	check("v1.11", false)
	wantFields(nil)
	stream := d.Connect(t)
	var seq uint64
	flush := func() {
		t.Helper()
		// The next event's ack fences all previous messages on this stream.
		seq++
		if err := stream.Send(paneltest.Event(d.Epoch, seq, server, offline)); err != nil {
			t.Fatal(err)
		}
		if msg, err := stream.NextIgnoringNodeSettings(t); err != nil || msg.GetEventAck().GetSeq() != seq {
			t.Fatalf("event %d ack = %v, %v", seq, msg, err)
		}
	}
	report := func(fields ...string) {
		t.Helper()
		if err := stream.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{
			NodeRuntime: &daemonv1.NodeRuntimeReport{UnsupportedNodeSettings: fields},
		}}); err != nil {
			t.Fatal(err)
		}
		flush()
	}
	dns := []openapi.UnappliedNodeSetting{{Field: "dns_servers", Reason: "feature_unavailable"}}
	report("dns_servers", "pids", "bridge_mtu")
	wantFields(dns)
	for _, invalid := range [][]string{{"tmpfs_exec", "tmpfs_exec"}, {"protected_tuples"}, make([]string, 9)} {
		report(invalid...)
		wantFields(dns)
	}
	stream = d.Connect(t)
	flush()
	wantFields(nil)
	report()
	wantFields([]openapi.UnappliedNodeSetting{})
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
