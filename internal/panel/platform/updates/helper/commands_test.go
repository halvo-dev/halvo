package helper_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/panel/platform/updates/helper"
)

// commandLines renders every command the helper ran as "user path args",
// with the world's directories replaced by placeholders so the list can be
// pinned.
func (w *world) commandLines() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	lines := make([]string, 0, len(w.calls))
	for _, c := range w.calls {
		user := c.User
		if user == "" {
			user = "root"
		}
		line := user + " " + strings.Join(append([]string{c.Path}, c.Args...), " ")
		line = strings.ReplaceAll(line, w.helperDir, "$HELPER")
		lines = append(lines, line)
	}
	return lines
}

// PRIV/parity D1-07 (FT-R1a, SPEC-0012): the update helper runs a fixed
// command list and has no hook mechanism. A successful apply runs exactly
// these programs with these arguments, in this order; any added program (a
// pre/post hook, a shell) fails this test.
func TestApplyRunsOnlyTheFixedCommandList(t *testing.T) {
	w := newWorld(t)
	run := w.request("1.2.0")
	if err := helper.Apply(context.Background(), w.env()); err != nil {
		t.Fatal(err)
	}
	if st := w.state(); st.Run == nil || st.Run.State != updates.StateSucceeded {
		t.Fatalf("state: %+v", st.Run)
	}
	want := []string{
		"root /usr/bin/pg_dump --version",
		"postgres /usr/bin/pg_dump -Fc --no-password -- halvo",
		"root /usr/bin/dpkg -i --force-confold -- " + filepath.Join("$HELPER", "private", "staging", run+".deb"),
		"halvo /usr/bin/halvo migrate",
		"root /usr/bin/systemctl restart halvo.service",
	}
	// TASK-0291: the stability watch only reads the unit's state: once
	// before and once per poll of its 30 s window (the fake clock advances
	// 2 s per poll).
	for range 1 + int(helper.WatchWindow/(2*time.Second)) {
		want = append(want, "root /usr/bin/systemctl show --property=ActiveState --property=MainPID --property=NRestarts -- halvo.service")
	}
	if got := w.commandLines(); !slices.Equal(got, want) {
		t.Fatalf("commands:\n got %q\nwant %q", got, want)
	}
}

// PRIV/parity D1-07 (FT-R1a): the rollback path is pinned as well: after
// a failing migration only the programs of the fixed list run (stop,
// database recreation and restore as postgres, reinstall of the cached
// previous package, restart), in this order, nothing else.
func TestRollbackRunsOnlyTheFixedCommandList(t *testing.T) {
	w := newWorld(t)
	w.migrateErr = errors.New("exit status 1")
	run := w.request("1.2.0")
	if err := helper.Apply(context.Background(), w.env()); err == nil {
		t.Fatal("apply succeeded")
	}
	if st := w.state(); st.Run == nil || st.Run.State != updates.StateRolledBack {
		t.Fatalf("state: %+v", st.Run)
	}
	want := []string{
		"root /usr/bin/pg_dump --version",
		"postgres /usr/bin/pg_dump -Fc --no-password -- halvo",
		"root /usr/bin/dpkg -i --force-confold -- " + filepath.Join("$HELPER", "private", "staging", run+".deb"),
		"halvo /usr/bin/halvo migrate",
		"root /usr/bin/systemctl stop halvo.service",
		"postgres /usr/bin/psql -X -q -v ON_ERROR_STOP=1 -v db=halvo -v owner=halvo_owner",
		"postgres /usr/bin/psql -X -q -v ON_ERROR_STOP=1",
		"postgres /usr/bin/pg_restore --exit-on-error --single-transaction --no-password -d halvo",
		"postgres /usr/bin/psql -X -q -v ON_ERROR_STOP=1",
		"root /usr/bin/dpkg -i --force-confold -- " + filepath.Join("$HELPER", "private", "cache", "1.1.0.deb"),
		"root /usr/bin/systemctl restart halvo.service",
	}
	if got := w.commandLines(); !slices.Equal(got, want) {
		t.Fatalf("commands:\n got %q\nwant %q", got, want)
	}
}
