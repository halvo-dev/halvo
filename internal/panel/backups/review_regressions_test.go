package backups_test

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

func readyReviewBackup(t *testing.T, limit int) (*world, openapi.Backup, *daemonv1.Command) {
	t.Helper()
	w := opsWorld(t, limit)
	b := w.createBackup(t, false)
	c := w.deliverBackup(t, b)
	w.succeedBackup(t, b, c, false)
	return w, b, c
}

func operationID(t *testing.T, w *world, operation string) string {
	t.Helper()
	var command string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM backups.operation_commands WHERE operation_id=$1 ORDER BY created_at DESC,id DESC LIMIT 1`, operation).Scan(&command); err != nil {
		t.Fatal(err)
	}
	return command
}

func TestBackupReviewFastFailuresAndMalformedHelloReplay(t *testing.T) {
	w := opsWorld(t, 30)
	d := w.p.EnrollNode("fast-result-replay")
	d.MustHello(t)
	w.node = d.NodeID
	w.server, _ = w.p.CreateServer(w.cookie, w.node, w.subj.UserID)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning='ready',install_state='skipped',runtime_state='offline',backup_limit=30 WHERE id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	source := w.createBackup(t, false)
	sourceCommand := w.deliverBackup(t, source)
	w.succeedBackup(t, source, sourceCommand, false)
	for _, tc := range []struct {
		name   string
		offset time.Duration
		bad    string
	}{
		{"fast failure", -50 * time.Millisecond, ""},
		{"before accepted", -50 * time.Millisecond, "acceptance lag"},
		{"before created", -5 * time.Second, ""},
		{"ahead clock", 5 * time.Second, ""},
		{"far past", -3 * time.Minute, ""},
		{"far future", 3 * time.Minute, ""},
		{"invalid timestamp", 0, "timestamp"},
		{"missing receipt", 0, "receipt"},
		{"overflow receipt", 0, "summary"},
		{"duplicate snapshot", 0, "duplicate"},
		{"delayed failure", 0, "delayed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := w.createBackup(t, false)
			cmd := w.deliverBackup(t, b)
			if tc.bad == "acceptance lag" {
				w.p.Clock.Advance(100 * time.Millisecond)
				if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.operation_commands SET accepted_at=$2 WHERE id=$1`, cmd.CommandId, w.p.Clock.Now()); err != nil {
					t.Fatal(err)
				}
				if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET started_at=$2 WHERE id=$1`, b.Id, w.p.Clock.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if tc.bad == "delayed" {
				w.p.Clock.Advance(55 * time.Hour)
			}
			result := paneltest.ResultMsg(cmd.CommandId, "backup_failed")
			result.CompletedAt = timestamppb.New(w.p.Clock.Now().Add(tc.offset))
			if tc.bad == "timestamp" {
				result.CompletedAt.Nanos = -1
			}
			if tc.bad == "receipt" || tc.bad == "summary" || tc.bad == "duplicate" {
				result.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED
				result.ErrorCode = ""
				if tc.bad != "receipt" {
					snapshot := strings.Repeat("a", 64)
					total := uint64(100)
					if tc.bad == "summary" {
						total = math.MaxUint64
					}
					result.Backup = &daemonv1.BackupOutcome{SnapshotId: snapshot, TotalBytes: total, Receipt: &daemonv1.BackupReceipt{AttemptId: cmd.GetBackupServer().AttemptId, SnapshotId: snapshot, Summary: []byte(fmt.Sprintf(`{"message_type":"summary","snapshot_id":%q}`, snapshot))}}
				}
			}
			if tc.name == "before created" || tc.bad == "receipt" {
				if _, err := d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: cmd.CommandId, AttemptId: cmd.GetBackupServer().AttemptId, Result: result}}); err != nil {
					t.Fatalf("first result import poisoned Hello: %v", err)
				}
			}
			if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}); err != nil {
				t.Fatalf("live result poisoned Process: %v", err)
			}
			for range 2 {
				if _, err := d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: cmd.CommandId, AttemptId: cmd.GetBackupServer().AttemptId, Result: result}}); err != nil {
					t.Fatalf("journal result poisoned Hello: %v", err)
				}
			}
			var state, code, commandState string
			var created, started, finished time.Time
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT b.state,b.error_code,c.state,b.created_at,coalesce(b.started_at,b.created_at),b.finished_at FROM backups.backups b JOIN backups.operation_commands c ON c.operation_id=b.id WHERE b.id=$1`, b.Id).Scan(&state, &code, &commandState, &created, &started, &finished); err != nil {
				t.Fatal(err)
			}
			if state != "failed" || commandState != "failed" || code != "backup_failed" || finished.Before(created) || finished.Before(started) || finished.After(w.p.Clock.Now()) {
				t.Fatalf("invalid durable failure: %s %s %s %v %v %v", state, commandState, code, created, started, finished)
			}
		})
	}
	for _, phase := range []daemonv1.RestorePhase{daemonv1.RestorePhase_RESTORE_PHASE_UNSPECIFIED, daemonv1.RestorePhase_RESTORE_PHASE_EXTRACTING} {
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET runtime_state='offline' WHERE id=$1`, w.server); err != nil {
			t.Fatal(err)
		}
		r, err := w.s.Restore(t.Context(), w.subj, w.server, source.Id, "replace", true)
		if err != nil {
			t.Fatal(err)
		}
		id := operationID(t, w, r.Id)
		_ = w.s.DeliverOperation(t.Context(), id)
		result := paneltest.ResultMsg(id, "")
		result.CompletedAt = timestamppb.New(w.p.Clock.Now())
		result.Restore = &daemonv1.RestoreOutcome{PhaseReached: phase}
		for range 2 {
			if _, err := d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: id, AttemptId: r.Id, Result: result}}); err != nil {
				t.Fatalf("invalid restore phase poisoned Hello: %v", err)
			}
		}
		var state, code string
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT state,error_code FROM backups.restores WHERE id=$1`, r.Id).Scan(&state, &code); err != nil || state != "failed" || code != "restore_verification_failed" {
			t.Fatalf("invalid restore result was not terminal: %s %s %v", state, code, err)
		}
	}
}

