package store

import (
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
)

func TestConsoleAliasIndexBackfillsAndPrunes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	now := time.Now()
	canonical, _, err := s.Accept(t.Context(), &Command{ID: "canonical", ServerID: "server", Action: "console", ReceivedAt: now, Console: &ConsoleWrite{Key: "key"}}, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Accept(t.Context(), &Command{ID: "alias", ServerID: "server", Action: "console", ReceivedAt: now, Console: &ConsoleWrite{Key: "key"}}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	// A database written by the pre-index daemon already contains aliases.
	if _, err := s.db.ExecContext(t.Context(), "DROP TABLE console_aliases"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s = openTest(t, dir, 1)
	canonical.Phase, canonical.CompletedAt = "done", now
	canonical.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED
	canonical.Console.State = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN
	if err := s.Commit(t.Context(), nil, []*Command{canonical}, nil); err != nil {
		t.Fatal(err)
	}
	alias, err := s.Command(t.Context(), "alias")
	if err != nil || alias.Result().GetConsole().GetState() != daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN {
		t.Fatal("old alias was not backfilled", alias, err)
	}
	rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN SELECT c.data FROM console_aliases a JOIN commands c ON c.id=a.alias_id WHERE a.canonical_id=?", canonical.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	indexed := false
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		indexed = indexed || strings.Contains(detail, "console_aliases_canonical")
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil || !indexed {
		t.Fatal("alias lookup scans the command journal", err)
	}
	if err := s.Prune(t.Context(), now.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM console_aliases").Scan(&count); err != nil || count != 0 {
		t.Fatal("orphan alias index entries", count, err)
	}
}

func TestConsoleKeyAtomicAcrossConcurrentCommandIDsAndRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	now := time.Now()
	var wg sync.WaitGroup
	results := make(chan *Command, 20)
	for range 20 {
		wg.Go(func() {
			c := &Command{ID: ids.New(ids.Command), ServerID: "server", Action: "console", ReceivedAt: now, Console: &ConsoleWrite{Key: "one-effect", State: daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN}}
			got, _, err := s.Accept(t.Context(), c, now.Add(time.Minute))
			if err != nil {
				t.Error(err)
				return
			}
			results <- got
		})
	}
	wg.Wait()
	close(results)
	var winner *Command
	for c := range results {
		if winner == nil {
			winner = c
		} else if c.Console.AliasOf == "" {
			if winner.Console.AliasOf != "" {
				winner = c
			} else {
				t.Fatal("duplicate effect accepted")
			}
		}
	}
	if winner == nil || winner.Console.AliasOf != "" {
		t.Fatal("no accepted result")
	}
	winner.Phase = "done"
	winner.CompletedAt = now
	winner.Console.State = daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN
	winner.Console.BytesWritten = 17
	winner.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED
	if err := s.Commit(t.Context(), nil, []*Command{winner}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, dir, 1)
	requested := ids.New(ids.Command)
	replay, fresh, err := s.Accept(t.Context(), &Command{ID: requested, ServerID: "server", Action: "console", ReceivedAt: now, Console: &ConsoleWrite{Key: "one-effect"}}, now.Add(time.Minute))
	if err != nil || fresh || replay.ID != requested || replay.Console.AliasOf != winner.ID || replay.Result().GetConsole().GetBytesWritten() != 17 {
		t.Fatalf("restart replay: %v %v %v", replay, fresh, err)
	}
	// Keys are scoped to a server, never globally to unrelated tenants.
	_, fresh, err = s.Accept(t.Context(), &Command{ID: ids.New(ids.Command), ServerID: "neighbor", Action: "console", ReceivedAt: now, Console: &ConsoleWrite{Key: "one-effect"}}, now.Add(time.Minute))
	if err != nil || !fresh {
		t.Fatal("cross-tenant key collision", err)
	}
}
