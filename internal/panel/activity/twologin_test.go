package activity_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// D62: a whole panel runs as the runtime login of a two-login install
// (migrated by the owner login, runtime grants only): users, nodes,
// servers, node ingest, settings and activity reads work, and startup logs
// no residual. The same panel code on a single-login database warns.
func TestPanelOnTwoLogins(t *testing.T) {
	runtime, _ := paneltest.TwoLoginDatabaseURL(t)
	w := newIngestWorldOn(t, paneltest.Options{DBURL: runtime})
	if strings.Contains(w.p.Logs.String(), "SPEC-0008 D62") {
		t.Fatalf("two-login startup warned: %s", w.p.Logs.String())
	}
	var user string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT current_user`).Scan(&user); err != nil || user != paneltest.RuntimeLogin {
		t.Fatalf("panel login %q %v", user, err)
	}
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 1, 0, w.console(3)...)), 1, 3)
	// SPEC-0009 D87: mail.password is root_only (sudo mode).
	res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: w.p.SudoLogin(w.admin),
		Body: map[string]any{"values": map[string]any{"activity.retention_days": 120, "mail.password": "x-planted"}}})
	if res.Status != http.StatusOK {
		t.Fatalf("settings: %d %s", res.Status, res.Body)
	}
	l, _ := (&visWorld{t: t, p: w.p}).get(w.p.Login(w.owner), "/api/client/servers/"+w.srv+"/activity", http.StatusOK)
	if len(l.Data) != 3 {
		t.Fatalf("server activity %s", events(l))
	}
	if err := w.p.App.ActivityMaintenance.RunRetention(context.Background()); err != nil {
		t.Fatalf("retention as the runtime login: %v", err)
	}

	single := paneltest.New(t, paneltest.Options{DBURL: paneltest.AppDatabaseURL(t)})
	if !strings.Contains(single.Logs.String(), "SPEC-0008 D62") || !strings.Contains(single.Logs.String(), "ADMIN option on halvo_activity_owner") {
		t.Fatalf("single-login startup did not warn: %s", single.Logs.String())
	}
}
