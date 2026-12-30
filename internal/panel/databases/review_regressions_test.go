package databases_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

type selectiveDatabaseInserter struct {
	delegate servers.Inserter
	reject   string
	calls    []string
}

func TestDatabaseGrantIdentifierLengthAdmission(t *testing.T) {
	w := databaseSetup(t)
	h := w.fakeHost(nil)
	name64 := strings.Repeat("a", 43) + strings.Repeat("_", 5)
	name65 := strings.Repeat("a", 42) + strings.Repeat("_", 6)
	w.reserve(h, name64)
	before := w.count(`SELECT count(*) FROM river_job WHERE kind='databases.operation'`)
	for _, name := range []string{name65, strings.Repeat("_", 48)} {
		_, err := w.s.CreateDatabase(t.Context(), w.admin, w.server, databases.CreateInput{HostID: h.ID, Name: name}, true)
		code(t, err, apierrors.ValidationFailed)
		var p *problem.Error
		if !errors.As(err, &p) || len(p.Fields) != 1 || p.Fields[0].Pointer != "/name" {
			t.Fatal("escaped length failure is not attached to /name")
		}
		_, err = w.s.CreateDatabase(t.Context(), w.owner, w.server, databases.CreateInput{Name: name}, false)
		code(t, err, apierrors.DatabaseHostUnavailable)
	}
	if w.count(`SELECT count(*) FROM databases.databases WHERE server_id=$1`, w.server) != 1 || w.count(`SELECT count(*) FROM river_job WHERE kind='databases.operation'`) != before {
		t.Fatal("invalid grant length reserved database or outbox work")
	}
	// D76: IP account hosts are stored in canonical RFC 5952 form, so the
	// engines' textual comparison with the client address matches.
	for i, tc := range [][2]string{{"::A", "::a"}, {"2001:0DB8:0:0::A", "2001:db8::a"}, {"2001:db8:0:0:1:0:0:1", "2001:db8::1:0:0:1"}, {"203.0.113.0/255.255.255.0", "203.0.113.0/255.255.255.0"}} {
		d, err := w.s.CreateDatabase(t.Context(), w.admin, w.server, databases.CreateInput{HostID: h.ID, Name: fmt.Sprintf("remote%d", i), Remote: tc[0]}, true)
		if err != nil || d.Remote != tc[1] {
			t.Fatalf("account host %q stored as %q, want %q: %v", tc[0], d.Remote, tc[1], err)
		}
	}
	// Eligibility uses each host's actual grant semantics. ON does not escape
	// underscores, so automatic placement can skip an escaped-mode host.
	w.s.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "literal"}, nil
	}
	in := h.HostInput
	in.Name = "literal host"
	in.Password = secret.New("LiteralFixturePassword")
	literal, err := w.s.SaveHost(t.Context(), w.admin, "", in)
	if err != nil {
		t.Fatal(err)
	}
	d, err := w.s.CreateDatabase(t.Context(), w.owner, w.server, databases.CreateInput{Name: name65}, false)
	if err != nil || d.HostID != literal.ID {
		t.Fatalf("automatic placement did not skip incompatible host: %s %v", d.HostID, err)
	}
}

func (s *selectiveDatabaseInserter) InsertTx(ctx context.Context, tx pgx.Tx, args river.JobArgs, opts *river.InsertOpts) error {
	o := args.(databases.OperationArgs)
	s.calls = append(s.calls, o.OperationID)
	if o.OperationID == s.reject {
		return errors.New("injected outbox failure")
	}
	return s.delegate.InsertTx(ctx, tx, args, opts)
}

