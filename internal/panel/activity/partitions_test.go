package activity_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/secret"
)

// appWorld is a database used by a non-superuser login (AC-18): in the
// single-login mode of D62 that login owns, migrated and uses it; in the
// two-login mode it is paneltest.RuntimeLogin and paneltest.AppLogin owns
// and migrated it.
type appWorld struct {
	t      *testing.T
	login  string
	twoLog bool
	pool   *pgxpool.Pool
	super  *pgxpool.Pool
	clk    *clock.Manual
	rec    *activity.Recorder
	m      *activity.Maintenance
	days   int64
}

func newAppWorld(t *testing.T, now time.Time) *appWorld {
	t.Helper()
	return worldOn(t, now, paneltest.AppDatabaseURL(t), paneltest.AppLogin, false)
}

func newTwoLoginWorld(t *testing.T, now time.Time) *appWorld {
	t.Helper()
	runtime, _ := paneltest.TwoLoginDatabaseURL(t)
	return worldOn(t, now, runtime, paneltest.RuntimeLogin, true)
}

func worldOn(t *testing.T, now time.Time, dsn secret.Secret, login string, two bool) *appWorld {
	t.Helper()
	w := &appWorld{t: t, login: login, twoLog: two, pool: paneltest.PoolFor(t, dsn), super: paneltest.SuperuserPool(t, dsn), clk: clock.NewManual(now), days: 90}
	w.rec = activity.NewRecorder(w.clk)
	w.m = &activity.Maintenance{Pool: w.pool, Clock: w.clk, Setting: func(context.Context, db.DBTX, gensettings.Key) (int64, error) { return w.days, nil }}
	var user string
	var super bool
	if err := w.pool.QueryRow(context.Background(), `SELECT current_user, rolsuper FROM pg_roles WHERE rolname = current_user`).Scan(&user, &super); err != nil || super || user != login {
		t.Fatalf("the login must be the non-superuser %s: %s %v %v", login, user, super, err)
	}
	return w
}

