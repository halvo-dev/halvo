package helper_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/panel/platform/updates/helper"
)

// keepSchema makes the world's release one without a new migration: the
// fake migrate leaves the schema version as it was.
func keepSchema(w *world, env helper.Env) helper.Env {
	inner := env.Runner
	env.Runner = runnerFunc(func(ctx context.Context, c helper.Command) (string, error) {
		out, err := inner.Run(ctx, c)
		if c.Path == "/usr/bin/halvo" {
			w.mu.Lock()
			w.version = 92
			w.mu.Unlock()
		}
		return out, err
	})
	return env
}

// writeDuringWatch writes a row once the panel answers again (maintenance
// off, the third systemctl show is inside the watch) and then breaks the
// new panel, so the stability watch fails. It reports whether the marker
// was off when the row was written.
func writeDuringWatch(w *world) *bool {
	off := new(bool)
	shows := 0
	w.onRun = func(c helper.Command) {
		if c.Path != "/usr/bin/systemctl" || len(c.Args) == 0 {
			return
		}
		switch c.Args[0] {
		case "stop":
			// A rollback stops the broken version; the previous one is
			// healthy again.
			w.mu.Lock()
			w.healthy, w.unitState = true, ""
			w.mu.Unlock()
		case "show":
			shows++
			if shows == 3 {
				*off = !w.markerExists()
				w.mu.Lock()
				w.rows = append(w.rows, "server created after maintenance off")
				w.unitState = "failed"
				w.mu.Unlock()
			}
		}
	}
	return off
}

// TASK-0317 AC-01, AC-02: a write made after maintenance mode went off is
// never lost when the stability watch fails. A release without a schema
// change rolls back to the previous package without touching the database;
// a release that changed the schema is not rolled back automatically (the
// previous binary refuses the newer schema, so a rollback would have to
// restore the pre-update dump): the run ends rollback_failed at check, the
// new version stays installed, maintenance mode is on again and the steps
// name both ways out.
// Task: TASK-0317 AC-01
// Task: TASK-0317 AC-02
// AC: SPEC-0012 AC-04
func TestWriteAfterReadySurvivesFailedWatch(t *testing.T) {
	for _, migrated := range []bool{false, true} {
		name := map[bool]string{false: "same schema", true: "schema changed"}[migrated]
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.rows = []string{"server created before the update"}
			off := writeDuringWatch(w)
			w.request("1.2.0")
			env := w.env()
			if !migrated {
				env = keepSchema(w, env)
			}
			if err := helper.Apply(context.Background(), env); err == nil {
				t.Fatal("apply succeeded")
			}
			if !*off {
				t.Fatal("maintenance mode was on when the row was written")
			}
			if !slices.Contains(w.rows, "server created after maintenance off") {
				t.Fatalf("the write made after maintenance off was lost: rows %q (pg_restore ran %v)", w.rows, w.ran("/usr/bin/pg_restore"))
			}
			if w.ran("/usr/bin/pg_restore") {
				t.Fatal("the dump was restored after maintenance off")
			}
			previous := filepath.Join(w.helperDir, "private", "cache", "1.1.0.deb")
			st := w.state()
			if !migrated {
				if st.Run.State != updates.StateRolledBack || st.Run.FailedStep != "check" || w.markerExists() || !w.ran("/usr/bin/dpkg", "-i", "--force-confold", "--", previous) {
					t.Fatalf("run %+v marker %v", st.Run, w.markerExists())
				}
				return
			}
			if st.Run.State != updates.StateRollbackFailed || st.Run.FailedStep != "check" || !w.markerExists() {
				t.Fatalf("run %+v marker %v", st.Run, w.markerExists())
			}
			if w.ran("/usr/bin/dpkg", "-i", "--force-confold", "--", previous) || w.ran("/usr/bin/systemctl", "stop", "halvo.service") {
				t.Fatal("the new version was stopped or replaced")
			}
			if !strings.Contains(st.Run.Detail, "not rolled back") {
				t.Fatalf("detail %q", st.Run.Detail)
			}
			out := w.out.String()
			for _, want := range []string{"not rolled back", "halvo update resolve", "halvo update rollback --restore-database", "1.2.0", "1.1.0"} {
				if !strings.Contains(out, want) {
					t.Errorf("steps without %q:\n%s", want, out)
				}
			}
			// The operator's ways out: rollback without --restore-database
			// refuses (it would drop the write); resolve keeps the new
			// version and ends maintenance mode.
			if err := helper.Rollback(context.Background(), w.env(), helper.RollbackOptions{}); err == nil || !strings.Contains(err.Error(), "--restore-database") {
				t.Fatalf("rollback without --restore-database: %v", err)
			}
			if err := helper.Resolve(context.Background(), w.env()); err != nil || w.markerExists() {
				t.Fatalf("resolve: %v marker %v", err, w.markerExists())
			}
			if !slices.Contains(w.rows, "server created after maintenance off") {
				t.Fatal("the write was lost after resolve")
			}
		})
	}
}

// TASK-0317 AC-02: a helper killed during the stability watch follows the
// same rule at its next start: rolled back without a restore when the
// schema is unchanged, otherwise held (rollback_failed at check, marker
// on) with the write kept.
// Task: TASK-0317 AC-02
func TestInterruptedWatchKeepsWrites(t *testing.T) {
	for _, migrated := range []bool{false, true} {
		w := newWorld(t)
		w.onRun = func(c helper.Command) {
			if c.Path == "/usr/bin/systemctl" && len(c.Args) > 0 && c.Args[0] == "show" {
				w.onRun = nil
				w.rows = append(w.rows, "written during the watch")
				panic(crash{})
			}
		}
		w.request("1.2.0")
		env := w.env()
		if !migrated {
			env = keepSchema(w, env)
		}
		func() {
			defer func() {
				if r := recover(); r != (crash{}) {
					t.Fatalf("no crash: %v", r)
				}
			}()
			_ = helper.Apply(context.Background(), env)
		}()
		err := helper.Apply(context.Background(), env)
		st := w.state()
		if !slices.Contains(w.rows, "written during the watch") || w.ran("/usr/bin/pg_restore") {
			t.Fatalf("migrated %v: the write was lost: %q", migrated, w.rows)
		}
		if !migrated && (err != nil || st.Run.State != updates.StateRolledBack || st.Run.FailedStep != "check" || w.markerExists()) {
			t.Fatalf("same schema: %v %+v", err, st.Run)
		}
		if migrated && (err == nil || st.Run.State != updates.StateRollbackFailed || st.Run.FailedStep != "check" || !w.markerExists()) {
			t.Fatalf("schema changed: %v %+v", err, st.Run)
		}
	}
}
