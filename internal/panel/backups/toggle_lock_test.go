package backups_test

import (
	"sync"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// A toggle turns the lock around for whoever may change backups, also for
// somebody who may not list them. Two at the same moment are two changes.
//
// Task: TASK-0531 AC-01 (S-01)
func TestToggleLock(t *testing.T) {
	w := opsWorld(t, 3)
	b := w.createBackup(t, false)
	member := func(name string, list ...string) paneltest.User {
		u := w.p.CreateUser(name, false)
		if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, $4, now(), now())`,
			ids.New(ids.Subuser), w.server, u.ID, list); err != nil {
			t.Fatal(err)
		}
		return u
	}
	changer := paneltest.Subject(member("lock-changer", string(permissions.ServerBackupsDelete)))
	for _, want := range []bool{true, false} {
		if got, err := w.s.ToggleLock(t.Context(), changer, w.server, b.Id); err != nil || got.Locked != want || got.Name != b.Name {
			t.Fatalf("locked %v, name %q, %v", got.Locked, got.Name, err)
		}
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerBackupLock, activitytest.HasSubject("backup", b.Id))
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerBackupUnlock, activitytest.HasSubject("backup", b.Id))

	reader := paneltest.Subject(member("lock-reader", string(permissions.ServerBackupsRead), string(permissions.ServerBackupsCreate)))
	if _, err := w.s.ToggleLock(t.Context(), reader, w.server, b.Id); problem.CodeOf(err) != apierrors.Forbidden {
		t.Errorf("without the permission: %v", err)
	}
	if _, err := w.s.ToggleLock(t.Context(), w.subj, w.server, ids.New(ids.Backup)); problem.CodeOf(err) != apierrors.NotFound {
		t.Errorf("an unknown backup: %v", err)
	}

	var group sync.WaitGroup
	for range 7 {
		group.Go(func() {
			if _, err := w.s.ToggleLock(t.Context(), w.subj, w.server, b.Id); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if got, err := w.s.Get(t.Context(), w.subj, w.server, b.Id); err != nil || !got.Locked {
		t.Errorf("after seven toggles: locked %v, %v", got.Locked, err)
	}
}
