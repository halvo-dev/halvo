package main

import (
	"bytes"
	"context"
	"encoding/base32"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeSSH writes a wrapper that stores the script it receives on stdin in
// dir/script and prints out, standing in for vm-ssh.
func fakeSSH(t *testing.T, out string) (wrapper, script string) {
	t.Helper()
	dir := t.TempDir()
	script = filepath.Join(dir, "script")
	wrapper = filepath.Join(dir, "vm-ssh")
	body := "#!/usr/bin/env bash\ncat > " + shellQuote(script) + "\nprintf '%s\\n' " + shellQuote(out) + "\n"
	if err := os.WriteFile(wrapper, []byte(body), 0o700); err != nil { //nolint:gosec // test wrapper
		t.Fatal(err)
	}
	return wrapper, script
}

func TestLocalHandoverDoesNotSendCredentialsToTheHost(t *testing.T) {
	var log bytes.Buffer
	f := handoverFlow(t, "/must-not-run", &log)
	dir := t.TempDir()
	path := filepath.Join(dir, "admin.txt")
	f.handover = "local:" + path
	if err := f.writeHandover(context.Background()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("handover mode: %v, %v", info, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	text, err := root.ReadFile("admin.txt")
	if err != nil || !strings.Contains(string(text), f.password) {
		t.Fatal("local handover is incomplete")
	}
	if strings.Contains(log.String(), f.password) {
		t.Fatal("credentials reached the log")
	}
}

func TestInstallCommandUsesExplicitPublicURL(t *testing.T) {
	f := &flow{origin: "https://127.0.0.1:10444", publicURL: "https://staging.example.test"}
	if !strings.Contains(f.installCmd(f.origin+"/rel"), "'--public-url' 'https://staging.example.test'") {
		t.Fatal("explicit public URL missing from install command")
	}
}

func TestConfigureEdgeUsesAuthenticatedSettingsAPI(t *testing.T) {
	var routes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPatch {
			var body struct {
				Values map[string]string `json:"values"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Values["security.edge"] != "cloudflare" {
				t.Error("wrong edge settings request")
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	f := &flow{edgeMode: "cloudflare", api: &api{base: srv.URL, hc: srv.Client()}}
	if err := f.configureEdge(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(routes, []string{"POST /api/client/auth/sudo", "PATCH /api/application/settings"}) {
		t.Fatalf("routes: %v", routes)
	}
}

func handoverFlow(t *testing.T, ssh string, log *bytes.Buffer) *flow {
	t.Helper()
	f := &flow{
		vm:     &vm{ssh: ssh, log: log},
		report: &report{path: filepath.Join(t.TempDir(), "report.md")},
		user:   adminUser, mail: adminEmail, panelURL: "https://203.0.113.7",
		fingerprint: "AB:CD", handover: "/root/halvo-handover.txt",
		recovery: []string{"rc-aaaa-1111", "rc-bbbb-2222"},
	}
	// Generated like the run's own values, never fixed literals.
	f.password = randomPassword()
	f.totpSecret = base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte(f.password)[:20])
	f.vm.secret(f.password)
	f.vm.secret(f.totpSecret)
	for _, c := range f.recovery {
		f.vm.secret(c)
	}
	return f
}

// TASK-0250 AC-03: the login reaches the host only inside the script; the
// command log and the report name the file, never its contents.
func TestHandoverNeverReachesTheLogOrReport(t *testing.T) {
	wrapper, script := fakeSSH(t, "600 root root")
	var log bytes.Buffer
	f := handoverFlow(t, wrapper, &log)
	if err := f.writeHandover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.report.write(nil); err != nil {
		t.Fatal(err)
	}
	sent, err := os.ReadFile(script) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	rep, err := os.ReadFile(f.report.path)
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{f.password, f.totpSecret, "rc-aaaa-1111", "rc-bbbb-2222", "otpauth://"}
	for _, s := range secrets {
		if !strings.Contains(string(sent), s) {
			t.Errorf("the handover script lacks %q", s)
		}
		if strings.Contains(log.String(), s) || strings.Contains(string(rep), s) {
			t.Errorf("%q leaked into the log or the report", s)
		}
	}
	for _, want := range []string{"umask 077", "chmod 0600", "chown root:root", "<<'" + handoverEOF + "'", "/root/halvo-handover.txt"} {
		if !strings.Contains(string(sent), want) {
			t.Errorf("the handover script lacks %q:\n%s", want, sent)
		}
	}
	if !strings.Contains(string(rep), "/root/halvo-handover.txt") {
		t.Errorf("the report must name the file: %s", rep)
	}
}

func TestHandoverRefusesAnUnexpectedMode(t *testing.T) {
	wrapper, _ := fakeSSH(t, "644 root root")
	var log bytes.Buffer
	if err := handoverFlow(t, wrapper, &log).writeHandover(context.Background()); err == nil {
		t.Fatal("a world-readable handover file must fail the step")
	}
}

func TestHandoverText(t *testing.T) {
	var log bytes.Buffer
	f := handoverFlow(t, "/not-executed", &log)
	text, err := f.handoverText()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"https://203.0.113.7/", "AB:CD", adminUser, adminEmail, f.password, f.totpSecret, "rc-bbbb-2222",
		"otpauth://totp/Halvo:admin?"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	f.otpauthURI = "otpauth://totp/Halvo%20panel:admin?secret=X&issuer=Halvo"
	if text, _ = f.handoverText(); !strings.Contains(text, f.otpauthURI) {
		t.Error("the panel's own URI must be preferred")
	}
	f.recovery = []string{handoverEOF}
	if _, err := f.handoverText(); err == nil {
		t.Error("the here-document delimiter inside the contents must be refused")
	}
	f.recovery, f.totpSecret = nil, ""
	if _, err := f.handoverText(); err == nil {
		t.Error("a handover without TOTP must be refused")
	}
}

func TestOTPAuthURIFallback(t *testing.T) {
	u, err := url.Parse(otpauthURI("Halvo", "admin", "JBSWY3DP"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Scheme != "otpauth" || u.Host != "totp" || u.Path != "/Halvo:admin" ||
		q.Get("secret") != "JBSWY3DP" || q.Get("issuer") != "Halvo" || q.Get("algorithm") != "SHA1" ||
		q.Get("digits") != "6" || q.Get("period") != "30" {
		t.Fatalf("otpauth URI %s", u)
	}
	got, err := totp("JBSWY3DP", time.Unix(0, 0))
	if err != nil || len(got) != 6 {
		t.Fatalf("the fallback secret must stay usable for totp: %q %v", got, err)
	}
}

func TestVMRedactsRegisteredSecrets(t *testing.T) {
	wrapper, _ := fakeSSH(t, "the password is hunter2-secret-value")
	var log bytes.Buffer
	v := &vm{ssh: wrapper, log: &log}
	v.secret("hunter2-secret-value")
	v.secret("")
	if _, err := v.must(context.Background(), "probe", "true", time.Minute); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), "hunter2") || !strings.Contains(log.String(), "[redacted]") {
		t.Fatalf("log: %s", log.String())
	}
}

// TASK-0250 AC-01/AC-02: remote mode keeps the scenario but drops the
// nested VM's shaping; -skip-updates leaves out only the update part.
func TestRemoteStepsAndShaping(t *testing.T) {
	names := func(f *flow) []string {
		var n []string
		for _, s := range f.steps() {
			n = append(n, s.name)
		}
		return n
	}
	versions := []string{"0.90.0", "0.90.1", "0.90.2"}
	nested := names(&flow{versions: versions})
	if len(nested) != 10 || slices.ContainsFunc(nested, func(s string) bool { return strings.Contains(s, "handover") }) {
		t.Fatalf("the nested scenario changed: %q", nested)
	}
	full := names(&flow{versions: versions, handover: "/root/h"})
	if len(full) != 11 || !strings.Contains(full[4], "handover") || !strings.HasPrefix(full[3], "one command") {
		t.Fatalf("the handover must follow the timed path: %q", full)
	}
	short := names(&flow{versions: versions, handover: "/root/h", skipUpdates: true})
	if !slices.Equal(short, full[:6]) {
		t.Fatalf("-skip-updates: %q", short)
	}

	for _, shape := range []bool{true, false} {
		wrapper, script := fakeSSH(t, "")
		f := &flow{vm: &vm{ssh: wrapper, log: &bytes.Buffer{}}, origin: "https://127.0.0.1:10444", shape: shape}
		if err := f.dropIns(context.Background()); err != nil {
			t.Fatal(err)
		}
		sent, err := os.ReadFile(script) //nolint:gosec // the test's own file
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(sent), "tbf") != shape {
			t.Errorf("shape=%t, script:\n%s", shape, sent)
		}
		if !strings.Contains(string(sent), "HALVO_UPDATE_TEST_ORIGINS=%s\\n' 'https://127.0.0.1:10444'") {
			t.Errorf("the test-origin drop-ins are missing:\n%s", sent)
		}
	}
}

func TestRemoteReportIsNotRCEvidence(t *testing.T) {
	r := &report{path: filepath.Join(t.TempDir(), "report.md"), panel: 70 * time.Second, timed: 200 * time.Second,
		panelBudget: 2 * time.Minute, paperCeiling: 15 * time.Minute, remote: true}
	if err := r.write(nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"remote-host run", "Test-signed pre-RC run", "not the RC-INSTALL-BUDGET record",
		"RC VPS target 5m0s: met", "**Result: passed**"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("missing %q in report: %s", want, data)
		}
	}
	if strings.Contains(string(data), "nested-VM regression") {
		t.Fatalf("a remote report must not call itself the nested run: %s", data)
	}
}

// TASK-0250: when the MFA policy does not demand a factor, the handover
// still enrolls TOTP through the account endpoints (sudo first) and keeps
// the secret, the URI and the recovery codes, all redacted from logs.
func TestHandoverEnrollsTOTPWhenLoginIsAlreadyAuthenticated(t *testing.T) {
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte(randomPassword())[:20])
	var routes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/client/auth/login":
			_, _ = w.Write([]byte(`{"state":"authenticated"}`))
		case "/api/client/auth/sudo":
			_, _ = w.Write([]byte(`{}`))
		case "/api/client/account/mfa/totp/setup":
			_ = json.NewEncoder(w).Encode(map[string]string{"secret": secret, "otpauth_uri": "otpauth://totp/Halvo:admin?secret=" + secret})
		case "/api/client/account/mfa/totp/confirm":
			var body struct{ Code string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Code) != 6 {
				t.Errorf("confirm body: %+v %v", body, err)
			}
			_, _ = w.Write([]byte(`{"recovery_codes":{"codes":["rc-one","rc-two"]}}`))
		default:
			http.Error(w, "unexpected", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	f := &flow{api: &api{base: srv.URL, hc: srv.Client()}, vm: &vm{}, user: adminUser, password: randomPassword(), handover: "/root/h"}
	if err := f.login(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"POST /api/client/auth/login", "POST /api/client/auth/sudo",
		"POST /api/client/account/mfa/totp/setup", "POST /api/client/account/mfa/totp/confirm"}
	if !slices.Equal(routes, want) {
		t.Fatalf("routes %q", routes)
	}
	if f.totpSecret != secret || !strings.HasPrefix(f.otpauthURI, "otpauth://") || !slices.Equal(f.recovery, []string{"rc-one", "rc-two"}) {
		t.Fatalf("kept %q %q %q", f.totpSecret, f.otpauthURI, f.recovery)
	}
	if got := f.vm.clean("x " + secret + " rc-two"); strings.Contains(got, secret) || strings.Contains(got, "rc-two") {
		t.Fatalf("not redacted: %s", got)
	}

	// Without a handover the nested run keeps its behavior: no enrollment.
	routes = nil
	f = &flow{api: &api{base: srv.URL, hc: srv.Client()}, vm: &vm{}, user: adminUser, password: randomPassword()}
	if err := f.login(context.Background()); err != nil || len(routes) != 1 {
		t.Fatalf("nested login: routes %q, %v", routes, err)
	}
}