func firstOfMonth(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func monthNames(from, to time.Time) []string {
	var out []string
	for m := from; !m.After(to); m = m.AddDate(0, 1, 0) {
		out = append(out, "events_p"+m.Format("200601"))
	}
	return out
}

func (w *appWorld) partitions() []string {
	w.t.Helper()
	rows, err := w.super.Query(context.Background(), `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		WHERE i.inhparent = 'activity.events'::regclass ORDER BY 1`)
	if err != nil {
		w.t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		w.t.Fatal(err)
	}
	return names
}

func (w *appWorld) record(at time.Time) {
	w.t.Helper()
	props, _ := genactivity.AdminSettingsUpdateProperties{Changed: []string{"activity.retention_days"}}.Build()
	ev := genactivity.Event{Name: genactivity.AdminSettingsUpdate, Actor: genactivity.Actor{Kind: genactivity.SystemActor}, Properties: props, OccurredAt: at}
	if err := db.InTx(context.Background(), w.pool, func(tx pgx.Tx) error { return w.rec.Record(context.Background(), tx, ev) }); err != nil {
		w.t.Fatalf("record at %s: %v", at, err)
	}
}

func refused(t *testing.T, name string, err error, codes ...string) {
	t.Helper()
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || !slices.Contains(codes, pg.Code) {
		t.Fatalf("%s: %v, want SQLSTATE %v", name, err, codes)
	}
}

// AC-18 (D40): partitions from the oldest retained month to now + 2 months;
// a restart after three months of downtime catches up the missed months.
// Dates follow the wall clock: the database checks its own window.
// AC: SPEC-0008 AC-18
func TestEnsurePartitionsCatchesUpAfterDowntime(t *testing.T) {
	ctx := context.Background()
	current := firstOfMonth(time.Now())
	then := current.AddDate(0, -3, 14) // mid-month, three months ago
	w := newAppWorld(t, then)
	created, err := w.m.EnsurePartitions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := monthNames(firstOfMonth(then.AddDate(0, 0, -90)), firstOfMonth(then).AddDate(0, activity.MonthsAhead, 0))
	if got := w.partitions(); created != len(want) || !slices.Equal(got, want) {
		t.Fatalf("created %d: %v, want %v", created, got, want)
	}
	// Idempotent.
	if created, err := w.m.EnsurePartitions(ctx); err != nil || created != 0 {
		t.Fatalf("second ensure: %d %v", created, err)
	}
	// Restart three months later.
	w.clk.Set(time.Now())
	if created, err = w.m.EnsurePartitions(ctx); err != nil || created != 3 {
		t.Fatalf("catch up: %d %v", created, err)
	}
	got := w.partitions()
	if last := "events_p" + current.AddDate(0, activity.MonthsAhead, 0).Format("200601"); got[len(got)-1] != last || len(got) != len(want)+3 {
		t.Fatalf("after downtime: %v", got)
	}
	// Both tables are partitioned alike.
	var subjects int
	if err := w.super.QueryRow(ctx, `SELECT count(*) FROM pg_inherits WHERE inhparent = 'activity.event_subjects'::regclass`).Scan(&subjects); err != nil || subjects != len(got) {
		t.Fatalf("event_subjects partitions: %d %v", subjects, err)
	}
	w.record(w.clk.Now())
}

// AC-18 (D40, D55): the window of ensure_partition, and events only into
// existing partitions (nodes and callers never create partitions by
// inserting).
// AC: SPEC-0008 AC-18
func TestPartitionWindowAndMissingPartition(t *testing.T) {
	ctx := context.Background()
	w := newAppWorld(t, time.Now())
	if _, err := w.m.EnsurePartitions(ctx); err != nil {
		t.Fatal(err)
	}
	conn, err := w.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SET ROLE "+activity.MaintenanceRole); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(ctx, "RESET ROLE") }()
	far := time.Now().UTC().AddDate(0, 4, 0)
	for name, month := range map[string]string{
		"far future": time.Date(far.Year(), far.Month(), 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly),
		"ancient":    "1999-01-01",
		"mid-month":  time.Now().UTC().Format("2006-01") + "-15",
	} {
		_, err := conn.Exec(ctx, `SELECT activity.ensure_partition($1::date)`, month)
		refused(t, name, err, "22023")
	}
	// An event outside every partition is refused, not routed elsewhere.
	props, _ := genactivity.AdminSettingsUpdateProperties{Changed: []string{"x"}}.Build()
	ev := genactivity.Event{Name: genactivity.AdminSettingsUpdate, Actor: genactivity.Actor{Kind: genactivity.SystemActor}, Properties: props, OccurredAt: time.Now().AddDate(1, 0, 0)}
	err = db.InTx(ctx, w.pool, func(tx pgx.Tx) error { return w.rec.Record(ctx, tx, ev) })
	refused(t, "no partition", err, "23514")
}

// AC-18 (D1, D46 (1), D55, D62): in both login modes, every change other
// than INSERT is refused to the panel login on the parents and on a child
// partition; the trigger refuses UPDATE, DELETE and TRUNCATE even for a
// superuser. Only the two-login mode holds against a compromised panel: a
// single-login install keeps the residual ADMIN escalation of D62, asserted
// here as what it is.
// AC: SPEC-0008 AC-18
func TestAppendOnlyForTheApplicationRole(t *testing.T) {
	for name, mk := range map[string]func(*testing.T, time.Time) *appWorld{"two-login": newTwoLoginWorld, "single-login": newAppWorld} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w := mk(t, time.Now())
			if _, err := w.m.EnsurePartitions(ctx); err != nil {
				t.Fatal(err)
			}
			w.record(w.clk.Now())
			appendOnlyRefusals(t, w)
			// F3: the owner role has no CREATE on the database.
			var create bool
			if err := w.super.QueryRow(ctx, `SELECT has_database_privilege('halvo_activity_owner', current_database(), 'CREATE')`).Scan(&create); err != nil || create {
				t.Fatalf("halvo_activity_owner has CREATE on the database: %v %v", create, err)
			}
			var ownerMember, ownerAdmin, setMaint, inheritMaint, adminMaint bool
			if err := w.super.QueryRow(ctx, `SELECT
				coalesce(bool_or(true) FILTER (WHERE g.rolname = 'halvo_activity_owner'), false),
				coalesce(bool_or(m.admin_option) FILTER (WHERE g.rolname = 'halvo_activity_owner'), false),
				coalesce(bool_or(m.set_option) FILTER (WHERE g.rolname = 'halvo_maintenance'), false),
				coalesce(bool_or(m.inherit_option) FILTER (WHERE g.rolname = 'halvo_maintenance'), false),
				coalesce(bool_or(m.admin_option) FILTER (WHERE g.rolname = 'halvo_maintenance'), false)
				FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid JOIN pg_roles r ON r.oid = m.member WHERE r.rolname = $1`, w.login).
				Scan(&ownerMember, &ownerAdmin, &setMaint, &inheritMaint, &adminMaint); err != nil {
				t.Fatal(err)
			}
			if !setMaint || inheritMaint {
				t.Fatalf("maintenance membership: set=%v inherit=%v", setMaint, inheritMaint)
			}
			residual, err := migrations.AppendOnlyResidual(ctx, w.pool)
			if err != nil {
				t.Fatal(err)
			}
			probe := []string{
				"GRANT halvo_activity_owner TO " + w.login + " WITH INHERIT FALSE, SET TRUE",
				"SET ROLE halvo_activity_owner",
				"ALTER TABLE activity.events DISABLE TRIGGER events_append_only",
				"DELETE FROM activity.events",
				"DROP TABLE activity.events_p" + w.clk.Now().UTC().Format("200601"),
			}
			if w.twoLog {
				// D62: no membership in the owner role at all, no ADMIN on
				// either role; the reviewer's escalation fails at its first step.
				if ownerMember || ownerAdmin || adminMaint || residual != "" {
					t.Fatalf("two-login: owner member=%v admin=%v, maintenance admin=%v, residual %q", ownerMember, ownerAdmin, adminMaint, residual)
				}
				for _, stmt := range probe[:2] {
					_, err := w.pool.Exec(ctx, stmt)
					refused(t, stmt, err, "42501")
				}
				escalate(t, w, func(tx pgx.Tx) {
					for _, stmt := range []string{"SET LOCAL ROLE halvo_maintenance", "DELETE FROM activity.events"} {
						if _, err := tx.Exec(ctx, stmt); err != nil {
							refused(t, stmt, err, "42501")
							return
						}
					}
					t.Fatal("DELETE through halvo_maintenance succeeded")
				})
				return
			}
			// Single-login residual (D62, T-B11): the login that created the
			// roles keeps ADMIN on halvo_activity_owner and can escalate.
			if !ownerAdmin || ownerMember && !ownerAdmin || !strings.Contains(residual, "ADMIN") {
				t.Fatalf("single-login residual not visible: admin=%v residual %q", ownerAdmin, residual)
			}
			escalate(t, w, func(tx pgx.Tx) {
				for _, stmt := range probe {
					if _, err := tx.Exec(ctx, stmt); err != nil {
						t.Fatalf("the documented residual changed (%s): %v", stmt, err)
					}
				}
			})
			var n int
			if err := w.pool.QueryRow(ctx, `SELECT count(*) FROM activity.events`).Scan(&n); err != nil || n != 1 {
				t.Fatalf("events after the rolled-back escalation: %d %v", n, err)
			}
		})
	}
}

