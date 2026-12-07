package activity_test

import (
	"net/http"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0008 D6, D20 (emitted_by panel/activity): PATCH
// /api/application/settings records admin:settings.update with the
// changed key names only, the admin as actor and the request's origin; a
// PATCH that changes nothing records nothing.
func TestSettingsUpdateRecorded(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	ck := p.SudoLogin(root) // SPEC-0009 D87: mail.password is root_only
	patch := func(values map[string]any) {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: ck,
			Headers: map[string]string{"User-Agent": "halvo-coverage/1"}, Body: map[string]any{"values": values}})
		if res.Status != http.StatusOK {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
	}
	patch(map[string]any{"activity.retention_days": 120, "mail.password": "s3cret-not-recorded"})
	activitytest.AssertOne(t, p.Pool, genactivity.AdminSettingsUpdate,
		activitytest.Actor(genactivity.UserActor, root.ID), activitytest.Admin(false),
		activitytest.Props(map[string]any{"changed": []string{"activity.retention_days", "mail.password"}}),
		activitytest.IP("127.0.0.1"))
	patch(map[string]any{"activity.retention_days": 120})
	if n := activitytest.Count(t, p.Pool, genactivity.AdminSettingsUpdate); n != 1 {
		t.Fatalf("%d events after a no-op PATCH", n)
	}
}
