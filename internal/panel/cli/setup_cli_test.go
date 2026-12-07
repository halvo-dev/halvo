package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/doctor"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/panel/tlsacme"
)

type cliEnv struct {
	t   *testing.T
	p   *paneltest.Panel
	env map[string]string
}

func newCLIEnv(t *testing.T) *cliEnv {
	p := paneltest.New(t, paneltest.Options{})
	// The fixture represents a panel already started at this origin.
	if _, err := p.App.Settings.Update(t.Context(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{"app.public_url": {Value: "https://panel.example.com:8443"}}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	return &cliEnv{t: t, p: p, env: map[string]string{config.EnvDatabaseURL: p.DBURL.Reveal(), config.EnvMasterKeyFile: p.KeyPath,
		config.EnvPublicURL: "https://panel.example.com:8443", "HALVO_TLS_DIR": filepath.Join(dir, "tls"), "HALVO_ACME_DIR": filepath.Join(dir, "acme"),
		"HALVO_DATA_DIR": dir}}
}

// TASK-0189 AC-03: CLI commands read the stored URL with no environment
// override, and an old installer seed cannot replace the wizard value.
func TestCLIUsesStoredPublicURL(t *testing.T) {
	e := newCLIEnv(t)
	delete(e.env, config.EnvPublicURL)
	e.env[config.EnvInitialPublicURL] = "https://192.0.2.10"
	const origin = "https://wizard.example.com"
	if _, err := e.p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
		map[string]settings.Change{"app.public_url": {Value: origin}}); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := e.run("node", "create", "--dev", "--name", "url-node", "--public-url", "https://node.example.com")
	if code != 0 || !strings.Contains(out, "--panel "+origin) {
		t.Fatalf("node create did not use stored URL: %d %s %s", code, out, errOut)
	}
	nodeID := strings.Fields(out)[1]
	if code, out, errOut = e.run("node", "token", "--dev", nodeID); code != 0 || !strings.Contains(out, "--panel "+origin) {
		t.Fatalf("node token did not use stored URL: %d %s %s", code, out, errOut)
	}
	if code, out, errOut = e.run("setup", "code", "--dev"); code != 0 || !strings.Contains(out, origin+"/setup") {
		t.Fatalf("setup code did not use stored URL: %d %s %s", code, out, errOut)
	}
	delete(e.env, config.EnvInitialPublicURL)
	if code, out, errOut = e.run("node", "token", "--dev", nodeID); code != 0 || !strings.Contains(out, "--panel "+origin) {
		t.Fatalf("node token without bootstrap URL: %d %s %s", code, out, errOut)
	}
}

func (e *cliEnv) run(args ...string) (int, string, string) {
	e.t.Helper()
	var out, errOut bytes.Buffer
	code := cli.Main(context.Background(), args, cli.IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
		Env: func(k string) string { return e.env[k] }, Clock: e.p.Clock})
	return code, out.String(), errOut.String()
}

var codeLine = regexp.MustCompile(`Setup code: ([A-Z2-7]{4}-[A-Z2-7]{4}-[A-Z2-7]{4}) `)

