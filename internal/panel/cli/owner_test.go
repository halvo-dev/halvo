package cli_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
)

// credentialsDir writes systemd-style credentials (name → content) into a
// new directory and returns it ($CREDENTIALS_DIRECTORY).
func credentialsDir(t *testing.T, creds map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, v := range creds {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v+"\n"), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// writeEnvFile writes an operator env file (0640) and returns its path.
func writeEnvFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "halvo.env")
	if err := os.WriteFile(p, []byte(content), 0o640); err != nil { //nolint:gosec // the operator file's mode (0640 root:halvo, D52)
		t.Fatal(err)
	}
	return p
}

// SPEC-0008 D62: with the owner credential (SPEC-0012 D43, SPEC-0014 D5:
// database-owner-url in $CREDENTIALS_DIRECTORY), migrate runs the
// migrations as the owner login and grants the runtime login only what it
// needs; no residual warning, the owner URL never appears in the output.
func TestMigrateWithOwnerLogin(t *testing.T) {
	runtime, owner := paneltest.TwoLoginEmptyDatabaseURL(t)
	keyPath := filepath.Join(t.TempDir(), "master.key")
	env := map[string]string{config.EnvDatabaseURL: runtime.Reveal(), config.EnvMasterKeyFile: keyPath,
		config.EnvCredentialsDirectory: credentialsDir(t, map[string]string{config.CredentialOwnerURL: owner.Reveal()})}
	for range 2 { // idempotent
		r := halvo(t, env, "", "migrate", "--dev")
		if r.code != 0 {
			t.Fatalf("migrate: %d %s", r.code, r.stderr)
		}
		if strings.Contains(r.stderr, "append-only only against") || strings.Contains(r.stderr, "halvo-app-test") {
			t.Fatalf("stderr: %s", r.stderr)
		}
	}
	pool := paneltest.PoolFor(t, runtime)
	ctx := context.Background()
	if residual, err := migrations.AppendOnlyResidual(ctx, pool); err != nil || residual != "" {
		t.Fatalf("residual %q %v", residual, err)
	}
	var tableOwner string
	var canInsert, canDelete bool
	if err := pool.QueryRow(ctx, `SELECT tableowner, has_table_privilege('activity.events', 'INSERT'), has_table_privilege('activity.events', 'DELETE')
		FROM pg_tables WHERE schemaname = 'platform' AND tablename = 'settings'`).Scan(&tableOwner, &canInsert, &canDelete); err != nil {
		t.Fatal(err)
	}
	if tableOwner != paneltest.AppLogin || !canInsert || canDelete {
		t.Fatalf("owner %s insert %v delete %v", tableOwner, canInsert, canDelete)
	}
	// The runtime login bootstrapped the keys through its grants.
	if n := signingKeys(t, pool); n != 1 {
		t.Fatalf("%d signing keys", n)
	}
	// Single-login migrate of the same database warns about the residual.
	r := halvo(t, map[string]string{config.EnvDatabaseURL: owner.Reveal(), config.EnvMasterKeyFile: keyPath}, "", "migrate", "--dev")
	if r.code != 0 || !strings.Contains(r.stderr, "SPEC-0008 D62") {
		t.Fatalf("single-login migrate: %d %s", r.code, r.stderr)
	}
}

// The owner URL is a secret: an unreachable one never appears in errors,
// and it must name another login than the runtime URL.
func TestOwnerURLNotLogged(t *testing.T) {
	const word = "0wner-db-planted-value"
	runtime := paneltest.DatabaseURL(t)
	owner := func(v string) map[string]string {
		return map[string]string{config.EnvDatabaseURL: runtime.Reveal(),
			config.EnvCredentialsDirectory: credentialsDir(t, map[string]string{config.CredentialOwnerURL: v})}
	}
	r := halvo(t, owner("postgres://o:"+word+"@127.0.0.1:1/x?connect_timeout=1"), "", "migrate")
	if r.code == 0 || strings.Contains(r.stderr, word) {
		t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
	}
	r = halvo(t, owner(runtime.Reveal()), "", "migrate")
	if r.code == 0 || !strings.Contains(r.stderr, config.CredentialOwnerURL) || strings.Contains(r.stderr, runtime.Reveal()) {
		t.Fatalf("same URL: %d %s", r.code, r.stderr)
	}
}

// SPEC-0014 AC-08, S-13: the owner URL is accepted only as the credential
// (SPEC-0012 D43). The variable in the environment fails migrate naming
// the credential (never the value), and an env file holding it fails the
// start of every command that reads one.
// AC: SPEC-0014 AC-08
func TestOwnerURLOnlyAsCredential(t *testing.T) {
	const word = "0wner-in-the-environment"
	r := halvo(t, map[string]string{config.EnvDatabaseURL: "postgres://rt@127.0.0.1:1/x", config.EnvDatabaseOwnerURL: "postgres://o:" + word + "@db/x"}, "", "migrate")
	if r.code != 1 || !strings.Contains(r.stderr, config.CredentialOwnerURL) || strings.Contains(r.stderr, word) {
		t.Fatalf("owner URL from the environment: %d %s", r.code, r.stderr)
	}
	// Review L4: every command that reads configuration refuses it too.
	for _, args := range [][]string{{"info"}, {"serve", "--dev"}, {"user", "list"}, {"health"}, {"doctor"}} {
		r := halvo(t, map[string]string{config.EnvDatabaseURL: "postgres://rt@127.0.0.1:1/x", config.EnvDatabaseOwnerURL: "postgres://o:" + word + "@db/x"}, "", args...)
		if r.code == 0 || !strings.Contains(r.stderr, config.CredentialOwnerURL) || strings.Contains(r.stderr, word) {
			t.Errorf("%v with the owner URL in the environment: %d %s", args, r.code, r.stderr)
		}
	}
	file := writeEnvFile(t, config.EnvDatabaseOwnerURL+"=postgres://o:"+word+"@db/x\n")
	r = halvo(t, nil, "", "info", "--env-file", file)
	if r.code != 1 || !strings.Contains(r.stderr, config.EnvDatabaseOwnerURL) || !strings.Contains(r.stderr, config.CredentialOwnerURL) || strings.Contains(r.stderr, word) {
		t.Fatalf("owner URL in the env file: %d %s", r.code, r.stderr)
	}
}

// Review L4: every command but migrate drops the owner connection from its
// process environment, so no child process inherits it.
func TestOwnerURLDroppedFromTheEnvironment(t *testing.T) {
	t.Setenv(config.EnvDatabaseOwnerURL, "postgres://owner@db/halvo")
	if r := halvo(t, nil, "", "--version"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	if v, set := os.LookupEnv(config.EnvDatabaseOwnerURL); set {
		t.Fatalf("owner URL still in the environment: %q", v)
	}
}
