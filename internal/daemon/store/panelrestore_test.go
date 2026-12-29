package store

import (
	"errors"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
)

func withSpec(t *testing.T, s *Store, generation uint64, state daemonv1.ServerState) *Server {
	t.Helper()
	server := &Server{ID: ids.New(ids.Server), State: state}
	server.Spec = specOf(t, server.ID, generation)
	if err := s.Commit(t.Context(), server, nil, nil); err != nil {
		t.Fatal(err)
	}
	return server
}

func specOf(t *testing.T, id string, generation uint64) []byte {
	t.Helper()
	spec, err := proto.Marshal(&daemonv1.ServerSpec{ServerId: id, Generation: generation})
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func read(t *testing.T, s *Store, id string) *Server {
	t.Helper()
	servers, err := s.Servers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, server := range servers {
		if server.ID == id {
			return server
		}
	}
	t.Fatal("no server", id)
	return nil
}

// EventAfter stores an event only if none follows the number yet. It has the
// present state of a server that is up, or else of one that is not.
//
// Task: TASK-0717 AC-01, AC-03
func TestEventAfter(t *testing.T) {
	ctx, s := t.Context(), openTest(t, t.TempDir(), 1)
	events := func(after uint64) []*daemonv1.ServerStateChanged {
		t.Helper()
		list, err := s.Events(ctx, after, 128)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	if err := s.EventAfter(ctx, 0); err != nil || len(events(0)) != 0 {
		t.Fatal("a node without a server:", err, events(0))
	}
	if err := s.Commit(ctx, &Server{ID: ids.New(ids.Server)}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.EventAfter(ctx, 0); err != nil || len(events(0)) != 0 {
		t.Fatal("a server without a spec:", err, events(0))
	}
	offline := withSpec(t, s, 3, daemonv1.ServerState_SERVER_STATE_OFFLINE)
	if err := s.EventAfter(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if got := events(0); len(got) != 1 || got[0].GetSeq() != 1 || got[0].GetServerId() != offline.ID || got[0].GetState() != offline.State || got[0].GetObservedGeneration() != 3 || got[0].GetExitReason() != 0 {
		t.Fatal(got)
	}
	running := withSpec(t, s, 8, daemonv1.ServerState_SERVER_STATE_RUNNING)
	if err := s.EventAfter(ctx, 0); err != nil || len(events(0)) != 1 {
		t.Fatal("an event follows already:", err, events(0))
	}
	if err := s.EventAfter(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got := events(1); len(got) != 1 || got[0].GetServerId() != running.ID || got[0].GetState() != running.State || got[0].GetObservedGeneration() != 8 {
		t.Fatal(got)
	}
	// The number counts, not the row: a confirmed event is enough, too.
	if err := errors.Join(s.Ack(ctx, 1, 2), s.EventAfter(ctx, 1)); err != nil || len(events(0)) != 0 {
		t.Fatal(err, events(0))
	}
}

// While the panel is away the event takes no room that a stop needs.
//
// Task: TASK-0717 AC-01
func TestEventAfterLeavesTheReservedRoom(t *testing.T) {
	ctx, s := t.Context(), openTest(t, t.TempDir(), 1)
	withSpec(t, s, 1, daemonv1.ServerState_SERVER_STATE_RUNNING)
	if _, err := s.db.ExecContext(ctx, "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?) INSERT INTO events(seq,data) SELECT i,x'00' FROM n", AdmissionLimit); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE meta SET seq=? WHERE id=1", AdmissionLimit); err != nil {
		t.Fatal(err)
	}
	if err := s.EventAfter(ctx, AdmissionLimit); err != nil {
		t.Fatal(err)
	}
	if last, _, err := s.Cursor(ctx); err != nil || last != AdmissionLimit {
		t.Fatal(last, err)
	}
}

// After a restore each spec is marked until the panel sends one. The mark stays
// over a restart of halvod, and over a commit of a server that was read before
// the restore. A spec that was asked for before the restore does not clear it.
//
// Task: TASK-0717 AC-02
func TestSpecIsMarkedUntilThePanelSendsOne(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	s := openTest(t, dir, 1)
	server, other := withSpec(t, s, 3, daemonv1.ServerState_SERVER_STATE_RUNNING), withSpec(t, s, 3, daemonv1.ServerState_SERVER_STATE_OFFLINE)
	empty := &Server{ID: ids.New(ids.Server)}
	if err := s.Commit(ctx, empty, nil, nil); err != nil {
		t.Fatal(err)
	}
	held, asked := read(t, s, server.ID), s.Restores()
	if s.SpecStale(held) {
		t.Fatal("marked without a restore")
	}
	if err := s.PanelRestored(ctx); err != nil {
		t.Fatal(err)
	}
	if !s.SpecStale(held) || !s.SpecStale(read(t, s, other.ID)) || s.SpecStale(read(t, s, empty.ID)) {
		t.Fatal("marks after a restore")
	}
	held.State = daemonv1.ServerState_SERVER_STATE_STOPPING
	if err := s.Commit(ctx, held, nil, nil); err != nil {
		t.Fatal(err)
	}
	held.Adopt(specOf(t, server.ID, 4), asked)
	if err := s.Commit(ctx, held, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = openTest(t, dir, 1)
	if s.Restores() != 0 {
		t.Fatal("restores of the new process", s.Restores())
	}
	held = read(t, s, server.ID)
	if !s.SpecStale(held) || held.State != daemonv1.ServerState_SERVER_STATE_STOPPING {
		t.Fatal("the mark is gone after a restart", held)
	}
	held.Adopt(specOf(t, server.ID, 2), s.Restores())
	if err := s.Commit(ctx, held, nil, nil); err != nil {
		t.Fatal(err)
	}
	if s.SpecStale(held) || s.SpecStale(read(t, s, server.ID)) || !s.SpecStale(read(t, s, other.ID)) {
		t.Fatal("marks after the panel sent a spec")
	}
	if err := s.PanelRestored(ctx); err != nil || !s.SpecStale(read(t, s, server.ID)) {
		t.Fatal("not marked by the next restore", err)
	}
}

// A new enrollment can be with a restored panel, too.
//
// Task: TASK-0717 AC-02
func TestANewEnrollmentMarksTheSpecs(t *testing.T) {
	dir := t.TempDir()
	s := enrolled(t, dir, "key", 1)
	server := withSpec(t, s, 3, daemonv1.ServerState_SERVER_STATE_OFFLINE)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = enrolled(t, dir, "key", 1)
	if s.SpecStale(read(t, s, server.ID)) {
		t.Fatal("marked by the same enrollment")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = enrolled(t, dir, "another key", 1)
	if !s.SpecStale(read(t, s, server.ID)) {
		t.Fatal("not marked by a new enrollment")
	}
}

// After a restore of the panel, and with a new enrollment, the next settings of
// the node count although their revision is lower. The stored values stay until
// then. Without either, and after the next ones, older settings are ignored.
//
// Task: TASK-0717 AC-02
func TestSettingsCountAgain(t *testing.T) {
	settings := func(revision uint64, reserve uint32) *daemonv1.NodeSettings {
		return &daemonv1.NodeSettings{SettingsRevision: revision, MemoryReserveMib: reserve}
	}
	for name, again := range map[string]func(*testing.T, *Store, string) *Store{
		"a restore": func(t *testing.T, s *Store, _ string) *Store {
			if err := s.PanelRestored(t.Context()); err != nil {
				t.Fatal(err)
			}
			return s
		},
		"a new enrollment": func(t *testing.T, s *Store, dir string) *Store {
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			return enrolled(t, dir, "another key", 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := enrolled(t, dir, "key", 1)
			give := func(revision uint64, reserve uint32) {
				t.Helper()
				if err := s.SetNodeSettings(t.Context(), settings(revision, reserve)); err != nil {
					t.Fatal(err)
				}
			}
			want := func(what string, revision uint64, reserve uint32) {
				t.Helper()
				if got, err := s.NodeSettings(t.Context()); err != nil || !proto.Equal(got, settings(revision, reserve)) {
					t.Fatalf("%s: %v %v", what, got, err)
				}
			}
			give(7, 700)
			give(5, 500)
			want("nothing was restored", 7, 700)
			s = again(t, s, dir)
			want("before the settings of the panel", 0, 700)
			give(5, 500)
			want("the settings of the panel", 5, 500)
			give(4, 400)
			want("older ones", 5, 500)
		})
	}
}

// A delivery that leaves the node without settings in force has revision 0. The
// panel refuses that answer and every Hello with it, so it goes out as a failure,
// also one that halvod 1.0.0-beta.1 has stored.
//
// Task: TASK-0717
func TestStoredAnswerWithoutARevision(t *testing.T) {
	c := &Command{ID: ids.New(ids.Command), Action: "node-settings", Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, NodeSettingsRevision: new(uint64(0))}
	if r := c.Result(); r.GetNodeSettings() != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || r.GetErrorCode() != "network_unavailable" {
		t.Fatal(r)
	}
	c.NodeSettingsRevision = new(uint64(3))
	if r := c.Result(); r.GetNodeSettings().GetSettingsRevision() != 3 || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(r)
	}
}

// A restore is stored as a whole or not at all: with a part of it, nothing would
// show the next session that the rest is missing.
//
// Task: TASK-0717 AC-02
func TestRestoreIsStoredAsAWhole(t *testing.T) {
	ctx := t.Context()
	s := openTest(t, t.TempDir(), 1)
	server, user := withSpec(t, s, 3, daemonv1.ServerState_SERVER_STATE_RUNNING), ids.New(ids.User)
	if err := s.SetNodeSettings(ctx, &daemonv1.NodeSettings{SettingsRevision: 7}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ApplyRevocations(ctx, []RevocationEntry{{Seq: 1, UserID: user, AuthVersion: 4}}, 1, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	want := func(when string, restored bool) {
		t.Helper()
		settings, err := s.NodeSettings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		mark, err := s.Watermark(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.SpecStale(read(t, s, server.ID)); got != restored {
			t.Errorf("%s: the spec is marked: %t", when, got)
		}
		if got := settings.GetSettingsRevision() == 0; got != restored {
			t.Errorf("%s: revision %d", when, settings.GetSettingsRevision())
		}
		if got := mark.Restarted && mark.Cursor == 0 && len(mark.Users) == 0; got != restored {
			t.Errorf("%s: revocations %+v", when, mark)
		}
	}
	for _, table := range []string{"UPDATE ON servers", "UPDATE ON node_settings", "INSERT ON revocation_restart", "UPDATE ON revocation_meta"} {
		if _, err := s.db.ExecContext(ctx, "CREATE TRIGGER broken BEFORE "+table+" BEGIN SELECT RAISE(ABORT,'disk full'); END"); err != nil {
			t.Fatal(err)
		}
		if err := s.PanelRestored(ctx); err == nil {
			t.Fatal(table, "does not fail")
		}
		if _, err := s.db.ExecContext(ctx, "DROP TRIGGER broken"); err != nil {
			t.Fatal(err)
		}
		want(table, false)
	}
	if err := s.PanelRestored(ctx); err != nil {
		t.Fatal(err)
	}
	want("restored", true)
}
