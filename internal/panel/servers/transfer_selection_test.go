package servers_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/proto"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// add stores a backup of the server in the repository. digit makes up its
// snapshot ID; without one the attempt failed.
func (w *repoWorld) add(server, repo, digit string) string {
	w.t.Helper()
	id := ids.New(ids.Backup)
	if digit == "" {
		w.exec(`INSERT INTO backups.backups (id, repository_id, server_id, name, state, error_code, created_at) VALUES ($1, $2, $3, 'b', 'failed', 'backup_failed', now())`, id, repo, server)
		return id
	}
	w.exec(`INSERT INTO backups.backups (id, repository_id, server_id, name, state, snapshot_id, created_at) VALUES ($1, $2, $3, 'b', 'succeeded', $4, now())`,
		id, repo, server, strings.Repeat(digit, 64))
	return id
}

// gatewayBackup stores a backup of the server on a backup server.
func (w *repoWorld) gatewayBackup() string {
	w.t.Helper()
	w.exec(`UPDATE backups.targets SET is_default=false`)
	w.exec(`INSERT INTO backups.targets (id, name, kind, root, gateway_url, is_default, created_at) VALUES ('btg_gateway', 'gateway', 'gateway_disk', '/backups', 'https://backup.example.test', true, now())`)
	var repo string
	if err := db.InTx(w.t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		r, err := w.p.App.Backups.EnsureRepositoryTx(w.t.Context(), tx, w.srv)
		repo = r.ID
		return err
	}); err != nil {
		w.t.Fatal(err)
	}
	return w.add(w.srv, repo, "9")
}

func (w *repoWorld) body(more map[string]any) map[string]any {
	b := map[string]any{"target_node_id": w.dst.NodeID, "allocations": map[string]any{"auto": autoAny()}}
	for k, v := range more {
		b[k] = v
	}
	return b
}

// beginWith starts a transfer that keeps the given backups.
func (w *repoWorld) beginWith(take ...string) string {
	w.t.Helper()
	if take == nil {
		take = []string{}
	}
	wantStatus(w.t, "start", w.start(w.srv, w.body(map[string]any{"take_backup_ids": take})), http.StatusAccepted, "")
	return w.str(`SELECT id FROM servers.transfers WHERE server_id=$1 ORDER BY created_at DESC, id DESC LIMIT 1`, w.srv)
}

// deleting are the backups marked for deletion or deleted by the transfer.
func (w *repoWorld) deleting() []string {
	w.t.Helper()
	rows, err := w.p.Pool.Query(w.t.Context(), `SELECT id FROM backups.backups WHERE deletion_reason='admin' ORDER BY id`)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

// forgetJob is the only deletion job of the queue, read as River stored it:
// a panel that restarted knows no more.
func (w *repoWorld) forgetJob() backups.JobArgs {
	w.t.Helper()
	var args backups.JobArgs
	if err := json.Unmarshal([]byte(w.str(`SELECT args::text FROM river_job WHERE kind='backups.infrastructure' AND args->>'operation'='forget_transferred'`)), &args); err != nil {
		w.t.Fatal(err)
	}
	return args
}

// wantNothingDeleted checks that no backup, event or job says otherwise.
func (w *repoWorld) wantNothingDeleted(when string) {
	w.t.Helper()
	if got := w.deleting(); len(got) != 0 {
		w.t.Fatalf("%s: %v are being deleted", when, got)
	}
	if n := w.n(`SELECT count(*) FROM river_job WHERE args->>'operation'='forget_transferred'`); n != 0 {
		w.t.Fatalf("%s: a deletion is queued", when)
	}
	activitytest.AssertNotRecorded(w.t, w.p.Pool, genactivity.ServerBackupDelete)
}

func (w *repoWorld) wantSnooze(args backups.JobArgs) {
	w.t.Helper()
	var snooze *river.JobSnoozeError
	if err := w.p.App.Backups.Work(w.t.Context(), args); !errors.As(err, &snooze) {
		w.t.Fatalf("%s: %v, want a snooze", args.Operation, err)
	}
}

func (w *repoWorld) open(name string, payload []byte) *daemonv1.Command {
	w.t.Helper()
	plain, err := keys.Open(w.p.App.Backups.Master, name, payload)
	if err != nil {
		w.t.Fatal(err)
	}
	var cmd daemonv1.Command
	if err := proto.Unmarshal(plain.RevealBytes(), &cmd); err != nil {
		w.t.Fatal(err)
	}
	return &cmd
}

// sent is the open management command and the node it goes to.
func (w *repoWorld) sent() (node string, cmd *daemonv1.Command) {
	w.t.Helper()
	var id string
	var payload []byte
	if err := w.p.Pool.QueryRow(w.t.Context(), `SELECT command_id, node_id, payload FROM backups.management_commands WHERE state='pending'`).Scan(&id, &node, &payload); err != nil {
		w.t.Fatal(err)
	}
	return node, w.open("management/"+id, payload)
}

func (w *repoWorld) reload(id string) openapi.Transfer {
	w.t.Helper()
	var out openapi.Transfer
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + w.srv + "/transfer", Cookie: w.admin})
	wantStatus(w.t, "get", res, http.StatusOK, "")
	res.JSON(w.t, &out)
	if out.Id != id {
		w.t.Fatalf("transfer %s", out.Id)
	}
	return out
}

