package backups_test

import (
	"encoding/json"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
)

// escapeText is printable text. Its JSON encoding holds the escape sequence of
// a NUL.
const escapeText = `world \u0000 one`

// namesWorld is a server on an enrolled node with mail set up for every backup
// event. The server and the backup are named escapeText.
func namesWorld(t *testing.T) (*world, *paneltest.Daemon, backups.CreateInput) {
	t.Helper()
	w := opsWorld(t, 30)
	d := w.p.EnrollNode("names")
	d.MustHello(t)
	w.node = d.NodeID
	w.server, _ = w.p.CreateServer(w.cookie, w.node, w.subj.UserID)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET name=$2,provisioning='ready',install_state='skipped',runtime_state='offline',backup_limit=30 WHERE id=$1`, w.server, escapeText); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO mail.server_notification_settings(user_id,server_id,backup_finished_manual,backup_finished_scheduled,updated_at) VALUES($1,$2,true,true,now())`, w.subj.UserID, w.server); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.Settings.Update(t.Context(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{
		"mail.host": {Value: "127.0.0.1"}, "mail.port": {Value: json.Number("2525")}, "mail.encryption": {Value: "none"},
		"mail.from_address": {Value: "panel@example.test"}, "mail.allow_private_network": {Value: true},
	}); err != nil {
		t.Fatal(err)
	}
	return w, d, backups.CreateInput{Name: escapeText}
}

// wantNotified checks that one event was recorded once, with its mail and its
// notification in the panel, and that both have the names.
func (w *world) wantNotified(t *testing.T, name genactivity.Name, template, kind string) {
	t.Helper()
	activitytest.AssertOne(t, w.p.Pool, name, activitytest.Server(w.server))
	for _, q := range []struct{ what, query, arg string }{
		{"mail", `SELECT count(*),coalesce(min(data->>'server_name'),''),coalesce(min(data->>'backup_name'),'') FROM mail.outbox WHERE template=$1`, template},
		{"notification", `SELECT count(*),coalesce(min(params->>'server_name'),''),coalesce(min(params->>'backup_name'),'') FROM notifications.notifications WHERE kind=$1`, kind},
	} {
		var n int
		var server, backup string
		if err := w.p.Pool.QueryRow(t.Context(), q.query, q.arg).Scan(&n, &server, &backup); err != nil {
			t.Fatal(err)
		}
		if n != 1 || server != escapeText || backup != escapeText {
			t.Errorf("%d of %s %s with the names %q and %q, want one with %q", n, q.what, q.arg, server, backup, escapeText)
		}
	}
}

// A name is any printable text. The end of an operation is recorded and mailed
// with it, whether the node reports it or the panel settles it itself.
//
// Task: TASK-0661
func TestOperationEndsWithAnyName(t *testing.T) {
	restore := func(t *testing.T) (*world, *paneltest.Daemon, string, string) {
		t.Helper()
		w, d, in := namesWorld(t)
		source, err := w.s.Create(t.Context(), w.subj, w.server, in, backups.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		w.succeedBackup(t, source, w.deliverBackup(t, source), false)
		if _, err := w.p.Pool.Exec(t.Context(), `DELETE FROM mail.outbox`); err != nil {
			t.Fatal(err)
		}
		r, err := w.s.Restore(t.Context(), w.subj, w.server, source.Id, "replace", true)
		if err != nil {
			t.Fatal(err)
		}
		return w, d, r.Id, operationID(t, w, r.Id)
	}
	wantRestore := func(t *testing.T, w *world, id, state, code string) {
		t.Helper()
		var gotState, gotCode string
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT state,coalesce(error_code,'') FROM backups.restores WHERE id=$1`, id).Scan(&gotState, &gotCode); err != nil {
			t.Fatal(err)
		}
		if gotState != state || gotCode != code {
			t.Errorf("restore is %s (%s), want %s (%s)", gotState, gotCode, state, code)
		}
	}
	receipt := func(w *world, command string) *daemonv1.CommandResult {
		res := paneltest.ResultMsg(command, "")
		res.CompletedAt = timestamppb.New(w.p.Clock.Now())
		res.Restore = &daemonv1.RestoreOutcome{PhaseReached: daemonv1.RestorePhase_RESTORE_PHASE_DONE}
		return res
	}
	t.Run("restore in Hello", func(t *testing.T) {
		w, d, id, command := restore(t)
		_ = w.s.DeliverOperation(t.Context(), command)
		for i := range 2 {
			if _, err := d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: command, AttemptId: id, Fenced: true, Result: receipt(w, command)}}); err != nil {
				t.Fatalf("Hello %d: %v", i, err)
			}
		}
		wantRestore(t, w, id, "succeeded", "")
		w.wantNotified(t, genactivity.ServerBackupRestoreComplete, "restore_finished", "restore_finished")
	})
	t.Run("restore on the stream", func(t *testing.T) {
		w, _, id, command := restore(t)
		_ = w.s.DeliverOperation(t.Context(), command)
		if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: receipt(w, command)}}); err != nil {
			t.Fatalf("result closes the stream: %v", err)
		}
		wantRestore(t, w, id, "succeeded", "")
		w.wantNotified(t, genactivity.ServerBackupRestoreComplete, "restore_finished", "restore_finished")
	})
	// sweep settles the undelivered command of an operation once it expired.
	sweep := func(t *testing.T, w *world, command string) {
		t.Helper()
		var expires time.Time
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT expires_at FROM backups.operation_commands WHERE id=$1`, command).Scan(&expires); err != nil {
			t.Fatal(err)
		}
		w.p.Clock.Advance(expires.Sub(w.p.Clock.Now()) + time.Second)
		if err := w.s.SweepOperations(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("restore in the sweep", func(t *testing.T) {
		w, _, id, command := restore(t)
		sweep(t, w, command)
		wantRestore(t, w, id, "failed", "command_expired")
		w.wantNotified(t, genactivity.ServerBackupRestoreFail, "restore_finished", "restore_finished")
	})
	t.Run("backup in the sweep", func(t *testing.T) {
		w, _, in := namesWorld(t)
		b, err := w.s.Create(t.Context(), w.subj, w.server, in, backups.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		sweep(t, w, operationID(t, w, b.Id))
		if got, err := w.s.Get(t.Context(), w.subj, w.server, b.Id); err != nil || got.State != "failed" {
			t.Errorf("backup is %s (%v), want failed", got.State, err)
		}
		w.wantNotified(t, genactivity.ServerBackupFail, "backup_finished", "backup_failed")
	})
}