func TestBackupReviewAcceptedDeadlineSkewAndInvalidAcceptance(t *testing.T) {
	w := opsWorld(t, 5)
	for _, test := range []string{"skew", "too long", "malformed"} {
		b := w.createBackup(t, false)
		cmd := w.deliverBackup(t, b)
		// Exercise the acceptance path again from pending with the persisted
		// immutable command, including a node clock five seconds ahead.
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.operation_commands SET state='pending' WHERE id=$1`, cmd.CommandId); err != nil {
			t.Fatal(err)
		}
		deadline := cmd.ExpiresAt.AsTime().Add(time.Duration(cmd.GetBackupServer().Lease.DurationSeconds)*time.Second + 5*time.Second)
		if test == "too long" {
			deadline = deadline.Add(10 * time.Hour)
		}
		accepted := paneltest.Accepted(cmd.CommandId, deadline)
		if test == "malformed" {
			accepted.GetCommandAccepted().ExecutionDeadline.Nanos = -1
		}
		if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, accepted); err != nil {
			t.Fatalf("acceptance poisoned Process: %v", err)
		}
		var state string
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT state FROM backups.operation_commands WHERE id=$1`, cmd.CommandId).Scan(&state); err != nil {
			t.Fatal(err)
		}
		want := "accepted"
		if test != "skew" {
			want = "failed"
		}
		if state != want {
			t.Fatalf("acceptance state=%s want=%s", state, want)
		}
	}
}

func createFromReviewBackup(t *testing.T, w *world, backup string) openapi.Server {
	t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: w.cookie, Body: reviewCreateBody(w, backup)})
	if res.Status != http.StatusCreated {
		t.Fatalf("from backup: %d %s", res.Status, res.Body)
	}
	var server openapi.Server
	res.JSON(t, &server)
	return server
}

func reviewCreateBody(w *world, backup string) map[string]any {
	return map[string]any{"name": "from backup review", "node_id": w.node, "egg": "halvo-test-server", "from_backup_id": backup, "limits": map[string]int{"memory_mib": 128, "cpu_percent": 10, "disk_mib": 256}}
}

