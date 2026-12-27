package servers_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// A server was restored from a node-local repository and has moved to another
// node since. The decommission of the repository's node forgets the repository,
// which clears the latest restore of that server: it is locked in ID order with
// the servers of the node, and before the fence writes the first repository
// (internal/panel/doc.go).
// Task: TASK-0656 AC-01
func TestDecommissionVersusRestoredServerLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pause string
		run         func(w *tw, backup string) error
	}{
		// The decommission holds the server of the lost node.
		{"egg update", "DELETE FROM backups.restores WHERE backup_id", func(w *tw, _ string) error {
			return updateServersEgg(w.p, w.root)
		}},
		// The restore holds its server and then needs the repository, whose
		// credential the fence rotates.
		{"restore from the lost node", "SELECT id FROM auth.users WHERE id IN (SELECT owner_id", func(w *tw, backup string) error {
			_, err := w.p.App.Backups.Restore(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.srv, backup, "merge", true)
			var pe *pgconn.PgError
			if errors.As(err, &pe) {
				return err
			}
			if problem.CodeOf(err) != apierrors.NotFound {
				t.Errorf("restore: %v, want %s for the forgotten backup", err, apierrors.NotFound)
			}
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newTW(t)
			lost := w.server(w.dst.NodeID, w.allocID(w.dst.NodeID, 30002))
			if lost <= w.srv {
				t.Fatalf("server IDs are not in the order of their creation: %s, %s", w.srv, lost)
			}
			target, repo := ids.New(ids.BackupTarget), ids.New(ids.BackupRepository)
			backup, restore := ids.New(ids.Backup), ids.New(ids.Restore)
			w.exec(`INSERT INTO backups.targets(id,name,kind,created_at) VALUES($1,'local','node_local',now())`, target)
			w.exec(`INSERT INTO backups.repositories(id,server_id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 VALUES($1,$2,$2,'s',$3,$4,$1,'\x00','u','\x00','ready',1073741824,now())`, repo, lost, target, w.dst.NodeID)
			w.exec(`INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,created_at) VALUES($1,$2,$3,'b','succeeded',$4,now())`, backup, repo, lost, strings.Repeat("a", 64))
			w.exec(`INSERT INTO backups.restores(id,server_id,backup_id,mode,state,created_at) VALUES($1,$2,$3,'merge','succeeded',now())`, restore, w.srv, backup)
			w.exec(`UPDATE servers.servers SET latest_restore_id=$2 WHERE id=$1`, w.srv, restore)
			lose(w.p)

			s, ready, release := pausedService(t, w.p, tc.pause)
			var res servers.DecommissionResult
			errDecommission, errOther := raceNodeLock(t, w.p, ready, release,
				func() (err error) {
					res, err = s.DecommissionNode(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, w.dst.NodeID, "target", true)
					return err
				},
				func() error { return tc.run(w, backup) })
			if errDecommission != nil || errOther != nil {
				t.Fatalf("decommission: %v, %s: %v", errDecommission, tc.name, errOther)
			}
			if res.Purged != 1 || res.LocalLost != 1 {
				t.Errorf("%d servers purged and %d repositories lost, want 1 and 1", res.Purged, res.LocalLost)
			}
			if n := w.n(`SELECT count(*) FROM servers.servers WHERE id=$1 AND latest_restore_id IS NULL`, w.srv); n != 1 {
				t.Error("the server on the living node is gone or still names the forgotten restore")
			}
		})
	}
}