func TestSetupCodeDoesNotPublishEnvironmentCandidate(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	old := p.App.Infra.PanelOrigin()
	env := map[string]string{config.EnvDatabaseURL: p.DBURL.Reveal(), config.EnvPublicURL: "https://proposed.example.com"}
	var out, errOut bytes.Buffer
	code := cli.Main(t.Context(), []string{"setup", "code", "--dev"}, cli.IO{Env: func(k string) string { return env[k] }, Clock: p.Clock, Stdout: &out, Stderr: &errOut, Stdin: strings.NewReader("")})
	if code != 0 || strings.Contains(out.String(), "proposed.example.com") || !strings.Contains(out.String(), p.PublicURL.Host+"/setup") {
		t.Fatalf("setup must use the accepted origin: %d %s %s", code, out.String(), errOut.String())
	}
	var seeded bool
	if err := p.Pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM platform.settings WHERE key='app.public_url')`).Scan(&seeded); err != nil {
		t.Fatal(err)
	}
	if seeded || p.App.Infra.PanelOrigin() != old {
		t.Fatal("read-only CLI published an unguarded environment seed")
	}
}

// SPEC-0012 D19, D45(7), T-I03: `halvo setup code` prints the URL without
// the code, the code and the self-signed fingerprint to standard output
// only; the log never sees the code; a second run needs --regenerate.
func TestSetupCodeCommand(t *testing.T) {
	e := newCLIEnv(t)
	m, err := tlsacme.New(tlsacme.Config{CacheDir: e.env["HALVO_ACME_DIR"], SelfSignedDir: e.env["HALVO_TLS_DIR"]})
	if err != nil {
		t.Fatal(err)
	}
	code, out, errOut := e.run("setup", "code", "--dev")
	if code != 0 {
		t.Fatalf("setup code: %d %s", code, errOut)
	}
	match := codeLine.FindStringSubmatch(out)
	if match == nil || !strings.Contains(out, "Open the setup wizard: https://panel.example.com:8443/setup\n") ||
		!strings.Contains(out, "Certificate fingerprint (SHA-256): "+m.Fingerprint()) {
		t.Fatalf("output: %s", out)
	}
	secretCode := match[1]
	if strings.Contains(errOut, secretCode) || strings.Contains(errOut, strings.ReplaceAll(secretCode, "-", "")) {
		t.Fatal("the setup code reached the log")
	}
	if code, _, errOut = e.run("setup", "code", "--dev"); code != 1 || !strings.Contains(errOut, "--regenerate") {
		t.Fatalf("second run: %d %s", code, errOut)
	}
	code, out, _ = e.run("setup", "code", "--regenerate", "--dev")
	if code != 0 || codeLine.FindStringSubmatch(out) == nil || codeLine.FindStringSubmatch(out)[1] == secretCode {
		t.Fatalf("regenerate: %d %s", code, out)
	}
}

// SPEC-0012 D33, S-13: the master key is written 0600 to a new file only,
// never to the log or standard output, and the wizard's master_key step
// becomes confirmable.
func TestMasterKeyExport(t *testing.T) {
	e := newCLIEnv(t)
	out := filepath.Join(t.TempDir(), "master.key.backup")
	if code, _, errOut := e.run("master-key", "export", "--dev"); code != 1 || !strings.Contains(errOut, "--out") {
		t.Fatalf("without --out: %d %s", code, errOut)
	}
	// Review F5: outside dev mode only root may export (the tests run
	// unprivileged), and nothing is written or recorded.
	if os.Geteuid() != 0 {
		refused := filepath.Join(t.TempDir(), "refused.key")
		if code, _, errOut := e.run("master-key", "export", "--out", refused); code != 1 || !strings.Contains(errOut, "run as root") {
			t.Fatalf("non-root export: %d %s", code, errOut)
		}
		if _, err := os.Stat(refused); !os.IsNotExist(err) {
			t.Fatal("a refused export wrote the file")
		}
	}
	code, stdout, errOut := e.run("master-key", "export", "--out", out, "--dev")
	if code != 0 {
		t.Fatalf("export: %d %s", code, errOut)
	}
	want, _ := os.ReadFile(e.p.KeyPath)
	got, err := os.ReadFile(out) //nolint:gosec // the test's own temporary file
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("exported key differs: %v", err)
	}
	if st, _ := os.Stat(out); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	for _, s := range []string{stdout, errOut} {
		if bytes.Contains([]byte(s), want) || strings.Contains(s, string(want)) {
			t.Fatal("the master key reached the terminal or the log")
		}
	}
	var exported bool
	if err := e.p.Pool.QueryRow(context.Background(), `SELECT master_key_exported_at IS NOT NULL FROM setup.state`).Scan(&exported); err != nil || !exported {
		t.Fatalf("export not recorded: %v", err)
	}
	// An existing file (or a symlink at the path) is never overwritten.
	if code, _, _ := e.run("master-key", "export", "--out", out, "--dev"); code != 1 {
		t.Fatal("export overwrote an existing file")
	}
	link := filepath.Join(t.TempDir(), "link")
	target := filepath.Join(t.TempDir(), "target")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := e.run("master-key", "export", "--out", link, "--dev"); code != 1 {
		t.Fatal("export followed a symlink")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("export wrote through a symlink")
	}
}

// SPEC-0012 D23, D43, D45(1), D45(10): `halvo doctor --json` checks the
// database, migrations, the single-login warning, the mail status, the
// certificate and every node's Node.checks (container-runtime warning).
func TestDoctorCommand(t *testing.T) {
	// This fixture models a running panel; do not inspect the developer's or
	// CI runner's systemd unit (which need not have Halvo installed).
	bin := t.TempDir()
	// #nosec G306 -- executable fixture in the test's private directory.
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\n[ \"$*\" = 'is-active -- halvo.service' ] || exit 2\nprintf 'active\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	e := newCLIEnv(t)
	if _, err := tlsacme.New(tlsacme.Config{CacheDir: e.env["HALVO_ACME_DIR"], SelfSignedDir: e.env["HALVO_TLS_DIR"]}); err != nil {
		t.Fatal(err)
	}
	d := e.p.EnrollNode("node-a")
	d.MustHello(t)
	if _, err := e.p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET checks = '[{"id":"container_runtime","status":"warning"},{"id":"cgroup","status":"ok"}]' WHERE id = $1`, d.NodeID); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := e.run("doctor", "--json", "--dev")
	var r doctor.Report
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("doctor --json: %d %v %s %s", code, err, out, errOut)
	}
	byID := map[string]doctor.Check{}
	for _, c := range r.Checks {
		byID[c.Node+"/"+c.ID] = c
	}
	for id, status := range map[string]string{"/service": doctor.OK, "/database": doctor.OK, "/migrations": doctor.OK, "/smtp": doctor.Warning,
		"/certificate": doctor.Warning, "/release_keys": doctor.OK, "/maintenance": doctor.OK,
		"node-a/container_runtime": doctor.Warning, "node-a/cgroup": doctor.OK} {
		if byID[id].Status != status {
			t.Errorf("%s: %+v, want %s", id, byID[id], status)
		}
	}
	// Slot 1 holds Jonas's production key (TASK-0334).
	// Task: TASK-0334 AC-01
	if c := byID["/release_keys"]; !strings.Contains(c.Detail, "FA2FB7405E648E08") {
		t.Errorf("release_keys: %+v, want key FA2FB7405E648E08", c)
	}
	// The test database is a single login: D43's warning.
	if c := byID["/database_logins"]; c.Status != doctor.Warning || !strings.Contains(c.Detail, "single-login") {
		t.Errorf("database_logins: %+v", c)
	}
	if code != 1 || r.Status != doctor.Warning {
		t.Fatalf("exit %d, status %s, checks %+v", code, r.Status, r.Checks)
	}
	code, out, _ = e.run("doctor", "--dev")
	if code != 1 || !strings.Contains(out, "WARNING") || !strings.Contains(out, "node node-a: container_runtime") {
		t.Fatalf("text report: %d %s", code, out)
	}
}

