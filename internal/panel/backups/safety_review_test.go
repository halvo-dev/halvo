package backups_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

// safetyHistory uses the previous panel's inserts, which omit the new columns.
func safetyHistory(t *testing.T, w *world) (target, pre, restore, comparison string) {
	t.Helper()
	target, pre, restore, comparison = safetyTarget(t, w).Id, ids.New(ids.Backup), ids.New(ids.Restore), ids.New(ids.BackupComparison)
	ctx := t.Context()
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,created_at)
 VALUES($1,$2,$3,'pre-backup','succeeded',$4,$5)`, pre, w.repositoryID(t), w.server, strings.Repeat("a", 64), w.p.Clock.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.restores(id,server_id,backup_id,mode,state,created_at)
 VALUES($1,$2,$3,'replace','succeeded',$4)`, restore, w.server, target, w.p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	var receipt, waiting bool
	var preLink, restoreLink *string
	if err := w.p.Pool.QueryRow(ctx, `SELECT b.safety_receipt,b.pre_restore_of,r.safety_waiting,r.pre_backup_id
 FROM backups.backups b CROSS JOIN backups.restores r WHERE b.id=$1 AND r.id=$2`, pre, restore).Scan(&receipt, &preLink, &waiting, &restoreLink); err != nil || receipt || waiting || preLink != nil || restoreLink != nil {
		t.Fatalf("previous-panel defaults: receipt=%t waiting=%t links=%v/%v err=%v", receipt, waiting, preLink, restoreLink, err)
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.backups SET pre_restore_of=$2,safety_receipt=true WHERE id=$1`, pre, target); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.restores SET pre_backup_id=$2 WHERE id=$1`, restore, pre); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.comparisons(id,server_id,backup_id,node_id,hello_session,state,error_code,created_at)
 VALUES($1,$2,$3,$4,1,'failed','feature_unavailable',$5)`, comparison, w.server, target, w.node, w.p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	return target, pre, restore, comparison
}

// Task: TASK-0452 AC-01
func TestSafetyMigrationDeletionCompatibility(t *testing.T) {
	t.Run("forget-local-repositories", func(t *testing.T) {
		w := opsWorld(t, 5)
		_, _, _, comparison := safetyHistory(t, w)
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.targets SET kind='node_local' WHERE id=$1`, w.target); err != nil {
			t.Fatal(err)
		}
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			count, err := w.s.ForgetNodeLocalRepositoriesTx(t.Context(), tx, w.node)
			if err == nil && count != 1 {
				t.Fatalf("forgot %d repositories, want 1", count)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var remaining int
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM backups.repositories WHERE node_id=$1)
 +(SELECT count(*) FROM backups.backups WHERE server_id=$2)+(SELECT count(*) FROM backups.restores WHERE server_id=$2)
 +(SELECT count(*) FROM backups.comparisons WHERE id=$3)`, w.node, w.server, comparison).Scan(&remaining); err != nil || remaining != 0 {
			t.Fatalf("forgotten repository retained children: %d %v", remaining, err)
		}
	})
	t.Run("delete-node-after-transfer", func(t *testing.T) {
		w := opsWorld(t, 5)
		target, pre, _, comparison := safetyHistory(t, w)
		destination := w.p.EnrollNode("safety-history-destination")
		destination.MustHello(t)
		// Model the committed transfer's node/allocation move with the real
		// backup transfer hook; comparison history still names the source.
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `UPDATE servers.servers SET node_id=$2 WHERE id=$1`, w.server, destination.NodeID); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), `UPDATE infra.allocations SET node_id=$2 WHERE server_id=$1`, w.server, destination.NodeID); err != nil {
				return err
			}
			return w.s.TransferCommitTx(t.Context(), tx, w.server, destination.NodeID, false)
		}); err != nil {
			t.Fatal(err)
		}
		w.p.Clock.Advance(time.Minute)
		if err := w.p.App.Servers.DeleteNode(t.Context(), w.subj, w.node); err != nil {
			t.Fatal(err)
		}
		var nodes, comparisons, kept int
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM infra.nodes WHERE id=$1),
 (SELECT count(*) FROM backups.comparisons WHERE id=$2),(SELECT count(*) FROM backups.backups WHERE id=ANY($3))`, w.node, comparison, []string{target, pre}).Scan(&nodes, &comparisons, &kept); err != nil || nodes != 0 || comparisons != 0 || kept != 2 {
			t.Fatalf("node deletion: nodes=%d comparisons=%d kept=%d err=%v", nodes, comparisons, kept, err)
		}
	})
	t.Run("previous-panel-purge", func(t *testing.T) {
		w := opsWorld(t, 5)
		target, pre, restore, _ := safetyHistory(t, w)
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET deleted_at=$2 WHERE id=$1`, pre, w.p.Clock.Now()); err != nil {
			t.Fatal(err)
		}
		// The previous panel's SweepOperations purge deliberately has no
		// knowledge of pre_backup_id or comparisons (self-update rollback).
		if _, err := w.p.Pool.Exec(t.Context(), `DELETE FROM backups.backups b WHERE b.deleted_at IS NOT NULL AND b.created_at<=$1 AND NOT EXISTS(SELECT 1 FROM backups.restores r WHERE r.backup_id=b.id) AND NOT EXISTS(SELECT 1 FROM backups.downloads d WHERE d.backup_id=b.id)`, w.p.Clock.Now()); err != nil {
			t.Fatal(err)
		}
		var preLink *string
		var keptTarget, keptPre int
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT r.pre_backup_id,(SELECT count(*) FROM backups.backups WHERE id=$2),
 (SELECT count(*) FROM backups.backups WHERE id=$3) FROM backups.restores r WHERE r.id=$1`, restore, target, pre).Scan(&preLink, &keptTarget, &keptPre); err != nil || preLink != nil || keptTarget != 1 || keptPre != 0 {
			t.Fatalf("previous-panel purge: link=%v target=%d pre=%d err=%v", preLink, keptTarget, keptPre, err)
		}
	})
}

