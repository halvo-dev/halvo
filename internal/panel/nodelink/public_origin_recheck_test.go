package nodelink_test

import (
	"context"
	"fmt"
	"net/url"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/settings"
)

func TestRecheckTASK0189ConcurrentNewNodeEnrollment(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	old := p.App.Infra.PanelOrigin()
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Pause the real transition after all its guards/writes, before commit.
	_, err = p.App.Settings.ApplyInTx(ctx, tx, map[string]settings.Change{"app.public_url": {Value: "https://next.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan *paneltest.Daemon, 1)
	ready := make(chan struct{})
	go func() { done <- p.EnrollNode("concurrent-node"); close(ready) }()
	p.WaitReadyOrBlocked(t, ready)
	// The fixed path waits on the shared invariant lock; the reproduction
	// previously completed enrollment against the old origin before commit.
	var early *paneltest.Daemon
	select {
	case early = <-done:
		t.Error("enrollment bypassed the transition lock")
	default:
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	d := early
	if d == nil {
		d = <-done
	}
	var origin string
	if err := p.Pool.QueryRow(ctx, `SELECT enrolled_panel_origin FROM infra.nodes WHERE id=$1`, d.NodeID).Scan(&origin); err != nil {
		t.Fatal(err)
	}
	if origin != p.App.Infra.PanelOrigin() || origin == old {
		t.Fatalf("post-transition enrollment used stale origin %q", origin)
	}

}

func TestRecheckTASK0189EnvironmentCapabilityAndBound(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	d := p.EnrollNode("env-legacy")
	old := p.App.Infra.PanelOrigin()
	master, err := keys.LoadMasterKey(p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	// A legacy daemon must stop the first restart before it publishes anything.
	raw := "https://env-first.example.com"
	u, _ := url.Parse(raw)
	_, err = app.New(app.Options{Pool: p.Pool, Clock: p.Clock, Logger: p.Logger, PublicURL: u, Dev: true, Signing: p.Signing, Master: master, Env: func(k string) string {
		if k == "HALVO_PUBLIC_URL" {
			return raw
		}
		return ""
	}})
	if err == nil {
		t.Error("environment startup bypassed node_capability_missing")
	}
	if got := p.App.Infra.PanelOrigin(); got != old {
		t.Errorf("refused startup changed accepted origin to %s", got)
	}
	d.MustHello(t)
	for i := 0; i < 17; i++ {
		raw := fmt.Sprintf("https://env-%d.example.com", i)
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		a, err := app.New(app.Options{Pool: p.Pool, Clock: p.Clock, Logger: p.Logger, PublicURL: u, Dev: true, Signing: p.Signing, Master: master,
			Env: func(k string) string {
				if k == "HALVO_PUBLIC_URL" {
					return raw
				}
				return ""
			},
		})
		if err != nil {
			t.Fatalf("startup %d failed: %v", i, err)
		}
		if i == 0 {
			var pinned string
			if err := p.Pool.QueryRow(ctx, `SELECT enrolled_panel_origin FROM infra.nodes WHERE id=$1`, d.NodeID).Scan(&pinned); err != nil {
				t.Fatal(err)
			}
			t.Logf("env startup accepted legacy node: effective=%s enrolled=%s old=%s", a.Infra.PanelOrigin(), pinned, old)
			if _, err := a.Settings.Update(ctx, activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}, map[string]settings.Change{"app.public_url": {Value: "https://other.example"}}); err == nil {
				t.Error("environment lock did not refuse API write")
			}
		}
	}
	var count int
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM infra.panel_origins`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	t.Logf("origin rows after 17 env-only restarts=%d", count)
	if count > 16 {
		t.Errorf("environment path bypassed origin bound: %d", count)
	}
}

func TestPublicOriginEnvironmentRemovalAndIdempotence(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := t.Context()
	ev := activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}
	baseURL := "https://db.example.com"
	if _, err := p.App.Settings.Update(ctx, ev, map[string]settings.Change{"app.public_url": {Value: baseURL}}); err != nil {
		t.Fatal(err)
	}
	d := p.EnrollNode("override-removal")
	d.MustHello(t)
	master, err := keys.LoadMasterKey(p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	restart := func(override string) *app.App {
		t.Helper()
		u := p.PublicURL
		if override != "" {
			u, err = url.Parse(override)
			if err != nil {
				t.Fatal(err)
			}
		}
		a, err := app.New(app.Options{Pool: p.Pool, Clock: p.Clock, Logger: p.Logger, PublicURL: u, Dev: true, Signing: p.Signing, Master: master, Hasher: paneltest.FastHasher{}, Env: func(k string) string {
			if k == "HALVO_PUBLIC_URL" {
				return override
			}
			return ""
		}})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	count := func() int {
		t.Helper()
		var n int
		if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM activity.events WHERE event='admin:public-url.change'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	a := restart("https://override.example.com")
	if a.Infra.PanelOrigin() != "https://override.example.com" {
		t.Fatal("override not published")
	}
	var stored string
	if err := p.Pool.QueryRow(ctx, `SELECT value #>> '{}' FROM platform.settings WHERE key='app.public_url'`).Scan(&stored); err != nil || stored != baseURL {
		t.Fatalf("override destroyed DB fallback %q, %v", stored, err)
	}
	if count() != before+1 {
		t.Fatal("startup transition did not record exactly one event")
	}
	restart("https://override.example.com")
	if count() != before+1 {
		t.Fatal("unchanged restart recorded another transition")
	}
	a = restart("")
	if a.Infra.PanelOrigin() != baseURL || count() != before+2 {
		t.Fatal("override removal bypassed transition publication")
	}
	var n int
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM infra.panel_origins`).Scan(&n); err != nil || n > 16 {
		t.Fatalf("unbounded origins: %d %v", n, err)
	}
}
