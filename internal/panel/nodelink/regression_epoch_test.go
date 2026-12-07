package nodelink_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// Regression tests for the TASK-0008 review (2026-11-23): each scenario
// failed before its fix.

// tracedLink mounts a second NodeLink handler whose database pool calls
// hook before every query, and returns a copy of p that talks to it. The
// servers service of the handler uses the same pool; infra and the
// connection registry are shared with p.
func tracedLink(t *testing.T, p *paneltest.Panel, hook func(sql string)) *paneltest.Panel {
	t.Helper()
	pool := p.TracedPool(hook)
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
	t.Cleanup(ts.Close)
	cp := *p
	cp.URL = ts.URL
	cp.H2C = ts.Client()
	cp.TracedServices = svc
	return &cp
}

// pauseAt returns a hook that blocks the first query containing the sqlc
// name until release closes, and closes ready when it got there.
func pauseAt(name string, ready chan<- struct{}, release <-chan struct{}) func(string) {
	var once sync.Once
	return func(sql string) {
		if strings.Contains(sql, "-- name: "+name+" ") {
			once.Do(func() { close(ready); <-release })
		}
	}
}

// reenroll replaces the node's key (epoch + 1) through the untraced panel.
func reenroll(t *testing.T, p *paneltest.Panel, nodeID string) *paneltest.Daemon {
	t.Helper()
	enr, err := p.App.Infra.IssueEnrollmentToken(context.Background(), nodeID)
	if err != nil {
		t.Fatal(err)
	}
	d, _, err := p.EnrollWith(enr.Token)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Review finding 1 (D19, AC-18): an assertion verified with the old key
// stays bound to the old epoch even if the request continues after a
// re-enrollment; the body cannot move it into the new epoch.
// AC: SPEC-0001 AC-18
func TestOldKeyBoundToItsEpochAcrossReenrollment(t *testing.T) {
	for _, rpc := range []string{"Hello", "GetServer", "Connect"} {
		t.Run(rpc, func(t *testing.T) {
			p := paneltest.New(t, paneltest.Options{})
			admin := p.Login(p.CreateUser("admin", true))
			old := p.EnrollNode("authrace")
			old.MustHello(t)
			srv, _ := p.CreateServer(admin, old.NodeID, "")
			ready, release := make(chan struct{}), make(chan struct{})
			// Pause right after the old key was looked up and verified, at
			// the jti insert.
			tp := tracedLink(t, p, pauseAt("RecordJTI", ready, release))
			stale := *old
			stale.P = tp
			stale.Epoch = 2 // the body claims the new epoch

			done := make(chan error, 1)
			switch rpc {
			case "Hello":
				go func() { _, err := stale.Hello(nil, nil); done <- err }()
			case "GetServer":
				go func() {
					_, err := stale.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: srv})
					done <- err
				}()
			case "Connect":
				go func() {
					s, err := stale.Client().Connect(context.Background())
					if err == nil {
						err = s.SendHeaders()
					}
					if err == nil {
						_, err = s.Receive()
					}
					done <- err
				}()
			}
			paneltest.Wait(t, ready)
			renewed := reenroll(t, p, old.NodeID)
			renewed.MustHello(t) // the new epoch's cursor exists now
			var seenBefore *time.Time
			_ = p.Pool.QueryRow(context.Background(), "SELECT last_seen_at FROM infra.nodes WHERE id = $1", old.NodeID).Scan(&seenBefore)
			p.Clock.Advance(time.Second)
			close(release)

			err := paneltest.Outcome(t, done)
			wantNodeAuthFailed(t, "old-key "+rpc+" after re-enrollment", err)
			var seen *time.Time
			if err := p.Pool.QueryRow(context.Background(), "SELECT last_seen_at FROM infra.nodes WHERE id = $1", old.NodeID).Scan(&seen); err != nil {
				t.Fatal(err)
			}
			if !seen.Equal(*seenBefore) {
				t.Fatalf("the old key touched the new epoch: last_seen_at %v → %v", seenBefore, seen)
			}
		})
	}
}