// Task: TASK-0452 AC-03
func TestSafetyRestoreSweepSettlesWaitingRestore(t *testing.T) {
	for _, accepted := range []bool{false, true} {
		name, backupState, code := "undelivered-expiry", "failed", "command_expired"
		if accepted {
			name, backupState, code = "accepted-uncertain", "uncertain", "backup_failed"
		}
		t.Run(name, func(t *testing.T) {
			w := opsWorld(t, 5)
			out, err := w.s.RestoreWithSafetyBackup(t.Context(), w.subj, w.server, safetyTarget(t, w).Id, "replace", false)
			if err != nil {
				t.Fatal(err)
			}
			var deadline time.Time
			if accepted {
				cmd := w.deliverBackup(t, out.PreBackup)
				if err := w.p.Pool.QueryRow(t.Context(), `SELECT execution_deadline FROM backups.operation_commands WHERE id=$1`, cmd.CommandId).Scan(&deadline); err != nil {
					t.Fatal(err)
				}
			} else if err := w.p.Pool.QueryRow(t.Context(), `SELECT expires_at FROM backups.operation_commands WHERE operation_id=$1`, out.PreBackup.Id).Scan(&deadline); err != nil {
				t.Fatal(err)
			}
			w.p.Clock.Advance(deadline.Sub(w.p.Clock.Now()) + time.Second)
			for range 2 {
				if err := w.s.SweepOperations(t.Context()); err != nil {
					t.Fatal(err)
				}
				state, fence, commands, failures := safetyState(t, w, out.Restore.Id)
				if state != "failed" || fence != nil || commands != 0 || failures != 1 {
					t.Fatalf("sweep did not settle once: state=%s fence=%v commands=%d failures=%d", state, fence, commands, failures)
				}
				var gotCode, gotBackupState string
				var waiting bool
				if err := w.p.Pool.QueryRow(t.Context(), `SELECT r.error_code,r.safety_waiting,b.state FROM backups.restores r JOIN backups.backups b ON b.id=r.pre_backup_id WHERE r.id=$1`, out.Restore.Id).Scan(&gotCode, &waiting, &gotBackupState); err != nil || gotCode != code || waiting || gotBackupState != backupState {
					t.Fatalf("sweep outcome: code=%s waiting=%t pre-backup=%s err=%v", gotCode, waiting, gotBackupState, err)
				}
			}
		})
	}
}