func sorted(list ...string) []string {
	slices.Sort(list)
	return list
}

// The server arrives with exactly the selected backups. The whole repository
// travels; the others are deleted on the target after the commit, each by its
// known snapshot ID, and a selected one can be restored there.
//
// Task: TASK-0552 AC-01
// AC: SPEC-0011 AC-09
func TestTransferWithASelection(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	kept, locked := w.backup, w.add(w.srv, w.repo, "1")
	w.exec(`UPDATE backups.backups SET locked=true WHERE id=$1`, locked)
	drop := sorted(w.add(w.srv, w.repo, "2"), w.add(w.srv, w.repo, "3"))
	failed := w.add(w.srv, w.repo, "")
	gateway := w.gatewayBackup()

	id := w.beginWith(kept, locked)
	if got := w.reload(id); !got.TakeNodeLocalRepository || got.TakeBackupIds == nil || !slices.Equal(*got.TakeBackupIds, []string{kept, locked}) {
		t.Fatalf("transfer %+v", got)
	}
	// A backup that ends between the start and the commit was not known to
	// whoever made the selection.
	late := w.add(w.srv, w.repo, "4")
	w.toVerified(id)
	w.advance(id)
	w.wantNothingDeleted("before the target confirmed the commit")
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
	w.advance(id)
	w.wantState("the commit", id, servers.TransferCommitted)
	if got := w.deleting(); !slices.Equal(got, drop) {
		t.Fatalf("deleting %v, want %v", got, drop)
	}
	for _, b := range drop {
		activitytest.AssertOne(t, w.p.Pool, genactivity.ServerBackupDelete, activitytest.Server(w.srv), activitytest.HasSubject("backup", b), activitytest.Prop("reason", "transfer"))
	}
	if n := activitytest.Count(t, w.p.Pool, genactivity.ServerBackupDelete); n != len(drop) {
		t.Fatalf("%d deletions recorded", n)
	}

	job := w.forgetJob()
	w.wantSnooze(job)
	node, cmd := w.sent()
	if want := []string{strings.Repeat("2", 64), strings.Repeat("3", 64)}; node != w.dst.NodeID || !slices.Equal(sorted(cmd.GetForgetSnapshots().GetSnapshotIds()...), want) {
		t.Fatalf("%s gets %v", node, cmd.GetForgetSnapshots().GetSnapshotIds())
	}
	// S-04: only the node the repository is on answers for it.
	w.result(w.src, cmd.GetCommandId(), "", nil)
	w.wantSnooze(job)
	w.result(w.dst, cmd.GetCommandId(), "", nil)
	if err := w.p.App.Backups.Work(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{kept, locked, failed, late, gateway} {
		if n := w.n(`SELECT count(*) FROM backups.backups WHERE id=$1 AND deleted_at IS NULL AND deletion_state IS NULL`, b); n != 1 {
			t.Errorf("backup %s is gone", b)
		}
	}
	if n := w.n(`SELECT count(*) FROM backups.backups WHERE id=ANY($1) AND deleted_at IS NOT NULL AND deletion_state IS NULL`, drop); n != len(drop) {
		t.Fatalf("%d deleted", n)
	}
	if n := w.n(`SELECT count(*) FROM river_job WHERE args->>'operation'='prune' AND args->>'repository_id'=$1`, w.repo); n != 1 {
		t.Fatalf("%d prunes queued", n)
	}
	// A repeated run finds nothing to do.
	if err := w.p.App.Backups.Work(t.Context(), job); err != nil {
		t.Fatal(err)
	}

	s := w.p.App.Backups
	w.exec(`UPDATE backups.repositories SET credential_ready=true`) // the probe of the backup server (D25)
	if _, err := s.Restore(t.Context(), w.subject(), w.srv, kept, "replace", true); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE servers.servers SET runtime_state='offline'`) // the target's report
	op := w.str(`SELECT id FROM backups.operation_commands`)
	_ = s.DeliverOperation(t.Context(), op) // measures the snapshot first
	node, cmd = w.sent()
	if node != w.dst.NodeID {
		t.Fatalf("the measurement goes to %s", node)
	}
	w.result(w.dst, cmd.GetCommandId(), "", func(r *daemonv1.CommandResult) {
		r.Management = &daemonv1.ManagementOutcome{RestoreSizeBytes: 10, RestoreFileCount: 1}
	})
	_ = s.DeliverOperation(t.Context(), op) // the command waits for its node
	var payload []byte
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT payload, node_id FROM backups.operation_commands WHERE id=$1`, op).Scan(&payload, &node); err != nil {
		t.Fatal(err)
	}
	if got := w.open("operation/"+op, payload).GetRestoreBackup(); node != w.dst.NodeID || got.GetSnapshotId() != strings.Repeat("b", 64) {
		t.Fatalf("restore on %s of %s", node, got.GetSnapshotId())
	}
}

