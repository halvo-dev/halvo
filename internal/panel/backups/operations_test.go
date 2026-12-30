package backups_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

func opsWorld(t *testing.T, limit int) *world {
	t.Helper()
	w := setup(t)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning='ready',install_state='skipped',runtime_state='offline',backup_limit=$2 WHERE id=$1`, w.server, limit); err != nil {
		t.Fatal(err)
	}
	// Operation fixtures must not inherit five percent of the host volume.
	// Reserve enforcement has dedicated tests with explicit bounds.
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.targets SET min_free_bytes=0 WHERE id=$1`, w.target); err != nil {
		t.Fatal(err)
	}
	w.s.ThrottleLimit = 100
	w.s.Runner = &operationRunner{runner: w.runner}
	return w
}

type operationSender struct {
	cmd   *daemonv1.Command
	node  string
	epoch int64
}
type operationRunner struct{ *runner }

func (*operationRunner) RestoreSize(context.Context, backups.Repo, string) (int64, error) {
	return 12345, nil
}

type failingForgetRunner struct {
	*runner
	fail bool
}

func (r *failingForgetRunner) Forget(context.Context, backups.Repo, []string) error {
	if r.fail {
		return errors.New("forget failed")
	}
	return nil
}
func (s *operationSender) SendEpoch(_ context.Context, node string, epoch int64, cmd *daemonv1.Command) error {
	s.cmd = proto.Clone(cmd).(*daemonv1.Command)
	s.node = node
	s.epoch = epoch
	return nil
}