func TestDatabaseSweepIsolationAndCleanupContention(t *testing.T) {
	w := databaseSetup(t)
	h := w.fakeHost(nil)
	poison, good := w.reserve(h, "poison"), w.reserve(h, "good")
	w.exec(`UPDATE river_job SET state='discarded',finalized_at=$1 WHERE kind='databases.operation'`, w.p.Clock.Now())
	w.exec(`UPDATE databases.operations SET created_at=$2 WHERE id=$1`, *poison.CurrentOperationID, w.p.Clock.Now().Add(-time.Hour))
	original := w.s.Inserter
	selective := &selectiveDatabaseInserter{delegate: original, reject: *poison.CurrentOperationID}
	w.s.Inserter = selective
	if err := w.s.Sweep(t.Context()); err == nil || len(selective.calls) != 2 {
		t.Fatal("sweep stopped at the first outbox failure")
	}
	if w.count(`SELECT count(*) FROM river_job WHERE kind='databases.operation' AND state='available' AND args->>'operation_id'=$1`, *good.CurrentOperationID) != 1 {
		t.Fatal("later operation was not independently queued")
	}
	w.s.Inserter = original
	for range 2 {
		if err := w.s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if w.count(`SELECT count(*) FROM river_job WHERE kind='databases.operation' AND state='available'`) != 2 {
		t.Fatal("sweep did not deduplicate active jobs")
	}
	if w.operation(poison).Attempt != 0 || w.operation(good).Attempt != 0 {
		t.Fatal("sweep executed SQL inline")
	}
	w.exec(`UPDATE databases.operations SET pending_password='broken'::bytea WHERE id=$1`, *poison.CurrentOperationID)
	if wait, err := w.s.Advance(t.Context(), *poison.CurrentOperationID); err != nil || wait != time.Minute {
		t.Fatalf("internal failure was not settled: %s %v", wait, err)
	}
	if w.operation(poison).State != "unknown" || w.operation(poison).NextAttemptAt == nil || w.count(`SELECT count(*) FROM databases.databases WHERE id=$1 AND state='creating'`, poison.ID) != 1 {
		t.Fatal("retrying create became terminal or lost its backoff")
	}
	// A worker that owns the PG gate has not necessarily observed a host failure.
	deletion, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, poison.ID, "delete", true)
	if err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM databases.operations WHERE id=$1 AND state='canceled' AND pending_password IS NULL`, *poison.CurrentOperationID) != 1 {
		t.Fatal("cancellation retained an unnecessary pending envelope")
	}
	lock, err := pgx.ConnectConfig(t.Context(), w.p.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close(context.WithoutCancel(t.Context())) }()
	if _, err := lock.Exec(t.Context(), `SELECT pg_advisory_lock(hashtextextended($1,7099))`, poison.ID); err != nil {
		t.Fatal(err)
	}
	command := beginDatabaseServerDeletion(t, w)
	if wait, err := w.s.Advance(t.Context(), deletion.ID); err != nil || wait != time.Minute {
		t.Fatalf("contended delete: %s %v", wait, err)
	}
	if w.count(`SELECT count(*) FROM databases.databases WHERE id=$1 AND server_id=$2 AND state='deleting'`, poison.ID, w.server) != 1 || w.count(`SELECT count(*) FROM databases.operations WHERE id=$1 AND state='pending'`, deletion.ID) != 1 {
		t.Fatal("lock contention created a false orphan")
	}
	finishDatabaseServerDeletion(t, w, command)
	if w.count(`SELECT count(*) FROM databases.databases WHERE server_id IS NULL AND state='deleting' AND former_server_id=$1`, w.server) != 2 {
		t.Fatal("purge fabricated a cleanup failure before a host attempt")
	}
	// Closing the connection alone does not wait until PostgreSQL has released
	// the lock.
	if _, err := lock.Exec(t.Context(), `SELECT pg_advisory_unlock(hashtextextended($1,7099))`, poison.ID); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A corrupt retained credential is a durable internal failure, rather than
	// an exception that repeatedly prevents the server's deletion hook.
	w.exec(`UPDATE databases.host_credentials SET password='broken'::bytea WHERE host_id=$1`, h.ID)
	if err := w.s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := w.p.Pool.Query(t.Context(), `SELECT current_operation_id FROM databases.databases WHERE former_server_id=$1 ORDER BY id`, w.server)
	if err != nil {
		t.Fatal(err)
	}
	operations, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range operations {
		if wait, err := w.s.Advance(t.Context(), id); err != nil || wait != time.Minute {
			t.Fatalf("internal failure: %s %v", wait, err)
		}
	}
	if w.count(`SELECT count(*) FROM databases.databases WHERE state='orphaned' AND server_id IS NULL AND former_server_id=$1`, w.server) != 2 || w.count(`SELECT count(*) FROM databases.operations WHERE kind='delete' AND state='unknown' AND next_attempt_at IS NOT NULL AND error_type='urn:halvo:problem:internal'`) != 2 {
		t.Fatal("internal cleanup failure did not preserve retryable orphans")
	}
}
