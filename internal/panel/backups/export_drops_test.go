package backups_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

// drops are the DropBackupExport commands without an answer, and whether each
// has its job.
func (w *exportWorld) drops(t *testing.T) []string {
	t.Helper()
	rows, err := w.p.Pool.Query(t.Context(), `SELECT command_id FROM backups.export_drops d WHERE EXISTS(SELECT 1 FROM river_job j WHERE j.args->>'operation'='export_drop' AND j.args->>'command_id'=d.command_id) ORDER BY command_id`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// drop delivers a DropBackupExport; nil when nothing was sent.
func (w *exportWorld) drop(t *testing.T, id string) *daemonv1.Command {
	t.Helper()
	sender := &operationSender{}
	w.s.Sender = sender
	_ = w.s.DeliverExportDrop(t.Context(), id)
	if sender.cmd != nil && (sender.node != w.node || sender.epoch != 1) {
		t.Fatal("sent to", sender.node, sender.epoch)
	}
	return sender.cmd
}

// Every way to delete a backup on a gateway target tells its node to drop the
// export, in the transaction that deletes the backup.
//
// Task: TASK-0551 AC-02 (SPEC-0006 AC-70)
func TestDeletedGatewayBackupDropsItsExport(t *testing.T) {
	for name, remove := range map[string]func(*testing.T, *exportWorld) error{
		"client": func(t *testing.T, w *exportWorld) error {
			return w.s.Delete(t.Context(), w.subj, w.server, w.backup.Id, false)
		},
		"client, all": func(t *testing.T, w *exportWorld) error { return w.s.DeleteAll(t.Context(), w.subj, w.server) },
		"admin": func(t *testing.T, w *exportWorld) error {
			return w.s.Delete(t.Context(), w.subj, "", w.backup.Id, true)
		},
		"retention": func(t *testing.T, w *exportWorld) error {
			w.exec(t, `UPDATE servers.servers SET backup_limit=1 WHERE id=$1`, w.server)
			_, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{Rotate: true})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newExportWorld(t)
			if err := remove(t, w); err != nil {
				t.Fatal(err)
			}
			failing := &failingForgetRunner{runner: w.runner, fail: true}
			w.s.Runner = failing
			if err := w.s.ForgetBackup(t.Context(), w.backup.Id); err == nil || len(w.drops(t)) != 0 {
				t.Fatal("the export of a kept backup is dropped", err)
			}
			failing.fail = false
			for range 2 {
				if err := w.s.ForgetBackup(t.Context(), w.backup.Id); err != nil {
					t.Fatal(err)
				}
			}
			all := w.drops(t)
			if len(all) != 1 {
				t.Fatal("commands", all)
			}
			d := w.drop(t, all[0]).GetDropBackupExport()
			if d.GetServerId() != w.server || d.GetBackupId() != w.backup.Id {
				t.Fatal(d)
			}
		})
	}
}

// The command is repeated until the node it was sent to answers it (S-04).
//
// Task: TASK-0551 AC-02 (SPEC-0006 AC-70)
func TestExportDropIsRepeatedUntilItsNodeAnswers(t *testing.T) {
	w := newExportWorld(t)
	w.p.EnrollNode("other").MustHello(t)
	other := w.str(t, `SELECT id FROM infra.nodes WHERE name='other'`)
	queue := func() string {
		id := ids.New(ids.Command)
		w.exec(t, `INSERT INTO backups.export_drops(command_id,node_id,epoch,server_id,backup_id,created_at) VALUES($1,$2,1,$3,$4,$5)`, id, w.node, w.server, w.backup.Id, w.p.Clock.Now())
		return id
	}
	open := func(id string) bool {
		return w.str(t, `SELECT count(*)::text FROM backups.export_drops WHERE command_id=$1`, id) == "1"
	}
	id := queue()
	for range 2 {
		cmd := w.drop(t, id)
		if cmd.GetCommandId() != id || !cmd.GetExpiresAt().AsTime().After(w.p.Clock.Now()) || cmd.GetExpiresAt().AsTime().After(w.p.Clock.Now().Add(10*time.Minute)) {
			t.Fatal(cmd)
		}
		w.p.Clock.Advance(time.Minute)
	}
	for name, c := range map[string]struct {
		node  string
		epoch int64
	}{"another node": {other, 1}, "another enrollment": {w.node, 2}} {
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			found, err := w.s.ApplyManagementResultTx(t.Context(), tx, c.node, c.epoch, paneltest.ResultMsg(id, ""))
			if found {
				t.Errorf("%s: owns the command", name)
			}
			return err
		}); err != nil || !open(id) {
			t.Errorf("%s: answered the command, %v", name, err)
		}
	}
	w.result(t, id, "backup_failed")
	if !open(id) {
		t.Fatal("a failed deletion is not repeated")
	}
	w.result(t, id, "")
	if open(id) || w.drop(t, id) != nil {
		t.Fatal("repeated after the answer")
	}
	if err := w.s.DeliverExportDrop(t.Context(), id); err != nil {
		t.Fatal("the job does not end", err)
	}
	// A server that is not on the node has no export there.
	id = queue()
	w.result(t, id, "backup_wrong_node")
	if open(id) {
		t.Fatal("repeated for a server of another node")
	}
}