func (w *world) createBackup(t *testing.T, rotate bool) openapi.Backup {
	t.Helper()
	b, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{Rotate: rotate})
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func (w *world) deliverBackup(t *testing.T, b openapi.Backup) *daemonv1.Command {
	t.Helper()
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.repositories SET state='ready',credential_ready=true WHERE server_id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM backups.operation_commands WHERE operation_id=$1 ORDER BY created_at DESC,id DESC LIMIT 1`, b.Id).Scan(&id); err != nil {
		t.Fatal(err)
	}
	sender := &operationSender{}
	w.s.Sender = sender
	_ = w.s.DeliverOperation(t.Context(), id)
	if sender.cmd == nil {
		t.Fatal("command was not delivered")
	}
	if sender.node != w.node || sender.epoch != 1 {
		t.Fatal("wrong node/epoch")
	}
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, paneltest.Accepted(id, w.p.Clock.Now().Add(time.Duration(sender.cmd.GetBackupServer().GetLease().GetDurationSeconds())*time.Second))); err != nil {
		t.Fatal(err)
	}
	return sender.cmd
}
func (w *world) succeedBackup(t *testing.T, b openapi.Backup, cmd *daemonv1.Command, incomplete bool) {
	t.Helper()
	snapshot := strings.Repeat("a", 64)
	exit := int32(0)
	if incomplete {
		exit = 3
	}
	result := paneltest.ResultMsg(cmd.CommandId, "")
	result.CompletedAt = timestamppb.New(w.p.Clock.Now())
	result.Backup = &daemonv1.BackupOutcome{SnapshotId: snapshot, BytesAdded: 10, TotalBytes: 100, Files: 2, Receipt: &daemonv1.BackupReceipt{AttemptId: cmd.GetBackupServer().AttemptId, SnapshotId: snapshot, ExitCode: exit, UnreadableFiles: 1, Summary: []byte(fmt.Sprintf(`{"message_type":"summary","snapshot_id":%q}`, snapshot))}}
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}); err != nil {
		t.Fatal(err)
	}
	got, err := w.s.Get(t.Context(), w.subj, w.server, b.Id)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "succeeded" || got.Incomplete != incomplete || got.Attempts != b.Attempts {
		t.Fatalf("wrong backup state %+v", got)
	}
}

// AC: SPEC-0006 AC-58
func TestBackupCountingMatrix(t *testing.T) {
	w := opsWorld(t, 1)
	w.s.ThrottleLimit = 1000
	repo := w.repository(t)
	for _, state := range []string{"pending", "running", "uncertain", "succeeded", "failed"} {
		for _, deletion := range []string{"", "cancel_requested", "pending", "failed"} {
			for _, tombstone := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/%t", state, deletion, tombstone), func(t *testing.T) {
					if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET deleted_at=$2 WHERE server_id=$1`, w.server, w.p.Clock.Now()); err != nil {
						t.Fatal(err)
					}
					id := ids.New(ids.Backup)
					var deleted *time.Time
					if tombstone {
						now := w.p.Clock.Now()
						deleted = &now
					}
					if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO backups.backups(id,repository_id,server_id,name,state,deletion_state,created_at,deleted_at) VALUES($1,$2,$3,'counting',$4,nullif($5,''),$6,$7)`, id, repo.ID, w.server, state, deletion, w.p.Clock.Now(), deleted); err != nil {
						t.Fatal(err)
					}
					want := state != "failed" && !tombstone
					_, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{})
					if want && problem.CodeOf(err) != apierrors.BackupLimitReached {
						t.Fatalf("counted row admitted backup: %v", err)
					}
					if !want && err != nil {
						t.Fatalf("uncounted row blocked backup: %v", err)
					}
				})
			}
		}
	}
}

// AC: SPEC-0006 AC-21
func TestBackupLimitConcurrencyThrottleAndValidation(t *testing.T) {
	w := opsWorld(t, 1)
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Go(func() {
			_, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	success := 0
	for err := range errs {
		if err == nil {
			success++
		} else if problem.CodeOf(err) != apierrors.BackupLimitReached {
			t.Fatal(err)
		}
	}
	if success != 1 {
		t.Fatalf("concurrent successes=%d", success)
	}
	b := mustList(t, w)[0]
	if err := w.s.Delete(t.Context(), w.subj, w.server, b.Id, false); problem.CodeOf(err) != apierrors.BackupBusy {
		t.Fatalf("active deletion=%v", err)
	}
	if err := w.s.ForceFail(t.Context(), w.subj, b.Id); problem.CodeOf(err) != apierrors.BackupBusy {
		t.Fatalf("force fail without proof=%v", err)
	}
	if err := w.s.FeatureLimits(t.Context(), w.subj, w.server, 5); err != nil {
		t.Fatal(err)
	}
	w.s.ThrottleLimit = 1
	_, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{})
	if problem.CodeOf(err) != apierrors.RateLimited {
		t.Fatalf("throttle=%v", err)
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.server + "/backups", Cookie: w.cookie, Body: map[string]any{}})
	if res.Status != 429 || res.Header.Get("Retry-After") != "600" {
		t.Fatalf("throttle HTTP=%d %s", res.Status, res.Body)
	}
	for _, in := range []backups.CreateInput{{Name: strings.Repeat("ü", 192)}, {Ignored: make([]string, 1001)}, {Ignored: []string{strings.Repeat("x", 513)}}} {
		if _, err := w.s.Create(t.Context(), w.subj, w.server, in, backups.CreateOptions{}); problem.CodeOf(err) != apierrors.ValidationFailed {
			t.Fatalf("invalid input=%v", err)
		}
	}
}
func mustList(t *testing.T, w *world) []openapi.Backup {
	t.Helper()
	var out []openapi.Backup
	if err := w.s.List(t.Context(), w.subj, w.server, func(b openapi.Backup) error {
		out = append(out, b)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// A malformed ID costs its progress sample, never the stream.
// Task: TASK-0661 AC-01
func TestBackupProgressWithAMalformedIDAlone(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	send := func(permille uint32, edit func(*daemonv1.BackupProgress)) {
		t.Helper()
		p := &daemonv1.BackupProgress{ServerId: w.server, OperationId: b.Id, AttemptId: cmd.GetBackupServer().AttemptId, Kind: daemonv1.ProgressKind_PROGRESS_KIND_BACKUP,
			BytesDone: uint64(permille), BytesTotal: 1000, Permille: permille, Epoch: 1}
		edit(p)
		if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_BackupProgress{BackupProgress: p}}); err != nil {
			t.Fatalf("%v\n%s", err, w.p.Logs.String())
		}
	}
	want := func(permille int) {
		t.Helper()
		if got, err := w.s.Get(t.Context(), w.subj, w.server, b.Id); err != nil || got.Progress == nil || got.Progress.Permille != permille {
			t.Fatalf("progress %+v %v, want %d", got.Progress, err, permille)
		}
	}
	good := func(*daemonv1.BackupProgress) {}
	send(100, good)
	for _, edit := range []func(*daemonv1.BackupProgress){
		func(p *daemonv1.BackupProgress) { p.OperationId = "raw-value\x00" },
		func(p *daemonv1.BackupProgress) { p.ServerId = "raw-value\x00" },
		func(p *daemonv1.BackupProgress) { p.AttemptId = "raw-value\x00" },
		func(p *daemonv1.BackupProgress) {
			p.Kind, p.OperationId, p.AttemptId = daemonv1.ProgressKind_PROGRESS_KIND_RESTORE, "raw-value\x00", "raw-value\x00"
		},
	} {
		send(900, edit)
		want(100)
	}
	send(200, good)
	want(200)
	if logs := w.p.Logs.String(); strings.Contains(logs, "raw-value") || strings.Count(logs, "malformed values of a node message discarded (summary)") != 1 {
		t.Errorf("want one summary without the value:\n%s", logs)
	}
}

// AC: SPEC-0006 AC-20
// AC: SPEC-0006 AC-22
// AC: SPEC-0006 AC-27
func TestBackupReceiptProgressAndNodeBinding(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	progress := &daemonv1.BackupProgress{ServerId: w.server, OperationId: b.Id, AttemptId: cmd.GetBackupServer().AttemptId, Kind: daemonv1.ProgressKind_PROGRESS_KIND_BACKUP, BytesDone: 25, BytesTotal: 100, Permille: 250, Epoch: 1}
	send := func(p *daemonv1.BackupProgress) {
		t.Helper()
		if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_BackupProgress{BackupProgress: p}}); err != nil {
			t.Fatal(err)
		}
	}
	send(progress)
	got, err := w.s.Get(t.Context(), w.subj, w.server, b.Id)
	if err != nil || got.Progress == nil || got.Progress.Permille != 250 {
		t.Fatalf("missing persisted progress %v %+v", err, got.Progress)
	}
	wrong := proto.Clone(progress).(*daemonv1.BackupProgress)
	wrong.AttemptId = ids.New(ids.BackupAttempt)
	wrong.Permille = 900
	send(wrong)
	wrong = proto.Clone(progress).(*daemonv1.BackupProgress)
	wrong.Epoch = 2
	wrong.Permille = 900
	send(wrong)
	got, _ = w.s.Get(t.Context(), w.subj, w.server, b.Id)
	if got.Progress.Permille != 250 {
		t.Fatal("stale sample applied")
	}
	// An unreceipted terminal report must never become success, and its
	// durable rejection must not poison the node's result replay.
	invalid := w.createBackup(t, false)
	invalidCommand := w.deliverBackup(t, invalid)
	result := paneltest.ResultMsg(invalidCommand.CommandId, "")
	result.Backup = &daemonv1.BackupOutcome{SnapshotId: strings.Repeat("b", 64)}
	err = db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		_, err := w.s.ApplyOperationResultTx(t.Context(), tx, w.node, 1, result)
		return err
	})
	if err != nil {
		t.Fatalf("unreceipted terminal result=%v", err)
	}
	rejected, err := w.s.Get(t.Context(), w.subj, w.server, invalid.Id)
	if err != nil || rejected.State != "failed" || rejected.SnapshotId != nil {
		t.Fatalf("unreceipted report became successful: %+v %v", rejected, err)
	}
	other := w.p.EnrollNode("foreign")
	other.MustHello(t)
	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		found, err := w.s.ApplyOperationResultTx(t.Context(), tx, other.NodeID, 1, result)
		if found {
			t.Error("foreign node accepted")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w.succeedBackup(t, b, cmd, true)
	send(progress)
	got, _ = w.s.Get(t.Context(), w.subj, w.server, b.Id)
	if got.Progress != nil {
		t.Fatal("terminal progress applied")
	}
	description, err := w.s.Description(t.Context(), w.subj, b.Id)
	if err != nil || description.Format != "halvo.server-description/v1" {
		t.Fatalf("description=%v", err)
	}
	if strings.Contains(w.p.Logs.String(), cmd.GetBackupServer().Repository.Password) {
		t.Fatal("secret in logs")
	}
}

// AC: SPEC-0006 AC-22
func TestBackupUncertainFencedRetryAndLostReceipt(t *testing.T) {
	w := opsWorld(t, 2)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	// Explicitly expired execution with an unexpired confirmed lease models a
	// lost command result; a repository lookup must not change this projection.
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.operation_commands SET execution_deadline=$2 WHERE id=$1`, cmd.CommandId, w.p.Clock.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := w.s.SweepOperations(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := w.s.Get(t.Context(), w.subj, w.server, b.Id)
	if got.State != "uncertain" {
		t.Fatalf("lost receipt=%s", got.State)
	}
	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		if err := w.s.FenceAttemptTx(t.Context(), tx, w.node, 1, cmd.GetCommandId(), cmd.GetBackupServer().AttemptId); err != nil {
			return err
		}
		return w.s.ReconcileFencedTx(t.Context(), tx, w.node, 1, cmd.GetBackupServer().AttemptId)
	}); err != nil {
		t.Fatal(err)
	}
	got, _ = w.s.Get(t.Context(), w.subj, w.server, b.Id)
	if got.State != "pending" || got.Attempts != 2 {
		t.Fatalf("retry state=%+v", got)
	}
	cmd2 := w.deliverBackup(t, got)
	if cmd2.GetBackupServer().AttemptId == cmd.GetBackupServer().AttemptId {
		t.Fatal("attempt ID reused")
	}
	// The predecessor's late snapshot remains suspicious, never success.
	w.runner.mu.Lock()
	w.runner.snapshots[strings.Repeat("c", 64)] = backups.Snapshot{ID: strings.Repeat("c", 64), Time: w.p.Clock.Now(), Tags: []string{"halvo:attempt=" + cmd.GetBackupServer().AttemptId}}
	w.runner.mu.Unlock()
	if err := w.s.ScanSnapshots(t.Context(), cmd.GetBackupServer().Repository.RepositoryId); err != nil {
		t.Fatal(err)
	}
	got, _ = w.s.Get(t.Context(), w.subj, w.server, b.Id)
	if got.State != "running" {
		t.Fatalf("snapshot settled backup=%s", got.State)
	}
	w.succeedBackup(t, got, cmd2, false)
}

