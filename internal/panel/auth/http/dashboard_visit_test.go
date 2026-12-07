package http_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Task: TASK-0454 AC-02
// Task: TASK-0454 AC-03
func TestAttackDashboardVisitHTTP(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u, other := p.CreateUser("visit-http", false), p.CreateUser("visit-other", false)
	ck := p.Login(u)
	var before int
	if err := p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM activity.events").Scan(&before); err != nil {
		t.Fatal(err)
	}
	path := "/api/client/account/dashboard-seen?user_id=" + other.ID
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: ck})
	if res.Status != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("mark %d %s", res.Status, res.Body)
	}
	var visit openapi.DashboardVisit
	res.JSON(t, &visit)
	if visit.LastVisitAt != nil || !visit.DashboardSeenAt.Equal(p.Clock.Now()) {
		t.Fatalf("visit %+v", visit)
	}
	var seen *time.Time
	if err := p.Pool.QueryRow(context.Background(), "SELECT dashboard_seen_at FROM auth.users WHERE id=$1", other.ID).Scan(&seen); err != nil || seen != nil {
		t.Fatalf("other user modified: %v %v", seen, err)
	}
	var after int
	if err := p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM activity.events").Scan(&after); err != nil || before != after {
		t.Fatalf("marker recorded activity: %d -> %d %v", before, after, err)
	}
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: ck})
	var account openapi.Account
	res.JSON(t, &account)
	if res.Status != http.StatusOK || account.DashboardSeenAt == nil || !account.DashboardSeenAt.Equal(visit.DashboardSeenAt) {
		t.Fatalf("account %d %s", res.Status, res.Body)
	}
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: path})
	if res.Status != http.StatusUnauthorized {
		t.Fatalf("anonymous %d %s", res.Status, res.Body)
	}
	k := createKey(t, p, u, "/api/client/account/api-keys", map[string]any{"description": "visit"})
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Headers: bearerHeader(k.Key)})
	if res.Status != http.StatusForbidden || res.Code() != "api_key_not_allowed" {
		t.Fatalf("key %d %s", res.Status, res.Body)
	}
}
