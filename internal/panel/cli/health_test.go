package cli_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0010 D15, D35, D50: `halvo health` prints the stored report and
// exits 0/1/2 by status (stale and no results count as failed); `halvo
// health token rotate` prints the token once (stored only as SHA-256),
// records admin:health.token-rotate as system and the token opens GET
// /health.
func TestHealthCommands(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	r := halvoOn(p, strings.NewReader(""), "health")
	if r.code != cli.HealthExitFailed || !strings.Contains(r.stdout, "stale") {
		t.Fatalf("no results: %d %q %q", r.code, r.stdout, r.stderr)
	}
	set := func(status string) {
		t.Helper()
		if _, err := p.Pool.Exec(context.Background(), `DELETE FROM platform.health_results`); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Pool.Exec(context.Background(), `INSERT INTO platform.health_results (check_id, status, message_key, checked_at) VALUES
			('database', 'ok', 'health.database.ok', $1), ('mail', '`+status+`', 'health.mail.x', $1)`, p.Clock.Now()); err != nil {
			t.Fatal(err)
		}
	}
	for status, want := range map[string]int{"ok": cli.HealthExitOK, "warning": cli.HealthExitWarning, "failed": cli.HealthExitFailed} {
		set(status)
		r := halvoOn(p, strings.NewReader(""), "health")
		if r.code != want || !strings.Contains(r.stdout, "mail") || !strings.Contains(r.stdout, "health.mail.x") {
			t.Errorf("%s: %d %q %q", status, r.code, r.stdout, r.stderr)
		}
	}
	if r := halvoOn(p, strings.NewReader(""), "health", "extra"); r.code != cli.HealthExitFailed {
		t.Fatalf("extra argument: %d", r.code)
	}

	r = halvoOn(p, strings.NewReader(""), "health", "token", "rotate")
	tok := strings.TrimSpace(r.stdout)
	if r.code != 0 || len(tok) != 43 || strings.Contains(r.stderr, tok) {
		t.Fatalf("rotate: %d %q %q", r.code, r.stdout, r.stderr)
	}
	var system int
	if err := p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM activity.events WHERE event = 'admin:health.token-rotate' AND actor_kind = 'system'`).Scan(&system); err != nil || system != 1 {
		t.Fatalf("event: %d %v", system, err)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/health", Headers: map[string]string{"X-Halvo-Health-Token": tok}}); res.Status == http.StatusNotFound {
		t.Fatalf("the rotated token does not open /health: %d", res.Status)
	}
	r2 := halvoOn(p, strings.NewReader(""), "health", "token", "rotate")
	if r2.code != 0 || strings.TrimSpace(r2.stdout) == tok {
		t.Fatal("a second rotation did not replace the token")
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/health", Headers: map[string]string{"X-Halvo-Health-Token": tok}}); res.Status != http.StatusNotFound {
		t.Fatalf("the old token still opens /health: %d", res.Status)
	}
}