// AC: SPEC-0006 AC-23
// AC: SPEC-0006 AC-58
func TestBackupRotationWaitsForForgetAndKeepsTombstoneThrottle(t *testing.T) {
	w := opsWorld(t, 1)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	w.succeedBackup(t, b, cmd, false)
	next := w.createBackup(t, true)
	if _, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{Rotate: true}); problem.CodeOf(err) != apierrors.BackupLimitReached {
		t.Fatalf("second victim allowed=%v", err)
	}
	var count int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM backups.backups WHERE server_id=$1 AND deleted_at IS NULL AND state<>'failed'`, w.server).Scan(&count); err != nil || count != 2 {
		t.Fatalf("rotation count=%d %v", count, err)
	}
	failing := &failingForgetRunner{runner: w.runner, fail: true}
	w.s.Runner = failing
	_ = next
	if err := w.s.ForgetBackup(t.Context(), b.Id); err == nil {
		t.Fatal("forget failure not retained")
	}
	if _, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{Rotate: true}); problem.CodeOf(err) != apierrors.BackupLimitReached {
		t.Fatalf("failed forget released slot=%v", err)
	}
	failing.fail = false
	if err := w.s.ForgetBackup(t.Context(), b.Id); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ForgetBackup(t.Context(), b.Id); err != nil {
		t.Fatal("idempotent forget", err)
	}
	w.s.ThrottleLimit = 2
	if _, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{}); problem.CodeOf(err) != apierrors.RateLimited {
		t.Fatalf("tombstone not throttled=%v", err)
	}
}

// AC: SPEC-0006 AC-24
// AC: SPEC-0006 AC-59
func TestBackupDownloadLatePrepareAndRestoreFence(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	w.succeedBackup(t, b, cmd, false)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.server + "/backups/" + b.Id + "/download", Cookie: w.cookie})
	if res.Status != 202 {
		t.Fatalf("download %d %s", res.Status, res.Body)
	}
	var grant openapi.BackupDownloadGrant
	res.JSON(t, &grant)
	if grant.State != "preparing" || grant.Token != nil || grant.Url != nil {
		t.Fatal("preparing token leaked")
	}
	var prepare string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM backups.operation_commands WHERE operation_id=$1`, grant.DownloadId).Scan(&prepare); err != nil {
		t.Fatal(err)
	}
	sender := &operationSender{}
	w.s.Sender = sender
	_ = w.s.DeliverOperation(t.Context(), prepare)
	if sender.cmd == nil {
		t.Fatal("no prepare command")
	}
	p := sender.cmd.GetPrepareBackupDownload()
	if p.TokenJti == grant.DownloadId || p.ExpiresAt.AsTime() != grant.ExpiresAt {
		t.Fatal("jti/expiry contract")
	}
	w.p.Clock.Advance(9*time.Minute + 45*time.Second)
	ready := paneltest.Result(prepare, "")
	ready.GetCommandResult().CompletedAt = timestamppb.New(w.p.Clock.Now())
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, ready); err != nil {
		t.Fatal(err)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + w.server + "/backups/" + b.Id + "/downloads/" + grant.DownloadId, Cookie: w.cookie})
	if res.Status != 200 {
		t.Fatalf("grant status=%d %s", res.Status, res.Body)
	}
	res.JSON(t, &grant)
	if grant.State != "expired" || grant.Token != nil {
		t.Fatal("late grant became ready")
	}
	restore, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", false)
	if err != nil {
		t.Fatal(err)
	}
	if restore.State != "pending" {
		t.Fatal("restore not pending")
	}
	if err := w.s.Delete(t.Context(), w.subj, w.server, b.Id, false); problem.CodeOf(err) != apierrors.ServerRestoring {
		t.Fatalf("restored backup deleted=%v", err)
	}
	if _, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{}); problem.CodeOf(err) != apierrors.ServerRestoring {
		t.Fatalf("backup during restore=%v", err)
	}
	write := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.server + "/files-token", Cookie: w.cookie, Body: map[string]string{"access": "write"}})
	if write.Status != 409 || write.Code() != "server_restoring" {
		t.Fatalf("write token=%d %s", write.Status, write.Body)
	}
	server := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + w.server, Cookie: w.cookie})
	if !strings.Contains(string(server.Body), `"restore_state":"pending"`) {
		t.Fatalf("restore projection=%s", server.Body)
	}
}

