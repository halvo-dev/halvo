package backups_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// A restore with a safety backup holds the repository of the restored backup
// and then needs a second one, that of the node's current target. Saving the
// recovery settings takes the recovery lock and then every repository: the
// restore takes that lock before its first repository
// (internal/panel/doc.go), whether the second one is created or exists.
// Task: TASK-0633 AC-01
// Task: TASK-0633 AC-02
func TestRecoverySettingsVersusSafetyRestoreLockOrder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		exists bool // the current target's repository, with the lower ID
	}{{"creates the repository", false}, {"repository exists", true}} {
		t.Run(tc.name, func(t *testing.T) {
			w := opsWorld(t, 5)
			backup := func() string {
				b := w.createBackup(t, false)
				w.succeedBackup(t, b, w.deliverBackup(t, b), false)
				return b.Id
			}
			root, gateway := t.TempDir(), "https://second.example.test"
			second, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "second", Kind: openapi.GatewayDisk, Root: &root, GatewayURL: &gateway})
			if err != nil {
				t.Fatal(err)
			}
			bind := func(target string) {
				if err := w.s.BindTarget(t.Context(), w.subj, w.node, &target); err != nil {
					t.Fatal(err)
				}
			}
			restored := backup()
			bind(second.Id)
			if tc.exists {
				restored = backup()
				bind(w.target)
			}

			// The restore holds the repository of the backup and is about to
			// look for the current target's.
			ready, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			deps := w.s.Deps
			deps.Pool = w.p.TracedPool(func(sql string) {
				if strings.Contains(sql, "SELECT id FROM backups.targets WHERE id=coalesce(") {
					once.Do(func() { close(ready); <-release })
				}
			})
			s, err := backups.NewService(deps)
			if err != nil {
				t.Fatal(err)
			}
			restore, recovery, done := make(chan error, 1), make(chan error, 1), make(chan struct{})
			go func() {
				_, err := s.RestoreWithSafetyBackup(context.Background(), w.subj, w.server, restored, "merge", false)
				restore <- err
			}()
			paneltest.Wait(t, ready)
			go func() {
				recovery <- w.s.ConfigureRecovery(context.Background(), []byte(strings.Repeat("x", 32)), false)
				close(done)
			}()
			w.p.WaitReadyOrBlocked(t, done)
			close(release)
			for what, ch := range map[string]chan error{"restore": restore, "recovery settings": recovery} {
				err := paneltest.Outcome(t, ch)
				var pe *pgconn.PgError
				if errors.As(err, &pe) && pe.Code == "40P01" {
					t.Errorf("%s: deadlock detected (%s): %s", what, pe.Where, pe.Detail)
				} else if err != nil {
					t.Errorf("%s: %v", what, err)
				}
			}
			// The settings were saved after the restore, so they cover the
			// repository it created, too.
			var repositories, covered int
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM backups.repositories),
 (SELECT count(DISTINCT repository_id) FROM backups.recovery_rotations)`).Scan(&repositories, &covered); err != nil {
				t.Fatal(err)
			}
			if repositories != 2 || covered != 2 {
				t.Errorf("%d repositories, %d with recovery, want 2 and 2", repositories, covered)
			}
		})
	}
}
