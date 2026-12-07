package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/updates"
)

func envFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "halvo.env")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func mapEnv(m map[string]string) config.Env { return func(k string) string { return m[k] } }

// SPEC-0014 D52: --env-file PATH, --env-file=PATH (one or two dashes) is
// taken out of the arguments before the command's own flags; given twice
// or without a value it is refused; after "--" it is an argument.
func TestSplitEnvFile(t *testing.T) {
	for _, c := range []struct {
		in   []string
		rest []string
		path string
		set  bool
	}{
		{[]string{"list", "--dev"}, []string{"list", "--dev"}, "", false},
		{[]string{"list", "--env-file", "/e", "--dev"}, []string{"list", "--dev"}, "/e", true},
		{[]string{"--env-file=/e", "list"}, []string{"list"}, "/e", true},
		{[]string{"-env-file", "/e"}, []string{}, "/e", true},
		{[]string{"--env-file="}, []string{}, "", true},
		{[]string{"x", "--", "--env-file", "/e"}, []string{"x", "--", "--env-file", "/e"}, "", false},
		{[]string{"--env-filex", "/e"}, []string{"--env-filex", "/e"}, "", false},
	} {
		rest, path, set, err := splitEnvFile(c.in)
		if err != nil || !slices.Equal(rest, c.rest) || path != c.path || set != c.set {
			t.Errorf("%q: %q %q %v %v", c.in, rest, path, set, err)
		}
	}
	for _, in := range [][]string{{"--env-file"}, {"--env-file", "/a", "--env-file=/b"}} {
		if _, _, _, err := splitEnvFile(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

// SPEC-0014 AC-08, D52: precedence flag > environment > env file >
// default. The process environment beats the file; the default file is
// read when it exists, a missing default is fine, a missing explicit
// file fails, --env-file= reads none.
// AC: SPEC-0014 AC-08
func TestEnvFilePrecedence(t *testing.T) {
	file := envFile(t, "# operator file\nHALVO_PUBLIC_URL=https://from-file.example\nHALVO_LISTEN=':9443'\nHALVO_APP_NAME=\"Datei Panel\"\nTZ=Europe/Berlin\n", 0o640)
	process := map[string]string{config.EnvListen: ":7443"}
	_, env, err := loadEnvironment([]string{"--env-file", file}, IO{Env: mapEnv(process)})
	if err != nil {
		t.Fatal(err)
	}
	if env(config.EnvPublicURL) != "https://from-file.example" || env(config.EnvListen) != ":7443" || env("HALVO_APP_NAME") != "Datei Panel" {
		t.Fatalf("public %q listen %q name %q", env(config.EnvPublicURL), env(config.EnvListen), env("HALVO_APP_NAME"))
	}
	if env("TZ") != "" {
		t.Fatal("a non-HALVO key of the file was read")
	}
	// The flag beats both (ParseServe on the merged environment).
	s, err := config.ParseServe([]string{"--dev", "--listen", "127.0.0.1:6443"}, mapEnv(map[string]string{config.EnvDatabaseURL: "postgres://x@db/x"}).Overlay(map[string]string{config.EnvListen: "127.0.0.1:9443", config.EnvPublicURL: "http://127.0.0.1:6443"}), nil)
	if err != nil || s.Listen != "127.0.0.1:6443" {
		t.Fatalf("flag: %v %v", s.Listen, err)
	}
	// The default file: read when it exists, skipped when it is missing.
	_, env, err = loadEnvironment(nil, IO{Env: mapEnv(nil), DefaultEnvFile: file})
	if err != nil || env(config.EnvPublicURL) != "https://from-file.example" {
		t.Fatalf("default file: %v", err)
	}
	missing := filepath.Join(t.TempDir(), "halvo.env")
	if _, _, err = loadEnvironment(nil, IO{Env: mapEnv(nil), DefaultEnvFile: missing}); err != nil {
		t.Fatalf("missing default file: %v", err)
	}
	if _, _, err = loadEnvironment([]string{"--env-file", missing}, IO{Env: mapEnv(nil)}); err == nil {
		t.Fatal("a missing explicit env file was accepted")
	}
	if _, env, err = loadEnvironment([]string{"--env-file="}, IO{Env: mapEnv(nil), DefaultEnvFile: file}); err != nil || env(config.EnvPublicURL) != "" {
		t.Fatalf("--env-file= read a file: %v", err)
	}
	// A missing default in a directory the D43 checks refuse is skipped
	// (the default is read only if it exists); once the file exists there,
	// the start fails.
	unsafe := t.TempDir()
	if err := os.Chmod(unsafe, 0o777); err != nil { //nolint:gosec // deliberately unsafe: the test checks the refusal
		t.Fatal(err)
	}
	def := filepath.Join(unsafe, "halvo.env")
	if _, _, err = loadEnvironment(nil, IO{Env: mapEnv(nil), DefaultEnvFile: def}); err != nil {
		t.Fatalf("missing default in an unsafe directory: %v", err)
	}
	if err := os.WriteFile(def, []byte("HALVO_APP_NAME=a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = loadEnvironment(nil, IO{Env: mapEnv(nil), DefaultEnvFile: def}); err == nil {
		t.Fatal("a default file in a world-writable directory was read")
	}
}

// SPEC-0014 AC-08, D52, D5, S-13 (negative cases 1 and 2): an unknown
// HALVO_* key, the daemon's HALVOD_* key, a duplicate, an over-long value
// and every secret value in the file fail the start naming the key; the
// message never shows the value.
// AC: SPEC-0014 AC-08
func TestEnvFileRefusals(t *testing.T) {
	const planted = "planted-hunter2"
	for name, c := range map[string]struct{ content, key string }{
		"unknown":       {"HALVO_NO_SUCH_KEY=" + planted + "\n", "HALVO_NO_SUCH_KEY"},
		"daemon key":    {"HALVOD_DISK_RESERVE=" + planted + "\n", "HALVOD_DISK_RESERVE"},
		"update key":    {"HALVO_UPDATE_DATABASE=" + planted + "\n", "HALVO_UPDATE_DATABASE"},
		"duplicate":     {"HALVO_APP_NAME=a\nHALVO_APP_NAME=" + planted + "\n", "HALVO_APP_NAME"},
		"over-long":     {"HALVO_APP_NAME=" + strings.Repeat("x", 4097) + "\n", "HALVO_APP_NAME"},
		"database url":  {config.EnvDatabaseURL + "=postgres://u:" + planted + "@db/x\n", config.EnvDatabaseURL},
		"owner url":     {config.EnvDatabaseOwnerURL + "=postgres://u:" + planted + "@db/x\n", config.EnvDatabaseOwnerURL},
		"mail password": {"HALVO_MAIL_PASSWORD=" + planted + "\n", "HALVO_MAIL_PASSWORD"},
		"turnstile":     {"HALVO_AUTH_TURNSTILE_SECRET_KEY=" + planted + "\n", "HALVO_AUTH_TURNSTILE_SECRET_KEY"},
		"owner file":    {config.EnvDatabaseOwnerURL + "_FILE=/" + planted + "\n", config.EnvDatabaseOwnerURL + "_FILE"},
		"expansion":     {"HALVO_APP_NAME=$" + planted + "\n", "HALVO_APP_NAME"},
	} {
		_, _, err := loadEnvironment([]string{"--env-file", envFile(t, c.content, 0o640)}, IO{Env: mapEnv(nil)})
		if err == nil || !strings.Contains(err.Error(), c.key) || strings.Contains(err.Error(), planted) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// SPEC-0014 AC-08, D43: the file checks of internal/shared/envfile apply
// to halvo.env, in the view of the process (the in-container rule: a file
// owned by the service user, here the test's own user, is accepted). A
// group- or world-writable file and a symlink are refused.
// AC: SPEC-0014 AC-08
func TestEnvFileModes(t *testing.T) {
	for _, mode := range []os.FileMode{0o600, 0o640, 0o644, 0o400} {
		if _, _, err := loadEnvironment([]string{"--env-file", envFile(t, "HALVO_APP_NAME=a\n", mode)}, IO{Env: mapEnv(nil)}); err != nil {
			t.Errorf("mode %04o: %v", mode, err)
		}
	}
	for _, mode := range []os.FileMode{0o660, 0o646, 0o666} {
		if _, _, err := loadEnvironment([]string{"--env-file", envFile(t, "HALVO_APP_NAME=a\n", mode)}, IO{Env: mapEnv(nil)}); err == nil {
			t.Errorf("mode %04o accepted", mode)
		}
	}
	target := envFile(t, "HALVO_APP_NAME=a\n", 0o640)
	link := filepath.Join(t.TempDir(), "halvo.env")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadEnvironment([]string{"--env-file", link}, IO{Env: mapEnv(nil)}); err == nil {
		t.Error("a symlinked env file was accepted")
	}
}

// SPEC-0014 AC-08, D5, D69: a secret's K_FILE form reads a file (0600,
// 0400; not readable by others) or credential:<name>; K and K_FILE
// together are refused; the process environment's form hides the file's.
// AC: SPEC-0014 AC-08
func TestSecretFiles(t *testing.T) {
	dir := t.TempDir()
	secretPath := filepath.Join(dir, "database-url")
	if err := os.WriteFile(secretPath, []byte("postgres://rt@db/halvo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := envFile(t, config.EnvDatabaseURLFile+"="+secretPath+"\nHALVO_MAIL_PASSWORD_FILE=credential:smtp\n", 0o640)
	creds := t.TempDir()
	if err := os.WriteFile(filepath.Join(creds, "smtp"), []byte("smtp-pass\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	_, env, err := loadEnvironment([]string{"--env-file", file}, IO{Env: mapEnv(map[string]string{config.EnvCredentialsDirectory: creds})})
	if err != nil {
		t.Fatal(err)
	}
	if env(config.EnvDatabaseURL) != "postgres://rt@db/halvo" || env("HALVO_MAIL_PASSWORD") != "smtp-pass" {
		t.Fatalf("resolved %q %q", env(config.EnvDatabaseURL), env("HALVO_MAIL_PASSWORD"))
	}
	c, err := config.ParseHealth(nil, env, nil)
	if err != nil || c.DatabaseURL.Reveal() != "postgres://rt@db/halvo" {
		t.Fatalf("health config: %v", err)
	}
	// The process environment's HALVO_DATABASE_URL hides the file's _FILE.
	_, env, err = loadEnvironment([]string{"--env-file", file}, IO{Env: mapEnv(map[string]string{config.EnvDatabaseURL: "postgres://shell@db/x", config.EnvCredentialsDirectory: creds})})
	if err != nil || env(config.EnvDatabaseURL) != "postgres://shell@db/x" {
		t.Fatalf("process environment: %q %v", env(config.EnvDatabaseURL), err)
	}
	// Both forms in one place are refused.
	if _, _, err = loadEnvironment(nil, IO{Env: mapEnv(map[string]string{config.EnvDatabaseURL: "postgres://a@db/x", config.EnvDatabaseURLFile: secretPath})}); err == nil {
		t.Fatal("HALVO_DATABASE_URL and its _FILE together were accepted")
	}
	// Review N3: credential: without $CREDENTIALS_DIRECTORY says so.
	if _, _, err = loadEnvironment(nil, IO{Env: mapEnv(map[string]string{config.EnvDatabaseURLFile: "credential:database-url"})}); err == nil || !strings.Contains(err.Error(), "$CREDENTIALS_DIRECTORY") {
		t.Fatalf("credential without a directory: %v", err)
	}
	// D69: a secret file readable by others, a missing credential, a
	// relative path and a credential name that leaves the directory fail.
	if err := os.Chmod(secretPath, 0o644); err != nil { //nolint:gosec // deliberately too open: the test checks that it is refused
		t.Fatal(err)
	}
	for name, ref := range map[string]string{"world-readable": secretPath, "missing credential": "credential:nope", //nolint:gosec // secret file references, no secret
		"relative": "database-url", "escape": "credential:../x"} {
		_, _, err := loadEnvironment(nil, IO{Env: mapEnv(map[string]string{config.EnvDatabaseURLFile: ref, config.EnvCredentialsDirectory: creds})})
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// SPEC-0014 D52: every HALVO_* variable the panel reads is a known key of
// the env file (or a refused secret), so no working variable becomes a
// start failure when moved into halvo.env.
func TestEnvFileKeysCoverPanelVariables(t *testing.T) {
	known := cliEnvKeys()
	secrets := config.SecretKeys()
	for _, k := range []string{config.EnvMasterKeyFile, config.EnvPublicURL, config.EnvListen, config.EnvTLSCertFile, config.EnvTLSKeyFile,
		config.EnvLogDir, config.EnvLogLevel, config.EnvResticPath, config.EnvBackupGatewayDirectory, config.EnvBackupGatewayStateDirectory,
		envTLSAuto, envTLSDir, envACMEDir, envACMEDirectory, envACMEEmail, envHTTPListen, envDataDir, updates.EnvSelfUpdate, updates.EnvDeployment,
		config.EnvDatabaseURLFile} {
		if !known[k] {
			t.Errorf("%s is not a known env file key", k)
		}
	}
	for _, key := range gensettings.All() {
		d, _ := gensettings.Describe(key)
		if d.Env == "" {
			continue
		}
		if d.Secret != slices.Contains(secrets, d.Env) || d.Secret == known[d.Env] {
			t.Errorf("setting %s (%s, secret %v): known %v", key, d.Env, d.Secret, known[d.Env])
		}
	}
	if known[config.EnvDatabaseURL] || known[config.EnvDatabaseOwnerURL] || known[config.EnvDatabaseOwnerURL+config.FileSuffix] {
		t.Error("a database URL is a known plain key")
	}
}