func TestBackupReviewPendingSourceSurvivesDeletionAndRotation(t *testing.T) {
	w, b, cmd := readyReviewBackup(t, 1)
	created := createFromReviewBackup(t, w, b.Id)
	if _, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{Rotate: true}); problem.CodeOf(err) != apierrors.BackupLimitReached {
		t.Fatalf("rotation selected provisioning source: %v", err)
	}
	if err := w.s.Delete(t.Context(), w.subj, w.server, b.Id, true); problem.CodeOf(err) != apierrors.ServerRestoring {
		t.Fatalf("delete accepted provisioning source: %v", err)
	}
	// Even an already queued forget must re-check references at exclusive
	// admission; this row models a delayed/replayed job.
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET deletion_state='pending' WHERE id=$1`, b.Id); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ForgetBackup(t.Context(), b.Id); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
		t.Fatalf("forget ignored provisioning source: %v", err)
	}
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET deletion_state=NULL WHERE id=$1`, b.Id); err != nil {
		t.Fatal(err)
	}
	deleted := w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/application/servers/" + w.server + "?keep_backups=false", Cookie: w.cookie})
	if deleted.Status != http.StatusAccepted {
		t.Fatalf("delete source: %d %s", deleted.Status, deleted.Body)
	}
	var queued openapi.CommandQueued
	deleted.JSON(t, &queued)
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, paneltest.Result(queued.CommandId, "")); err != nil {
		t.Fatal(err)
	}
	if err := w.s.DeleteRepository(t.Context(), cmd.GetBackupServer().Repository.RepositoryId); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
		t.Fatalf("repository deletion ignored pending source: %v", err)
	}
	var create string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM servers.commands WHERE server_id=$1 AND action='create'`, created.Id).Scan(&create); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, paneltest.Result(create, "")); err != nil {
			t.Fatalf("provisioning domain failure poisoned CreateServer result: %v", err)
		}
	}
	var provisioning, code string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT provisioning,provisioning_error_code FROM servers.servers WHERE id=$1`, created.Id).Scan(&provisioning, &code); err != nil || provisioning != "failed" || code != "backup_repository_busy" {
		t.Fatalf("provisioning=%s code=%s err=%v", provisioning, code, err)
	}
	var removed bool
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT deleted_at IS NOT NULL FROM backups.backups WHERE id=$1`, b.Id).Scan(&removed); err != nil || removed {
		t.Fatalf("source was forgotten while provisioning: %v %v", removed, err)
	}
}

type reviewStatsRunner struct {
	*runner
	during func()
}

func (r *reviewStatsRunner) RestoreSize(context.Context, backups.Repo, string) (int64, error) {
	if r.during != nil {
		r.during()
	}
	return 12345, nil
}

func TestBackupReviewRestorePreparationAndFreshBuild(t *testing.T) {
	for _, expire := range []bool{false, true} {
		t.Run(fmt.Sprint(expire), func(t *testing.T) {
			w, b, _ := readyReviewBackup(t, 5)
			if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET runtime_state='running' WHERE id=$1`, w.server); err != nil {
				t.Fatal(err)
			}
			r, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", false)
			if err != nil {
				t.Fatal(err)
			}
			id := operationID(t, w, r.Id)
			sender := &operationSender{}
			w.s.Sender = sender
			w.p.Clock.Advance(6 * time.Minute)
			_ = w.s.DeliverOperation(t.Context(), id)
			if sender.cmd != nil {
				t.Fatal("restore sent before offline")
			}
			if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET runtime_state='offline' WHERE id=$1`, w.server); err != nil {
				t.Fatal(err)
			}
			w.s.Runner = &reviewStatsRunner{runner: w.runner, during: func() {
				if expire {
					w.p.Clock.Advance(11 * time.Minute)
					if err := w.s.SweepOperations(t.Context()); err != nil {
						t.Fatal(err)
					}
				} else {
					w.p.Clock.Advance(4 * time.Minute)
				}
			}}
			_ = w.s.DeliverOperation(t.Context(), id)
			if expire {
				if sender.cmd != nil {
					t.Fatal("stale pending snapshot sent a swept command")
				}
				var state string
				var payload, lease bool
				if err := w.p.Pool.QueryRow(t.Context(), `SELECT state,payload IS NOT NULL,lease_id IS NOT NULL FROM backups.operation_commands WHERE id=$1`, id).Scan(&state, &payload, &lease); err != nil || state != "failed" || payload || lease {
					t.Fatalf("stale build state=%s payload=%t lease=%t %v", state, payload, lease, err)
				}
			} else if sender.cmd == nil || sender.cmd.GetRestoreBackup() == nil || !sender.cmd.ExpiresAt.AsTime().Equal(w.p.Clock.Now().Add(5*time.Minute)) {
				t.Fatal("preparation consumed the immutable delivery window")
			}
		})
	}
}

func TestBackupReviewExclusiveAdmissionAndBuildRace(t *testing.T) {
	w, _, _ := readyReviewBackup(t, 10)
	repo := w.repository(t)
	admitExclusive := func() string {
		t.Helper()
		var lease string
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			var err error
			lease, err = w.s.AcquireLeaseTx(t.Context(), tx, backups.Lease{RepositoryID: repo.ID, NodeID: w.node, Epoch: 1, Kind: "exclusive", AttemptID: ids.New(ids.Command), Duration: time.Hour, CommandExpiresAt: w.p.Clock.Now().Add(time.Minute)})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return lease
	}
	lease := admitExclusive()
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.server + "/backups", Cookie: w.cookie, Body: map[string]any{}})
	if res.Status != http.StatusConflict || res.Code() != "backup_repository_busy" {
		t.Fatalf("exclusive admission: %d %s", res.Status, res.Body)
	}
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.repository_leases SET state='ended',ended_at=$2 WHERE id=$1`, lease, w.p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	b := w.createBackup(t, false)
	admitExclusive()
	sender := &operationSender{}
	w.s.Sender = sender
	if err := w.s.DeliverOperation(t.Context(), operationID(t, w, b.Id)); err != nil {
		t.Fatal(err)
	}
	if sender.cmd != nil {
		t.Fatal("command sent after losing exclusive admission race")
	}
	var state, code string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT state,error_code FROM backups.backups WHERE id=$1`, b.Id).Scan(&state, &code); err != nil || state != "failed" || code != "backup_repository_busy" {
		t.Fatalf("build conflict state=%s code=%s %v", state, code, err)
	}
}

func TestBackupReviewRotationDeleteAndCreateParallel(t *testing.T) {
	w, b, _ := readyReviewBackup(t, 1)
	rotated := w.createBackup(t, true)
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for _, rotate := range []bool{false, true} {
		wg.Go(func() {
			_, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{Rotate: rotate})
			if problem.CodeOf(err) != apierrors.BackupLimitReached {
				errs <- fmt.Errorf("parallel create rotate=%t: %w", rotate, err)
			}
		})
	}
	wg.Go(func() { errs <- w.s.Delete(t.Context(), w.subj, w.server, b.Id, false) })
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var reason string
	var count int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT deletion_reason,(SELECT count(*) FROM backups.backups WHERE server_id=$2 AND state IN ('pending','running','uncertain','succeeded') AND deleted_at IS NULL) FROM backups.backups WHERE id=$1`, b.Id, w.server).Scan(&reason, &count); err != nil || reason != "rotation" || count != 2 || rotated.Id == b.Id {
		t.Fatalf("rotation reason=%s count=%d %v", reason, count, err)
	}
}

