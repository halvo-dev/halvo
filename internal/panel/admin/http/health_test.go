package http_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/admin/health"
	adminhttp "github.com/halvo/halvo/internal/panel/admin/http"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

type healthReport struct {
	Status       string  `json:"status"`
	Stale        bool    `json:"stale"`
	RefreshedAt  *string `json:"refreshed_at"`
	FailedCount  int     `json:"failed_count"`
	WarningCount int     `json:"warning_count"`
	Checks       []struct {
		ID         string `json:"id"`
		Status     string `json:"status"`
		MessageKey string `json:"message_key"`
		Details    []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"details"`
	} `json:"checks"`
}

// okStatfs reports plenty of free space (the disk check of test panels).
func okStatfs(string) (uint64, uint64, error) { return 500 << 30, 1000 << 30, nil }

// SPEC-0010 AC-04 over HTTP: the report (twelve checks after a refresh,
// keys of the SPA's catalog), the refresh with its per-actor limit and
// instance-wide coalescing (TASK-0090 F4: two actors at the same time get
// the same run, neither gets 429), and admin:health.refresh.
// AC: SPEC-0010 AC-04
func TestHealthReportAndRefresh(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{Statfs: okStatfs})
	root := p.CreateUser("root", true)
	other := p.CreateUser("other-root", true)
	cookie, otherCookie := p.Login(root), p.Login(other)

	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/health", Cookie: cookie})
	var rep healthReport
	res.JSON(t, &rep)
	if res.Status != http.StatusOK || !rep.Stale || rep.RefreshedAt != nil || len(rep.Checks) != 0 {
		t.Fatalf("before a refresh: %d %s", res.Status, res.Body)
	}
	// Past the start window of the scheduler check (rv0093 F5): the test
	// panel runs no River workers, so the dispatcher never completes.
	p.Clock.Advance(health.SchedulerStale + time.Second)
	var wg sync.WaitGroup
	results := make([]healthReport, 2)
	for i, c := range []string{cookie, otherCookie} {
		wg.Go(func() {
			res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/health/refresh", Cookie: c})
			if res.Status != http.StatusOK {
				t.Errorf("refresh %d: %d %s", i, res.Status, res.Body)
				return
			}
			res.JSON(t, &results[i])
		})
	}
	wg.Wait()
	rep = results[0]
	if len(rep.Checks) != 12 || rep.Stale || rep.RefreshedAt == nil {
		t.Fatalf("refresh: %+v", rep)
	}
	// Both actors were served (neither got 429); that they share one run
	// is TestRefreshCoalesces' (rv0093 F9).
	if results[1].RefreshedAt == nil || len(results[1].Checks) != 12 {
		t.Fatalf("second actor: %+v", results[1])
	}
	keys := map[string]string{}
	for i, c := range rep.Checks {
		if c.ID != health.Order[i] {
			t.Fatalf("check %d: %s", i, c.ID)
		}
		keys[c.ID] = c.MessageKey
	}
	// The test panel: no River workers (scheduler stale), no mail, no
	// recovery key, a root admin without a factor.
	for id, key := range map[string]string{
		"database": "health.database.ok", "scheduler": "health.scheduler.stale", "disk_space": "health.disk_space.ok",
		"mail": "health.mail.not_configured", "recovery_key": "health.recovery_key.missing", "admins_without_mfa": "health.admins_without_mfa.found",
		"panel_version": "health.panel_version.ok", "daemons": "health.daemons.ok", "debug_mode": "health.debug_mode.ok",
	} {
		if keys[id] != key {
			t.Errorf("%s: %s, want %s", id, keys[id], key)
		}
	}
	if rep.Status != "failed" || rep.FailedCount != 1 || rep.WarningCount != 3 {
		t.Errorf("status %s, %d failed, %d warnings", rep.Status, rep.FailedCount, rep.WarningCount)
	}
	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminHealthRefresh, activitytest.Actor(genactivity.UserActor, root.ID))
	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminHealthRefresh, activitytest.Actor(genactivity.UserActor, other.ID))

	// One refresh per minute per actor (S-09: the key names the actor).
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/health/refresh", Cookie: cookie})
	if res.Status != http.StatusTooManyRequests || res.Code() != string(apierrors.RateLimited) || res.Header.Get("Retry-After") == "" {
		t.Fatalf("second refresh: %d %s %v", res.Status, res.Body, res.Header)
	}
	p.Clock.Advance(time.Minute)
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/health/refresh", Cookie: cookie}); res.Status != http.StatusOK {
		t.Fatalf("after a minute: %d", res.Status)
	}
	// Without admin.health.read: 403.
	plain := p.Login(p.CreateUser("plain", false))
	for _, r := range []paneltest.Request{{Method: http.MethodGet, Path: "/api/application/health"}, {Method: http.MethodPost, Path: "/api/application/health/refresh"}} {
		r.Cookie = plain
		if res := p.Do(r); res.Status != http.StatusForbidden {
			t.Errorf("%s %s as a user: %d", r.Method, r.Path, res.Status)
		}
	}
}

// SPEC-0010 AC-04, D11, D35, D52, T-A05: GET /health is 404 while no
// token exists, without the header and with a wrong value (no oracle,
// constant-time compare in health.Probe), 422 for a repeated header; with
// the token 200 ok or 503 failing|stale with check IDs only. The token is
// rotated by a human root in sudo (shown once, admin:health.token-rotate)
// and the previous one stops working. GET /health/live answers without a
// token. Both are limited to 60 per minute per client IP.
// AC: SPEC-0010 AC-04
func TestHealthProbeEndpoints(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{Statfs: okStatfs})
	root := p.CreateUser("root", true)
	probe := func(headers map[string]string) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodGet, Path: "/health", Headers: headers})
	}
	if res := probe(map[string]string{"X-Halvo-Health-Token": strings.Repeat("a", 43)}); res.Status != http.StatusNotFound || res.Code() != string(apierrors.NotFound) {
		t.Fatalf("unset token: %d %s", res.Status, res.Body)
	}
	// Rotation needs a human root admin session in sudo mode.
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/health/token", Cookie: p.Login(root)}); res.Status != http.StatusForbidden || res.Code() != string(apierrors.SudoRequired) {
		t.Fatalf("without sudo: %d %s", res.Status, res.Body)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/health/token", Cookie: p.SudoLogin(p.CreateUser("nonroot", false))}); res.Status != http.StatusForbidden {
		t.Fatalf("non-root: %d %s", res.Status, res.Body)
	}
	rotate := func() string {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/health/token", Cookie: p.SudoLogin(root)})
		var body struct {
			Token     string `json:"token"`
			CreatedAt string `json:"created_at"`
		}
		res.JSON(t, &body)
		if res.Status != http.StatusCreated || len(body.Token) != 43 || body.CreatedAt == "" || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("rotate: %d %s", res.Status, res.Body)
		}
		return body.Token
	}
	tok := rotate()
	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminHealthTokenRotate, activitytest.Actor(genactivity.UserActor, root.ID), activitytest.Props(map[string]any{}))
	for _, ev := range activitytest.Events(t, p.Pool, "") {
		if strings.Contains(ev.Raw, tok) {
			t.Fatal("the token reached the activity log")
		}
	}
	for name, h := range map[string]map[string]string{
		"missing": nil, "empty": {"X-Halvo-Health-Token": ""}, "wrong": {"X-Halvo-Health-Token": tok[:42] + "x"},
		"prefix": {"X-Halvo-Health-Token": tok[:20]}, "long": {"X-Halvo-Health-Token": tok + tok},
	} {
		res := probe(h)
		if res.Status != http.StatusNotFound || res.Code() != string(apierrors.NotFound) || strings.Contains(string(res.Body), "health") {
			t.Errorf("%s token: %d %s", name, res.Status, res.Body)
		}
	}
	// D52: a repeated header is refused by the router before any compare.
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, p.URL+"/health", nil)
	req.Header.Add("X-Halvo-Health-Token", tok)
	req.Header.Add("X-Halvo-Health-Token", tok)
	resp, err := p.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("repeated header: %d", resp.StatusCode)
	}
	good := map[string]string{"X-Halvo-Health-Token": tok}
	res := probe(good)
	var body struct {
		Status string   `json:"status"`
		Failed []string `json:"failed"`
	}
	res.JSON(t, &body)
	if res.Status != http.StatusServiceUnavailable || body.Status != "stale" {
		t.Fatalf("before a refresh: %d %s", res.Status, res.Body)
	}
	p.Clock.Advance(health.SchedulerStale + time.Second) // past the scheduler's start window
	if _, err := p.App.Admin.Health.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	res = probe(good)
	body.Failed = nil
	res.JSON(t, &body)
	if res.Status != http.StatusServiceUnavailable || body.Status != "failing" || len(body.Failed) != 1 || body.Failed[0] != "scheduler" {
		t.Fatalf("failing: %d %s", res.Status, res.Body)
	}
	var keys map[string]any
	_ = json.Unmarshal(res.Body, &keys)
	if len(keys) != 2 {
		t.Fatalf("the probe says more than status and check IDs: %s", res.Body)
	}
	// Every check ok: 200 {status: ok}.
	if _, err := p.Pool.Exec(context.Background(), `UPDATE platform.health_results SET status = 'ok'`); err != nil {
		t.Fatal(err)
	}
	if res := probe(good); res.Status != http.StatusOK || strings.TrimSpace(string(res.Body)) != `{"status":"ok"}` {
		t.Fatalf("ok: %d %q", res.Status, res.Body)
	}
	p.Clock.Advance(health.StaleAfter + time.Second)
	if res := probe(good); res.Status != http.StatusServiceUnavailable || !strings.Contains(string(res.Body), "stale") {
		t.Fatalf("stale: %d %s", res.Status, res.Body)
	}
	// The previous token stops working at once.
	next := rotate()
	if res := probe(good); res.Status != http.StatusNotFound {
		t.Fatalf("old token: %d", res.Status)
	}
	if res := probe(map[string]string{"X-Halvo-Health-Token": next}); res.Status == http.StatusNotFound {
		t.Fatal("new token refused")
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/health/live"}); res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"ok"`) {
		t.Fatalf("live: %d %s", res.Status, res.Body)
	}
	// 60 per minute per client IP (the probes so far count too).
	p.Clock.Advance(time.Minute)
	limited := false
	for range adminhttp.ProbeLimit + 1 {
		if res := probe(good); res.Status == http.StatusTooManyRequests {
			limited = true
		}
	}
	if !limited {
		t.Fatal("GET /health is not rate-limited")
	}
}

// D11: /health/live never touches the database and is limited in process
// per client IP; it works on handlers without any wired service.
func TestHealthLiveWithoutDatabase(t *testing.T) {
	h := adminhttp.New(nil)
	ok := 0
	for range 70 {
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/health/live", nil)
		r.RemoteAddr = "192.0.2.10:4242"
		h.GetHealthLive(w, r)
		if w.Code == http.StatusOK {
			ok++
		} else if w.Code != http.StatusTooManyRequests {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	if ok != adminhttp.ProbeLimit {
		t.Fatalf("%d allowed, want %d", ok, adminhttp.ProbeLimit)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/health/live", nil)
	r.RemoteAddr = "192.0.2.11:4242"
	h.GetHealthLive(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("another client: %d", w.Code)
	}
}
