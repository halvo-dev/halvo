package migrations_test

import (
	"context"
	"errors"
	"regexp"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Every existing user and every user the previous release still creates gets an
// avatar ID of their own. A stored picture is bounded and goes with its user,
// whom the previous release deletes without knowing of it.
//
// Task: TASK-0548 AC-02
func TestUserAvatarsMigrationUpDown(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// users is the insert of the previous release: it names no avatar ID.
	users := func(from, to int) {
		t.Helper()
		exec(`INSERT INTO auth.users (id, username, email, root_admin, created_at)
			SELECT 'usr_' || lpad(i::text, 26, '0'), 'user' || i, 'user' || i || '@example.test', false, now() FROM generate_series($1::int, $2::int) i`, from, to)
	}
	up := func(to int64) {
		t.Helper()
		if _, err := p.UpTo(ctx, to); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(what, code, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != code {
			t.Errorf("%s: got %v, want SQLSTATE %s", what, err, code)
		}
	}

	session := func(user, state string, age int) {
		t.Helper()
		exec(`INSERT INTO auth.sessions (token_sha256, user_id, state, authenticated_factors, created_at, last_seen_at, idle_expires_at, absolute_expires_at, ip, user_agent, auth_version)
			SELECT sha256(convert_to($1 || $2 || $3::int, 'UTF8')), id, $2, '{password}', now() - make_interval(hours => $3::int), now(), now(), now(), '', '', auth_version FROM auth.users WHERE username = $1`, user, state, age)
	}

	up(133)
	users(1, 50)
	// user1 has three sessions, the newest waits for a second factor; user2 has
	// never finished a sign-in.
	session("user1", "authenticated", 9)
	session("user1", "authenticated", 5)
	session("user1", "mfa_pending", 1)
	session("user2", "mfa_pending", 1)
	session("user2", "mfa_setup_required", 2)
	up(137)
	users(51, 100)
	var known string
	if err := pool.QueryRow(ctx, `SELECT string_agg(username || ' ' || round(extract(epoch FROM now() - last_sign_in_at) / 3600), ',')
		FROM auth.users WHERE last_sign_in_at IS NOT NULL`).Scan(&known); err != nil || known != "user1 5" {
		t.Errorf("last sign-ins in hours: %q (%v), want the newest finished one of user1 alone", known, err)
	}
	rows, err := pool.Query(ctx, "SELECT avatar_id FROM auth.users")
	if err != nil {
		t.Fatal(err)
	}
	seen, pattern := map[string]bool{}, regexp.MustCompile(`^avt_[0-9a-f]{26}$`)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		if !pattern.MatchString(id) {
			t.Errorf("avatar ID %q", id)
		}
		seen[id] = true
	}
	if err := rows.Err(); err != nil || len(seen) != 100 {
		t.Fatalf("%d avatar IDs for 100 users (%v)", len(seen), err)
	}
	refused("a taken avatar ID", "23505", "UPDATE auth.users SET avatar_id = (SELECT avatar_id FROM auth.users WHERE username = 'user1') WHERE username = 'user2'")
	refused("an avatar ID of another form", "23514", "UPDATE auth.users SET avatar_id = id WHERE username = 'user2'")

	const put = `INSERT INTO profile.avatars (user_id, png, sha256, width, height, version, updated_at)
		VALUES ('usr_' || lpad($1, 26, '0'), decode(repeat('00', $2::int), 'hex'), decode(repeat('00', $3::int), 'hex'), $4, $5, $6, now())`
	exec(put, "1", 8, 32, 512, 1, "0123abcd")
	exec(put, "2", 1<<20, 32, 1, 512, "0123abcd")
	refused("a second picture", "23505", put, "1", 8, 32, 1, 1, "0123abcd")
	refused("a picture of nobody", "23503", put, "999", 8, 32, 1, 1, "0123abcd")
	refused("a picture over 1 MiB", "23514", put, "3", 1<<20+1, 32, 1, 1, "0123abcd")
	refused("an empty picture", "23514", put, "3", 0, 32, 1, 1, "0123abcd")
	refused("a short checksum", "23514", put, "3", 8, 31, 1, 1, "0123abcd")
	refused("a picture too wide", "23514", put, "3", 8, 32, 513, 1, "0123abcd")
	refused("a picture without height", "23514", put, "3", 8, 32, 1, 0, "0123abcd")
	refused("a version of another form", "23514", put, "3", 8, 32, 1, 1, "0123abcg")

	exec("DELETE FROM auth.users WHERE username = 'user1'")
	var left string
	if err := pool.QueryRow(ctx, "SELECT string_agg(user_id, ' ') FROM profile.avatars").Scan(&left); err != nil || left != "usr_00000000000000000000000002" {
		t.Errorf("pictures left: %q (%v), want the one of user2", left, err)
	}

	if _, err := p.DownTo(ctx, 133); err != nil {
		t.Fatal(err)
	}
	users(101, 101)
	up(137)
}