// AC: SPEC-0006 AC-26
func TestBackupCreateFromBackupAndKeepDeletion(t *testing.T) {
	for _, keep := range []bool{true, false} {
		t.Run(fmt.Sprint(keep), func(t *testing.T) {
			w := opsWorld(t, 5)
			b := w.createBackup(t, false)
			cmd := w.deliverBackup(t, b)
			w.succeedBackup(t, b, cmd, false)
			body := map[string]any{"name": "from backup", "node_id": w.node, "egg": "halvo-test-server", "from_backup_id": b.Id, "backup_limit": 3, "limits": map[string]int{"memory_mib": 128, "cpu_percent": 10, "disk_mib": 256}}
			res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: w.cookie, Body: body})
			if res.Status != 201 {
				t.Fatalf("from backup %d %s", res.Status, res.Body)
			}
			var created openapi.Server
			res.JSON(t, &created)
			if created.BackupLimit == nil || *created.BackupLimit != 3 {
				t.Fatal("backup limit not projected")
			}
			var createCommand string
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM servers.commands WHERE server_id=$1 AND action='create'`, created.Id).Scan(&createCommand); err != nil {
				t.Fatal(err)
			}
			if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, paneltest.Result(createCommand, "")); err != nil {
				t.Fatal(err)
			}
			var restores, installs int
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM backups.restores WHERE server_id=$1),(SELECT count(*) FROM servers.commands WHERE server_id=$1 AND action='install')`, created.Id).Scan(&restores, &installs); err != nil || restores != 1 || installs != 0 {
				t.Fatalf("provisioning restore=%d installs=%d %v", restores, installs, err)
			}
			deleted := w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: fmt.Sprintf("/api/application/servers/%s?keep_backups=%t", w.server, keep), Cookie: w.cookie})
			if deleted.Status != 202 {
				t.Fatalf("delete %d %s", deleted.Status, deleted.Body)
			}
			var queued openapi.CommandQueued
			deleted.JSON(t, &queued)
			if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, paneltest.Result(queued.CommandId, "")); err != nil {
				t.Fatal(err)
			}
			var server *string
			var requested bool
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT server_id,delete_requested FROM backups.repositories WHERE id=$1`, cmd.GetBackupServer().Repository.RepositoryId).Scan(&server, &requested); err != nil || server != nil || requested == keep {
				t.Fatalf("orphan=%v deletion=%v %v", server, requested, err)
			}
		})
	}
}

// AC: SPEC-0006 AC-25
// AC: SPEC-0006 AC-59
func TestBackupDownloadReadyClaimsRevocationAndConcurrency(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	w.succeedBackup(t, b, cmd, false)
	path := "/api/client/servers/" + w.server + "/backups/" + b.Id
	create := func() openapi.BackupDownloadGrant {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: "POST", Path: path + "/download", Cookie: w.cookie})
		if res.Status != 202 {
			t.Fatalf("create download %d %s", res.Status, res.Body)
		}
		var grant openapi.BackupDownloadGrant
		res.JSON(t, &grant)
		return grant
	}
	first := create()
	_ = create()
	third := w.p.Do(paneltest.Request{Method: "POST", Path: path + "/download", Cookie: w.cookie})
	if third.Status != 429 {
		t.Fatalf("pending grants did not reserve slots: %d %s", third.Status, third.Body)
	}
	var id string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM backups.operation_commands WHERE operation_id=$1`, first.DownloadId).Scan(&id); err != nil {
		t.Fatal(err)
	}
	sender := &operationSender{}
	w.s.Sender = sender
	_ = w.s.DeliverOperation(t.Context(), id)
	if sender.cmd == nil {
		t.Fatal("prepare was not sent")
	}
	result := paneltest.Result(id, "")
	result.GetCommandResult().CompletedAt = timestamppb.New(w.p.Clock.Now())
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, result); err != nil {
		t.Fatal(err)
	}
	res := w.p.Do(paneltest.Request{Method: "GET", Path: path + "/downloads/" + first.DownloadId, Cookie: w.cookie})
	if res.Status != 200 {
		t.Fatalf("ready %d %s", res.Status, res.Body)
	}
	res.JSON(t, &first)
	if first.State != "ready" || first.Token == nil || first.Url == nil || strings.Contains(*first.Url, *first.Token) || strings.Contains(*first.Url, "?") {
		t.Fatal("invalid ready grant")
	}
	verifier, err := tokens.NewDataPathVerifier(w.node, tokens.KeySet{w.p.Signing.KID: w.p.Signing.Public}, w.p.Clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := verifier.Verify(*first.Token, tokens.ScopeBackupDownload, w.server)
	if err != nil {
		t.Fatal(err)
	}
	if claims.ID != sender.cmd.GetPrepareBackupDownload().TokenJti || !claims.ExpiresAt.Equal(first.ExpiresAt) || claims.AuthVersion < 1 || claims.GrantGeneration < 1 {
		t.Fatal("claim binding failed")
	}
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET grant_generation=grant_generation+1 WHERE id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	res = w.p.Do(paneltest.Request{Method: "GET", Path: path + "/downloads/" + first.DownloadId, Cookie: w.cookie})
	res.JSON(t, &first)
	if first.State != "expired" || first.Token != nil {
		t.Fatal("revoked token was reissued")
	}
}