func TestBackupReviewSameBackupRecoveryAndTerminalForceFail(t *testing.T) {
	w, b, cmd := readyReviewBackup(t, 5)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET snapshot_id=$2 WHERE id=$1`, b.Id, strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ForceFail(t.Context(), w.subj, b.Id); problem.CodeOf(err) != apierrors.BackupBusy {
		t.Fatalf("terminal force-fail accepted: %v", err)
	}
	var state string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT state FROM backups.operation_commands WHERE id=$1`, cmd.CommandId).Scan(&state); err != nil || state != "succeeded" {
		t.Fatalf("terminal command rewritten: %s %v", state, err)
	}
	b2 := w.createBackup(t, false)
	c2 := w.deliverBackup(t, b2)
	w.succeedBackup(t, b2, c2, false)
	r, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", false)
	if err != nil {
		t.Fatal(err)
	}
	sender := &operationSender{}
	w.s.Sender = sender
	id := operationID(t, w, r.Id)
	_ = w.s.DeliverOperation(t.Context(), id)
	failure := paneltest.Result(id, "restore_verification_failed")
	failure.GetCommandResult().CompletedAt = timestamppb.New(w.p.Clock.Now())
	failure.GetCommandResult().Restore = &daemonv1.RestoreOutcome{PhaseReached: daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING}
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, failure); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Restore(t.Context(), w.subj, w.server, b2.Id, "merge", false); problem.CodeOf(err) != apierrors.ServerRestoring {
		t.Fatalf("different snapshot accepted for recovery: %v", err)
	}
	if _, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", false); err != nil {
		t.Fatalf("same backup recovery refused: %v", err)
	}
}

