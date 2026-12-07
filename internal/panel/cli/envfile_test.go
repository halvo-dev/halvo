package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
)

// SPEC-0014 AC-08, D52, D5: a CLI subcommand run from a shell takes its
// whole configuration from --env-file; the database URL comes from the
// file's HALVO_DATABASE_URL_FILE (a 0600 secret file), never from the env
// file itself. The process environment beats the file.
// AC: SPEC-0014 AC-08
func TestCLIWithEnvFile(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	secretPath := filepath.Join(t.TempDir(), "database-url")
	if err := os.WriteFile(secretPath, []byte(p.DBURL.Reveal()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := writeEnvFile(t, "# halvo.env\n"+config.EnvDatabaseURLFile+"="+secretPath+"\n"+config.EnvMasterKeyFile+"="+p.KeyPath+"\n"+config.EnvPublicURL+"="+p.PublicURL.String()+"\n")
	r := halvo(t, nil, "", "info", "--env-file", file, "--dev")
	if r.code != 0 || !strings.Contains(r.stdout, "panel: halvo") {
		t.Fatalf("info from the env file: %d %s %s", r.code, r.stdout, r.stderr)
	}
	if strings.Contains(r.stderr, p.DBURL.Reveal()) {
		t.Fatal("the database URL was logged")
	}
	// The process environment wins: an unreachable URL there fails.
	r = halvo(t, map[string]string{config.EnvDatabaseURL: "postgres://nobody@127.0.0.1:1/x?connect_timeout=1"}, "", "info", "--env-file", file, "--dev")
	if r.code == 0 {
		t.Fatal("the env file beat the process environment")
	}
	// Without --env-file and without a default file, nothing is read.
	if r = halvo(t, nil, "", "info", "--dev"); r.code == 0 || !strings.Contains(r.stderr, config.EnvDatabaseURL) {
		t.Fatalf("no env file: %d %s", r.code, r.stderr)
	}
}
