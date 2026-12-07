package cli_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
)

// SPEC-0012 D32, D45(3) (TASK-0114 AC-3, AC-8): halvo version --json names
// the product, version, contract and the built-in release key IDs (slot 1:
// Jonas's production key FA2FB7405E648E08, slot 2 empty, no test keys;
// TASK-0334).
// Task: TASK-0334 AC-01
func TestVersionJSON(t *testing.T) {
	r := halvo(t, nil, "", "version", "--json")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	var v cli.VersionInfo
	dec := json.NewDecoder(strings.NewReader(r.stdout))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("%v: %s", err, r.stdout)
	}
	if v.Product != "halvo" || v.ContractVersion != "v1.10" || !slices.Equal(v.ReleaseKeyIDs, []string{"FA2FB7405E648E08"}) || v.TestKeys || v.Version == "" {
		t.Fatalf("%+v", v)
	}
	if !strings.Contains(r.stdout, `"release_key_ids":["FA2FB7405E648E08"]`) {
		t.Fatalf("key IDs not exactly the production key: %s", r.stdout)
	}
	if r := halvo(t, nil, "", "version", "--bogus"); r.code == 0 {
		t.Fatal("unknown flag accepted")
	}
}

// fakePgDump puts a pg_dump on PATH that records its arguments and
// environment and writes a recognizable dump to stdout.
func fakePgDump(t *testing.T) (log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + log + "\nprintf 'user=%s db=%s pw=%s\\n' \"$PGUSER\" \"$PGDATABASE\" \"${PGPASSWORD:+set}\" >> " + log + "\nprintf 'PGDMP-fake'\n"
	if err := os.WriteFile(filepath.Join(dir, "pg_dump"), []byte(script), 0o700); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// SPEC-0012 D14, D45(3) (TASK-0114 AC-8): migrate --backup-dir writes a
// pg_dump -Fc into a new 0600 file before migrating, with the credentials
// only in pg_dump's environment (never argv); a database above the
// binary's highest migration is schema_too_new for migrate and serve
// (exit 1) and nothing is dumped or migrated.
func TestMigrateBackupDirAndSchemaTooNew(t *testing.T) {
	calls := fakePgDump(t)
	url := paneltest.EmptyDatabaseURL(t)
	keyPath := filepath.Join(t.TempDir(), "master.key")
	env := map[string]string{config.EnvDatabaseURL: url.Reveal(), config.EnvMasterKeyFile: keyPath}
	if r := halvo(t, env, "", "migrate", "--dev"); r.code != 0 {
		t.Fatalf("migrate: %s", r.stderr)
	}
	backups := filepath.Join(t.TempDir(), "db")
	if r := halvo(t, env, "", "migrate", "--backup-dir", backups); r.code != 0 {
		t.Fatalf("migrate --backup-dir: %s", r.stderr)
	}
	entries, err := os.ReadDir(backups)
	if err != nil || len(entries) != 1 {
		t.Fatalf("backups: %v %v", entries, err)
	}
	fi, _ := entries[0].Info()
	data, _ := os.ReadFile(filepath.Join(backups, entries[0].Name())) //nolint:gosec // test path
	if fi.Mode().Perm() != 0o600 || string(data) != "PGDMP-fake" || !strings.HasPrefix(entries[0].Name(), "halvo-") {
		t.Fatalf("backup %s %v %q", entries[0].Name(), fi.Mode(), data)
	}
	logged, _ := os.ReadFile(calls) //nolint:gosec // test path
	if !strings.Contains(string(logged), "-Fc --no-password\n") || strings.Contains(string(logged), url.Reveal()) || !strings.Contains(string(logged), "pw=set") {
		t.Fatalf("pg_dump call: %s", logged)
	}
	if r := halvo(t, env, "", "migrate", "--backup-dir", "relative"); r.code == 0 {
		t.Fatal("relative --backup-dir accepted")
	}
	pool := paneltest.PoolFor(t, url)
	if _, err := pool.Exec(context.Background(), `INSERT INTO platform_goose_version (version_id, is_applied) VALUES ($1, true)`, migrations.Latest()+1); err != nil {
		t.Fatal(err)
	}
	r := halvo(t, env, "", "migrate", "--backup-dir", backups)
	if r.code != 1 || !strings.Contains(r.stderr, "schema_too_new") {
		t.Fatalf("migrate of a newer schema: %d %s", r.code, r.stderr)
	}
	if entries, _ := os.ReadDir(backups); len(entries) != 1 {
		t.Fatal("a refused migrate dumped")
	}
	env[config.EnvPublicURL] = "http://127.0.0.1:8080"
	r = halvo(t, env, "", "serve", "--dev", "--listen", "127.0.0.1:0")
	if r.code != 1 || !strings.Contains(r.stderr, "schema_too_new") {
		t.Fatalf("serve of a newer schema: %d %s", r.code, r.stderr)
	}
}

// SPEC-0012 D42, D43 (TASK-0114 AC-6, AC-7): with the unit's
// LoadCredential= files, migrate reads the runtime and the owner URL from
// $CREDENTIALS_DIRECTORY (nothing in argv or the environment) and the master
// key from %d/master.key; the owner login owns the new schema.
func TestMigrateFromCredentialsDirectory(t *testing.T) {
	runtime, owner := paneltest.TwoLoginEmptyDatabaseURL(t)
	creds := t.TempDir()
	for name, v := range map[string]string{config.CredentialDatabaseURL: runtime.Reveal() + "\n", config.CredentialOwnerURL: owner.Reveal() + "\n"} {
		if err := os.WriteFile(filepath.Join(creds, name), []byte(v), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{config.EnvCredentialsDirectory: creds, config.EnvMasterKeyFile: "%d/" + config.CredentialMasterKey}
	r := halvo(t, env, "", "migrate", "--dev")
	if r.code != 0 {
		t.Fatalf("migrate: %d %s", r.code, r.stderr)
	}
	if strings.Contains(r.stderr, owner.Reveal()) || strings.Contains(r.stderr, "SPEC-0008 D62") {
		t.Fatalf("stderr: %s", r.stderr)
	}
	if fi, err := os.Stat(filepath.Join(creds, config.CredentialMasterKey)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("master key in the credentials directory: %v %v", fi, err)
	}
	pool := paneltest.PoolFor(t, runtime)
	var schemaOwner string
	if err := pool.QueryRow(context.Background(), `SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = 'updates'`).Scan(&schemaOwner); err != nil {
		t.Fatal(err)
	}
	if schemaOwner != paneltest.AppLogin {
		t.Fatalf("updates schema owned by %s", schemaOwner)
	}
	// Without the variable the master key is found as master.key there.
	if got := config.MasterKeyPath("", func(k string) string { return map[string]string{config.EnvCredentialsDirectory: creds}[k] }); got != filepath.Join(creds, config.CredentialMasterKey) {
		t.Fatalf("MasterKeyPath: %s", got)
	}
}
