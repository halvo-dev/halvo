package backups_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
)

// SPEC-0008 D5, D6, D56 (TASK-0072): the backups module records every
// client backup event in the change's transaction, the node-reported
// outcomes as the system actor, and the admin writes in the audit log.

func TestBackupClientActivityRecorded(t *testing.T) {
	w := opsWorld(t, 5)
	q := w.p.Pool
	owner := activitytest.Actor(genactivity.UserActor, w.subj.UserID)
	system := activitytest.Actor(genactivity.SystemActor, "")

	b, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{Name: "nightly"}, backups.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// The owner is a root admin here; on their own server the event is
	// not actor_is_admin (D4).
	activitytest.AssertOne(t, q, genactivity.ServerBackupStart, activitytest.Server(w.server), activitytest.HasSubject("backup", b.Id),
		owner, activitytest.Admin(false), activitytest.Props(map[string]any{"name": "nightly", "scheduled": false}))
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	activitytest.AssertOne(t, q, genactivity.ServerBackupComplete, activitytest.Server(w.server), activitytest.HasSubject("backup", b.Id),
		system, activitytest.Props(map[string]any{"bytes": 100, "incomplete": false}))

	name, yes, no := "weekly", true, false
	if _, err := w.s.Update(t.Context(), w.subj, w.server, b.Id, &name, nil, false); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.ServerBackupRename, activitytest.HasSubject("backup", b.Id), owner,
		activitytest.Props(map[string]any{"old_name": "nightly", "new_name": "weekly"}))
	if _, err := w.s.Update(t.Context(), w.subj, w.server, b.Id, &name, &yes, false); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.ServerBackupLock, activitytest.HasSubject("backup", b.Id), owner)
	if n := activitytest.Count(t, q, genactivity.ServerBackupRename); n != 1 {
		t.Fatalf("%d rename events; an unchanged name records nothing", n)
	}
	if _, err := w.s.Update(t.Context(), w.subj, w.server, b.Id, nil, &no, false); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.ServerBackupUnlock, activitytest.HasSubject("backup", b.Id), owner)

	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.server + "/backups/" + b.Id + "/download", Cookie: w.cookie})
	if res.Status != http.StatusAccepted {
		t.Fatalf("download %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, q, genactivity.ServerBackupDownload, activitytest.HasSubject("backup", b.Id), owner, activitytest.Props(map[string]any{}))

	// A restore that fails, then a replace restore by another root admin
	// (D56: restoreAdminBackup records server:backup.restore with
	// actor_is_admin) that completes.
	restore := func(sub string, mode string, admin bool) (openapi.Restore, string) {
		t.Helper()
		subj := w.subj
		if sub != "" {
			u := w.p.CreateUser(sub, true)
			subj = paneltest.Subject(u)
		}
		r, err := w.s.Restore(t.Context(), subj, w.server, b.Id, mode, admin)
		if err != nil {
			t.Fatal(err)
		}
		id := operationID(t, w, r.Id)
		sender := &operationSender{}
		w.s.Sender = sender
		_ = w.s.DeliverOperation(t.Context(), id)
		if sender.cmd == nil {
			t.Fatal("restore not delivered")
		}
		return r, subj.UserID
	}
	r, _ := restore("", "merge", false)
	activitytest.AssertOne(t, q, genactivity.ServerBackupRestore, activitytest.HasSubject("backup", b.Id), owner, activitytest.Admin(false),
		activitytest.Props(map[string]any{"truncate": false}))
	failure := paneltest.Result(operationID(t, w, r.Id), "restore_verification_failed")
	failure.GetCommandResult().CompletedAt = timestamppb.New(w.p.Clock.Now())
	failure.GetCommandResult().Restore = &daemonv1.RestoreOutcome{PhaseReached: daemonv1.RestorePhase_RESTORE_PHASE_EXTRACTING}
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, failure); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.ServerBackupRestoreFail, activitytest.HasSubject("backup", b.Id), system,
		activitytest.Props(map[string]any{"error_type": "urn:halvo:problem:restore_verification_failed"}))
	r, admin := restore("otheradmin", "replace", true)
	activitytest.AssertOne(t, q, genactivity.ServerBackupRestore, activitytest.Actor(genactivity.UserActor, admin), activitytest.Admin(true),
		activitytest.Props(map[string]any{"truncate": true}))
	done := paneltest.Result(operationID(t, w, r.Id), "")
	done.GetCommandResult().CompletedAt = timestamppb.New(w.p.Clock.Now())
	done.GetCommandResult().Restore = &daemonv1.RestoreOutcome{PhaseReached: daemonv1.RestorePhase_RESTORE_PHASE_DONE}
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, done); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.ServerBackupRestoreComplete, activitytest.HasSubject("backup", b.Id), system,
		activitytest.Props(map[string]any{"skipped_absolute_symlinks": 0}))

	if err := w.s.Delete(t.Context(), w.subj, w.server, b.Id, false); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.ServerBackupDelete, activitytest.Server(w.server), activitytest.HasSubject("backup", b.Id), owner)

	// An undelivered attempt expires (server:backup.fail, backup_finished).
	expired := w.createBackup(t, false)
	w.p.Clock.Advance(5*time.Minute + time.Second)
	if err := w.s.SweepOperations(t.Context()); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.ServerBackupFail, activitytest.HasSubject("backup", expired.Id), system,
		activitytest.Props(map[string]any{"error_type": "urn:halvo:problem:command_expired"}))
}

