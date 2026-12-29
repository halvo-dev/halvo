package cli_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/config"
)

// migrateAt runs `halvo migrate --backup-dir` at now.
func migrateAt(now time.Time, env map[string]string, backups string) run {
	var out, errOut bytes.Buffer
	code := cli.Main(context.Background(), []string{"migrate", "--dev", "--backup-dir", backups}, cli.IO{
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut, Clock: clock.NewManual(now),
		Env: func(k string) string { return env[k] },
	})
	return run{code: code, stdout: out.String(), stderr: errOut.String()}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// A start keeps the newest ten dumps and the newest one of each of the three
// schema versions before, and removes the others, but only when the dump and
// the migration succeeded. What does not have the name of a dump stays.
// Task: TASK-0714 AC-04
func TestMigrateKeepsTheNewestDumps(t *testing.T) {
	fakePgDump(t)
	url := paneltest.EmptyDatabaseURL(t)
	env := map[string]string{config.EnvDatabaseURL: url.Reveal(), config.EnvMasterKeyFile: filepath.Join(t.TempDir(), "master.key")}
	if r := halvo(t, env, "", "migrate", "--dev"); r.code != 0 {
		t.Fatalf("migrate: %s", r.stderr)
	}
	start := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	latest := migrations.Latest()
	dump := func(schema int64, day int) string {
		return fmt.Sprintf("halvo-%d-%s.dump", schema, start.AddDate(0, 0, day).Format("20060102T150405Z"))
	}
	dir := t.TempDir()
	put := func(name string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		return name
	}
	var keep, remove []string
	// Four older schema versions, each with two dumps.
	for i := range int64(4) {
		older := put(dump(latest-4+i, int(2*i)))
		newer := put(dump(latest-4+i, int(2*i)+1))
		remove = append(remove, older)
		if i == 0 {
			remove = append(remove, newer)
		} else {
			keep = append(keep, newer)
		}
	}
	// Twelve starts since the update, the last three within one second.
	for day := 10; day < 19; day++ {
		put(dump(latest, day))
	}
	second := strings.TrimSuffix(dump(latest, 19), ".dump")
	for _, n := range []string{"", "_2", "_10"} {
		keep = append(keep, put(second+n+".dump"))
	}
	for day := 10; day < 19; day++ {
		if day < 13 {
			remove = append(remove, dump(latest, day))
		} else {
			keep = append(keep, dump(latest, day))
		}
	}
	// None of these is a dump of migrate.
	for _, name := range []string{"halvo-2025-01-01.dump", "before-the-move.dump", "halvo-1-20250101T000000Z.dump.old", "halvo-01-20250101T000000Z.dump",
		"halvo-1-20251399T000000Z.dump", "halvo-1-20250101T000000Z_1.dump", "db-1.0.0-upd_1.dump", "notes.txt"} {
		keep = append(keep, put(name))
	}
	folder, link, target := "halvo-1-20250102T000000Z.dump", "halvo-1-20250103T000000Z.dump", filepath.Join(t.TempDir(), "target")
	if err := os.Mkdir(filepath.Join(dir, folder), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
		t.Fatal(err)
	}
	keep = append(keep, folder, link)
	before := dirNames(t, dir)

	// A failed dump.
	path := os.Getenv("PATH")
	putPgDump(t, "#!/bin/sh\nexit 1\n")
	if r := migrateAt(start.AddDate(0, 0, 20), env, dir); r.code == 0 {
		t.Fatal("migrate without a dump")
	}
	if got := dirNames(t, dir); !slices.Equal(got, before) {
		t.Fatalf("after a failed dump: %q, before %q", got, before)
	}
	t.Setenv("PATH", path)

	// A failed migration: its dump is one more, none is gone.
	pool := paneltest.PoolFor(t, url)
	execSQL(t, pool, "CREATE TABLE applied AS SELECT * FROM platform_goose_version", "DELETE FROM platform_goose_version WHERE version_id > 1")
	if r := migrateAt(start.AddDate(0, 0, 21), env, dir); r.code == 0 {
		t.Fatal("the migrations ran twice")
	}
	if got := dirNames(t, dir); len(got) != len(before)+1 || !slices.Contains(got, dump(1, 21)) {
		t.Fatalf("after a failed migration: %q, before %q", got, before)
	}
	execSQL(t, pool, "DELETE FROM platform_goose_version", "INSERT INTO platform_goose_version OVERRIDING SYSTEM VALUE SELECT * FROM applied")
	if err := os.Remove(filepath.Join(dir, dump(1, 21))); err != nil {
		t.Fatal(err)
	}

	r := migrateAt(start.AddDate(0, 0, 22), env, dir)
	if r.code != 0 {
		t.Fatalf("migrate: %s", r.stderr)
	}
	keep = append(keep, dump(latest, 22))
	slices.Sort(keep)
	if got := dirNames(t, dir); !slices.Equal(got, keep) {
		t.Errorf("kept:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(keep, "\n"))
	}
	if !strings.Contains(r.stderr, fmt.Sprintf("count=%d", len(remove))) && !strings.Contains(r.stderr, fmt.Sprintf(`"count":%d`, len(remove))) {
		t.Errorf("log without the number %d: %s", len(remove), r.stderr)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "precious" { //nolint:gosec // test path
		t.Errorf("target of the link: %q %v", data, err)
	}
}

// Starts within the same second write one dump each.
// Task: TASK-0714 AC-05
func TestStartsWithinOneSecondWriteTheirDumps(t *testing.T) {
	fakePgDump(t)
	env := map[string]string{config.EnvDatabaseURL: paneltest.EmptyDatabaseURL(t).Reveal(), config.EnvMasterKeyFile: filepath.Join(t.TempDir(), "master.key")}
	if r := halvo(t, env, "", "migrate", "--dev"); r.code != 0 {
		t.Fatalf("migrate: %s", r.stderr)
	}
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	runs := make([]run, 3)
	var wg sync.WaitGroup
	for i := range runs {
		wg.Go(func() { runs[i] = migrateAt(now, env, dir) })
	}
	wg.Wait()
	for _, r := range runs {
		if r.code != 0 {
			t.Errorf("exit %d: %s", r.code, r.stderr)
		}
	}
	base := fmt.Sprintf("halvo-%d-20261201T080000Z", migrations.Latest())
	if got, want := dirNames(t, dir), []string{base + ".dump", base + "_2.dump", base + "_3.dump"}; !slices.Equal(got, want) {
		t.Errorf("dumps %q, want %q", got, want)
	}
}
