package nodelink_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// Regression tests for the TASK-0008 re-review (2026-11-23).

// Re-review finding 2: GetServer reads the spec on the connection that
// holds the node lock; with a single-connection pool it still answers.
func TestReReviewGetServerPoolExhaustion(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("pool")
	d.MustHello(t)
	admin := p.Login(p.CreateUser("admin", true))
	srv, _ := p.CreateServer(admin, d.NodeID, "")
	cfg := p.Pool.Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	deps := p.App.Servers.Deps
	deps.Pool = pool
	svc, err := servers.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	h, err := nodelink.New(nodelink.Deps{
		Pool: pool, Clock: p.Clock, Logger: p.Logs.Logger(), Infra: p.App.Infra, Servers: svc, Revocations: p.App.Revoker,
		Signing: nodelink.SigningKeyInfo{KID: p.Signing.KID, Public: p.Signing.Public}, Registry: p.App.Registry,
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.Mount(mux)
	ts := httptest.NewUnstartedServer(mux)
	ts.EnableHTTP2 = true
	ts.StartTLS()
	defer ts.Close()
	cp := *p
	cp.URL, cp.H2C = ts.URL, ts.Client()
	dc := *d
	dc.P = &cp
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res, err := dc.Client().GetServer(ctx, &daemonv1.GetServerRequest{ServerId: srv})
	if err != nil {
		t.Fatalf("GetServer on a single-connection pool: %v", err)
	}
	if res.GetServer().GetServerId() != srv {
		t.Fatalf("spec %v", res.GetServer())
	}
}
