package store

import (
	"context"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestOperationEventsIndependentAckAndRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := Open(t.Context(), dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err = s.Commit(ctx, nil, nil, &daemonv1.ServerStateChanged{}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []daemonv1.LeaseEventKind{daemonv1.LeaseEventKind_LEASE_EVENT_KIND_STARTED, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE} {
		if err = s.CommitOperation(ctx, nil, &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_Lease{Lease: &daemonv1.LeaseEvent{Kind: kind, ProcessEnded: kind == daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.Ack(ctx, 1, 1); err != nil {
		t.Fatal(err)
	}
	before, err := s.OperationEvents(ctx, 0, 128)
	if err != nil || len(before) != 2 || before[1].GetSeq() != 2 {
		t.Fatal(before, err)
	}
	if err = s.AckOperation(ctx, 1, 3); err == nil {
		t.Fatal("accepted over-ack")
	}
	if err = s.AckOperation(ctx, 2, 2); err == nil {
		t.Fatal("accepted wrong epoch")
	}
	_ = s.Close()
	s, err = Open(ctx, dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.OperationEvents(ctx, 0, 128)
	if err != nil || len(after) != 2 || !proto.Equal(before[1], after[1]) {
		t.Fatal("lost deadline proof", err)
	}
	if err = s.AckOperation(ctx, 1, 1); err != nil {
		t.Fatal(err)
	}
	left, err := s.OperationEvents(ctx, 0, 128)
	if err != nil || len(left) != 1 || left[0].GetSeq() != 2 {
		t.Fatal(left, err)
	}
	_ = s.Close()
	s, err = Open(ctx, dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err = s.AckOperation(ctx, 1, 2); err == nil {
		t.Fatal("old epoch removed new events")
	}
	if err = s.CommitOperation(ctx, nil, &daemonv1.OperationEvent{}); err != nil {
		t.Fatal(err)
	}
	newEpoch, err := s.OperationEvents(ctx, 0, 128)
	if err != nil || len(newEpoch) != 1 || newEpoch[0].GetSeq() != 1 || newEpoch[0].GetEpoch() != 2 {
		t.Fatal(newEpoch, err)
	}
}

func TestBackupReceiptHelloRetentionAndAtomicProof(t *testing.T) {
	t.Parallel()
	s := openTest(t, t.TempDir(), 1)
	now := time.Now()
	result := &daemonv1.CommandResult{CommandId: "backup", Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, CompletedAt: timestamppb.New(now.Add(-6 * 24 * time.Hour)), Backup: &daemonv1.BackupOutcome{Receipt: &daemonv1.BackupReceipt{SnapshotId: "snapshot", ExitCode: 3}}}
	b, err := proto.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	c := &Command{ID: "backup", Action: "backup", Phase: "done", CompletedAt: result.CompletedAt.AsTime(), Backup: &BackupAttempt{ID: "attempt", Result: b}}
	if err = s.CommitOperation(t.Context(), c, &daemonv1.OperationEvent{}); err != nil {
		t.Fatal(err)
	}
	_, commands, _, err := s.Snapshot(t.Context())
	if err != nil || len(commands) != 1 || !proto.Equal(commands[0].Result(), result) {
		t.Fatal("receipt not retained for Hello", err)
	}
}