// AC: SPEC-0006 AC-24
func TestBackupRestoreProgressOutcomesAndRefusals(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	w.succeedBackup(t, b, cmd, false)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET runtime_state='running' WHERE id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	r, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "merge", false)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM backups.operation_commands WHERE operation_id=$1`, r.Id).Scan(&id); err != nil {
		t.Fatal(err)
	}
	sender := &operationSender{}
	w.s.Sender = sender
	_ = w.s.DeliverOperation(t.Context(), id)
	if sender.cmd != nil {
		t.Fatal("restore dispatched before the server stopped")
	}
	var stops int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM servers.commands WHERE server_id=$1 AND action='stop'`, w.server).Scan(&stops); err != nil || stops != 1 {
		t.Fatalf("restore stop commands=%d %v", stops, err)
	}
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET runtime_state='offline' WHERE id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	_ = w.s.DeliverOperation(t.Context(), id)
	if sender.cmd == nil || sender.cmd.GetRestoreBackup().RestoreSize != 12345 {
		t.Fatal("restore-size stats not used")
	}
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, paneltest.Accepted(id, w.p.Clock.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	p := &daemonv1.BackupProgress{ServerId: w.server, OperationId: r.Id, AttemptId: r.Id, Kind: daemonv1.ProgressKind_PROGRESS_KIND_RESTORE, BytesDone: 1, BytesTotal: 0, Epoch: 1}
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_BackupProgress{BackupProgress: p}}); err != nil {
		t.Fatal(err)
	}
	view := w.p.Do(paneltest.Request{Method: "GET", Path: "/api/client/servers/" + w.server, Cookie: w.cookie})
	var server openapi.Server
	view.JSON(t, &server)
	if server.RestoreProgress == nil || server.RestoreProgress.OperationId != r.Id || server.RestoreProgress.Permille != 0 {
		t.Fatal("restore progress missing")
	}
	failure := paneltest.Result(id, "restore_verification_failed")
	failure.GetCommandResult().CompletedAt = timestamppb.New(w.p.Clock.Now())
	failure.GetCommandResult().Restore = &daemonv1.RestoreOutcome{PhaseReached: daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING}
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, failure); err != nil {
		t.Fatal(err)
	}
	power := w.p.Do(paneltest.Request{Method: "POST", Path: "/api/client/servers/" + w.server + "/power", Cookie: w.cookie, Body: map[string]string{"action": "start"}})
	if power.Code() != "restore_incomplete" {
		t.Fatalf("start after failed publish: %d %s", power.Status, power.Body)
	}
	r2, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM backups.operation_commands WHERE operation_id=$1`, r2.Id).Scan(&id); err != nil {
		t.Fatal(err)
	}
	sender.cmd = nil
	_ = w.s.DeliverOperation(t.Context(), id)
	if sender.cmd == nil {
		t.Fatal("recovery restore not delivered")
	}
	done := paneltest.Result(id, "")
	done.GetCommandResult().CompletedAt = timestamppb.New(w.p.Clock.Now())
	done.GetCommandResult().Restore = &daemonv1.RestoreOutcome{PhaseReached: daemonv1.RestorePhase_RESTORE_PHASE_DONE}
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, done); err != nil {
		t.Fatal(err)
	}
	var state *string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT restore_state FROM servers.servers WHERE id=$1`, w.server).Scan(&state); err != nil || state != nil {
		t.Fatal("successful recovery left write fence", err)
	}
	if _, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", false); problem.CodeOf(err) != apierrors.RateLimited {
		t.Fatalf("restore throttle=%v", err)
	}
	other := w.p.EnrollNode("wrong-node")
	other.MustHello(t)
	target, _ := w.p.CreateServer(w.cookie, other.NodeID, w.subj.UserID)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning='ready',install_state='skipped' WHERE id=$1`, target); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Restore(t.Context(), w.subj, target, b.Id, "replace", true); problem.CodeOf(err) != apierrors.BackupWrongNode {
		t.Fatalf("cross-node=%v", err)
	}
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET suspended_at=$2 WHERE id=$1`, target, w.p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Restore(t.Context(), w.subj, target, b.Id, "replace", true); problem.CodeOf(err) != apierrors.ServerSuspended {
		t.Fatalf("admin suspended restore=%v", err)
	}
}

