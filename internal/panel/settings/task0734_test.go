package settings_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/doctor"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/profile"
)

var removedDaemonKeys = map[string]string{"daemon.connect_timeout": "7", "daemon.request_timeout": "45"}

// A panel whose database and environment still have the two removed daemon
// timeouts starts as before. Nothing shows them, and the rows stay as they are,
// so the release before still finds them after a rollback.
//
// Task: TASK-0734 AC-02
func TestStoredDaemonTimeoutsAreIgnored(t *testing.T) {
	url := paneltest.DatabaseURL(t)
	pool := paneltest.PoolFor(t, url)
	for key, value := range removedDaemonKeys {
		if _, err := pool.Exec(t.Context(), `INSERT INTO platform.settings (key, value, updated_at) VALUES ($1, $2::jsonb, '2026-01-02T03:04:05Z')`, key, value); err != nil {
			t.Fatal(err)
		}
	}
	stored := func(when string) {
		t.Helper()
		got := map[string]string{}
		rows, err := pool.Query(t.Context(), `SELECT key, value::text FROM platform.settings WHERE key LIKE 'daemon.%' AND updated_at = '2026-01-02T03:04:05Z'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var key, value string
			if err := rows.Scan(&key, &value); err != nil {
				t.Fatal(err)
			}
			got[key] = value
		}
		if err := rows.Err(); err != nil || !maps.Equal(got, removedDaemonKeys) {
			t.Errorf("%s: the stored rows are %v (%v), want %v", when, got, err, removedDaemonKeys)
		}
	}

	env := map[string]string{"HALVO_DAEMON_CONNECT_TIMEOUT": "9", "HALVO_DAEMON_REQUEST_TIMEOUT": "no number"}
	p := paneltest.New(t, paneltest.Options{DBURL: url, Env: func(k string) string { return env[k] }})
	stored("after the start")

	sudo := p.SudoLogin(p.CreateUser("root", true))
	list := func(method string, body any) {
		t.Helper()
		res := p.Do(paneltest.Request{Method: method, Path: "/api/application/settings", Cookie: sudo, Body: body})
		if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"app.name"`) || strings.Contains(string(res.Body), `"daemon.`) {
			t.Errorf("%s of the settings: %d %s", method, res.Status, res.Body)
		}
	}
	list(http.MethodGet, nil)
	list(http.MethodPatch, map[string]any{"values": map[string]any{"app.name": "Another name"}})
	stored("after another setting was saved")

	// The recovery profile is the one export that reads the stored settings.
	sections, err := profile.Read(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(sections.Settings, func(s profile.Setting) bool { return s.Key == "app.name" }) ||
		slices.ContainsFunc(sections.Settings, func(s profile.Setting) bool { return strings.HasPrefix(s.Key, "daemon.") }) {
		t.Errorf("the settings of the profile: %+v", sections.Settings)
	}

	// halvo doctor with both variables in halvo.env.
	dir := t.TempDir()
	file := filepath.Join(dir, "halvo.env")
	if err := os.WriteFile(file, []byte("HALVO_DAEMON_CONNECT_TIMEOUT=9\nHALVO_DAEMON_REQUEST_TIMEOUT=60\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	process := map[string]string{config.EnvDatabaseURL: url.Reveal(), config.EnvMasterKeyFile: p.KeyPath, config.EnvPublicURL: "https://panel.example.com",
		"HALVO_TLS_DIR": filepath.Join(dir, "tls"), "HALVO_ACME_DIR": filepath.Join(dir, "acme"), "HALVO_DATA_DIR": dir}
	var out, errOut bytes.Buffer
	cli.Main(t.Context(), []string{"doctor", "--json", "--dev", "--env-file", file}, cli.IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
		Env: func(k string) string { return process[k] }, Clock: p.Clock})
	var report doctor.Report
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("halvo doctor: %v %s %s", err, out.String(), errOut.String())
	}
	if !slices.ContainsFunc(report.Checks, func(c doctor.Check) bool { return c.ID == "database" && c.Status == doctor.OK }) {
		t.Errorf("halvo doctor did not check the database: %+v", report.Checks)
	}
	if strings.Contains(out.String()+errOut.String(), "daemon.connect_timeout") {
		t.Errorf("halvo doctor names a removed setting: %s %s", out.String(), errOut.String())
	}
	stored("after halvo doctor")
}

// The two removed keys get the answer of any unknown key.
//
// Task: TASK-0734 AC-03
func TestRemovedDaemonTimeoutsAreUnknownKeys(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	sudo := p.SudoLogin(p.CreateUser("root", true))
	for _, value := range []any{10, nil} {
		answer := func(key string) string {
			t.Helper()
			res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: sudo, Body: map[string]any{"values": map[string]any{key: value}}})
			var body map[string]any
			res.JSON(t, &body)
			if res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.ValidationFailed) || !strings.Contains(string(res.Body), `"/values/`+key+`"`) {
				t.Errorf("%s = %v: %d %s", key, value, res.Status, res.Body)
			}
			// Apart from the name of the key and the ID of the request.
			delete(body, "request_id")
			delete(body, "instance")
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			return strings.ReplaceAll(string(raw), key, "KEY")
		}
		want := answer("no.such_key")
		for key := range removedDaemonKeys {
			if got := answer(key); got != want {
				t.Errorf("%s = %v: %s, want the answer of an unknown key %s", key, value, got, want)
			}
		}
	}
}