// Everything but a backup of this server in its current node-local repository
// is the same 422, whether it exists or not.
//
// Task: TASK-0552 AC-01
// AC: SPEC-0011 AC-09
func TestTransferSelectionRefusals(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	w.other = w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25566))
	foreign := w.add(w.other, w.repo, "5")
	deleted := w.add(w.srv, w.repo, "6")
	w.exec(`UPDATE backups.backups SET deleted_at=now() WHERE id=$1`, deleted)
	var same string
	for name, id := range map[string]string{
		"unknown": ids.New(ids.Backup), "of another server": foreign, "on a backup server": w.gatewayBackup(),
		"deleted": deleted, "being deleted": w.jobs["forget"].CommandID,
	} {
		res := w.start(w.srv, w.body(map[string]any{"take_backup_ids": []string{w.backup, id}}))
		wantStatus(t, name, res, http.StatusUnprocessableEntity, "validation_failed")
		var p struct {
			Detail string            `json:"detail"`
			Errors []json.RawMessage `json:"errors"`
		}
		res.JSON(t, &p)
		got := p.Detail
		for _, e := range p.Errors {
			got += " " + string(e)
		}
		if len(p.Errors) != 1 || !strings.Contains(got, `"/take_backup_ids/1"`) {
			t.Errorf("%s: %s", name, res.Body)
		}
		if same == "" {
			same = got
		}
		if got != same {
			t.Errorf("%s: %s, another ID: %s", name, got, same)
		}
	}
	many := make([]string, servers.MaxSelectedBackups+1)
	for i := range many {
		many[i] = ids.New(ids.Backup)
	}
	for name, more := range map[string]map[string]any{
		"without the repository": {"take_backup_ids": []string{w.backup}, "take_node_local_repository": false},
		"no list":                {"take_backup_ids": w.backup},
		"null":                   {"take_backup_ids": nil},
		"no backup ID":           {"take_backup_ids": []string{w.srv}},
		"twice":                  {"take_backup_ids": []string{w.backup, w.backup}},
		"too many":               {"take_backup_ids": many},
	} {
		wantStatus(t, name, w.start(w.srv, w.body(more)), http.StatusUnprocessableEntity, "validation_failed")
	}
	w.exec(`UPDATE backups.backups SET locked=true WHERE id=$1`, w.backup)
	wantStatus(t, "a locked backup stays behind", w.start(w.srv, w.body(map[string]any{"take_backup_ids": []string{}})), http.StatusConflict, "backup_locked")
	if n := w.n(`SELECT count(*) FROM servers.transfers`); n != 0 {
		t.Fatalf("%d transfers", n)
	}
	w.wantNothingDeleted("refused")
}

