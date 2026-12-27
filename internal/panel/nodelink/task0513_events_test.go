package nodelink_test

import (
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// A daemon rolled back from v1.13 still has unacknowledged export events in its
// journal (TASK-0511). It repeats them after every reconnect, and the lease and
// download events behind them wait: each one is acknowledged without any
// effect.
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