func TestBackupAdminActivityRecorded(t *testing.T) {
	w := opsWorld(t, 5)
	q := w.p.Pool
	admin := activitytest.Actor(genactivity.UserActor, w.subj.UserID)

	// setup created the default target.
	activitytest.AssertOne(t, q, genactivity.AdminBackupTargetCreate, activitytest.HasSubject("backup_target", w.target), admin,
		activitytest.Props(map[string]any{"name": "disk"}))

	b := w.createBackup(t, false)
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	name, yes, no := "renamed", true, false
	if _, err := w.s.Update(t.Context(), w.subj, "", b.Id, &name, &yes, true); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.AdminBackupUpdate, activitytest.Server(w.server), activitytest.HasSubject("server", w.server),
		activitytest.HasSubject("backup", b.Id), admin, activitytest.Props(map[string]any{"changed": []string{"name", "locked"}}))
	if _, err := w.s.Update(t.Context(), w.subj, "", b.Id, nil, &no, true); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.AdminBackupUnlock, activitytest.HasSubject("backup", b.Id), admin, activitytest.Props(map[string]any{}))
	if n := activitytest.Count(t, q, genactivity.AdminBackupUpdate); n != 1 {
		t.Fatalf("%d admin:backup.update events; an unlock alone is admin:backup.unlock", n)
	}
	activitytest.AssertNotRecorded(t, q, genactivity.ServerBackupRename)
	if err := w.s.Delete(t.Context(), w.subj, "", b.Id, true); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.AdminBackupDelete, activitytest.HasSubject("server", w.server), activitytest.HasSubject("backup", b.Id), admin)
	activitytest.AssertNotRecorded(t, q, genactivity.ServerBackupDelete)

	// Force-fail after the lease is proven over: the audit event and the
	// server's failure event share one batch.
	f := w.createBackup(t, false)
	cmd := w.deliverBackup(t, f)
	if _, err := q.Exec(t.Context(), `UPDATE backups.repository_leases SET confirmed_deadline=$2 WHERE id=(SELECT lease_id FROM backups.operation_commands WHERE id=$1)`, cmd.CommandId, w.p.Clock.Now().Add(-3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ForceFail(t.Context(), w.subj, f.Id); err != nil {
		t.Fatal(err)
	}
	ff := activitytest.AssertOne(t, q, genactivity.AdminBackupForceFail, activitytest.HasSubject("server", w.server), activitytest.HasSubject("backup", f.Id), admin)
	activitytest.AssertOne(t, q, genactivity.ServerBackupFail, activitytest.HasSubject("backup", f.Id), activitytest.Batch(ff.BatchID), admin,
		activitytest.Props(map[string]any{"error_type": "urn:halvo:problem:backup_interrupted"}))

	repo := w.repository(t)
	var evidence int64
	if err := q.QueryRow(t.Context(), `INSERT INTO backups.suspicious_snapshots(repository_id,snapshot_id,time,first_seen_at) VALUES($1,$2,$3,$3) RETURNING id`, repo.ID, strings.Repeat("c", 64), w.p.Clock.Now()).Scan(&evidence); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ReviewSuspicious(t.Context(), w.subj, evidence, openapi.SuspiciousReviewAction("reviewed")); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.AdminBackupReviewSuspicious, activitytest.HasSubject("server", w.server), admin,
		activitytest.Props(map[string]any{"decision": "reviewed"}))
}

