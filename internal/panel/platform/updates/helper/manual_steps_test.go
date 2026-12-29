package helper_test

import (
	"context"
	"errors"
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
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/panel/platform/updates/helper"
)

// useOwner makes dsn the owner URL and its database the panel's.
func (w *world) useOwner(dsn, database string) {
	w.t.Helper()
	w.owner, w.database = dsn, database
	if err := os.WriteFile(filepath.Join(w.creds, helper.CredOwnerURL), []byte(dsn+"\n"), 0o600); err != nil {
		w.t.Fatal(err)
	}
	f, err := os.OpenFile(w.envFile, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		w.t.Fatal(err)
	}
	_, err = f.WriteString("HALVO_UPDATE_DATABASE=" + database + "\n")
	if err = errors.Join(err, f.Close()); err != nil {
		w.t.Fatal(err)
	}
}

// failRestore updates to a release whose migration fails, and whose rollback
// then fails before it touches the database. It returns the printed steps.
func (w *world) failRestore() string {
	w.t.Helper()
	w.migrateErr = errors.New("exit status 1")
	w.request("1.2.0")
	env := w.env()
	env.Runner = runnerFunc(func(ctx context.Context, c helper.Command) (string, error) {
		if c.Path == "/usr/bin/psql" {
			return "", errors.New("exit status 2")
		}
		return (*fakeRunner)(w).Run(ctx, c)
	})
	if err := helper.Apply(context.Background(), env); err == nil {
		w.t.Fatal("apply succeeded")
	}
	if st := w.state(); st.Run == nil || st.Run.State != updates.StateRollbackFailed {
		w.t.Fatalf("run %+v", st.Run)
	}
	_, steps, ok := strings.Cut(w.out.String(), "Restore it by hand in a root shell (sudo -i):\n")
	if !ok {
		w.t.Fatalf("no steps:\n%s", w.out.String())
	}
	return steps
}

