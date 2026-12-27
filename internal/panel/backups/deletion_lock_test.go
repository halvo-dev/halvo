package backups_test

import (
	"net/http"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// A backup whose deletion was accepted cannot be locked anymore, on the client
// and on the admin route: the job would delete it in spite of the lock. This
// also holds after a failed attempt, which the job repeats. Renaming and
// unlocking stay possible.
//
// Task: TASK-0552 AC-01
func TestBackupBeingDeletedCannotBeLocked(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	patch := func(path string, body map[string]any, status int) {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: path, Cookie: w.cookie, Body: body})
		if res.Status != status {
			t.Errorf("%s %v: %d %s, want %d", path, body, res.Status, res.Body, status)
		}
	}
	routes := []string{"/api/client/servers/" + w.server + "/backups/" + b.Id, "/api/application/backups/" + b.Id}
	for _, route := range routes {
		patch(route, map[string]any{"locked": true}, http.StatusOK)
		patch(route, map[string]any{"locked": false}, http.StatusOK)
	}
	for _, state := range []string{"pending", "failed"} {
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET deletion_state=$2, deletion_reason='user' WHERE id=$1`, b.Id, state); err != nil {
			t.Fatal(err)
		}
		for _, route := range routes {
			patch(route, map[string]any{"locked": true}, http.StatusUnprocessableEntity)
			patch(route, map[string]any{"locked": true, "name": "both"}, http.StatusUnprocessableEntity)
			patch(route, map[string]any{"locked": false, "name": state}, http.StatusOK)
		}
		var name string
		var locked bool
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT name, locked FROM backups.backups WHERE id=$1`, b.Id).Scan(&name, &locked); err != nil {
			t.Fatal(err)
		}
		if locked || name != state {
			t.Errorf("%s: name %q, locked %v", state, name, locked)
		}
	}
}