func TestBackupReviewSweepContinuesAfterRowFailure(t *testing.T) {
	w := opsWorld(t, 5)
	first := w.createBackup(t, false)
	second := w.createBackup(t, false)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.operation_commands SET generation=9223372036854775806 WHERE operation_id=$1`, first.Id); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(t.Context(), `CREATE FUNCTION backups.review_sweep_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture row failure'; END $$;
 CREATE TRIGGER review_sweep_failure BEFORE UPDATE ON backups.operation_commands FOR EACH ROW WHEN (OLD.generation=9223372036854775806 AND NEW.state<>OLD.state) EXECUTE FUNCTION backups.review_sweep_failure()`); err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(6 * time.Minute)
	if err := w.s.Sweep(t.Context()); err != nil {
		t.Fatalf("one row stopped all maintenance: %v", err)
	}
	var visited bool
	var state string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT last_swept_at IS NOT NULL FROM backups.operation_commands WHERE operation_id=$1`, first.Id).Scan(&visited); err != nil || !visited {
		t.Fatalf("failed visit was rolled back: %t %v", visited, err)
	}
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT state FROM backups.backups WHERE id=$1`, second.Id).Scan(&state); err != nil || state != "failed" {
		t.Fatalf("later operation not swept: %s %v", state, err)
	}
	var scheduled bool
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM river_job WHERE args->>'operation'='gateway_refusals')`).Scan(&scheduled); err != nil || !scheduled {
		t.Fatalf("maintenance scheduling was stalled: %t %v", scheduled, err)
	}
}

func TestBackupReviewFencedRetryHonorsCurrentServerState(t *testing.T) {
	w := opsWorld(t, 20)
	for _, tc := range []struct{ name, query string }{
		{"suspended", `UPDATE servers.servers SET suspended_at=created_at WHERE id=$1`},
		{"deleting", `UPDATE servers.servers SET deletion_state='pending' WHERE id=$1`},
		{"restoring", `UPDATE servers.servers SET restore_state='pending' WHERE id=$1`},
		{"purged", `UPDATE backups.operation_commands SET server_id=NULL WHERE server_id=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET suspended_at=NULL,deletion_state=NULL,restore_state=NULL WHERE id=$1`, w.server); err != nil {
				t.Fatal(err)
			}
			b := w.createBackup(t, false)
			cmd := w.deliverBackup(t, b)
			if _, err := w.p.Pool.Exec(t.Context(), tc.query, w.server); err != nil {
				t.Fatal(err)
			}
			if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
				attempt := cmd.GetBackupServer().AttemptId
				if err := w.s.FenceAttemptTx(t.Context(), tx, w.node, 1, cmd.GetCommandId(), attempt); err != nil {
					return err
				}
				return w.s.ReconcileFencedTx(t.Context(), tx, w.node, 1, attempt)
			}); err != nil {
				t.Fatalf("fenced report poisoned reconciliation: %v", err)
			}
			var state, code string
			var attempts int
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT state,error_code,attempts FROM backups.backups WHERE id=$1`, b.Id).Scan(&state, &code, &attempts); err != nil || state != "failed" || code != "backup_interrupted" || attempts != 1 {
				t.Fatalf("retry bypassed %s: %s %s %d %v", tc.name, state, code, attempts, err)
			}
		})
	}
}

func TestBackupReviewRotationSkipsCrossServerRestore(t *testing.T) {
	w, b, _ := readyReviewBackup(t, 1)
	target, _ := w.p.CreateServer(w.cookie, w.node, w.subj.UserID)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning='ready',install_state='skipped',runtime_state='offline' WHERE id=$1`, target); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Restore(t.Context(), w.subj, target, b.Id, "replace", true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{Rotate: true}); problem.CodeOf(err) != apierrors.BackupLimitReached {
		t.Fatalf("rotation selected an active cross-server restore: %v", err)
	}
}

