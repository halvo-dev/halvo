package cli_test

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/shared/secret"
)

// dumpInstall is a two-login install (SPEC-0012 D43) with a real pg_dump: the
// one in the container of the test database, so it has the server's version.
type dumpInstall struct {
	container string
	database  string
	backups   string
	env       map[string]string
	owner     *pgxpool.Pool
	super     *pgxpool.Pool
}

func newDumpInstall(t *testing.T) *dumpInstall {
	t.Helper()
	runtime, owner := paneltest.TwoLoginEmptyDatabaseURL(t)
	u, err := url.Parse(owner.Reveal())
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), "docker", "ps", "--quiet", "--no-trunc", "--filter", "publish="+u.Port()).Output() //nolint:gosec // the port of the test database
	id := strings.TrimSpace(string(out))
	if err != nil || id == "" || strings.Contains(id, "\n") {
		t.Fatalf("container of the test database: %q %v", out, err)
	}
	// migrate gives pg_dump PATH and PG* only; the docker client needs more.
	script := "#!/bin/sh\nexport HOME='" + os.Getenv("HOME") + "'\n"
	if v := os.Getenv("DOCKER_HOST"); v != "" {
		script += "export DOCKER_HOST='" + v + "'\n"
	}
	putPgDump(t, script+"exec docker exec --env PGUSER --env PGDATABASE --env PGPASSWORD --env PGHOST=127.0.0.1 "+id+` pg_dump "$@"`+"\n")
	creds := t.TempDir()
	for name, v := range map[string]secret.Secret{config.CredentialDatabaseURL: runtime, config.CredentialOwnerURL: owner} {
		if err := os.WriteFile(filepath.Join(creds, name), []byte(v.Reveal()), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	return &dumpInstall{container: id, database: strings.TrimPrefix(u.Path, "/"), backups: filepath.Join(t.TempDir(), "db"),
		env:   map[string]string{config.EnvCredentialsDirectory: creds, config.EnvMasterKeyFile: filepath.Join(t.TempDir(), "master.key")},
		owner: paneltest.PoolFor(t, owner), super: paneltest.SuperuserPool(t, owner)}
}

// putPgDump puts a pg_dump on PATH.
func putPgDump(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pg_dump"), []byte(script), 0o700); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// start is one start of the Compose panel: it returns the new dump, "" when
// migrate failed.
func (in *dumpInstall) start(t *testing.T) (dump string, r run) {
	t.Helper()
	before, _ := filepath.Glob(filepath.Join(in.backups, "*"))
	// Dumps are named by the second; move the earlier ones aside.
	for _, name := range before {
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	r = halvo(t, in.env, "", "migrate", "--dev", "--backup-dir", in.backups)
	files, err := filepath.Glob(filepath.Join(in.backups, "*"))
	if err != nil || (r.code == 0) != (len(files) == 1) {
		t.Fatalf("exit %d, dumps %v, %v: %s", r.code, files, err, r.stderr)
	}
	if r.code == 0 {
		dump = files[0]
	}
	return dump, r
}

// exec runs a client program in the container of the test database.
func (in *dumpInstall) exec(t *testing.T, stdin string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "docker", append([]string{"exec", "--interactive", "--env", "PGUSER=halvo", in.container}, args...)...) //nolint:gosec // fixed programs
	if stdin != "" {
		f, err := os.Open(stdin) //nolint:gosec // a dump of the test
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		cmd.Stdin = f
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %v: %s", args, err, out)
	}
}

func query(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func execSQL(t *testing.T, pool *pgxpool.Pool, statements ...string) {
	t.Helper()
	for _, sql := range statements {
		if _, err := pool.Exec(context.Background(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
}

// memberships are the roles the owner login is a member of, with the options.
func (in *dumpInstall) memberships(t *testing.T) []string {
	t.Helper()
	return query(t, in.super, `SELECT concat_ws(' ', m.roleid::regrole, m.grantor::regrole, m.admin_option, m.inherit_option, m.set_option)
		FROM pg_auth_members m WHERE m.member = $1::regrole ORDER BY 1`, paneltest.AppLogin)
}

const (
	thisMonth = `BEGIN; SET LOCAL ROLE halvo_maintenance; SELECT activity.ensure_partition(date_trunc('month', now() AT TIME ZONE 'UTC')::date); COMMIT`
	nextMonth = `BEGIN; SET LOCAL ROLE halvo_maintenance; SELECT activity.ensure_partition((date_trunc('month', now() AT TIME ZONE 'UTC') + interval '1 month')::date); COMMIT`
	oneEvent  = `INSERT INTO activity.events (occurred_at, event, scope, actor_kind, properties) VALUES (now(), 'server:power.start', 'server', 'system', '{}')`
	allEvents = `SELECT id::text FROM activity.events ORDER BY id`
	// Every relation with its owner and grants.
	allRelations = `SELECT concat_ws(' ', n.nspname, c.relname, pg_get_userbyid(c.relowner), c.relacl) FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname !~ '^(pg_|information_schema)' ORDER BY 1`
)

// Every start of a Compose panel dumps the database over the owner login,
// which does not own the activity tables: also the second one, and the first
// one in a new month. The dump has the activity, and the documented rollback
// (deploy/compose/README.md) restores it with all owners and grants. The
// memberships of the owner login never change.
// Task: TASK-0711 AC-01, AC-02, AC-04, AC-05
func TestMigrateDumpsEveryStartOverTheOwnerLogin(t *testing.T) {
	in := newDumpInstall(t)
	members := in.memberships(t)
	same := func(when string) {
		t.Helper()
		if got := in.memberships(t); !slices.Equal(got, members) {
			t.Fatalf("memberships %s: %q, before %q", when, got, members)
		}
	}
	// The first start: a database without any schema.
	if _, r := in.start(t); r.code != 0 {
		t.Fatalf("first start: %s", r.stderr)
	}
	members = in.memberships(t) // with halvo_maintenance, as 00066 grants it
	execSQL(t, in.owner, thisMonth, oneEvent, oneEvent)
	if _, r := in.start(t); r.code != 0 {
		t.Fatalf("second start: %s", r.stderr)
	}
	same("after the second start")
	execSQL(t, in.owner, nextMonth, oneEvent)
	dump, r := in.start(t)
	if r.code != 0 {
		t.Fatalf("start in a new month: %s", r.stderr)
	}
	same("after a new month")

	events, relations := query(t, in.owner, allEvents), query(t, in.owner, allRelations)
	if len(events) != 3 {
		t.Fatalf("events %v", events)
	}
	in.owner.Reset()
	in.super.Reset()
	in.exec(t, "", "dropdb", "--force", in.database)
	in.exec(t, "", "createdb", "--owner", paneltest.AppLogin, in.database)
	execSQL(t, in.owner, "GRANT halvo_activity_owner TO "+paneltest.AppLogin+" WITH INHERIT TRUE, SET TRUE")
	in.exec(t, dump, "pg_restore", "--username", paneltest.AppLogin, "--dbname", in.database, "--single-transaction", "--exit-on-error")
	execSQL(t, in.owner, "REVOKE halvo_activity_owner FROM "+paneltest.AppLogin)
	same("after the restore")
	if got := query(t, in.owner, allEvents); !slices.Equal(got, events) {
		t.Errorf("restored events %v, want %v", got, events)
	}
	if got := query(t, in.owner, allRelations); !slices.Equal(got, relations) {
		t.Errorf("restored relations differ:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(relations, "\n"))
	}
	if _, r := in.start(t); r.code != 0 {
		t.Fatalf("start after the restore: %s", r.stderr)
	}
}

// A failed dump leaves no file and no membership behind, and the owner login
// still cannot change the activity.
// Task: TASK-0711 AC-02
func TestMigrateDumpFailureChangesNoMembership(t *testing.T) {
	in := newDumpInstall(t)
	if _, r := in.start(t); r.code != 0 {
		t.Fatalf("first start: %s", r.stderr)
	}
	execSQL(t, in.owner, thisMonth)
	members := in.memberships(t)
	putPgDump(t, "#!/bin/sh\necho broken >&2\nexit 1\n")
	if _, r := in.start(t); r.code == 0 || !strings.Contains(r.stderr, "pg_dump failed") {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if got := in.memberships(t); !slices.Equal(got, members) {
		t.Fatalf("memberships %q, before %q", got, members)
	}
	// Reading is all the owner login got.
	got := query(t, in.owner, `SELECT concat_ws(' ', c.relname, has_table_privilege(c.oid, 'SELECT'), has_table_privilege(c.oid, 'UPDATE, DELETE, TRUNCATE'))
		FROM pg_class c WHERE c.relnamespace = 'activity'::regnamespace AND c.relkind IN ('r', 'p', 'S') AND c.relname <> 'node_inbox' ORDER BY 1`)
	if len(got) != 5 {
		t.Fatalf("relations %q", got)
	}
	for _, line := range got {
		if !strings.HasSuffix(line, " t f") {
			t.Errorf("owner login on %s", line)
		}
	}
}

// An operator who got past the error of 1.0.0-beta.1 and beta.2 with
// pg_read_all_data can update, and keeps that grant.
// Task: TASK-0711 AC-03
func TestMigrateDumpsWithPgReadAllData(t *testing.T) {
	in := newDumpInstall(t)
	if _, r := in.start(t); r.code != 0 {
		t.Fatalf("first start: %s", r.stderr)
	}
	execSQL(t, in.owner, thisMonth)
	execSQL(t, in.super, "GRANT pg_read_all_data TO "+paneltest.AppLogin+" WITH INHERIT TRUE")
	t.Cleanup(func() { execSQL(t, in.super, "REVOKE pg_read_all_data FROM "+paneltest.AppLogin) })
	members := in.memberships(t)
	if _, r := in.start(t); r.code != 0 {
		t.Fatalf("second start: %s", r.stderr)
	}
	if got := in.memberships(t); !slices.Equal(got, members) {
		t.Fatalf("memberships %q, before %q", got, members)
	}
}
