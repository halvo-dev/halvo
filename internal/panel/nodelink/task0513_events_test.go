package nodelink_test

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// A daemon rolled back from v1.13 still has unacknowledged events with v1.13
// content in its journal. It repeats them after every reconnect, and the
// events behind them wait: each one must be acknowledged.
//
// Task: TASK-0513 AC-03 (review finding 1)
func TestTASK0513StateChangesOfARolledBackDaemon(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	for _, version := range []string{"v1.10", "v1.11", "v1.12"} {
		t.Run(version, func(t *testing.T) {
			d := p.EnrollNode("node-" + strings.ReplaceAll(version, ".", "-"))
			d.Contract = version
			d.MustHello(t)
			server, _ := p.CreateServer(admin, d.NodeID, "")
			conflict := paneltest.Event(d.Epoch, 1, server, daemonv1.ServerState_SERVER_STATE_OFFLINE)
			conflict.GetStateChanged().ExitReason = daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT.Enum()
			conflict.GetStateChanged().ExitCode = proto.Int32(1)
			next := paneltest.Event(d.Epoch, 2, server, starting)

			first := d.Connect(t)
			if err := first.Send(conflict); err != nil {
				t.Fatal(err)
			}
			if err := first.Send(next); err != nil {
				t.Fatal(err)
			}
			for seq := uint64(1); seq <= 2; seq++ {
				if got := ack(t, first).GetSeq(); got != seq {
					t.Fatalf("ack %d, want %d", got, seq)
				}
			}
			first.Close()

			// The acks were lost: the daemon repeats both and goes on.
			second := d.Connect(t)
			for seq, event := range []*daemonv1.ConnectRequest{conflict, next, paneltest.Event(d.Epoch, 3, server, running)} {
				if err := second.Send(event); err != nil {
					t.Fatal(err)
				}
				if got, want := ack(t, second).GetSeq(), uint64(max(seq+1, 2)); got != want { //nolint:gosec // small and positive
					t.Fatalf("after the reconnect: ack %d, want %d", got, want)
				}
			}
			if got := p.Server(server).RuntimeState; got != "running" {
				t.Errorf("runtime state %s after the third event, want running", got)
			}
			var exit *string
			if err := p.Pool.QueryRow(t.Context(), `SELECT last_exit_reason FROM servers.servers WHERE id=$1`, server).Scan(&exit); err != nil || exit != nil {
				t.Errorf("last exit %v, %v; want none without a reason that the contract knows", exit, err)
			}
			second.Close()
		})
	}
}

// The same for the separate sequence of the operation events (TASK-0511): an
// export event of a daemon that is no longer on v1.13 is acknowledged without
// any effect, so the lease and download events behind it arrive.
//
// Task: TASK-0511 AC-03, TASK-0513 (review finding 1)
func TestTASK0511OperationEventsOfARolledBackDaemon(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	for _, version := range []string{"v1.10", "v1.11", "v1.12"} {
		t.Run(version, func(t *testing.T) {
			d := p.EnrollNode("node-" + strings.ReplaceAll(version, ".", "-"))
			d.Contract = version
			d.MustHello(t)
			events := []*daemonv1.OperationEvent{
				{Event: &daemonv1.OperationEvent_ExportProgress{ExportProgress: &daemonv1.BackupExportProgress{DownloadId: "bdl_x", Bytes: 7}}},
				{Event: &daemonv1.OperationEvent_ExportReady{ExportReady: &daemonv1.BackupExportReady{DownloadId: "bdl_x"}}},
				{Event: &daemonv1.OperationEvent_Lease{Lease: &daemonv1.LeaseEvent{}}},
			}
			for round, name := range []string{"first stream", "after a reconnect"} {
				s := d.Connect(t)
				for i, event := range events {
					event.Epoch, event.Seq = d.Epoch, uint64(i+1) //nolint:gosec // small and positive
					if err := s.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_OperationEvent{OperationEvent: event}}); err != nil {
						t.Fatal(err)
					}
				}
				// One more than the last known event proves that it was taken.
				tail := &daemonv1.OperationEvent{Epoch: d.Epoch, Seq: uint64(len(events) + round + 1)} //nolint:gosec // small and positive
				if err := s.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_OperationEvent{OperationEvent: tail}}); err != nil {
					t.Fatal(err)
				}
				var got uint64
				for range len(events) + 1 {
					m, err := s.Next(t)
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					if m.GetOperationEventAck() == nil {
						t.Fatalf("%s: got %v, want an OperationEventAck", name, m)
					}
					got = m.GetOperationEventAck().GetSeq()
				}
				if got != tail.GetSeq() {
					t.Fatalf("%s: acknowledged up to %d, want %d", name, got, tail.GetSeq())
				}
				s.Close()
			}
		})
	}
}
