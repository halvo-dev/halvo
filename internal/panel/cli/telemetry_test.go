package cli_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
)

// The command prints the payload that the panel shows and sends, with the same
// SHA-256, while telemetry is off. It needs no address and no key.
//
// Task: TASK-0543 AC-03
func TestTelemetryPreviewCommand(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	p.CreateUser("player", false)
	cookie := p.Login(p.CreateUser("root", true))
	var shown struct {
		Payload any    `json:"payload"`
		SHA256  string `json:"sha256"`
	}
	p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/telemetry/preview", Cookie: cookie}).JSON(t, &shown)
	canonical, err := json.Marshal(shown.Payload) // sorts the members
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{config.EnvDatabaseURL: p.DBURL.Reveal()}
	got := halvo(t, env, "", "telemetry", "preview", "--dev")
	if want := string(canonical) + "\nsha256: " + shown.SHA256 + "\n"; got.code != 0 || got.stdout != want || got.stderr != "" {
		t.Errorf("exit %d\n got %s\nwant %s\n%s", got.code, got.stdout, want, got.stderr)
	}
	for _, args := range [][]string{{"telemetry"}, {"telemetry", "send"}, {"telemetry", "preview", "--send"}} {
		if got := halvo(t, env, "", args...); got.code == 0 || strings.Contains(got.stdout, "sha256") {
			t.Errorf("%v: exit %d %s", args, got.code, got.stdout)
		}
	}
}

// serve looks at the consent before it answers the first request, next to the
// master key: a database that says telemetry is on without it is off.
//
// Task: TASK-0543 AC-01
func TestServeSettlesTelemetry(t *testing.T) {
	const id = "7f3c1b9e-0a4d-4c55-9b1e-2f6a8d0c4e11"
	p := paneltest.New(t, paneltest.Options{})
	env := map[string]string{config.EnvDatabaseURL: p.DBURL.Reveal(), config.EnvMasterKeyFile: p.KeyPath, config.EnvPublicURL: "https://panel.example.com",
		config.EnvLogDir: filepath.Join(t.TempDir(), "log")}
	for _, c := range []struct {
		consent string
		on      bool
	}{{id, true}, {"another", false}} {
		if _, err := p.Pool.Exec(t.Context(), `INSERT INTO platform.settings (key, value, updated_at) VALUES ('integrations.telemetry.enabled', 'true', now()) ON CONFLICT (key) DO NOTHING`); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Pool.Exec(t.Context(), `INSERT INTO platform.telemetry (instance_id, send_minute, enabled_at) VALUES ($1, 0, now()) ON CONFLICT DO NOTHING`, id); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(p.KeyPath), "telemetry-consent"), []byte(c.consent+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		ready, done := make(chan bool, 1), make(chan int, 1)
		go func() {
			done <- cli.Main(ctx, []string{"serve", "--dev", "--listen", "127.0.0.1:0"}, cli.IO{Env: func(k string) string { return env[k] }, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard,
				Ready: func(string) {
					on, err := p.App.Settings.Bool(ctx, nil, "integrations.telemetry.enabled")
					ready <- err == nil && on
				}})
		}()
		select {
		case on := <-ready:
			if on != c.on {
				t.Errorf("with the consent %q telemetry is on: %v", c.consent, on)
			}
		case <-time.After(20 * time.Second):
			t.Error("serve never became ready")
		}
		cancel()
		if code := <-done; code != 0 {
			t.Fatalf("serve exit=%d", code)
		}
	}
}