func TestBackupTargetActivityRecorded(t *testing.T) {
	w := setup(t)
	q := w.p.Pool
	admin := activitytest.Actor(genactivity.UserActor, w.subj.UserID)

	old, err := w.s.GetTarget(t.Context(), w.subj, w.target)
	if err != nil {
		t.Fatal(err)
	}
	in := backups.TargetInput{Name: "disk two", Kind: old.View.Kind, Root: old.View.Root, GatewayURL: old.View.GatewayUrl, CAPEM: &old.CA, IsDefault: true}
	if _, err := w.s.SaveTarget(t.Context(), w.subj, w.target, in); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.AdminBackupTargetUpdate, activitytest.HasSubject("backup_target", w.target), admin,
		activitytest.Props(map[string]any{"changed": []string{"name"}}))
	if _, err := w.s.SaveTarget(t.Context(), w.subj, w.target, in); err != nil {
		t.Fatal(err)
	}
	if n := activitytest.Count(t, q, genactivity.AdminBackupTargetUpdate); n != 1 {
		t.Fatalf("%d update events; an unchanged save records nothing", n)
	}

	if err := w.s.BindTarget(t.Context(), w.subj, w.node, &w.target); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.AdminNodeBackupTarget, activitytest.HasSubject("node", w.node), activitytest.HasSubject("backup_target", w.target), admin)
	if err := w.s.BindTarget(t.Context(), w.subj, w.node, nil); err != nil {
		t.Fatal(err)
	}
	if n := activitytest.Count(t, q, genactivity.AdminNodeBackupTarget, activitytest.HasSubject("node", w.node)); n != 2 {
		t.Fatalf("%d node binding events, want bind and unbind", n)
	}

	repo := w.repository(t)
	if err := w.s.RotateCredential(t.Context(), w.subj, repo.ID); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.AdminBackupTargetRotateCredential, activitytest.HasSubject("backup_target", w.target), admin)

	// The CLI's recovery init and rotate run without a subject: the system.
	system := activitytest.Actor(genactivity.SystemActor, "")
	if err := w.s.ConfigureRecovery(t.Context(), []byte(strings.Repeat("x", 32)), false); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.AdminRecoveryInit, system, activitytest.Props(map[string]any{}))
	if _, err := q.Exec(t.Context(), `UPDATE backups.recovery_rotations SET state='done',new_password=NULL`); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ConfigureRecovery(t.Context(), []byte(strings.Repeat("y", 32)), true); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.AdminRecoveryRotate, system)

	extra := t.TempDir()
	u := "https://gateway-two.example.test"
	v, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "spare", Kind: openapi.GatewayDisk, Root: &extra, GatewayURL: &u})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.DeleteTarget(t.Context(), w.subj, v.Id); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, q, genactivity.AdminBackupTargetDelete, activitytest.HasSubject("backup_target", v.Id), admin,
		activitytest.Props(map[string]any{"name": "spare"}))
}

