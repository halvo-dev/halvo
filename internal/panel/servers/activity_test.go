package servers_test

import (
	"net/http"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
)

// SPEC-0008 D56 (emitted_by panel/servers; the operation is served by the
// backups module under the server row lock): updateServerFeatureLimits
// records admin:server.feature-limits with the names of the limits that
// changed; an unchanged request records nothing.
func TestFeatureLimitsRecorded(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	limits := func(body map[string]any) {
		t.Helper()
		okStatus(t, "feature limits", w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/feature-limits"), body), http.StatusOK)
	}
	limits(map[string]any{"backup_limit": 4, "database_limit": 2})
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerFeatureLimits, activitytest.Server(srv), activitytest.HasSubject("server", srv),
		activitytest.Actor(genactivity.UserActor, w.root.ID), activitytest.Props(map[string]any{"changed": []string{"backup_limit", "database_limit"}}))
	limits(map[string]any{"backup_limit": 4})
	limits(map[string]any{"backup_limit": 5})
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerFeatureLimits, activitytest.Props(map[string]any{"changed": []string{"backup_limit"}}))
	if n := activitytest.Count(t, w.p.Pool, genactivity.AdminServerFeatureLimits); n != 2 {
		t.Fatalf("%d events, want 2 (the unchanged request records nothing)", n)
	}
}