func TestBackupGatewayFailureUsesSameRepositoryAttemptWindow(t *testing.T) {
	for _, matches := range []bool{true, false} {
		t.Run(fmt.Sprint(matches), func(t *testing.T) {
			w := opsWorld(t, 5)
			b := w.createBackup(t, false)
			cmd := w.deliverBackup(t, b)
			repo := cmd.GetBackupServer().Repository.RepositoryId
			at := w.p.Clock.Now()
			if !matches {
				at = at.Add(-backups.ClockAllowance - time.Minute)
			}
			if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO backups.gateway_refusals(target_id,journal_id,sequence,repository_id,at,at_unix_nano) VALUES($1,'ops-test',1,$2,$3,$4)`, w.target, repo, at, at.UnixNano()); err != nil {
				t.Fatal(err)
			}
			failure := paneltest.Result(cmd.CommandId, "backup_storage_limit")
			failure.GetCommandResult().CompletedAt = timestamppb.New(w.p.Clock.Now())
			if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, failure); err != nil {
				t.Fatal(err)
			}
			got, err := w.s.Get(t.Context(), w.subj, w.server, b.Id)
			if err != nil {
				t.Fatal(err)
			}
			want := "urn:halvo:problem:backup_failed"
			if matches {
				want = "urn:halvo:problem:backup_storage_limit"
			}
			if got.ErrorType == nil || *got.ErrorType != want {
				t.Fatalf("classification=%v", got.ErrorType)
			}
		})
	}
}

func TestBackupRepositoryDeletionRemovesKnownLayoutAndPreservesUnknowns(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(fmt.Sprint(unknown), func(t *testing.T) {
			w := opsWorld(t, 5)
			b := w.createBackup(t, false)
			cmd := w.deliverBackup(t, b)
			w.succeedBackup(t, b, cmd, false)
			id := cmd.GetBackupServer().Repository.RepositoryId
			dir := filepath.Join(w.root, id)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "config"), []byte("fixture"), 0o600); err != nil {
				t.Fatal(err)
			}
			if unknown {
				w.runner.mu.Lock()
				w.runner.snapshots[strings.Repeat("d", 64)] = backups.Snapshot{ID: strings.Repeat("d", 64), Time: w.p.Clock.Now()}
				w.runner.mu.Unlock()
			}
			if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.repositories SET server_id=NULL,delete_requested=true WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
			err := w.s.DeleteRepository(t.Context(), id)
			if unknown {
				if problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
					t.Fatalf("unknown snapshot deletion=%v", err)
				}
				if _, err := os.Stat(filepath.Join(dir, "config")); err != nil {
					t.Fatal("unknown repository removed", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("known layout still exists: %v", err)
			}
			var count int
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM backups.repositories WHERE id=$1`, id).Scan(&count); err != nil || count != 0 {
				t.Fatalf("repository metadata retained: %d %v", count, err)
			}
		})
	}
}

