package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/platform/config"
)

func env(m map[string]string) config.Env { return func(k string) string { return m[k] } }

func credentials(t *testing.T, owner string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, config.CredentialOwnerURL), []byte(owner+"\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TASK-0068 R5 (SPEC-0008 D62): only migrate reads the owner connection;
// serve and the user commands ignore it, so they never hold the owner
// credential and a misconfigured owner credential cannot stop them.
// SPEC-0014 D5 (TASK-0135): the owner URL is read only from the
// credential database-owner-url (SPEC-0012 D43); the variable is refused.
func TestOwnerURLOnlyForMigrate(t *testing.T) {
	vars := map[string]string{
		config.EnvDatabaseURL:          "postgres://runtime@db/halvo",
		config.EnvCredentialsDirectory: credentials(t, "postgres://owner@db/halvo"),
		config.EnvPublicURL:            "http://127.0.0.1:8080",
	}
	m, err := config.ParseMigrate(nil, env(vars), nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.OwnerURL.Reveal() != "postgres://owner@db/halvo" {
		t.Fatal("migrate did not read the owner credential")
	}
	viaEnv := map[string]string{config.EnvDatabaseURL: vars[config.EnvDatabaseURL], config.EnvDatabaseOwnerURL: "postgres://owner@db/halvo"}
	if _, err := config.ParseMigrate(nil, env(viaEnv), nil); err == nil || !strings.Contains(err.Error(), config.CredentialOwnerURL) {
		t.Fatalf("migrate accepted the owner URL from the environment: %v", err)
	}
	// The same login twice is refused by migrate only.
	same := map[string]string{config.EnvDatabaseURL: vars[config.EnvDatabaseURL], config.EnvCredentialsDirectory: credentials(t, vars[config.EnvDatabaseURL]), config.EnvPublicURL: vars[config.EnvPublicURL]}
	if _, err := config.ParseMigrate(nil, env(same), nil); err == nil {
		t.Fatal("migrate accepted the runtime login as owner")
	}
	if _, err := config.ParseServe([]string{"--dev", "--listen", "127.0.0.1:8080"}, env(same), nil); err != nil {
		t.Fatalf("serve refused because of the owner variable: %v", err)
	}
	if _, err := config.ParseUserCreate([]string{"--username", "a", "--email", "a@example.test"}, env(same), nil); err != nil {
		t.Fatalf("user create refused because of the owner variable: %v", err)
	}
	if _, err := config.ParseSetPassword([]string{"a@example.test"}, env(same), nil); err != nil {
		t.Fatalf("set-password refused because of the owner variable: %v", err)
	}
}

// SPEC-0012 D21, ADR-0021: with HALVO_TLS_AUTO=true and no certificate
// files, serve takes a non-loopback listen (the automatic TLS supplies the
// certificate); without it the refusal of SPEC-0001 D9 stays.
func TestServeTLSAutoWithoutCertificateFiles(t *testing.T) {
	vars := func(auto string) map[string]string {
		m := map[string]string{
			config.EnvDatabaseURL: "postgres://runtime@db/halvo",
			config.EnvListen:      ":8443",
			config.EnvPublicURL:   "https://203.0.113.7",
		}
		if auto != "" {
			m[config.EnvTLSAuto] = auto
		}
		return m
	}
	s, err := config.ParseServe(nil, env(vars("true")), nil)
	if err != nil {
		t.Fatalf("serve refused automatic TLS on a non-loopback listen: %v", err)
	}
	if s.Listen != ":8443" || s.TLSCertFile != "" || s.Dev || s.PublicURL.String() != "https://203.0.113.7" {
		t.Fatalf("unexpected serve config %+v", s)
	}
	for _, auto := range []string{"", "false", "yes"} {
		_, err := config.ParseServe(nil, env(vars(auto)), nil)
		if err == nil || err.Error() != "config: without --tls-cert/--tls-key only --dev on a loopback address is allowed" {
			t.Fatalf("HALVO_TLS_AUTO=%q: serve without certificate files: %v", auto, err)
		}
	}
	// Automatic TLS does not relax --dev: plain HTTP stays loopback only.
	dev := vars("true")
	dev[config.EnvPublicURL] = "http://127.0.0.1:8080"
	if _, err := config.ParseServe([]string{"--dev", "--listen", "0.0.0.0:8080"}, env(dev), nil); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("serve --dev accepted a non-loopback listen with automatic TLS: %v", err)
	}
	// D56: absent bootstrap values defer URL resolution to the DB.
	noURL := vars("true")
	delete(noURL, config.EnvPublicURL)
	if s, err := config.ParseServe(nil, env(noURL), nil); err != nil || s.PublicURL != nil {
		t.Fatalf("serve with DB URL: %+v, %v", s, err)
	}
	noURL[config.EnvInitialPublicURL] = "https://192.0.2.10"
	if s, err := config.ParseServe(nil, env(noURL), nil); err != nil || s.PublicURL.String() != "https://192.0.2.10" {
		t.Fatalf("serve with initial URL: %+v, %v", s, err)
	}
}
