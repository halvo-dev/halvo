package store

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"google.golang.org/protobuf/proto"
)

func openTest(t *testing.T, dir string, epoch uint64) *Store {
	t.Helper()
	s, err := Open(t.Context(), dir, epoch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestHelloSnapshotIsAtomicWithConcurrentTransitions(t *testing.T) {
	t.Parallel()
	s := openTest(t, t.TempDir(), 1)
	ctx := t.Context()
	done := make(chan error, 1)
	go func() {
		for i := uint64(1); i <= 100; i++ {
			server := &Server{ID: "server", ContainerID: strconv.FormatUint(i, 10)}
			command := &Command{ID: "command", Generation: i, Phase: "done", CompletedAt: time.Now()}
			if err := s.Commit(ctx, server, []*Command{command}, &daemonv1.ServerStateChanged{}); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for {
		servers, commands, seq, err := s.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if seq > 0 {
			if len(servers) != 1 || len(commands) != 1 || servers[0].ContainerID != strconv.FormatUint(seq, 10) || commands[0].Generation != seq {
				t.Fatal("torn Hello snapshot", seq, servers, commands)
			}
		}
		if seq == 100 {
			break
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestOrderedEventsReconnectEpochAndAtomicity(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "state")
	s := openTest(t, dir, 1)
	for _, id := range []string{"a", "b", "a", "b"} {
		event := &daemonv1.ServerStateChanged{ServerId: id, State: daemonv1.ServerState_SERVER_STATE_RUNNING}
		if err := s.Commit(t.Context(), nil, nil, event); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Ack(t.Context(), 1, 2); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s = openTest(t, dir, 1)
	events, err := s.Events(t.Context(), 2, 100)
	if err != nil || len(events) != 2 || events[0].GetSeq() != 3 || events[1].GetSeq() != 4 || events[0].GetServerId() != "a" {
		t.Fatalf("ordered replay: %v %v", events, err)
	}
	if err = s.Ack(t.Context(), 2, 4); !errors.Is(err, runtime.Failure("node_auth_failed")) {
		t.Fatalf("foreign epoch ack: %v", err)
	}
	if err = s.Ack(t.Context(), 1, 5); err == nil {
		t.Fatal("accepted future ack")
	}
	_ = s.Close()
	s = openTest(t, dir, 2)
	seq, ack, err := s.Cursor(t.Context())
	if err != nil || seq != 0 || ack != 0 {
		t.Fatalf("epoch reset: %d %d %v", seq, ack, err)
	}
	event := &daemonv1.ServerStateChanged{ServerId: "a"}
	if err = s.Commit(t.Context(), nil, nil, event); err != nil || event.GetEpoch() != 2 || event.GetSeq() != 1 {
		t.Fatalf("new epoch: %v %v", event, err)
	}
}

func TestDedupBeforeExpiryRetentionAndDeadlinePersistence(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	now := time.Now()
	c := &Command{ID: "command", Action: "start", ReceivedAt: now, StartDeadline: now.Add(time.Minute), ExecutionDeadline: now.Add(70 * time.Second)}
	if _, fresh, err := s.Accept(t.Context(), c, now.Add(time.Second)); err != nil || !fresh {
		t.Fatal(fresh, err)
	}
	duplicate := &Command{ID: c.ID, ReceivedAt: now.Add(time.Hour)}
	got, fresh, err := s.Accept(t.Context(), duplicate, now.Add(time.Second))
	if err != nil || fresh || !got.StartDeadline.Equal(c.StartDeadline) {
		t.Fatal(got, fresh, err)
	}
	c.Phase = "done"
	c.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED
	c.CompletedAt = now
	if err = s.Commit(t.Context(), nil, []*Command{c}, nil); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s = openTest(t, dir, 1)
	got, fresh, err = s.Accept(t.Context(), duplicate, now)
	if err != nil || fresh || got.Phase != "done" {
		t.Fatal(got, fresh, err)
	}
	if err = s.Prune(t.Context(), now.Add(6*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err = s.Command(t.Context(), c.ID); err != nil || got == nil {
		t.Fatal("pruned before seven days", err)
	}
	if err = s.Prune(t.Context(), now.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err = s.Command(t.Context(), c.ID); err != nil || got != nil {
		t.Fatal("not pruned", err)
	}
	_, _, err = s.Accept(t.Context(), duplicate, now)
	if !errors.Is(err, runtime.Failure("command_expired")) {
		t.Fatal(err)
	}
}

func seedEvents(t *testing.T, s *Store, n int) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	statement, err := tx.PrepareContext(ctx, "INSERT INTO events VALUES (?,?)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = statement.Close() }()
	for i := 1; i <= n; i++ {
		b, e := proto.Marshal(&daemonv1.ServerStateChanged{Seq: uint64(i), Epoch: 1})
		if e != nil {
			t.Fatal(e)
		}
		if _, e = statement.ExecContext(ctx, i, b); e != nil {
			t.Fatal(e)
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE meta SET seq=? WHERE id=1", n); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryNotificationsCannotConsumeReservedEventHeadroom(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	ctx := t.Context()
	seedEvents(t, s, AdmissionLimit-1)
	command := &Command{ID: "accepted-start", Action: "start", ReceivedAt: time.Now()}
	if _, _, err := s.Accept(ctx, command, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	server := &Server{ID: "server", State: daemonv1.ServerState_SERVER_STATE_RUNNING, RecoveryPending: true}
	for range 10 {
		if err := s.CommitRecovery(ctx, server, &daemonv1.ServerStateChanged{ServerId: server.ID, State: server.State}); err != nil {
			t.Fatal(err)
		}
		if !server.RecoveryPending {
			t.Fatal("recovery consumed an accepted command reservation")
		}
	}
	seq, _, _ := s.Cursor(ctx)
	if seq != AdmissionLimit-1 {
		t.Fatal("recovery used reserved headroom", seq)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, dir, 1)
	servers, err := s.Servers(ctx)
	if err != nil || len(servers) != 1 || !servers[0].RecoveryPending || servers[0].ObservationFailed {
		t.Fatal("deferred notification was not durable", servers, err)
	}
	for _, state := range []daemonv1.ServerState{daemonv1.ServerState_SERVER_STATE_STOPPING, daemonv1.ServerState_SERVER_STATE_OFFLINE} {
		server.State = state
		if err = s.Commit(ctx, server, nil, &daemonv1.ServerStateChanged{ServerId: server.ID, State: state}); err != nil {
			t.Fatal("stop/exit lost reserved capacity", err)
		}
	}
	seq, _, _ = s.Cursor(ctx)
	if err = s.Ack(ctx, 1, seq); err != nil {
		t.Fatal(err)
	}
	if err = s.CommitRecovery(ctx, server, &daemonv1.ServerStateChanged{ServerId: server.ID, State: server.State}); err != nil {
		t.Fatal(err)
	}
	if server.RecoveryPending {
		t.Fatal("recovery did not resume after acknowledgement")
	}
	after, _, _ := s.Cursor(ctx)
	if after != seq+1 {
		t.Fatal("deferred recovery was not emitted exactly once", after, seq)
	}
}

// AC: SPEC-0001 AC-34a
func TestAttackEventAdmissionReservesStopsForAllServers(t *testing.T) {
	t.Parallel()
	s := openTest(t, t.TempDir(), 1)
	seedEvents(t, s, 99199)
	now := time.Now()
	accepted := &Command{ID: "last-start", Action: "start", ReceivedAt: now}
	if _, _, err := s.Accept(t.Context(), accepted, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"start", "create"} {
		_, _, err := s.Accept(t.Context(), &Command{ID: action, Action: action, ReceivedAt: now}, now.Add(time.Minute))
		if !errors.Is(err, runtime.Failure("event_buffer_full")) {
			t.Fatal("admission must include pending reservations", err)
		}
	}
	if err := s.Commit(t.Context(), nil, []*Command{accepted}, &daemonv1.ServerStateChanged{ServerId: "last"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		for _, state := range []daemonv1.ServerState{daemonv1.ServerState_SERVER_STATE_STOPPING, daemonv1.ServerState_SERVER_STATE_OFFLINE} {
			if err := s.Commit(t.Context(), nil, nil, &daemonv1.ServerStateChanged{State: state}); err != nil {
				t.Fatal(err)
			}
		}
	}
	seq, _, err := s.Cursor(t.Context())
	if err != nil || seq != 99400 {
		t.Fatalf("stops/exits dropped: %d %v", seq, err)
	}
	for seq < EventLimit {
		if err = s.Commit(t.Context(), nil, nil, &daemonv1.ServerStateChanged{}); err != nil {
			t.Fatal(err)
		}
		seq++
	}
	if err = s.Commit(t.Context(), nil, nil, &daemonv1.ServerStateChanged{}); !errors.Is(err, runtime.Failure("event_buffer_full")) {
		t.Fatal("hard limit exceeded", err)
	}
	seq, _, err = s.Cursor(t.Context())
	if err != nil || seq != EventLimit {
		t.Fatal(seq, err)
	}
}

func TestReadinessResultAndEventShareTransaction(t *testing.T) {
	t.Parallel()
	s := openTest(t, t.TempDir(), 1)
	seedEvents(t, s, EventLimit)
	c := &Command{ID: "start", Action: "start", Phase: "waiting_ready"}
	if err := s.Commit(t.Context(), nil, []*Command{c}, nil); err != nil {
		t.Fatal(err)
	}
	c.Phase = "done"
	c.ReadyAt = time.Now()
	c.CompletedAt = c.ReadyAt
	err := s.Commit(t.Context(), &Server{ID: "server", ReadyAt: c.ReadyAt}, []*Command{c}, &daemonv1.ServerStateChanged{})
	if !errors.Is(err, runtime.Failure("event_buffer_full")) {
		t.Fatal(err)
	}
	got, err := s.Command(t.Context(), c.ID)
	if err != nil || got.Phase != "waiting_ready" || !got.ReadyAt.IsZero() {
		t.Fatal("partial readiness commit", got, err)
	}
	servers, err := s.Servers(t.Context())
	if err != nil || len(servers) != 0 {
		t.Fatal("partial server commit", servers, err)
	}
}