// escalate runs fn in a transaction that is always rolled back.
func escalate(t *testing.T, w *appWorld, fn func(tx pgx.Tx)) {
	t.Helper()
	ctx := context.Background()
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	fn(tx)
}

func appendOnlyRefusals(t *testing.T, w *appWorld) {
	t.Helper()
	ctx := context.Background()
	child := "activity.events_p" + w.clk.Now().UTC().Format("200601")
	childSubjects := "activity.event_subjects_p" + w.clk.Now().UTC().Format("200601")
	for _, stmt := range []string{
		"UPDATE activity.events SET reported_by_node = true",
		"DELETE FROM activity.events",
		"TRUNCATE activity.events",
		"UPDATE activity.event_subjects SET position = 0",
		"DELETE FROM activity.event_subjects",
		"TRUNCATE activity.event_subjects",
		"DROP TABLE activity.events",
		"ALTER TABLE activity.events DETACH PARTITION " + child,
		"ALTER TABLE activity.events DISABLE TRIGGER events_append_only",
		"UPDATE " + child + " SET reported_by_node = true",
		"DELETE FROM " + child,
		"TRUNCATE " + child,
		"DROP TABLE " + child,
		"TRUNCATE " + childSubjects,
		"DROP TABLE " + childSubjects,
		"ALTER TABLE activity.event_subjects DETACH PARTITION " + childSubjects,
		"CREATE TABLE activity.events_p190001 PARTITION OF activity.events FOR VALUES FROM ('1900-01-01') TO ('1900-02-01')",
		"SELECT activity.ensure_partition(date_trunc('month', now())::date)",
		"SELECT activity.drop_partitions_before('1900-01-01')",
		"SET ROLE halvo_activity_owner",
	} {
		_, err := w.pool.Exec(ctx, stmt)
		refused(t, stmt, err, "42501", "42809")
	}
	// The trigger holds even without privilege checks (superuser).
	for _, stmt := range []string{
		"UPDATE activity.events SET reported_by_node = true",
		"DELETE FROM activity.events",
		"TRUNCATE activity.events",
		"TRUNCATE " + child,
		"UPDATE " + child + " SET reported_by_node = true",
		"DELETE FROM " + child, // row triggers fire only for existing rows
		"TRUNCATE activity.event_subjects",
		"TRUNCATE " + childSubjects,
	} {
		_, err := w.super.Exec(ctx, stmt)
		refused(t, "superuser "+stmt, err, "42501")
	}
	var n int
	if err := w.pool.QueryRow(ctx, `SELECT count(*) FROM activity.events`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("events after refused changes: %d %v", n, err)
	}
}

