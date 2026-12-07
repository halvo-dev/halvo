package cli_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
)

// packagedCredentials writes the installer's credential directory
// (SPEC-0012 D42, D43: 0700, files 0600) with the runtime URL and the
// master key.
func packagedCredentials(t *testing.T, p *paneltest.Panel) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "credentials")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{config.CredentialDatabaseURL: []byte(p.DBURL.Reveal() + "\n"), config.CredentialMasterKey: key} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func halvoWithCredentials(t *testing.T, env map[string]string, credentials string, args ...string) run {
	t.Helper()
	var out, errOut bytes.Buffer
	code := cli.Main(context.Background(), args, cli.IO{
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
		Env:                   func(k string) string { return env[k] },
		DefaultCredentialsDir: credentials,
	})
	return run{code: code, stdout: out.String(), stderr: errOut.String()}
}

// TASK-0157 F2: the commands install.sh prints (`sudo halvo recovery init`,
// `sudo halvo master-key export`, `sudo halvo doctor`) run from a root
// shell without $CREDENTIALS_DIRECTORY. They read the packaged credential
// directory itself (/etc/halvo/credentials in the halvo binary) under the
// same credential rule; an explicit $CREDENTIALS_DIRECTORY (systemd, the
// update helper) still wins.
func TestCLIReadsPackagedCredentialsOutsideSystemd(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	dir := packagedCredentials(t, p)

	// No database URL anywhere: the old failure.
	if r := halvoWithCredentials(t, nil, "", "info", "--dev"); r.code == 0 || !strings.Contains(r.stderr, config.EnvDatabaseURL) {
		t.Fatalf("without credentials: %d %s", r.code, r.stderr)
	}
	// The packaged directory: database URL and master key.
	r := halvoWithCredentials(t, nil, dir, "info", "--dev")
	if r.code != 0 || !strings.Contains(r.stdout, "panel: halvo") {
		t.Fatalf("info from the packaged credentials: %d %s %s", r.code, r.stdout, r.stderr)
	}
	out := filepath.Join(t.TempDir(), "exported.key")
	r = halvoWithCredentials(t, nil, dir, "master-key", "export", "--out", out, "--dev")
	if r.code != 0 {
		t.Fatalf("master-key export: %d %s", r.code, r.stderr)
	}
	want, _ := os.ReadFile(filepath.Join(dir, config.CredentialMasterKey))   //nolint:gosec // the test's own directory
	if got, err := os.ReadFile(out); err != nil || !bytes.Equal(got, want) { //nolint:gosec // the test's own file
		t.Fatalf("the export is not the packaged master key: %v", err)
	}
	if strings.Contains(r.stderr, p.DBURL.Reveal()) || strings.Contains(r.stdout, p.DBURL.Reveal()) {
		t.Fatal("the database URL was printed")
	}

	// An explicit $CREDENTIALS_DIRECTORY wins: an empty one has no URL.
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	r = halvoWithCredentials(t, map[string]string{config.EnvCredentialsDirectory: empty}, dir, "info", "--dev")
	if r.code == 0 || !strings.Contains(r.stderr, config.EnvDatabaseURL) {
		t.Fatalf("the packaged directory beat $CREDENTIALS_DIRECTORY: %d %s", r.code, r.stderr)
	}
	// The process environment's URL wins over the credential as before.
	r = halvoWithCredentials(t, map[string]string{config.EnvDatabaseURL: "postgres://nobody@127.0.0.1:1/x?connect_timeout=1"}, dir, "info", "--dev")
	if r.code == 0 {
		t.Fatal("the credential beat HALVO_DATABASE_URL")
	}
	// A missing packaged directory changes nothing.
	if r = halvoWithCredentials(t, nil, filepath.Join(dir, "missing"), "info", "--dev"); r.code == 0 || !strings.Contains(r.stderr, config.EnvDatabaseURL) {
		t.Fatalf("missing directory: %d %s", r.code, r.stderr)
	}
}

// A packaged directory others may write is refused by the credential rule
// (envfile.readCredential), never read.
func TestCLIRefusesUnsafePackagedCredentials(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	dir := packagedCredentials(t, p)
	if err := os.Chmod(dir, 0o777); err != nil { //nolint:gosec // the unsafe mode under test
		t.Fatal(err)
	}
	r := halvoWithCredentials(t, nil, dir, "info", "--dev")
	if r.code == 0 || !strings.Contains(r.stderr, "writable by group or others") {
		t.Fatalf("unsafe directory accepted: %d %s", r.code, r.stderr)
	}
}