// In doubt a backup is kept: one that was locked, that is being restored or
// that a new server is made from when the transfer commits. One that somebody
// deleted in between is not deleted a second time. The log names the kept ones.
//
// Task: TASK-0552 AC-01
func TestTransferKeepsBackupsInUse(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	w.other = w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25566))
	locked, restoring, source, gone, drop := w.add(w.srv, w.repo, "1"), w.add(w.srv, w.repo, "2"), w.add(w.srv, w.repo, "3"), w.add(w.srv, w.repo, "4"), w.add(w.srv, w.repo, "5")
	third := w.server(w.src.NodeID, "")
	id := w.beginWith(w.backup)
	w.exec(`UPDATE backups.backups SET locked=true WHERE id=$1`, locked)
	if _, err := w.p.App.Backups.Restore(t.Context(), w.subject(), w.other, restoring, "replace", true); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE servers.servers SET from_backup_id=$2, provisioning='pending' WHERE id=$1`, third, source)
	w.exec(`UPDATE backups.backups SET deletion_state='pending', deletion_reason='user' WHERE id=$1`, gone)
	w.commit(id)
	var line struct {
		TransferID string   `json:"transfer_id"`
		BackupIDs  []string `json:"backup_ids"`
	}
	said := 0
	for text := range strings.Lines(w.p.Logs.String()) {
		if strings.Contains(text, "Transfer kept backups that were not selected") {
			said++
			if err := json.Unmarshal([]byte(text), &line); err != nil {
				t.Fatal(err)
			}
		}
	}
	if said != 1 || line.TransferID != id || !slices.Equal(line.BackupIDs, sorted(locked, restoring, source)) {
		t.Errorf("said %d times: %+v, want the three kept backups of %s", said, line, id)
	}
	if got := w.deleting(); !slices.Equal(got, []string{drop}) {
		t.Fatalf("deleting %v, want %s", got, drop)
	}
	if got := w.forgetJob().BackupIDs; !slices.Equal(got, []string{drop}) {
		t.Fatalf("the job deletes %v", got)
	}
}

// A transfer that did not take place deletes nothing.
//
// Task: TASK-0552 AC-01
// AC: SPEC-0011 AC-09
func TestTransferWithoutAMoveDeletesNothing(t *testing.T) {
	t.Parallel()
	for name, end := range unfinished {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newRepoWorld(t)
			id := w.beginWith()
			want := end(w, id)
			w.advance(id)
			w.wantState("the end", id, want)
			w.wantNothingDeleted(name)
		})
	}
}

// The commit, the marks and the job are one transaction. A panel that stops
// before its end has deleted nothing and does all of it later.
//
// Task: TASK-0552 AC-01
func TestTransferSelectionIsAtomic(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	id := w.beginWith()
	w.toVerified(id)
	w.advance(id)
	w.exec(`CREATE FUNCTION public.stop_panel() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF NEW.args->>'operation'='forget_transferred' THEN RAISE EXCEPTION 'stopped'; END IF; RETURN NEW; END $$`)
	w.exec(`CREATE TRIGGER stop_panel BEFORE INSERT ON river_job FOR EACH ROW EXECUTE FUNCTION public.stop_panel()`)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
	if err := w.p.App.Servers.Advance(t.Context(), id); err == nil {
		t.Fatal("the commit survived the lost job")
	}
	w.wantState("stopped", id, servers.TransferCommitting)
	w.wantNothingDeleted("stopped")
	w.exec(`DROP TRIGGER stop_panel ON river_job`)
	w.advance(id)
	w.wantState("again", id, servers.TransferCommitted)
	if got := w.deleting(); !slices.Equal(got, []string{w.backup}) || !slices.Equal(w.forgetJob().BackupIDs, got) {
		t.Fatalf("deleting %v", got)
	}
}

// A target that cannot forget leaves the backups visible as not deleted yet,
// and the job goes on later. During the next transfer it waits like all
// maintenance (TASK-0647) and then runs on the new node.
//
// Task: TASK-0552 AC-01
// AC: SPEC-0011 AC-09
func TestForgetOfUnselectedBackupsRetries(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	w.commit(w.beginWith())
	job := w.forgetJob()
	state := func() string {
		return w.str(`SELECT coalesce(deletion_state,'')||' '||(deleted_at IS NOT NULL)::text FROM backups.backups WHERE id=$1`, w.backup)
	}
	for range 3 {
		w.wantSnooze(job)
		_, cmd := w.sent()
		w.result(w.dst, cmd.GetCommandId(), "backup_failed", nil)
		w.p.Clock.Advance(time.Minute)
	}
	var snooze *river.JobSnoozeError
	if err := w.p.App.Backups.Work(t.Context(), job); err == nil || errors.As(err, &snooze) {
		t.Fatalf("a node that keeps refusing: %v", err)
	}
	if got := state(); got != "failed false" {
		t.Fatalf("backup %s", got)
	}
	w.p.Clock.Advance(time.Hour)
	w.src.MustHello(t)
	w.dst.MustHello(t)

	// Back to the source while the deletion is open. An ID of an open
	// deletion is no selection.
	w.src, w.dst = w.dst, w.src
	w.exec(`UPDATE servers.transfers SET state='done', finished_at=now()`)
	w.exec(`DELETE FROM servers.transfer_cleanups`)
	next := w.begin2()
	w.wantSnooze(job)
	if n := w.n(`SELECT count(*) FROM backups.management_commands WHERE state='pending'`); n != 0 {
		t.Fatal("a deletion was sent during a transfer")
	}
	w.commit(next)
	w.wantSnooze(job)
	node, cmd := w.sent()
	if node != w.dst.NodeID {
		t.Fatalf("the deletion runs on %s", node)
	}
	w.result(w.dst, cmd.GetCommandId(), "", nil)
	if err := w.p.App.Backups.Work(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != " true" {
		t.Fatalf("backup %s", got)
	}
}

// begin2 starts another transfer of the server without a selection.
func (w *repoWorld) begin2() string {
	w.t.Helper()
	wantStatus(w.t, "next start", w.start(w.srv, w.body(map[string]any{"take_node_local_repository": true})), http.StatusAccepted, "")
	return w.str(`SELECT id FROM servers.transfers WHERE server_id=$1 AND state='pending'`, w.srv)
}

// One command forgets at most 500 snapshots: a larger one could not be read
// back from its envelope.
//
// Task: TASK-0552 AC-01
func TestForgetOfManyUnselectedBackups(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	many := make([]string, 1000)
	for i := range many {
		many[i] = ids.New(ids.Backup)
	}
	w.exec(`INSERT INTO backups.backups (id, repository_id, server_id, name, state, snapshot_id, created_at)
 SELECT id, $1, $2, 'b', 'succeeded', lpad(i::text, 64, '0'), now() FROM unnest($3::text[]) WITH ORDINALITY AS l(id, i)`, w.repo, w.srv, many)
	w.commit(w.beginWith())
	job := w.forgetJob()
	for _, want := range []int{500, 500, 1} {
		w.wantSnooze(job)
		_, cmd := w.sent()
		if got := len(cmd.GetForgetSnapshots().GetSnapshotIds()); got != want {
			t.Fatalf("%d snapshots, want %d", got, want)
		}
		w.result(w.dst, cmd.GetCommandId(), "", nil)
	}
	if err := w.p.App.Backups.Work(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if n := w.n(`SELECT count(*) FROM backups.backups WHERE deletion_reason='admin' AND deleted_at IS NOT NULL`); n != 1001 {
		t.Fatalf("%d deleted", n)
	}
}

// Without a selection nothing changes: single or in a batch, which knows no
// selection.
//
// Task: TASK-0552 AC-01
// AC: SPEC-0011 AC-09
func TestTransferWithoutASelection(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	batch := map[string]any{"server_ids": []string{w.srv}, "target_node_id": w.dst.NodeID, "allocation_strategy": map[string]any{"auto": autoAny()}, "take_node_local_repository": true}
	create := func() paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/transfers/batch", Cookie: w.admin, Body: batch})
	}
	batch["take_backup_ids"] = []string{w.backup}
	wantStatus(t, "a batch with a selection", create(), http.StatusUnprocessableEntity, "validation_failed")
	delete(batch, "take_backup_ids")
	wantStatus(t, "batch", create(), http.StatusAccepted, "")
	id := w.str(`SELECT id FROM servers.transfers`)
	if w.str(`SELECT prepare_command_id FROM servers.transfers`) == "" {
		w.advance(id)
	}
	w.commit(id)
	w.wantNothingDeleted("without a selection")
	if got := w.reload(id); got.TakeBackupIds != nil || !got.TakeNodeLocalRepository {
		t.Fatalf("transfer %+v", got)
	}
}

// An empty selection is one: it keeps no backup. A server without a
// repository has none to delete.
//
// Task: TASK-0552 AC-01
func TestTransferWithAnEmptySelection(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	w.exec(`DELETE FROM backups.backups`)
	w.exec(`DELETE FROM backups.suspicious_snapshots`)
	w.exec(`DELETE FROM backups.recovery_rotations`)
	w.exec(`DELETE FROM backups.repositories`)
	id := w.beginWith()
	if got := w.reload(id); got.TakeBackupIds == nil || len(*got.TakeBackupIds) != 0 || got.TakeNodeLocalRepository {
		t.Fatalf("transfer %+v", got)
	}
	w.commit(id)
	w.wantNothingDeleted("no repository")
}

// The selection is part of the request an Idempotency-Key stands for.
//
// Task: TASK-0552 AC-01
func TestTransferSelectionIdempotency(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	post := func(take ...string) paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer", Cookie: w.admin,
			Headers: map[string]string{"Idempotency-Key": "transfer-with-a-selection"}, Body: w.body(map[string]any{"take_backup_ids": append([]string{}, take...)})})
	}
	first := post(w.backup)
	wantStatus(t, "start", first, http.StatusAccepted, "")
	if again := post(w.backup); again.Status != http.StatusAccepted || string(again.Body) != string(first.Body) {
		t.Fatalf("replay: %d %s", again.Status, again.Body)
	}
	if other := post(); other.Status == http.StatusAccepted {
		t.Fatalf("another selection replays: %s", other.Body)
	}
}