// F2 (D62): the definer functions put pg_temp last and qualify the
// catalogs, so temp tables of the caller named like catalogs cannot make
// drop_partitions_before drop a foreign table.
func TestDefinerFunctionsIgnoreTempShadowing(t *testing.T) {
	ctx := context.Background()
	w := newTwoLoginWorld(t, time.Now())
	if _, err := w.super.Exec(ctx, `CREATE TABLE activity.events_p190001 (x int)`); err != nil {
		t.Fatal(err)
	}
	conn, err := w.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, stmt := range []string{
		"SET ROLE " + activity.MaintenanceRole,
		`CREATE TEMP TABLE pg_inherits (inhrelid oid, inhparent oid)`,
		`CREATE TEMP TABLE pg_class (oid oid, relname name, relnamespace oid)`,
		`CREATE TEMP TABLE pg_namespace (oid oid, nspname name)`,
		`INSERT INTO pg_temp.pg_inherits VALUES ('activity.events_p190001'::regclass, 'activity.events'::regclass)`,
		`INSERT INTO pg_temp.pg_class VALUES ('activity.events_p190001'::regclass, 'events_p190001', 'activity'::regnamespace)`,
		`INSERT INTO pg_temp.pg_namespace VALUES ('activity'::regnamespace, 'activity')`,
		`GRANT SELECT ON pg_temp.pg_inherits, pg_temp.pg_class, pg_temp.pg_namespace TO PUBLIC`,
	} {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	var dropped int
	if err := conn.QueryRow(ctx, `SELECT activity.drop_partitions_before('1990-01-01')`).Scan(&dropped); err != nil || dropped != 0 {
		t.Fatalf("drop with shadowed catalogs: %d %v", dropped, err)
	}
	var created bool
	if err := conn.QueryRow(ctx, `SELECT activity.ensure_partition(date_trunc('month', now() AT TIME ZONE 'UTC')::date)`).Scan(&created); err != nil {
		t.Fatalf("ensure with shadowed catalogs: %v", err)
	}
	_, _ = conn.Exec(ctx, "RESET ROLE")
	var foreign bool
	if err := w.super.QueryRow(ctx, `SELECT to_regclass('activity.events_p190001') IS NOT NULL`).Scan(&foreign); err != nil || !foreign {
		t.Fatalf("the foreign table was dropped through shadowed catalogs: %v %v", foreign, err)
	}
	var path []string
	if err := w.super.QueryRow(ctx, `SELECT array_agg(p.proconfig[1] ORDER BY p.proname) FROM pg_proc p
		WHERE p.pronamespace = 'activity'::regnamespace AND p.prosecdef`).Scan(&path); err != nil ||
		!slices.Equal(path, []string{"search_path=pg_catalog, activity, pg_temp", "search_path=pg_catalog, activity, pg_temp"}) {
		t.Fatalf("definer search paths %v %v", path, err)
	}
}

// AC-02, AC-18 (D8, D55): retention drops whole monthly partitions only
// (injected clock across month boundaries), refuses a cutoff inside the
// retention and leaves a foreign table of the schema alone.
// AC: SPEC-0008 AC-02
// AC: SPEC-0008 AC-18
func TestRetentionDropsWholePartitions(t *testing.T) {
	ctx := context.Background()
	base := firstOfMonth(time.Now()).AddDate(0, -10, 0) // ten months ago
	start := base.AddDate(0, 0, 9)
	w := newAppWorld(t, start)
	w.days = 400
	if _, err := w.m.EnsurePartitions(ctx); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{start, start.AddDate(0, 1, 0), start.AddDate(0, 2, 0)} {
		w.record(at)
	}
	if _, err := w.super.Exec(ctx, `CREATE TABLE activity.events_p190001 (x int)`); err != nil {
		t.Fatal(err)
	}
	older := len(monthNames(firstOfMonth(start.AddDate(0, 0, -400)), base.AddDate(0, -1, 0)))
	w.days = 90
	// The cutoff lies 20 days into the base month: it ends after the cutoff.
	w.clk.Set(base.AddDate(0, 0, 90+20).Add(23 * time.Hour))
	if n, err := w.m.DropExpired(ctx); err != nil || n != 2*older {
		t.Fatalf("drop before the month boundary: %d %v, want %d", n, err, 2*older)
	}
	if got := w.partitions(); got[0] != "events_p"+base.Format("200601") {
		t.Fatalf("partitions: %v", got)
	}
	// Across the boundary: the cutoff is the first of the next month.
	w.clk.Set(base.AddDate(0, 1, 90))
	if n, err := w.m.DropExpired(ctx); err != nil || n != 2 {
		t.Fatalf("drop after the month boundary: %d %v", n, err)
	}
	var left int
	if err := w.pool.QueryRow(ctx, `SELECT count(*) FROM activity.events`).Scan(&left); err != nil || left != 2 {
		t.Fatalf("events left: %d %v", left, err)
	}
	var foreign bool
	if err := w.super.QueryRow(ctx, `SELECT to_regclass('activity.events_p190001') IS NOT NULL`).Scan(&foreign); err != nil || !foreign {
		t.Fatalf("foreign table dropped: %v %v", foreign, err)
	}
	// A cutoff inside the stored retention (default 90, read by the
	// function itself) is refused, whatever the caller believes.
	w.days = 30
	w.clk.Set(time.Now())
	if _, err := w.m.DropExpired(ctx); !errors.Is(err, activity.ErrCutoffInsideRetention) {
		t.Fatalf("cutoff inside the retention: %v", err)
	}
	if _, err := w.super.Exec(ctx, `INSERT INTO platform.settings (key, value, updated_at) VALUES ('activity.retention_days', '30', now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.m.DropExpired(ctx); err != nil {
		t.Fatalf("cutoff at the stored retention: %v", err)
	}
}

// AC-18 (D55, readiness audit): the roles are created idempotently: the
// superuser template and two application databases migrated in one
// cluster, and the role block run again.
// AC: SPEC-0008 AC-18
func TestRolesIdempotent(t *testing.T) {
	ctx := context.Background()
	a := newAppWorld(t, time.Now())
	b := newAppWorld(t, time.Now())
	for _, w := range []*appWorld{a, b} {
		if _, err := w.m.EnsurePartitions(ctx); err != nil {
			t.Fatal(err)
		}
		w.record(w.clk.Now())
	}
	if _, err := a.super.Exec(ctx, `DO $$ BEGIN
		IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'halvo_activity_owner') THEN CREATE ROLE halvo_activity_owner NOLOGIN; END IF;
		IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'halvo_maintenance') THEN CREATE ROLE halvo_maintenance NOLOGIN; END IF;
	END $$`); err != nil {
		t.Fatal(err)
	}
	var owner string
	if err := a.super.QueryRow(ctx, `SELECT tableowner FROM pg_tables WHERE schemaname = 'activity' AND tablename = 'events'`).Scan(&owner); err != nil || owner != "halvo_activity_owner" {
		t.Fatalf("owner %q %v", owner, err)
	}
	// The superuser-migrated databases of every other test use the same roles.
	p := paneltest.Pool(t)
	if err := p.QueryRow(ctx, `SELECT tableowner FROM pg_tables WHERE schemaname = 'activity' AND tablename = 'events'`).Scan(&owner); err != nil || owner != "halvo_activity_owner" {
		t.Fatalf("template owner %q %v", owner, err)
	}
}
