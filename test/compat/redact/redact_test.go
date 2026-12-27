package redact_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/test/compat/redact"
)

// The secrets of the tests are put together at run time, so that no scanner
// takes them for real ones.
var (
	pterodactylKey = "ptla_" + strings.Repeat("Ab3", 14)
	pelicanKey     = "papp_" + strings.Repeat("Cd4", 14)
	jwt            = "eyJ" + strings.Repeat("hbGci", 4) + ".eyJ" + strings.Repeat("zdWIi", 4) + "." + strings.Repeat("Sig_", 6)
)

// Task: TASK-0617 AC-02. Every kind of secret is replaced, and what a
// client needs to understand the answer stays.
func TestText(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, in, want, rule string }{
		{"pterodactyl key", pterodactylKey, "REDACTED_KEY", "api-key"},
		{"pelican key", "key " + pelicanKey, "key REDACTED_KEY", "api-key"},
		{"bearer", "Bearer " + strings.Repeat("x1", 12), "Bearer REDACTED_KEY", "bearer"},
		{"jwt", jwt, "REDACTED_JWT", "jwt"},
		{"link with a token", "http://node1.pelican.example.com:8080/download/file?token=" + jwt, "http://node1.pelican.example.com:8080/download/file?token=REDACTED_JWT", "jwt"},
		{"link with a signature", "https://s3.example.com/a?signature=abc123&x=1", "https://s3.example.com/a?signature=REDACTED_TOKEN&x=1", "url-credential"},
		{"user in a URL", "mysql://root:hunter2@db.example.com", "mysql://db.example.com", "url-credential"},
		{"app key", "base64:" + strings.Repeat("Zm9v", 11), "REDACTED_KEY", "app-key"},
		{"private key", "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----", "REDACTED_KEY", "private-key"},
		{"mail address", "mail jane@company.tld now", "mail redacted@example.com now", "email"},
		{"host in a URL", "https://panel.company.tld:8443/x", "https://redacted.example.com:8443/x", "host"},
		{"bare host", "node7.company.net is offline", "redacted.example.com is offline", "host"},
		{"IPv4", "from 10.1.2.3", "from 192.0.2.254", "ip"},
		{"IPv4 in a URL", "ws://10.1.2.3:8080/ws", "ws://192.0.2.254:8080/ws", "host"},
		{"IPv6", "from fd00:1:2::3 now", "from 2001:db8::254 now", "ip"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, rules := redact.Text(tt.in)
			if got != tt.want {
				t.Errorf("Text(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if !slices.Contains(rules, tt.rule) {
				t.Errorf("rules = %v, want %s", rules, tt.rule)
			}
			if again, rules := redact.Text(got); again != got || len(rules) != 0 {
				t.Errorf("a second run changes %q to %q (%v)", got, again, rules)
			}
		})
	}
}

// Task: TASK-0617 AC-02. The invented values of the data set, versions,
// file names, times and event names are no secrets.
func TestTextKeeps(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"owner@example.com", "http://pterodactyl.example.com/api/client?page=2", "192.0.2.10", "127.0.0.1", "0.0.0.0",
		"server.properties", "serve.sh", "ghcr.io/pterodactyl/yolks:alpine", "2026-12-27T16:30:00+00:00",
		"server:backup.complete", "11111111-1111-4111-8111-111111111111", "sh ./serve.sh {{SERVER_PORT}}", "1.15.3",
		"sha1:da39a3ee5e6b4b0d3255bfef95601890afd80709", "http://{{server.host}}/x",
		"The limits.io field is required.", "https://www.gravatar.com/avatar/0",
	} {
		if got, rules := redact.Text(s); got != s {
			t.Errorf("Text(%q) = %q (%v), want it unchanged", s, got, rules)
		}
	}
}

// Task: TASK-0617 AC-02. A credential field is replaced whatever its value
// looks like; null, empty and plain fields stay.
func TestValueSecretFields(t *testing.T) {
	t.Parallel()
	v, err := redact.Decode([]byte(`{"attributes": {"password": "plain", "token": null, "secret": "", "name": "token", "memory": 128.0}, "list": [{"token": "abc"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	v, log := redact.Value(v)
	out, err := redact.Encode(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"password": "REDACTED_PASSWORD"`, `"token": null`, `"secret": ""`, `"name": "token"`, `"token": "REDACTED_TOKEN"`, `"memory": 128.0`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("no %s in\n%s", want, out)
		}
	}
	if len(log) != 2 || log[0].Path != "attributes.password" || log[1].Path != "list[0].token" {
		t.Errorf("log = %v", log)
	}
	if strings.Contains(string(out), "plain") {
		t.Error("the password is still in the fixture")
	}
}

// Task: TASK-0617 AC-02. Two runs over the same recording write the same
// bytes, and the log names rules and files, never a value.
func TestDirIsDeterministic(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	plant(t, src, "pelican-1.0.0/C19/credentials.json", `{"response": {"body": {"data": {"token": "`+jwt+`", "socket": "ws://10.0.0.9:8080/x"}}}}`)
	var first string
	for range 2 {
		dst := t.TempDir()
		log, err := redact.Dir(src, dst)
		if err != nil {
			t.Fatal(err)
		}
		if got := log["pelican-1.0.0/C19/credentials.json"]; got["secret-field"] != 1 || got["host"] != 1 {
			t.Errorf("log = %v", log)
		}
		out := read(t, dst, "pelican-1.0.0/C19/credentials.json") + read(t, dst, redact.LogName)
		if strings.Contains(out, "eyJ") || strings.Contains(out, "10.0.0.9") {
			t.Errorf("a secret is left:\n%s", out)
		}
		if first == "" {
			first = out
		} else if first != out {
			t.Error("two runs differ")
		}
	}
}

// Task: TASK-0617 AC-02, negative case: a planted fixture with a secret or a
// real host name is found.
func TestCheckDirFindsPlanted(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"key":     `{"x": "` + pterodactylKey + `"}`,
		"field":   `{"response": {"body": {"password": "plain"}}}`,
		"link":    `{"url": "http://node1.example.com/download?token=` + jwt + `"}`,
		"host":    `{"detail": "panel.company.net did not answer"}`,
		"address": `{"ip": "10.20.30.40"}`,
		"mail":    `{"email": "jane@company.tld"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			plant(t, dir, "A01/list.json", body)
			problems, err := redact.CheckDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(problems) == 0 {
				t.Errorf("CheckDir finds nothing in %s", body)
			}
		})
	}
	if _, err := redact.CheckDir(t.TempDir()); err == nil {
		t.Error("CheckDir accepts a directory without fixtures")
	}
}

// Task: TASK-0617 AC-02. No committed fixture holds a value the redaction
// would replace.
func TestCommittedFixtures(t *testing.T) {
	t.Parallel()
	problems, err := redact.CheckDir("../testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

func plant(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := fs.ReadFile(os.DirFS(dir), name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
