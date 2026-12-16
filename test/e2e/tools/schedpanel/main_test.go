package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// AC-16 saves multiple schedules with the clock near the start of the same
// injected minute. A different session does not get a fresh creation budget
// on the same server, but a different server does.
func TestScheduleCreateBudgetIsPerServer(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("schedule-admin", true))
	owner := p.CreateUser("schedule-owner", false)
	ownerSession := p.Login(owner)
	node := p.EnrollNode("schedule-node")
	node.MustHello(t)
	first, _ := p.CreateServer(admin, node.NodeID, owner.ID)
	second, _ := p.CreateServer(admin, node.NodeID, owner.ID)

	for _, request := range []struct {
		name, server, session string
		status                int
		code                  string
	}{
		{"ordered", first, ownerSession, http.StatusCreated, ""},
		{"offline", first, ownerSession, http.StatusCreated, ""},
		{"same server, new session", first, p.Login(owner), http.StatusTooManyRequests, "rate_limited"},
		{"different server", second, ownerSession, http.StatusCreated, ""},
	} {
		res := p.Do(paneltest.Request{
			Method: http.MethodPost, Path: "/api/client/servers/" + request.server + "/schedules", Cookie: request.session,
			Body: map[string]any{"name": request.name, "cron": "*/1 * * * *", "timezone": "UTC"},
		})
		t.Logf("%s: clock=%s server=%s status=%d code=%s", request.name, p.Clock.Now(), request.server, res.Status, res.Code())
		if res.Status != request.status || res.Code() != request.code {
			t.Errorf("%s: got HTTP %d (%s), want HTTP %d (%s)", request.name, res.Status, res.Code(), request.status, request.code)
		}
	}
}

func TestOffsetClockFollowsTheWallClock(t *testing.T) {
	c := &offsetClock{}
	before := time.Now()
	if got := c.Now(); got.Before(before) || got.Sub(before) > time.Second {
		t.Fatalf("zero offset must be the wall clock, got %v vs %v", got, before)
	}
	if err := c.Set(-90 * time.Second); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(c.Now()); d < 89*time.Second || d > 91*time.Second {
		t.Fatalf("offset -90 s, wall clock difference %v", d)
	}
	for _, bad := range []time.Duration{maxOffset + time.Second, -maxOffset - time.Second} {
		if err := c.Set(bad); err == nil {
			t.Fatalf("offset %v accepted", bad)
		}
	}
	if c.Offset() != -90*time.Second {
		t.Fatalf("a refused offset changed the clock: %v", c.Offset())
	}
}

func TestControlHandler(t *testing.T) {
	c := &offsetClock{}
	h := controlHandler(c)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := do(http.MethodPut, "/offset", `{"seconds":-120}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT status %d", w.Code)
	}
	var v offsetView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || v.OffsetSeconds != -120 {
		t.Fatalf("PUT view %+v (%v)", v, err)
	}
	if w := do(http.MethodGet, "/offset", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"offset_seconds":-120`) {
		t.Fatalf("GET %d %s", w.Code, w.Body.String())
	}
	for _, body := range []string{``, `{}`, `{"seconds":"x"}`, `{"seconds":1,"extra":1}`, `{"seconds":999999999}`} {
		if w := do(http.MethodPut, "/offset", body); w.Code != http.StatusBadRequest {
			t.Fatalf("PUT %q status %d", body, w.Code)
		}
	}
	if w := do(http.MethodPost, "/offset", `{"seconds":0}`); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status %d", w.Code)
	}
	if w := do(http.MethodGet, "/dispatch", ""); w.Code != http.StatusNotFound {
		t.Fatalf("unknown route status %d", w.Code)
	}
	if c.Offset() != -120*time.Second {
		t.Fatalf("refused requests changed the clock: %v", c.Offset())
	}
}

func TestControlSocketIsPrivate(t *testing.T) {
	if _, err := listenControl(t.Context(), "relative"); err == nil {
		t.Fatal("relative run directory accepted")
	}
	// A short directory: Unix socket paths are limited to about 104 bytes.
	dir, err := os.MkdirTemp("/tmp", "schedpanel-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	// A directory others can enter (/tmp is 1777) is refused: the socket's
	// 0600 would not protect it; MkdirTemp's 0700 directory is accepted.
	if _, err := listenControl(t.Context(), "/tmp"); err == nil {
		t.Fatal("group/other-accessible run directory accepted")
	}
	ln, err := listenControl(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	info, err := os.Stat(filepath.Join(dir, SocketName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v", info.Mode().Perm())
	}
	c := &offsetClock{}
	srv := &http.Server{Handler: controlHandler(c), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, SocketName))
	}}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "http://clock/offset", strings.NewReader(`{"seconds":-60}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || c.Offset() != -time.Minute {
		t.Fatalf("status %d offset %v", res.StatusCode, c.Offset())
	}
}

func TestRunRefusesAnythingButServe(t *testing.T) {
	env := func(string) string { return "" }
	for _, args := range [][]string{nil, {"migrate"}, {"control"}} {
		err := run(t.Context(), args, env)
		var failure *stepError
		if !errors.As(err, &failure) || failure.step != "usage" {
			t.Fatalf("args %v: %v", args, err)
		}
	}
	var failure *stepError
	if err := run(t.Context(), []string{"serve"}, env); !errors.As(err, &failure) || failure.step != "config" {
		t.Fatalf("serve without a database URL: %v", err)
	}
}