// A node that builds no exports never gets the command, and it is given up when
// there is nothing left to drop.
//
// Task: TASK-0551 AC-02 (SPEC-0006 D124)
func TestExportDropNeedsACapableNode(t *testing.T) {
	forget := func(t *testing.T, w *exportWorld) {
		t.Helper()
		if err := w.s.Delete(t.Context(), w.subj, "", w.backup.Id, true); err != nil {
			t.Fatal(err)
		}
		if err := w.s.ForgetBackup(t.Context(), w.backup.Id); err != nil {
			t.Fatal(err)
		}
		if n := w.str(t, `SELECT count(*)::text FROM backups.backups WHERE id=$1 AND deleted_at IS NOT NULL`, w.backup.Id); n != "1" {
			t.Fatal("the backup is not deleted")
		}
	}
	for name, sql := range map[string]string{
		"v1.12 node":              `UPDATE infra.nodes SET contract_version='v1.12' WHERE id=$1`,
		"exports not built":       `UPDATE infra.nodes SET supports_backup_exports=false WHERE id=$1`,
		"server gone from a node": `UPDATE backups.backups SET server_id=NULL WHERE $1<>''`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newExportWorld(t)
			w.exec(t, sql, w.node)
			forget(t, w)
			if n := w.str(t, `SELECT count(*)::text FROM backups.export_drops`); n != "0" {
				t.Fatal("commands queued", n)
			}
		})
	}
	for name, c := range map[string]struct {
		sql  string
		wait time.Duration
		gone bool
	}{
		"rolled back":    {`UPDATE infra.nodes SET contract_version='v1.12' WHERE id=$1`, 0, false},
		"enrolled again": {`UPDATE infra.nodes SET enrollment_epoch=2 WHERE id=$1`, 0, true},
		"outlived":       {`SELECT $1::text`, 24 * time.Hour, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newExportWorld(t)
			forget(t, w)
			all := w.drops(t)
			if len(all) != 1 {
				t.Fatal(all)
			}
			w.exec(t, c.sql, w.node)
			w.p.Clock.Advance(c.wait)
			if cmd := w.drop(t, all[0]); cmd != nil {
				t.Error("sent", cmd)
			}
			if gone := len(w.drops(t)) == 0; gone != c.gone {
				t.Errorf("given up: %v", gone)
			}
		})
	}
}

// A command whose job was discarded goes with the maintenance sweep once the
// export has outlived its retention.
//
// Task: TASK-0551 AC-02 (SPEC-0006 D124)
func TestExportDropWithoutItsJobIsSwept(t *testing.T) {
	w := newExportWorld(t)
	add := func() string {
		id := ids.New(ids.Command)
		w.exec(t, `INSERT INTO backups.export_drops(command_id,node_id,epoch,server_id,backup_id,created_at) VALUES($1,$2,1,$3,$4,$5)`, id, w.node, w.server, w.backup.Id, w.p.Clock.Now())
		return id
	}
	add()
	w.p.Clock.Advance(time.Second)
	kept := add()
	w.p.Clock.Advance(24*time.Hour - time.Second)
	if err := w.s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if left := w.str(t, `SELECT string_agg(command_id,',') FROM backups.export_drops`); left != kept {
		t.Fatal(left)
	}
}

// The export of a node_local backup goes with ForgetSnapshots; the node gets no
// second command for it.
//
// Task: TASK-0551 AC-02 (SPEC-0006 AC-70)
func TestNodeLocalBackupNeedsNoExportDrop(t *testing.T) {
	w := newExportWorld(t)
	w.exec(t, `UPDATE backups.targets SET kind='node_local',root=NULL,gateway_url=NULL WHERE id=$1`, w.target)
	if err := w.s.Delete(t.Context(), w.subj, w.server, w.backup.Id, false); err != nil {
		t.Fatal(err)
	}
	if target, err := w.s.Target(t.Context(), nil, w.target); err != nil || target.View.Kind != openapi.NodeLocal {
		t.Fatal(target.View.Kind, err)
	}
	if err := w.s.ForgetBackup(t.Context(), w.backup.Id); err == nil {
		t.Fatal("forgotten without the node")
	}
	w.result(t, w.str(t, `SELECT command_id FROM backups.management_commands WHERE operation='forget'`), "")
	if err := w.s.ForgetBackup(t.Context(), w.backup.Id); err != nil {
		t.Fatal(err)
	}
	if n := w.str(t, `SELECT count(*)::text||(SELECT deleted_at IS NOT NULL FROM backups.backups WHERE id=$1)::text FROM backups.export_drops`, w.backup.Id); n != "0true" {
		t.Fatal(n)
	}
}
