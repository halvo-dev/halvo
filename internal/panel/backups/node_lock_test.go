package backups_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// A stop holds its server row and then inserts its command, whose foreign
// key locks the node row FOR KEY SHARE. A backup download takes the node row
// first and then waits for the server row; its node lock must let the stop
// through.
// Task: TASK-0632 AC-01
func TestStopVersusBackupDownloadLockOrder(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET runtime_state='running' WHERE id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	ready, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	deps := w.p.App.Servers.Deps
	deps.Pool = w.p.TracedPool(func(sql string) {
		if strings.Contains(sql, "-- name: InsertCommand ") {
			once.Do(func() { close(ready); <-release })
		}
	})
	s, err := servers.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	stop, download, done := make(chan error, 1), make(chan error, 1), make(chan struct{})
	go func() {
		_, err := s.Power(context.Background(), w.subj, w.server, servers.ActionStop)
		stop <- err
	}()
	paneltest.Wait(t, ready)
	var res paneltest.Response
	go func() {
		defer close(done)
		res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.server + "/backups/" + b.Id + "/download", Cookie: w.cookie})
		download <- nil
	}()
	w.p.WaitReadyOrBlocked(t, done)
	close(release)
	if err := paneltest.Outcome(t, stop); err != nil {
		t.Errorf("stop: %v", err)
	}
	if err := paneltest.Outcome(t, download); err != nil {
		t.Fatal(err)
	}
	if res.Status != http.StatusAccepted {
		t.Errorf("download: %d %s", res.Status, res.Body)
	}
	if strings.Contains(w.p.Logs.String(), "deadlock detected") {
		t.Error("deadlock detected")
	}
}