func TestBackupSweepUndeliveredExpiryAndProvenLostAttempt(t *testing.T) {
	w := opsWorld(t, 1)
	b := w.createBackup(t, false)
	w.p.Clock.Advance(5*time.Minute + time.Second)
	if err := w.s.SweepOperations(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := w.s.Get(t.Context(), w.subj, w.server, b.Id)
	if err != nil || got.State != "failed" || got.ErrorType == nil || *got.ErrorType != "urn:halvo:problem:command_expired" {
		t.Fatalf("undelivered expiry=%+v %v", got, err)
	}
	b = w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	w.p.Clock.Advance(5*time.Minute + time.Second)
	if err := w.s.SweepOperations(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err = w.s.Get(t.Context(), w.subj, w.server, b.Id)
	if err != nil || got.State != "running" {
		t.Fatalf("delivery expiry changed accepted attempt: %+v %v", got, err)
	}
	proveExpired := func(command string) {
		t.Helper()
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.repository_leases SET confirmed_deadline=$2 WHERE id=(SELECT lease_id FROM backups.operation_commands WHERE id=$1)`, command, w.p.Clock.Now().Add(-3*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.operation_commands SET execution_deadline=$2 WHERE id=$1`, command, w.p.Clock.Now().Add(-time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	proveExpired(cmd.CommandId)
	if err := w.s.SweepOperations(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err = w.s.Get(t.Context(), w.subj, w.server, b.Id)
	if err != nil || got.State != "pending" || got.Attempts != 2 {
		t.Fatalf("proven-expiry retry=%+v %v", got, err)
	}
	cmd = w.deliverBackup(t, got)
	proveExpired(cmd.CommandId)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET overall_deadline=$2 WHERE id=$1`, b.Id, w.p.Clock.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := w.s.SweepOperations(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err = w.s.Get(t.Context(), w.subj, w.server, b.Id)
	if err != nil || got.State != "failed" || got.ErrorType == nil || *got.ErrorType != "urn:halvo:problem:backup_interrupted" {
		t.Fatalf("lost receipt terminal=%+v %v", got, err)
	}
}

// AC: SPEC-0006 AC-21
// AC: SPEC-0006 AC-15
func TestBackupStateRefusals(t *testing.T) {
	w := opsWorld(t, 10)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	w.succeedBackup(t, b, cmd, false)
	for _, tc := range []struct {
		name, query string
		code        apierrors.Code
	}{
		{"suspended", `UPDATE servers.servers SET suspended_at=created_at WHERE id=$1`, apierrors.ServerSuspended},
		{"restoring", `UPDATE servers.servers SET restore_state='pending' WHERE id=$1`, apierrors.ServerRestoring},
		{"installing", `UPDATE servers.servers SET install_state='pending' WHERE id=$1`, apierrors.ServerInstalling},
		{"migrating", `UPDATE servers.servers SET storage_migration='{"phase":"copying"}'::jsonb WHERE id=$1`, apierrors.StorageMigrationRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET suspended_at=NULL,restore_state=NULL,install_state='skipped',storage_migration=NULL WHERE id=$1`, w.server); err != nil {
				t.Fatal(err)
			}
			if _, err := w.p.Pool.Exec(t.Context(), tc.query, w.server); err != nil {
				t.Fatal(err)
			}
			if _, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{}); problem.CodeOf(err) != tc.code {
				t.Fatalf("backup refusal=%v want %s", err, tc.code)
			}
			if _, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", true); problem.CodeOf(err) != tc.code {
				t.Fatalf("admin restore refusal=%v want %s", err, tc.code)
			}
			if _, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", false); problem.CodeOf(err) != tc.code {
				t.Fatalf("client restore refusal=%v want %s", err, tc.code)
			}
			for _, operation := range []string{"createBackup", "restoreAdminBackup", "restoreBackup"} {
				codes, ok := apierrors.OperationErrors(operation)
				if !ok || !slices.Contains(codes, tc.code) {
					t.Errorf("%s does not declare refusal %s", operation, tc.code)
				}
			}
		})
	}
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET storage_migration='{"phase":"done"}'::jsonb WHERE id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{}); err != nil {
		t.Fatalf("completed migration blocked backup: %v", err)
	}
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET deletion_state='pending' WHERE id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", true); problem.CodeOf(err) != apierrors.ServerDeleting {
		t.Fatalf("deleting admin restore refusal=%v", err)
	}
	codes, ok := apierrors.OperationErrors("restoreAdminBackup")
	if !ok || !slices.Contains(codes, apierrors.ServerDeleting) {
		t.Fatal("restoreAdminBackup does not declare server_deleting")
	}
}

