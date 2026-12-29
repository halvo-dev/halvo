package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

const writeBeside = "INSERT INTO node_settings_applied VALUES (1,'1') ON CONFLICT(id) DO UPDATE SET revision=revision+1"

// besideTest is the connection of a command that waits for nothing, so that a
// test sees at once who has the lock of the writer.
func besideTest(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "daemon.db")+"?_txlock=immediate&_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	return db
}

// A transaction of the daemon that has read something still gets to write: no
// command writes in between.
//
// Task: TASK-0721 AC-01
func TestCommandCannotWriteInsideATransaction(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, beside := openTest(t, dir, 1), besideTest(t, dir)
	refused := false
	err := s.commitWith(t.Context(), nil, nil, nil, false, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(t.Context(), "SELECT count(*) FROM servers").Scan(&n); err != nil {
			return err
		}
		_, err := beside.ExecContext(t.Context(), writeBeside)
		refused = err != nil
		_, err = tx.ExecContext(t.Context(), "INSERT INTO servers VALUES ('server','{}')")
		return err
	})
	if err != nil || !refused {
		t.Errorf("the daemon: %v, the command had to wait: %t", err, refused)
	}
	if _, err = beside.ExecContext(t.Context(), writeBeside); err != nil {
		t.Errorf("the command after the daemon: %v", err)
	}
}

// The same through the store, with the real waits: whoever comes second waits,
// and nobody fails.
//
// Task: TASK-0721 AC-01
func TestWritesBesideTheDaemon(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	beside, err := OpenBeside(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = beside.Close() }()
	const rounds = 200
	start, done := make(chan uint64), make(chan error)
	go func() {
		defer close(done)
		for i := range start {
			done <- beside.SetAppliedSettingsRevision(t.Context(), i)
		}
	}()
	failed := 0
	for i := range uint64(rounds) {
		start <- i
		if err := s.Commit(t.Context(), &Server{ID: "server"}, nil, &daemonv1.ServerStateChanged{ServerId: "server"}); err != nil {
			failed++
			t.Logf("round %d: the daemon: %v", i, err)
		}
		if err := <-done; err != nil {
			failed++
			t.Logf("round %d: the command: %v", i, err)
		}
	}
	close(start)
	if err, more := <-done; more {
		t.Errorf("one write too many: %v", err)
	}
	if failed > 0 {
		t.Errorf("%d of %d writes failed", failed, 2*rounds)
	}
}

// Transactions that only read go on while a command has the lock of the writer.
// The driver lets such a transaction write, but here it would fail: a new one
// belongs into this list.
//
// Task: TASK-0721 AC-02
func TestReadsDoNotWaitForAWriter(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	if err := s.Commit(t.Context(), &Server{ID: "server"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	reads := map[string]func(context.Context) error{
		"Snapshot": func(ctx context.Context) error {
			servers, _, _, err := s.Snapshot(ctx)
			if err == nil && len(servers) != 1 {
				err = fmt.Errorf("%d servers", len(servers))
			}
			return err
		},
		"Watermark": func(ctx context.Context) error { _, err := s.Watermark(ctx); return err },
	}
	writer, err := besideTest(t, dir).BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback() }()
	if _, err = writer.ExecContext(t.Context(), "DELETE FROM servers"); err != nil {
		t.Fatal(err)
	}
	for name, read := range reads {
		if err := read(t.Context()); err != nil {
			t.Errorf("%s beside a writer: %v", name, err)
		}
	}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	marked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f) //nolint:gosec // a file of this package
		if err != nil {
			t.Fatal(err)
		}
		marked += strings.Count(string(b), "&sql.TxOptions{ReadOnly: true}")
	}
	if marked != len(reads) {
		t.Errorf("%d transactions say that they only read, %d are tested here", marked, len(reads))
	}
}

// BenchmarkCommit is the change of one server with its event, on a node with as
// many servers as it can have, and an event alone beside 1000 rows.
//
// Task: TASK-0721 AC-04
func BenchmarkCommit(b *testing.B) {
	for _, servers := range []int{ServerLimit, 1000} {
		b.Run(fmt.Sprint("servers=", servers), func(b *testing.B) {
			ctx := b.Context()
			s, err := Open(ctx, b.TempDir(), 1)
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			spec := strings.Repeat("x", 4096)
			if _, err = s.db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
				INSERT INTO servers SELECT 'server'||i, json_object('ID','server'||i,'ContainerID',?) FROM n`, servers, spec); err != nil {
				b.Fatal(err)
			}
			var server *Server
			if servers <= ServerLimit {
				server = &Server{ID: "server1", ContainerID: spec}
			}
			command := &Command{ID: "command", ServerID: "server1", Phase: "done", CompletedAt: time.Now()}
			for b.Loop() {
				event := &daemonv1.ServerStateChanged{ServerId: "server1"}
				if err := s.Commit(ctx, server, []*Command{command}, event); err != nil {
					b.Fatal(err)
				}
				if err := s.Ack(ctx, 1, event.Seq); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
