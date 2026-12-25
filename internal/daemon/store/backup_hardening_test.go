package store

import (
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/proto"
)

func TestOnlyBackupResultsGetSevenDayHelloRetention(t *testing.T) {
	t.Parallel()
	s := openTest(t, t.TempDir(), 1)
	for _, fixture := range []struct {
		id, action string
		age        time.Duration
	}{
		{"old-backup", "backup", 6 * 24 * time.Hour},
		{"old-management", "backup-management", 2 * time.Hour},
		{"recent-management", "backup-management", 30 * time.Minute},
	} {
		result := &daemonv1.CommandResult{CommandId: fixture.id, Snapshots: &daemonv1.SnapshotList{NextCursor: "bounded-page"}}
		if fixture.action == "backup" {
			result.Backup = &daemonv1.BackupOutcome{Receipt: &daemonv1.BackupReceipt{SnapshotId: "snapshot"}}
		}
		b, err := proto.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		c := &Command{ID: fixture.id, Action: fixture.action, Phase: "done", CompletedAt: time.Now().Add(-fixture.age), Backup: &BackupAttempt{ID: fixture.id, Result: b}}
		if err = s.CommitOperation(t.Context(), c, nil); err != nil {
			t.Fatal(err)
		}
	}
	_, commands, _, err := s.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, c := range commands {
		listed[c.ID] = true
	}
	if !listed["old-backup"] || !listed["recent-management"] || listed["old-management"] {
		t.Fatal(listed)
	}
}

func TestFullOperationBufferStillPersistsTerminalProofAndRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := Open(t.Context(), dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.ExecContext(t.Context(), `WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<?) INSERT INTO operation_events SELECT x,x'' FROM n`, EventLimit); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.ExecContext(t.Context(), "UPDATE operation_meta SET seq=? WHERE id=1", EventLimit); err != nil {
		t.Fatal(err)
	}
	lease := func(kind daemonv1.LeaseEventKind, ended bool) *daemonv1.OperationEvent {
		return &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_Lease{Lease: &daemonv1.LeaseEvent{AttemptId: "attempt", Kind: kind, ProcessEnded: ended}}}
	}
	if err = s.CommitOperation(t.Context(), nil, lease(daemonv1.LeaseEventKind_LEASE_EVENT_KIND_RENEWED, false)); err != nil {
		t.Fatal("redundant renewal must not fail writer", err)
	}
	c := &Command{ID: "backup", Action: "backup", Phase: "done", CompletedAt: time.Now(), Backup: &BackupAttempt{ID: "attempt", Fenced: true}}
	if err = s.CommitOperation(t.Context(), c, lease(daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE, true)); err != nil {
		t.Fatal("deadline proof lost", err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(t.Context(), dir, 1)
	if err != nil {
		t.Fatal("restart blocked by full buffer", err)
	}
	defer func() { _ = s.Close() }()
	if err = s.CommitOperation(t.Context(), c, lease(daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED, true)); err != nil {
		t.Fatal("startup fencing blocked", err)
	}
	events, err := s.OperationEvents(t.Context(), EventLimit, 128)
	if err != nil || len(events) != 2 || events[0].GetSeq() != EventLimit+1 || !events[1].GetLease().GetProcessEnded() {
		t.Fatal(events, err)
	}
}