func TestBackupReviewGatewayClassificationUsesPanelClock(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	at := w.p.Clock.Now()
	if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO backups.gateway_refusals(target_id,journal_id,sequence,repository_id,at,at_unix_nano) VALUES($1,'review-skew',1,$2,$3,$4)`, w.target, cmd.GetBackupServer().Repository.RepositoryId, at, at.UnixNano()); err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(time.Second)
	result := paneltest.Result(cmd.CommandId, "backup_failed")
	result.GetCommandResult().CompletedAt = timestamppb.New(w.p.Clock.Now().Add(-5 * time.Second))
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, result); err != nil {
		t.Fatal(err)
	}
	var code string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT error_code FROM backups.backups WHERE id=$1`, b.Id).Scan(&code); err != nil || code != "backup_storage_limit" {
		t.Fatalf("node clock lost gateway evidence: %s %v", code, err)
	}
}

func TestBackupReviewDownloadRefusesQueuedDeletion(t *testing.T) {
	w, b, _ := readyReviewBackup(t, 5)
	if err := w.s.Delete(t.Context(), w.subj, w.server, b.Id, false); err != nil {
		t.Fatal(err)
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.server + "/backups/" + b.Id + "/download", Cookie: w.cookie})
	if res.Status != http.StatusConflict || res.Code() != "backup_not_ready" {
		t.Fatalf("grant for queued deletion: %d %s", res.Status, res.Body)
	}
}

func TestBackupReviewFollowupDeclarations(t *testing.T) {
	w, b, cmd := readyReviewBackup(t, 5)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.repositories SET delete_requested=true WHERE id=$1`, cmd.GetBackupServer().Repository.RepositoryId); err != nil {
		t.Fatal(err)
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: w.cookie, Body: reviewCreateBody(w, b.Id)})
	if res.Status != http.StatusConflict || res.Code() != "backup_repository_busy" {
		t.Fatalf("source repository refusal: %d %s", res.Status, res.Body)
	}
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.repositories SET delete_requested=false WHERE id=$1`, cmd.GetBackupServer().Repository.RepositoryId); err != nil {
		t.Fatal(err)
	}
	service := w.p.App.Servers.Backups
	w.p.App.Servers.Backups = nil
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: w.cookie, Body: reviewCreateBody(w, b.Id)})
	w.p.App.Servers.Backups = service
	if res.Status != http.StatusServiceUnavailable || res.Code() != "backup_target_unavailable" {
		t.Fatalf("missing service refusal: %d %s", res.Status, res.Body)
	}
	other := w.p.EnrollNode("transferred-destination")
	other.MustHello(t)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET node_id=$2 WHERE id=$1`, w.server, other.NodeID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", false); problem.CodeOf(err) != apierrors.BackupWrongNode {
		t.Fatalf("client restore wrong node: %v", err)
	}
	for _, tc := range []struct {
		operation string
		code      apierrors.Code
	}{{"createServer", apierrors.BackupRepositoryBusy}, {"createServer", apierrors.BackupTargetUnavailable}, {"restoreBackup", apierrors.BackupWrongNode}} {
		codes, ok := apierrors.OperationErrors(tc.operation)
		if !ok || !slices.Contains(codes, tc.code) {
			t.Errorf("%s does not declare %s", tc.operation, tc.code)
		}
	}
}
