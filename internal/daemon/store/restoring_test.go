package store_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/store/storetest"
	"github.com/halvo/halvo/internal/shared/ids"
)

func openStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	s, err := store.Open(t.Context(), dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// edit changes the database without the store.
func edit(t *testing.T, dir, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// restoring asks while a transaction is held open.
func restoring(t *testing.T, s *store.Store, id string) bool {
	t.Helper()
	release := storetest.Hold(t, s)
	defer release()
	answer := make(chan bool, 1)
	go func() {
		is, err := s.Restoring(context.Background(), id)
		if err != nil {
			t.Error(err)
		}
		answer <- is
	}()
	select {
	case is := <-answer:
		return is
	case <-time.After(5 * time.Second):
		t.Error("Restoring waits for the database")
		return false
	}
}

// Task: TASK-0686 AC-02
func TestRestoringFollowsTheFence(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openStore(t, dir)
	id, other := ids.New(ids.Server), ids.New(ids.Server)
	j := &store.RestoreJournal{ServerID: id, FenceID: ids.New(ids.Restore)}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	expect := func(what string, want bool) {
		t.Helper()
		if got := restoring(t, s, id); got != want {
			t.Errorf("%s: %v", what, got)
		}
		if restoring(t, s, other) {
			t.Errorf("%s: another server is restoring", what)
		}
	}
	// read is the one call after a failed write that reads the row.
	read := func(what string, want bool) {
		t.Helper()
		if got, err := s.Restoring(t.Context(), id); err != nil || got != want {
			t.Errorf("%s: %v, %v", what, got, err)
		}
		expect(what, want)
	}

	expect("no restore", false)
	if s.SaveRestore(ended, j, nil) == nil {
		t.Fatal("saved with an ended context")
	}
	if _, err := s.Restoring(ended, id); err == nil {
		t.Error("a row that cannot be read counts as no fence")
	}
	read("the first write failed", false)
	if s.ClearRestore(ended, id, j.FenceID) == nil {
		t.Fatal("cleared with an ended context")
	}
	expect("a failed delete without a fence", false)

	if err := s.SaveRestore(t.Context(), j, nil); err != nil {
		t.Fatal(err)
	}
	expect("saved", true)
	if s.SaveRestore(ended, j, nil) == nil {
		t.Fatal("saved with an ended context")
	}
	read("a later write failed", true)
	if err := s.ClearRestore(t.Context(), id, ids.New(ids.Restore)); err != nil {
		t.Fatal(err)
	}
	expect("another fence cleared", true)
	if s.ClearRestore(ended, id, j.FenceID) == nil {
		t.Fatal("cleared with an ended context")
	}
	read("the delete failed", true)
	if s.ClearRestore(ended, id, j.FenceID) == nil {
		t.Fatal("cleared with an ended context")
	}
	edit(t, dir, "DELETE FROM write_fences WHERE server_id=?", id)
	read("the delete reported an error, but the row is gone", false)
	if err := s.SaveRestore(t.Context(), j, nil); err != nil {
		t.Fatal(err)
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, dir)
	expect("after a restart", true)
	if err := s.ClearRestore(t.Context(), id, j.FenceID); err != nil {
		t.Fatal(err)
	}
	expect("cleared", false)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, dir)
	expect("cleared, after a restart", false)
}

// A row that cannot be read is a fence, too, until the server is deleted.
//
// Task: TASK-0686 AC-02
func TestRestoringWithACorruptFence(t *testing.T) {
	t.Parallel()
	dir, id := t.TempDir(), ids.New(ids.Server)
	if err := openStore(t, dir).Close(); err != nil {
		t.Fatal(err)
	}
	edit(t, dir, "INSERT INTO write_fences(server_id,data) VALUES (?,'{')", id)
	s := openStore(t, dir)
	if !restoring(t, s, id) {
		t.Error("the corrupt fence is ignored")
	}
	if err := s.ClearRestoreForDelete(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if restoring(t, s, id) {
		t.Error("the deleted fence still counts")
	}
}
