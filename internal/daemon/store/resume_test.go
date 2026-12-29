package store

import (
	"errors"
	"slices"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// A panel that was restored from an older dump names a lower number than it
// confirmed. The events that are left go on from there, in their order and with
// their content, also after a restart of halvod (TASK-0713).
func TestResumeAfterThePanelWentBack(t *testing.T) {
	t.Parallel()
	ctx, dir := t.Context(), t.TempDir()
	s := openTest(t, dir, 7)
	commit := func(id string) {
		t.Helper()
		if err := s.Commit(ctx, nil, nil, &daemonv1.ServerStateChanged{ServerId: id, State: daemonv1.ServerState_SERVER_STATE_RUNNING}); err != nil {
			t.Fatal(err)
		}
		if err := s.CommitOperation(ctx, nil, &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_Lease{Lease: &daemonv1.LeaseEvent{AttemptId: id}}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		commit(id)
	}
	type numbered struct {
		id  string
		seq uint64
	}
	check := func(step string, seq, ack uint64, want ...numbered) {
		t.Helper()
		var states, operations []numbered
		events, err := s.Events(ctx, ack, 128)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if e.GetEpoch() != 7 || e.GetState() != daemonv1.ServerState_SERVER_STATE_RUNNING {
				t.Fatalf("%s: event %v", step, e)
			}
			states = append(states, numbered{e.GetServerId(), e.GetSeq()})
		}
		leases, err := s.OperationEvents(ctx, ack, 128)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range leases {
			if e.GetEpoch() != 7 {
				t.Fatalf("%s: operation event %v", step, e)
			}
			operations = append(operations, numbered{e.GetLease().GetAttemptId(), e.GetSeq()})
		}
		gotSeq, gotAck, err := s.Cursor(ctx)
		if err != nil || gotSeq != seq || gotAck != ack || !slices.Equal(states, want) || !slices.Equal(operations, want) {
			t.Fatalf("%s: cursor (%d, %d), events %v, operations %v, %v; want (%d, %d) and %v", step, gotSeq, gotAck, states, operations, err, seq, ack, want)
		}
	}
	resume := func(step string, epoch, seq uint64, wantBack bool) {
		t.Helper()
		back, err := s.Resume(ctx, epoch, seq)
		if err != nil || back != wantBack {
			t.Fatalf("%s: back %t, %v", step, back, err)
		}
		if back, err = s.ResumeOperations(ctx, epoch, seq); err != nil || back != wantBack {
			t.Fatalf("%s: operations back %t, %v", step, back, err)
		}
	}
	resume("an ordinary answer confirms", 7, 3, false)
	check("an ordinary answer confirms", 5, 3, numbered{"d", 4}, numbered{"e", 5})
	resume("the same answer again", 7, 3, false)
	check("the same answer again", 5, 3, numbered{"d", 4}, numbered{"e", 5})

	resume("the panel went back", 7, 1, true)
	check("the panel went back", 3, 1, numbered{"d", 2}, numbered{"e", 3})
	resume("the next connection", 7, 1, false)
	_ = s.Close()
	s = openTest(t, dir, 7)
	check("after a restart", 3, 1, numbered{"d", 2}, numbered{"e", 3})
	commit("f")
	check("a new event", 4, 1, numbered{"d", 2}, numbered{"e", 3}, numbered{"f", 4})
	resume("the panel has them", 7, 4, false)
	check("the panel has them", 4, 4)

	resume("a panel without any event", 7, 0, true)
	check("a panel without any event", 0, 0)
	commit("g")
	check("the first event for it", 1, 0, numbered{"g", 1})

	// Another epoch or a number that was never given changes nothing.
	for _, f := range []func(epoch, seq uint64) (bool, error){
		func(epoch, seq uint64) (bool, error) { return s.Resume(ctx, epoch, seq) },
		func(epoch, seq uint64) (bool, error) { return s.ResumeOperations(ctx, epoch, seq) },
	} {
		if back, err := f(6, 0); back || !errors.Is(err, runtime.Failure("node_auth_failed")) {
			t.Fatalf("another epoch: %t, %v", back, err)
		}
		if back, err := f(7, 2); back || err == nil {
			t.Fatalf("a number that no event has: %t, %v", back, err)
		}
	}
	check("nothing changed", 1, 0, numbered{"g", 1})
}

// One event that cannot be read leaves all numbers as they were.
func TestResumeIsAllOrNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTest(t, t.TempDir(), 1)
	for range 4 {
		if err := s.Commit(ctx, nil, nil, &daemonv1.ServerStateChanged{ServerId: "a"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Ack(ctx, 1, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE events SET data=x'ff' WHERE seq=4"); err != nil {
		t.Fatal(err)
	}
	if back, err := s.Resume(ctx, 1, 0); back || err == nil {
		t.Fatalf("a damaged event: %t, %v", back, err)
	}
	seq, ack, err := s.Cursor(ctx)
	if err != nil || seq != 4 || ack != 2 {
		t.Fatalf("cursor (%d, %d), %v", seq, ack, err)
	}
	var numbers string
	if err = s.db.QueryRowContext(ctx, "SELECT group_concat(seq) FROM events").Scan(&numbers); err != nil || numbers != "3,4" {
		t.Fatalf("events %s, %v", numbers, err)
	}
}