// SPEC-0008 D14 (TASK-0072 AC-4): the backup_finished mail goes to the
// owner only when they turned on the toggle of the backup's kind for the
// server (both off by default); the activity event is recorded either way.
func TestBackupFinishedMailFollowsUserToggles(t *testing.T) {
	w := opsWorld(t, 10)
	ctx := t.Context()
	if _, err := w.p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{
		"mail.host": {Value: "192.0.2.25"}, "mail.from_address": {Value: "panel@example.test"},
	}); err != nil {
		t.Fatal(err)
	}
	path := "/api/client/servers/" + w.server + "/notification-settings"
	toggles := func(manual, scheduled bool) {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: path, Cookie: w.cookie, Body: map[string]bool{"backup_finished_manual": manual, "backup_finished_scheduled": scheduled}})
		var got openapi.NotificationSettings
		if res.Status != http.StatusOK {
			t.Fatalf("patch %d %s", res.Status, res.Body)
		}
		res.JSON(t, &got)
		if got.BackupFinishedManual != manual || got.BackupFinishedScheduled != scheduled {
			t.Fatalf("patch answered %+v", got)
		}
	}
	mails := func(backup string) int {
		t.Helper()
		var n int
		if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM mail.outbox WHERE template='backup_finished' AND recipient_user_id=$1 AND data->>'backup_name'=(SELECT name FROM backups.backups WHERE id=$2)`, w.subj.UserID, backup).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	seq := 0
	finish := func(name string, scheduled bool) string {
		t.Helper()
		b, err := w.s.Create(ctx, w.subj, w.server, backups.CreateInput{Name: name}, backups.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.backups SET scheduled=$2 WHERE id=$1`, b.Id, scheduled); err != nil {
			t.Fatal(err)
		}
		b.Scheduled = scheduled
		w.succeedBackup(t, b, w.deliverBackup(t, b), false)
		activitytest.AssertOne(t, w.p.Pool, genactivity.ServerBackupComplete, activitytest.HasSubject("backup", b.Id))
		// succeedBackup reports one fixed snapshot ID; move this one aside
		// so the next receipt is not a duplicate.
		seq++
		if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.backups SET snapshot_id=$2 WHERE id=$1`, b.Id, fmt.Sprintf("%064x", seq)); err != nil {
			t.Fatal(err)
		}
		return b.Id
	}

	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: w.cookie})
	var got openapi.NotificationSettings
	res.JSON(t, &got)
	if res.Status != http.StatusOK || got.BackupFinishedManual || got.BackupFinishedScheduled {
		t.Fatalf("default settings %d %s", res.Status, res.Body)
	}
	if n := mails(finish("default-off", false)); n != 0 {
		t.Fatalf("%d mails with the default toggles off", n)
	}
	toggles(true, false)
	if n := mails(finish("manual-on", false)); n != 1 {
		t.Fatalf("%d mails for a manual backup with the manual toggle on", n)
	}
	if n := mails(finish("scheduled-off", true)); n != 0 {
		t.Fatalf("%d mails for a scheduled backup with the scheduled toggle off", n)
	}
	toggles(false, true)
	if n := mails(finish("scheduled-on", true)); n != 1 {
		t.Fatalf("%d mails for a scheduled backup with the scheduled toggle on", n)
	}
	if n := mails(finish("manual-off", false)); n != 0 {
		t.Fatalf("%d mails for a manual backup after the manual toggle went off", n)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: w.cookie})
	res.JSON(t, &got)
	if !got.BackupFinishedScheduled || got.BackupFinishedManual {
		t.Fatalf("stored settings %s", res.Body)
	}
	// Both fields are required booleans.
	for _, body := range []any{map[string]any{"backup_finished_manual": true}, map[string]any{"backup_finished_manual": "yes", "backup_finished_scheduled": false}, map[string]any{"backup_finished_manual": true, "backup_finished_scheduled": true, "extra": 1}} {
		if res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: path, Cookie: w.cookie, Body: body}); res.Status != http.StatusBadRequest && res.Status != http.StatusUnprocessableEntity {
			t.Fatalf("invalid body %v: %d %s", body, res.Status, res.Body)
		}
	}
	// A stranger sees no server.
	stranger := w.p.CreateUser("stranger", false)
	if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: w.p.Login(stranger)}); res.Status != http.StatusNotFound {
		t.Fatalf("stranger %d %s", res.Status, res.Body)
	}
}

// Cross-review H1 (SPEC-0008 D65): a name within the API's 191 code points
// but over the property's 191 bytes never fails the change; the event
// holds the name truncated at a code point boundary. H2: force-failing an
// orphaned backup (its server deleted) records the audit event without a
// server and no server:backup.fail.
func TestBackupActivityMultibyteNamesAndOrphans(t *testing.T) {
	w := opsWorld(t, 5)
	q := w.p.Pool
	long := strings.Repeat("ä", 150) // 150 code points, 300 bytes
	b, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{Name: long}, backups.CreateOptions{})
	if err != nil {
		t.Fatalf("create with a multibyte name: %v", err)
	}
	cut := strings.Repeat("ä", 95) // 190 bytes
	activitytest.AssertOne(t, q, genactivity.ServerBackupStart, activitytest.HasSubject("backup", b.Id), activitytest.Prop("name", cut))
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	short := "short"
	if _, err := w.s.Update(t.Context(), w.subj, w.server, b.Id, &short, nil, false); err != nil {
		t.Fatalf("rename of a multibyte name: %v", err)
	}
	activitytest.AssertOne(t, q, genactivity.ServerBackupRename, activitytest.Props(map[string]any{"old_name": cut, "new_name": "short"}))
	if _, err := w.s.Update(t.Context(), w.subj, w.server, b.Id, &long, nil, false); err != nil {
		t.Fatalf("rename to a multibyte name: %v", err)
	}
	activitytest.AssertOne(t, q, genactivity.ServerBackupRename, activitytest.Props(map[string]any{"old_name": "short", "new_name": cut}))
	if err := w.s.Delete(t.Context(), w.subj, w.server, b.Id, false); err != nil {
		t.Fatalf("delete: %v", err)
	}
	activitytest.AssertOne(t, q, genactivity.ServerBackupDelete, activitytest.HasSubject("backup", b.Id))

	// H2: the server of a stuck attempt is deleted (server_id NULL, as
	// DeleteServerBackupsTx leaves it); the admin force-fails it.
	f := w.createBackup(t, false)
	cmd := w.deliverBackup(t, f)
	if _, err := q.Exec(t.Context(), `UPDATE backups.repository_leases SET confirmed_deadline=$2 WHERE id=(SELECT lease_id FROM backups.operation_commands WHERE id=$1)`, cmd.CommandId, w.p.Clock.Now().Add(-3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Exec(t.Context(), `UPDATE backups.backups SET server_id=NULL WHERE id=$1`, f.Id); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ForceFail(t.Context(), w.subj, f.Id); err != nil {
		t.Fatalf("force-fail of an orphaned backup: %v", err)
	}
	ff := activitytest.AssertOne(t, q, genactivity.AdminBackupForceFail, activitytest.HasSubject("backup", f.Id), activitytest.Server(""))
	if ff.Subject("server") != "" {
		t.Fatalf("orphan force-fail names a server: %v", ff.Subjects)
	}
	activitytest.AssertNotRecorded(t, q, genactivity.ServerBackupFail, activitytest.HasSubject("backup", f.Id))
	var state string
	if err := q.QueryRow(t.Context(), `SELECT state FROM backups.backups WHERE id=$1`, f.Id).Scan(&state); err != nil || state != "failed" {
		t.Fatalf("orphan state %q %v", state, err)
	}
}