func strs(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) []string {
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

// The steps that a failed rollback prints, run as they are by a shell on a
// real PostgreSQL: they bring back the dump with all owners and grants over the
// owner login and leave its memberships as they were. Only the superuser part
// runs as postgres, and the password is in no argument and not in the steps.
// Task: TASK-0714 AC-01, AC-02
func TestPrintedRestoreStepsWork(t *testing.T) {
	_, owner := paneltest.TwoLoginDatabaseURL(t)
	u, err := url.Parse(owner.Reveal())
	if err != nil {
		t.Fatal(err)
	}
	database := strings.TrimPrefix(u.Path, "/")
	password, _ := u.User.Password()
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "docker", args...).CombinedOutput() //nolint:gosec // fixed programs
		if err != nil {
			t.Fatalf("docker %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	container := docker("ps", "--quiet", "--no-trunc", "--filter", "publish="+u.Port())
	if container == "" || strings.Contains(container, "\n") {
		t.Fatalf("container of the test database: %q", container)
	}

	const (
		memberships = `SELECT concat_ws(' ', m.roleid::regrole, m.grantor::regrole, m.admin_option, m.inherit_option, m.set_option)
			FROM pg_auth_members m WHERE m.member = $1::regrole ORDER BY 1`
		relations = `SELECT concat_ws(' ', n.nspname, c.relname, pg_get_userbyid(c.relowner), c.relacl) FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname !~ '^(pg_|information_schema)' ORDER BY 1`
		events = `SELECT id::text FROM activity.events ORDER BY id`
	)
	pool, super := paneltest.PoolFor(t, owner), paneltest.SuperuserPool(t, owner)
	run := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	const event = `INSERT INTO activity.events (occurred_at, event, scope, actor_kind, properties) VALUES (now(), 'server:power.start', 'server', 'system', '{}')`
	run(`BEGIN; SET LOCAL ROLE halvo_maintenance; SELECT activity.ensure_partition(date_trunc('month', now() AT TIME ZONE 'UTC')::date); COMMIT`)
	run(event)
	wantMembers, wantRelations, wantEvents := strs(t, super, memberships, paneltest.AppLogin), strs(t, pool, relations), strs(t, pool, events)
	if !slices.ContainsFunc(wantMembers, func(m string) bool {
		return strings.HasPrefix(m, "halvo_activity_owner ") && strings.HasSuffix(m, " t f f")
	}) {
		t.Fatalf("the owner login has no ADMIN OPTION on halvo_activity_owner: %q", wantMembers)
	}

	w := newWorld(t)
	w.useOwner(owner.Reveal(), database)
	steps := w.failRestore()
	if password == "" || strings.Contains(steps, password) {
		t.Fatalf("the steps show the password:\n%s", steps)
	}

	// The helper dumps as postgres. After the dump the update changed data.
	dumps, err := filepath.Glob(filepath.Join(w.helperDir, "private", "dumps", "*.dump"))
	if err != nil || len(dumps) != 1 {
		t.Fatalf("dumps %v %v", dumps, err)
	}
	dump, err := exec.CommandContext(t.Context(), "docker", "exec", container, "pg_dump", "-Fc", "--username", "halvo", database).Output() //nolint:gosec // fixed program
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dumps[0], dump, 0o600); err != nil {
		t.Fatal(err)
	}
	run(event)
	run(`CREATE TABLE left_by_the_update ()`)

	// The database clients run in the container. Its address, unlike
	// 127.0.0.1, asks for the password. The superuser there is "halvo".
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	address := docker("exec", container, "hostname", "-i")
	for name, script := range map[string]string{
		"runuser": `[ "$1 $2 $3" = "-u postgres --" ] || exit 64
shift 3
echo "${PGUSER:-postgres} $*" >> '` + calls + `'
[ -n "$PGUSER" ] || exec docker exec -i --env PGUSER=halvo ` + container + ` "$@"
[ "$PGHOST:$PGPORT" = '` + u.Hostname() + ":" + u.Port() + `' ] || exit 65
exec docker exec -i --env PGHOST=` + address + ` --env PGUSER --env PGPASSWORD --env PGDATABASE ` + container + ` "$@"`,
		"systemctl": `echo "systemctl $*" >> '` + calls + "'",
		"dpkg":      `echo "dpkg $*" >> '` + calls + "'",
		"halvo":     `echo "halvo $*" >> '` + calls + "'",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil { //nolint:gosec // test executable
			t.Fatal(err)
		}
	}
	// Not on standard input: docker exec -i would read the rest of the steps.
	sh := exec.CommandContext(t.Context(), "sh", "-euc", steps) //nolint:gosec // the steps under test
	sh.Env = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	if v := os.Getenv("DOCKER_HOST"); v != "" {
		sh.Env = append(sh.Env, "DOCKER_HOST="+v)
	}
	if out, err := sh.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s\n%s", err, out, steps)
	}

	pool.Reset()
	super.Reset()
	if got := strs(t, super, memberships, paneltest.AppLogin); !slices.Equal(got, wantMembers) {
		t.Errorf("memberships %q, before %q", got, wantMembers)
	}
	if got := strs(t, pool, events); !slices.Equal(got, wantEvents) {
		t.Errorf("events %q, want %q", got, wantEvents)
	}
	if got := strs(t, pool, relations); !slices.Equal(got, wantRelations) {
		t.Errorf("relations differ:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantRelations, "\n"))
	}
	data, err := os.ReadFile(calls) //nolint:gosec // test path
	if err != nil {
		t.Fatal(err)
	}
	login := paneltest.AppLogin
	want := []string{
		"systemctl stop halvo.service",
		`postgres psql -X -d postgres -c DROP DATABASE IF EXISTS "` + database + `" WITH (FORCE) -c CREATE DATABASE "` + database + `" OWNER "` + login + `"`,
		login + ` psql -X -c GRANT halvo_activity_owner TO "` + login + `" WITH INHERIT TRUE, SET TRUE`,
		login + " pg_restore --exit-on-error --single-transaction -d " + database,
		login + ` psql -X -c REVOKE halvo_activity_owner FROM "` + login + `"`,
		"systemctl start halvo.service",
		"halvo update resolve",
	}
	if got := strings.Split(strings.TrimSpace(string(data)), "\n"); !slices.Equal(got, want) {
		t.Errorf("commands:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Whatever the owner URL looks like, the steps never show its password, and
// values from it stay one word of the shell.
// Task: TASK-0714 AC-01
func TestPrintedRestoreStepsNeverShowThePassword(t *testing.T) {
	for _, tc := range []struct{ name, dsn, want, not string }{
		{"password that needs decoding", "postgres://halvo_owner:planted%2Fsecret@localhost/halvo", "it is in ", "export PGPASSWORD"},
		{"password as a parameter", "postgres://halvo_owner@localhost/halvo?password=planted-secret", "it is in ", "export PGPASSWORD"},
		{"keywords", "host=localhost user=halvo_owner password=planted-secret dbname=halvo", "it is in ", "export PGPASSWORD"},
		{"quotes", "postgres://o'%22$(id):planted-secret@localhost/halvo", `PGUSER='o'\''"$(id)'`, "PGUSER=o"},
		{"unreadable URL", "postgres://localhost/planted-secret", "halvo update rollback --restore-database", "DROP DATABASE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.useOwner(tc.dsn, "halvo")
			steps := w.failRestore()
			if !strings.Contains(steps, tc.want) || strings.Contains(steps, tc.not) {
				t.Errorf("steps:\n%s", steps)
			}
			if out := w.out.String(); strings.Contains(out, "planted") {
				t.Errorf("the steps show the password:\n%s", out)
			}
		})
	}
}