// SPEC-0013 D25(18), SPEC-0014 D40 (TASK-0124 review L5): `halvo doctor`
// reads app.units from the database and renders the free disk space in
// it.
func TestDoctorUnits(t *testing.T) {
	e := newCLIEnv(t)
	disk := func() string {
		t.Helper()
		_, out, errOut := e.run("doctor", "--json", "--dev")
		var r doctor.Report
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatalf("doctor --json: %v %s %s", err, out, errOut)
		}
		for _, c := range r.Checks {
			if c.ID == "disk" && c.Node == "" {
				return c.Detail
			}
		}
		t.Fatalf("no disk check: %s", out)
		return ""
	}
	binary := regexp.MustCompile(`\([0-9][0-9.,]* (B|KiB|MiB|GiB|TiB|PiB|EiB)\)$`)
	decimal := regexp.MustCompile(`\([0-9][0-9.,]* (B|kB|MB|GB|TB|PB|EB)\)$`)
	if d := disk(); !binary.MatchString(d) {
		t.Fatalf("default: %s", d)
	}
	if _, err := e.p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
		map[string]settings.Change{"app.units": {Value: "decimal"}}); err != nil {
		t.Fatal(err)
	}
	if d := disk(); !decimal.MatchString(d) {
		t.Fatalf("decimal: %s", d)
	}
}

// TASK-0323 review S2: after a public URL change the setup URL's host is
// served by an additional self-signed pair; `halvo setup code` prints that
// certificate's fingerprint, not the main one's.
func TestSetupCodePrintsTheFingerprintOfTheURLHost(t *testing.T) {
	e := newCLIEnv(t)
	old, err := tlsacme.New(tlsacme.Config{CacheDir: e.env["HALVO_ACME_DIR"], SelfSignedDir: e.env["HALVO_TLS_DIR"], Hosts: []string{"192.0.2.10"}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := tlsacme.New(tlsacme.Config{CacheDir: e.env["HALVO_ACME_DIR"], SelfSignedDir: e.env["HALVO_TLS_DIR"], Hosts: []string{"panel.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	extra := m.SelfSignedFingerprintFor("panel.example.com")
	if extra == old.Fingerprint() {
		t.Fatal("no additional pair for the URL host")
	}
	code, out, errOut := e.run("setup", "code", "--dev")
	if code != 0 || !strings.Contains(out, "Open the setup wizard: https://panel.example.com:8443/setup\n") ||
		!strings.Contains(out, "Certificate fingerprint (SHA-256): "+extra+"\n") || strings.Contains(out, old.Fingerprint()) {
		t.Fatalf("setup code: %d %s %s", code, out, errOut)
	}
}

// TASK-0323 review S4: `halvo doctor` reads the self-signed certificates
// from HALVO_TLS_DIR, not only from the default directory.
func TestDoctorReadsTheConfiguredTLSDir(t *testing.T) {
	e := newCLIEnv(t)
	e.env["HALVO_TLS_DIR"] = filepath.Join(t.TempDir(), "custom-tls")
	m, err := tlsacme.New(tlsacme.Config{CacheDir: e.env["HALVO_ACME_DIR"], SelfSignedDir: e.env["HALVO_TLS_DIR"], Hosts: []string{"panel.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	_, out, errOut := e.run("doctor", "--json", "--dev")
	var r doctor.Report
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("doctor --json: %v %s %s", err, out, errOut)
	}
	for _, c := range r.Checks {
		if c.ID == "self_signed" && c.Node == "" {
			if !strings.Contains(c.Detail, "self-signed.crt for localhost, panel.example.com, sha256 "+m.Fingerprint()) {
				t.Fatalf("self_signed: %+v", c)
			}
			return
		}
	}
	t.Fatalf("no self_signed check: %+v", r.Checks)
}
