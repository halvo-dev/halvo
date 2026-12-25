package store

import (
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
)

func TestRestoreFencesQuarantinesCorruptRowWithoutLosingHealthyRows(t *testing.T) {
	t.Parallel()
	s, err := Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for _, id := range []string{"bad", "healthy"} {
		if err = s.SaveRestore(t.Context(), &RestoreJournal{ServerID: id, CommandID: id}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.db.ExecContext(t.Context(), "UPDATE write_fences SET data=? WHERE server_id=?", "{", "bad"); err != nil {
		t.Fatal(err)
	}
	rows, err := s.RestoreFences(t.Context())
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	if !rows[0].Corrupt || !rows[0].Blocked || rows[0].ServerID != "bad" || rows[1].Corrupt || rows[1].ServerID != "healthy" {
		t.Fatal(rows)
	}
	if _, err = s.RestoreFence(t.Context(), "bad"); err == nil {
		t.Fatal("poisoned journal was silently replaced")
	}
	if err = s.ClearRestoreForDelete(t.Context(), "bad"); err != nil {
		t.Fatal("corrupt fence blocks deletion", err)
	}
	if j, e := s.RestoreFence(t.Context(), "bad"); e != nil || j != nil {
		t.Fatal(j, e)
	}
	if j, e := s.RestoreFence(t.Context(), "healthy"); e != nil || j == nil {
		t.Fatal("foreign row removed", j, e)
	}
}

func TestAttackCorruptRestoreFenceIsLocalDuringPruning(t *testing.T) {
	t.Parallel()
	s, err := Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	old := time.Now().Add(-30 * 24 * time.Hour)
	var commands []*Command
	for range 2 {
		c := &Command{ID: ids.New(ids.Command), ServerID: ids.New(ids.Server), Action: "restore", ReceivedAt: old}
		if _, _, err = s.Accept(t.Context(), c, old.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		c.Phase, c.CompletedAt = "done", old
		if err = s.CommitOperation(t.Context(), c, nil); err != nil {
			t.Fatal(err)
		}
		commands = append(commands, c)
	}
	bad, healthy := commands[0], commands[1]
	if _, err = s.db.ExecContext(t.Context(), "INSERT INTO write_fences(server_id,data) VALUES (?,?)", bad.ServerID, "{"); err != nil {
		t.Fatal(err)
	}
	if err = s.Prune(t.Context(), time.Now()); err != nil {
		t.Fatal("one corrupt restore stopped maintenance", err)
	}
	if c, err := s.Command(t.Context(), bad.ID); err != nil || c == nil {
		t.Fatal("lost uncertain server evidence", c, err)
	}
	if c, err := s.Command(t.Context(), healthy.ID); err != nil || c != nil {
		t.Fatal("other server pruning was blocked", c, err)
	}
}

func TestRestoreFenceRetainsCommandPastNormalReceiptLifetime(t *testing.T) {
	t.Parallel()
	s, err := Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	old := time.Now().Add(-30 * 24 * time.Hour)
	c := &Command{ID: ids.New(ids.Command), ServerID: ids.New(ids.Server), Action: "restore", ReceivedAt: old}
	if _, _, err = s.Accept(t.Context(), c, old.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	c.Phase = "done"
	c.CompletedAt = old
	j := &RestoreJournal{ServerID: c.ServerID, CommandID: c.ID, FenceID: ids.New(ids.Restore), Failed: true}
	if err = s.SaveRestore(t.Context(), j, c); err != nil {
		t.Fatal(err)
	}
	if err = s.Prune(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, e := s.Command(t.Context(), c.ID); e != nil || got == nil {
		t.Fatal("retained fence lost its recovery command", got, e)
	}
	if err = s.ClearRestore(t.Context(), j.ServerID, j.FenceID); err != nil {
		t.Fatal(err)
	}
	if err = s.Prune(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, e := s.Command(t.Context(), c.ID); e != nil || got != nil {
		t.Fatal("released fence prevented ordinary pruning", got, e)
	}
}
