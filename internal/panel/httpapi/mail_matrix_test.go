package httpapi_test

import (
	"context"
	"crypto/sha256"
	"net/http"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
)

// mailRequests is the SPEC-0008 test mail of TASK-0070 (D19) and the
// notification settings of TASK-0072 (D14) in the permission matrix. Mail points at a documentation address (TEST-NET-1),
// which the SMTP dial policy refuses without a connection, so an allowed
// call answers 200 with ok = false; every call starts with a fresh
// per-admin test mail budget (the limit has its own test in mail/http).
func (w *world) mailRequests() map[string]func(string, paneltest.User) paneltest.Request {
	ctx := context.Background()
	if _, err := w.p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{
		"mail.host": {Value: "192.0.2.25"}, "mail.from_address": {Value: "panel@example.test"},
	}); err != nil {
		w.p.T.Fatal(err)
	}
	return map[string]func(string, paneltest.User) paneltest.Request{
		"testMail": func(c string, u paneltest.User) paneltest.Request {
			key := sha256.Sum256([]byte("mail.test\x00" + u.ID))
			if _, err := w.p.Pool.Exec(ctx, `DELETE FROM platform.rate_counters WHERE key = $1`, key[:]); err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/settings/mail/test", Cookie: c, Body: map[string]string{"to": "admin@example.test"}}
		},
		// SPEC-0008 D14 (TASK-0072): the caller's own toggles on a
		// server they can see (server.details.read).
		"getNotificationSettings": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + w.serverID + "/notification-settings", Cookie: c}
		},
		"updateNotificationSettings": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPatch, Path: "/api/client/servers/" + w.serverID + "/notification-settings", Cookie: c,
				Body: map[string]bool{"backup_finished_manual": true, "backup_finished_scheduled": false}}
		},
	}
}