// AC: SPEC-0006 AC-22
func TestBackupReceiptReplayedThroughHello(t *testing.T) {
	w := opsWorld(t, 5)
	d := w.p.EnrollNode("receipt-replay")
	d.MustHello(t)
	w.node = d.NodeID
	w.server, _ = w.p.CreateServer(w.cookie, w.node, w.subj.UserID)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning='ready',install_state='skipped',backup_limit=5 WHERE id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET state='uncertain' WHERE id=$1`, b.Id); err != nil {
		t.Fatal(err)
	}
	result := paneltest.ResultMsg(cmd.CommandId, "")
	result.CompletedAt = timestamppb.New(w.p.Clock.Now())
	snapshot := strings.Repeat("e", 64)
	result.Backup = &daemonv1.BackupOutcome{SnapshotId: snapshot, TotalBytes: 100, Files: 2, Receipt: &daemonv1.BackupReceipt{AttemptId: cmd.GetBackupServer().AttemptId, SnapshotId: snapshot, Summary: []byte(fmt.Sprintf(`{"message_type":"summary","snapshot_id":%q}`, snapshot))}}
	for range 2 {
		if _, err := d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: cmd.CommandId, AttemptId: cmd.GetBackupServer().AttemptId, Result: result}}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := w.s.Get(t.Context(), w.subj, w.server, b.Id)
	if err != nil || got.State != "succeeded" || got.SnapshotId == nil || *got.SnapshotId != snapshot {
		t.Fatalf("Hello receipt=%+v %v", got, err)
	}
}
