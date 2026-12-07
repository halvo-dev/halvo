package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Task: TASK-0343 AC-02
// Task: TASK-0343 AC-04
func TestMaintenancePrunesResourceHistory(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("history-root", true)
	d := p.EnrollNode("history-prune")
	d.MustHello(t)
	id, _ := p.CreateServer(p.Login(root), d.NodeID, root.ID)
	ctx := context.Background()
	now := p.Clock.Now()
	if _, err := p.Pool.Exec(ctx, `INSERT INTO servers.resource_history
		SELECT $1, m, 25.5, 1024, 2048, 100, 200
		FROM generate_series($2::timestamptz - interval '10002 minutes', $2::timestamptz, interval '1 minute') m`, id, now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(ctx, `INSERT INTO servers.resource_history VALUES ($1, $2, 1, 2, NULL, 3, 4)`, id, now); err != nil {
		t.Fatal(err)
	}
	// This enters the production periodic maintenance path, with a backlog
	// larger than its 10,000-row SQL batch.
	if err := p.App.Prune(ctx, p.Pool, p.Clock); err != nil {
		t.Fatal(err)
	}
	var count int
	var earliest time.Time
	if err := p.Pool.QueryRow(ctx, `SELECT count(*), min(minute) FROM servers.resource_history WHERE server_id = $1`, id).Scan(&count, &earliest); err != nil {
		t.Fatal(err)
	}
	if count != 2 || !earliest.Equal(now.Add(-24*time.Hour)) {
		t.Fatalf("retention boundary: %d rows, earliest %s", count, earliest)
	}
	if err := p.App.Prune(ctx, p.Pool, p.Clock); err != nil {
		t.Fatal(err)
	}
}

// Task: TASK-0343 AC-02
// Task: TASK-0343 AC-04
func TestMaintenanceHistoryFailureStillPrunesSecurityState(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("history-prune-failure", true)
	p.Login(root)
	d := p.EnrollNode("history-prune-failure")
	ctx := context.Background()
	expired := p.Clock.Now().Add(-2 * time.Hour)
	key := make([]byte, 32)
	for _, query := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE auth.sessions SET idle_expires_at = $1 WHERE user_id = $2`, []any{expired, root.ID}},
		{`INSERT INTO nodelink.assertion_jtis VALUES ($1, 'abcdefghijklmnopqrstuv', $2)`, []any{d.NodeID, expired}},
		{`INSERT INTO platform.rate_counters VALUES ($1, $2, 1)`, []any{key, expired}},
		{`INSERT INTO platform.rate_buckets VALUES ($1, 0, $2)`, []any{key, expired}},
		// Only this test's isolated database loses the history relation.
		{`ALTER TABLE servers.resource_history RENAME TO resource_history_unavailable`, nil},
	} {
		if _, err := p.Pool.Exec(ctx, query.sql, query.args...); err != nil {
			t.Fatal(err)
		}
	}
	err := p.App.Prune(ctx, p.Pool, p.Clock)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42P01" {
		t.Fatalf("expected the missing history relation error, got %v", err)
	}
	var sessions, assertions, counters, buckets int
	if err := p.Pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM auth.sessions WHERE user_id = $1),
		(SELECT count(*) FROM nodelink.assertion_jtis WHERE jti = 'abcdefghijklmnopqrstuv'),
		(SELECT count(*) FROM platform.rate_counters WHERE key = $2),
		(SELECT count(*) FROM platform.rate_buckets WHERE key = $2)`, root.ID, key).Scan(&sessions, &assertions, &counters, &buckets); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 || assertions != 0 || counters != 0 || buckets != 0 {
		t.Fatalf("history error skipped security pruning: sessions=%d assertions=%d counters=%d buckets=%d", sessions, assertions, counters, buckets)
	}
}
