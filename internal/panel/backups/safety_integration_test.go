package backups_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups/restoreview"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

func safetyTarget(t *testing.T, w *world) openapi.Backup {
	t.Helper()
	r := w.repository(t)
	id := ids.New(ids.Backup)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.repositories SET state='ready',credential_ready=true WHERE id=$1`, r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,created_at) VALUES($1,$2,$3,'restore target','succeeded',$4,$5)`, id, r.ID, w.server, strings.Repeat("b", 64), w.p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	b, err := w.s.Get(t.Context(), w.subj, w.server, id)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func safetyState(t *testing.T, w *world, id string) (string, *string, int, int) {
	t.Helper()
	var state string
	var fence *string
	var commands, failures int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT r.state,s.restore_state,(SELECT count(*) FROM backups.operation_commands WHERE operation='restore' AND operation_id=r.id),(SELECT count(*) FROM activity.events WHERE server_id=s.id AND event='server:backup.restore-fail') FROM backups.restores r JOIN servers.servers s ON s.id=r.server_id WHERE r.id=$1`, id).Scan(&state, &fence, &commands, &failures); err != nil {
		t.Fatal(err)
	}
	return state, fence, commands, failures
}

// Task: TASK-0452 AC-03
func TestSafetyRestoreStartsOnlyFromUsableCompletion(t *testing.T) {
	w := opsWorld(t, 5)
	target := safetyTarget(t, w)
	out, err := w.s.RestoreWithSafetyBackup(t.Context(), w.subj, w.server, target.Id, "merge", true)
	if err != nil {
		t.Fatal(err)
	}
	if out.Restore.PreBackupId == nil || *out.Restore.PreBackupId != out.PreBackup.Id || out.PreBackup.PreRestoreOf == nil || *out.PreBackup.PreRestoreOf != target.Id || !out.PreBackup.Locked || !strings.HasPrefix(out.PreBackup.Name, "Before restore ") {
		t.Fatalf("links missing: %+v", out)
	}
	state, fence, commands, _ := safetyState(t, w, out.Restore.Id)
	if state != "pending" || fence == nil || *fence != "pending" || commands != 0 {
		t.Fatal("restore queued before pre-backup completion")
	}
	if _, err := w.s.Restore(t.Context(), w.subj, w.server, target.Id, "merge", false); problem.CodeOf(err) != apierrors.ServerRestoring {
		t.Fatalf("parallel restore: %v", err)
	}
	cmd := w.deliverBackup(t, out.PreBackup)
	w.succeedBackup(t, out.PreBackup, cmd, false)
	state, fence, commands, failures := safetyState(t, w, out.Restore.Id)
	if state != "pending" || fence == nil || commands != 1 || failures != 0 {
		t.Fatalf("usable completion: %s %v %d %d", state, fence, commands, failures)
	}
	var leases int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM backups.operation_commands c JOIN backups.repository_leases l ON l.id=c.lease_id WHERE c.operation_id=$1 AND l.kind='restore'`, out.Restore.Id).Scan(&leases); err != nil || leases != 1 {
		t.Fatalf("missing atomic restore lease: %d %v", leases, err)
	}
	views, err := restoreview.ForServers(t.Context(), w.p.Pool, []string{w.server})
	if err != nil || views[w.server].JSON().PreBackupId == nil || *views[w.server].JSON().PreBackupId != out.PreBackup.Id {
		t.Fatalf("polling lost pre-backup: %v", err)
	}
	var command string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM backups.operation_commands WHERE operation_id=$1`, out.Restore.Id).Scan(&command); err != nil {
		t.Fatal(err)
	}
	sender := &operationSender{}
	w.s.Sender = sender
	_ = w.s.DeliverOperation(t.Context(), command)
	if sender.cmd == nil || sender.cmd.GetRestoreBackup() == nil || sender.cmd.GetRestoreBackup().BackupId != target.Id {
		t.Fatal("ordinary restore delivery missing")
	}
}

// Task: TASK-0452 AC-03
func TestSafetyRestoreUnusableOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, state, code   string
		incomplete, deleted bool
		deletion            *string
		entries, ceiling    *int64
		want                apierrors.Code
	}{
		{name: "failed", state: "failed", code: "backup_interrupted", want: apierrors.BackupInterrupted},
		{name: "canceled", state: "failed", code: "operation_canceled", want: apierrors.OperationCanceled},
		{name: "uncertain", state: "uncertain", want: apierrors.BackupFailed},
		{name: "incomplete", state: "succeeded", incomplete: true, want: apierrors.BackupFailed},
		{name: "above-ceiling", state: "succeeded", entries: ptr(int64(11)), ceiling: ptr(int64(10)), want: apierrors.BackupTooLarge},
		{name: "deleted", state: "succeeded", deletion: ptr("pending"), want: apierrors.BackupNotReady},
		{name: "no-snapshot", state: "succeeded", want: apierrors.BackupNotReady},
		{name: "tombstone", state: "succeeded", deleted: true, want: apierrors.BackupNotReady},
		{name: "no-receipt", state: "succeeded", want: apierrors.BackupFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := opsWorld(t, 5)
			target := safetyTarget(t, w)
			out, err := w.s.RestoreWithSafetyBackup(t.Context(), w.subj, w.server, target.Id, "replace", false)
			if err != nil {
				t.Fatal(err)
			}
			err = db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
				var snapshot *string
				if tc.state == "succeeded" && tc.name != "no-snapshot" {
					snapshot = ptr(strings.Repeat("a", 64))
				}
				var deleted *time.Time
				if tc.deleted {
					deleted = ptr(w.p.Clock.Now())
				}
				if _, err := tx.Exec(t.Context(), `UPDATE backups.backups SET state=$2,error_code=nullif($3,''),incomplete=$4,deletion_state=$5,entries=$6,restorable_entry_ceiling=$7,snapshot_id=$8,safety_receipt=$9,deleted_at=$10 WHERE id=$1`, out.PreBackup.Id, tc.state, tc.code, tc.incomplete, tc.deletion, tc.entries, tc.ceiling, snapshot, tc.name != "no-receipt", deleted); err != nil {
					return err
				}
				return w.s.AfterBackupTx(t.Context(), tx, w.repositoryID(t))
			})
			if err != nil {
				t.Fatal(err)
			}
			state, fence, commands, failures := safetyState(t, w, out.Restore.Id)
			if state != "failed" || fence != nil || commands != 0 || failures != 1 {
				t.Fatalf("unsafe failure: %s %v %d %d", state, fence, commands, failures)
			}
			var code string
			var kept int
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT error_code,(SELECT count(*) FROM backups.backups WHERE id=$2) FROM backups.restores WHERE id=$1`, out.Restore.Id, out.PreBackup.Id).Scan(&code, &kept); err != nil || code != string(tc.want) || kept != 1 {
				t.Fatalf("failure/retention: %s %d %v", code, kept, err)
			}
			// Replayed completions cannot enqueue or record the failure twice.
			if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error { return w.s.AfterBackupTx(t.Context(), tx, w.repositoryID(t)) }); err != nil {
				t.Fatal(err)
			}
			_, _, commands, failures = safetyState(t, w, out.Restore.Id)
			if commands != 0 || failures != 1 {
				t.Fatal("completion was not idempotent")
			}
		})
	}
}

func (w *world) repositoryID(t *testing.T) string {
	t.Helper()
	var id string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM backups.repositories WHERE server_id=$1`, w.server).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Task: TASK-0452 AC-03
func TestSafetyRestoreRechecksAfterPreBackup(t *testing.T) {
	w := opsWorld(t, 5)
	target := safetyTarget(t, w)
	out, err := w.s.RestoreWithSafetyBackup(t.Context(), w.subj, w.server, target.Id, "replace", false)
	if err != nil {
		t.Fatal(err)
	}
	cmd := w.deliverBackup(t, out.PreBackup)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET maintenance_mode=true WHERE id=$1`, w.node); err != nil {
		t.Fatal(err)
	}
	w.succeedBackup(t, out.PreBackup, cmd, false)
	state, fence, commands, failures := safetyState(t, w, out.Restore.Id)
	if state != "failed" || fence != nil || commands != 0 || failures != 1 {
		t.Fatal("restore ignored maintenance change")
	}
}

// Task: TASK-0452 AC-03
func TestSafetyRestoreRejectsIncompleteOrFailedReceipt(t *testing.T) {
	for _, incomplete := range []bool{false, true} {
		t.Run(fmt.Sprint(incomplete), func(t *testing.T) {
			w := opsWorld(t, 5)
			target := safetyTarget(t, w)
			out, err := w.s.RestoreWithSafetyBackup(t.Context(), w.subj, w.server, target.Id, "replace", false)
			if err != nil {
				t.Fatal(err)
			}
			cmd := w.deliverBackup(t, out.PreBackup)
			if incomplete {
				w.succeedBackup(t, out.PreBackup, cmd, true)
			} else {
				result := paneltest.ResultMsg(cmd.CommandId, "backup_failed")
				result.CompletedAt = timestamppb.New(w.p.Clock.Now())
				if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}); err != nil {
					t.Fatal(err)
				}
			}
			state, fence, commands, failures := safetyState(t, w, out.Restore.Id)
			if state != "failed" || fence != nil || commands != 0 || failures != 1 {
				t.Fatal("unusable receipt started restore")
			}
		})
	}
}

// Task: TASK-0452 AC-03
func TestSafetyRestoreCompoundPermissionsAndQuota(t *testing.T) {
	w := opsWorld(t, 5)
	target := safetyTarget(t, w)
	for _, tc := range []struct {
		scopes []string
		locked bool
	}{
		{[]string{"server.details.read", "server.backups.create"}, false},
		{[]string{"server.details.read", "server.backups.restore"}, false},
		{[]string{"server.details.read", "server.backups.restore", "server.backups.create"}, true},
	} {
		sub := authz.NewKeySubject(w.subj.UserID, ids.New(ids.Key), authz.AccountKey, tc.scopes, true)
		if _, err := w.s.RestoreWithSafetyBackup(t.Context(), sub, w.server, target.Id, "replace", tc.locked); problem.CodeOf(err) != apierrors.Forbidden {
			t.Fatalf("compound permission: %v", err)
		}
	}
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET backup_limit=1 WHERE id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.RestoreWithSafetyBackup(t.Context(), w.subj, w.server, target.Id, "replace", false); problem.CodeOf(err) != apierrors.BackupLimitReached {
		t.Fatalf("quota: %v", err)
	}
	var count int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM backups.restores WHERE server_id=$1`, w.server).Scan(&count); err != nil || count != 0 {
		t.Fatal("failed admission left restore")
	}
}

func comparisonCommand(t *testing.T, w *world, id string) *daemonv1.Command {
	t.Helper()
	var command string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM backups.operation_commands WHERE operation_id=$1`, id).Scan(&command); err != nil {
		t.Fatal(err)
	}
	sender := &operationSender{}
	w.s.Sender = sender
	_ = w.s.DeliverOperation(t.Context(), command)
	if sender.cmd == nil || sender.cmd.GetCompareBackup() == nil {
		t.Fatal("comparison was not sent")
	}
	if sender.cmd.GetCompareBackup().ComparisonId != id || !ids.Valid(ids.BackupComparison, id) {
		t.Fatal("the public comparison identity must remain bcm_")
	}
	if sender.node != w.node || sender.epoch != 1 || sender.cmd.GetCompareBackup().MaxEntries != 1000000 || sender.cmd.ExpiresAt.AsTime().After(w.p.Clock.Now().Add(time.Minute)) {
		t.Fatal("comparison delivery bounds")
	}
	var attempt, leaseAttempt string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT c.attempt_id,l.attempt_id FROM backups.operation_commands c JOIN backups.repository_leases l ON l.id=c.lease_id WHERE c.id=$1`, command).Scan(&attempt, &leaseAttempt); err != nil {
		t.Fatal(err)
	}
	if attempt != command || leaseAttempt != command {
		t.Fatalf("comparison attempt must be command-bound: %s %s, command %s", attempt, leaseAttempt, command)
	}
	return sender.cmd
}

// Task: TASK-0452 AC-02
// Task: TASK-0452 AC-04
func TestComparisonLifecycleAndUnsupportedDevDaemon(t *testing.T) {
	w := opsWorld(t, 5)
	b := safetyTarget(t, w)
	ctx := t.Context()
	if _, err := w.p.Pool.Exec(ctx, `UPDATE infra.nodes SET daemon_version='dev',contract_version=$2 WHERE id=$1`, w.node, infra.PreviousContractVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.CreateComparison(ctx, w.subj, w.server, b.Id); problem.CodeOf(err) != apierrors.FeatureUnavailable {
		t.Fatalf("previous-minor command would be stripped: %v", err)
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE infra.nodes SET contract_version=$2 WHERE id=$1`, w.node, infra.ContractVersion); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"0.91.99", "0.92.0", "dev"} {
		if _, err := w.p.Pool.Exec(ctx, `UPDATE infra.nodes SET daemon_version=$2 WHERE id=$1`, w.node, version); err != nil {
			t.Fatal(err)
		}
		c, err := w.s.CreateComparison(ctx, w.subj, w.server, b.Id)
		if version == "0.91.99" {
			if problem.CodeOf(err) != apierrors.FeatureUnavailable {
				t.Fatal(err)
			}
			var commands int
			if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM backups.operation_commands WHERE server_id=$1 AND operation='compare'`, w.server).Scan(&commands); err != nil || commands != 0 {
				t.Fatal("outdated release queued a command", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		again, err := w.s.CreateComparison(ctx, w.subj, w.server, b.Id)
		if err != nil || again.Id != c.Id {
			t.Fatal("pending comparison not reused")
		}
		cmd := comparisonCommand(t, w, c.Id)
		leaseEvent := &daemonv1.LeaseEvent{LeaseId: cmd.GetCompareBackup().GetLease().GetLeaseId(), RepositoryId: cmd.GetCompareBackup().GetRepository().GetRepositoryId(), AttemptId: cmd.CommandId, Epoch: 1, Kind: daemonv1.LeaseEventKind_LEASE_EVENT_KIND_STARTED, At: timestamppb.New(w.p.Clock.Now()), Deadline: timestamppb.New(w.p.Clock.Now().Add(time.Minute))}
		if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return w.s.ApplyLeaseEventTx(ctx, tx, w.node, 1, 1, leaseEvent) }); err != nil {
			t.Fatal(err)
		}
		var leaseState string
		if err := w.p.Pool.QueryRow(ctx, `SELECT state FROM backups.repository_leases WHERE id=$1`, leaseEvent.LeaseId).Scan(&leaseState); err != nil || leaseState != "started" {
			t.Fatalf("command-bound lease event was not applied: %s %v", leaseState, err)
		}
		result := paneltest.ResultMsg(cmd.CommandId, "")
		result.CompletedAt = timestamppb.New(w.p.Clock.Now())
		if version == "dev" {
			result = paneltest.ResultMsg(cmd.CommandId, "validation_failed")
		} else {
			result.CompareBackup = &daemonv1.CompareBackupOutcome{Complete: true, Changed: 1, TypeChanged: 1}
		}
		result.CompletedAt = timestamppb.New(w.p.Clock.Now())
		// A result from another node is never applied.
		other := w.p.EnrollNode("foreign-compare-" + version)
		if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
			found, err := w.s.ApplyOperationResultTx(ctx, tx, other.NodeID, 1, result)
			if found {
				t.Error("foreign result accepted")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.p.App.NodeLink.Process(ctx, w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}); err != nil {
			t.Fatal(err)
		}
		got, err := w.s.Comparison(ctx, w.subj, w.server, b.Id)
		if err != nil {
			t.Fatal(err)
		}
		if version == "dev" {
			if got.State != "failed" || got.ErrorType == nil || *got.ErrorType != "urn:halvo:problem:feature_unavailable" {
				t.Fatalf("unknown command shape: %+v", got)
			}
			res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + w.server + "/backups/" + b.Id + "/comparison", Cookie: w.cookie})
			if res.Status != http.StatusOK {
				t.Fatalf("frozen GET: %d %s", res.Status, res.Body)
			}
			if _, err := w.s.CreateComparison(ctx, w.subj, w.server, b.Id); problem.CodeOf(err) != apierrors.FeatureUnavailable {
				t.Fatalf("cached unsupported: %v", err)
			}
			res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.server + "/backups/" + b.Id + "/comparison", Cookie: w.cookie})
			if res.Status != http.StatusServiceUnavailable || res.Code() != string(apierrors.FeatureUnavailable) {
				t.Fatalf("unsupported POST: %d %s", res.Status, res.Body)
			}
		} else if got.State != "succeeded" || got.Result == nil || got.Result.TypeChanged != 1 {
			t.Fatalf("result lost: %+v", got)
		}
	}
	// This is the persisted Hello projection of an upgraded/reconnected node.
	if _, err := w.p.Pool.Exec(ctx, `UPDATE infra.nodes SET daemon_version='0.92.1',hello_session=hello_session+1 WHERE id=$1`, w.node); err != nil {
		t.Fatal(err)
	}
	c, err := w.s.CreateComparison(ctx, w.subj, w.server, b.Id)
	if err != nil || c.State != "pending" {
		t.Fatalf("upgrade stayed unavailable: %v", err)
	}
	cmd := comparisonCommand(t, w, c.Id)
	result := paneltest.ResultMsg(cmd.CommandId, "validation_failed")
	result.CompletedAt = timestamppb.New(w.p.Clock.Now())
	result.CompareBackup = &daemonv1.CompareBackupOutcome{}
	if _, err := w.p.App.NodeLink.Process(ctx, w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}); err != nil {
		t.Fatal(err)
	}
	got, err := w.s.Comparison(ctx, w.subj, w.server, b.Id)
	if err != nil || got.ErrorType == nil || *got.ErrorType != "urn:halvo:problem:validation_failed" {
		t.Fatalf("W3 failure confused with unsupported command: %+v %v", got, err)
	}
	w.p.Clock.Advance(15 * time.Minute)
	if _, err := w.s.Comparison(ctx, w.subj, w.server, b.Id); problem.CodeOf(err) != apierrors.NotFound {
		t.Fatalf("result lifetime: %v", err)
	}
}

// Task: TASK-0452 AC-02
func TestComparisonConcurrentRateLimitAndRefusals(t *testing.T) {
	w := opsWorld(t, 5)
	b := safetyTarget(t, w)
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[string]bool{}
	for range 8 {
		wg.Go(func() {
			c, err := w.s.CreateComparison(t.Context(), w.subj, w.server, b.Id)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
			} else {
				seen[c.Id] = true
			}
		})
	}
	wg.Wait()
	if len(seen) != 1 {
		t.Fatal("more than one running comparison")
	}
	other := ids.New(ids.Backup)
	if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,created_at) VALUES($1,$2,$3,'other','succeeded',$4,$5)`, other, w.repositoryID(t), w.server, strings.Repeat("c", 64), w.p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.CreateComparison(t.Context(), w.subj, w.server, other); problem.CodeOf(err) != apierrors.RateLimited {
		t.Fatalf("second running backup: %v", err)
	}
	for i := 1; i < 10; i++ {
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.comparisons SET state='failed' WHERE server_id=$1`, w.server); err != nil {
			t.Fatal(err)
		}
		if _, err := w.s.CreateComparison(t.Context(), w.subj, w.server, b.Id); err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.comparisons SET state='failed' WHERE server_id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.CreateComparison(t.Context(), w.subj, w.server, b.Id); problem.CodeOf(err) != apierrors.RateLimited {
		t.Fatalf("hourly limit: %v", err)
	}
	for _, tc := range []struct {
		sql  string
		want apierrors.Code
	}{
		{`UPDATE servers.servers SET restore_state='pending' WHERE id=$1`, apierrors.ServerRestoring},
		{`UPDATE servers.servers SET restore_state=NULL,install_state='running' WHERE id=$1`, apierrors.ServerInstalling},
		{`UPDATE servers.servers SET install_state='skipped',suspended_at=now() WHERE id=$1`, apierrors.ServerSuspended},
	} {
		if _, err := w.p.Pool.Exec(t.Context(), tc.sql, w.server); err != nil {
			t.Fatal(err)
		}
		if _, err := w.s.CreateComparison(t.Context(), w.subj, w.server, b.Id); problem.CodeOf(err) != tc.want {
			t.Fatalf("refusal %s: %v", tc.want, err)
		}
	}
}

// Task: TASK-0452 AC-02
func TestComparisonAdmissionRefusalsAndPermissions(t *testing.T) {
	w := opsWorld(t, 5)
	b := safetyTarget(t, w)
	repo := w.repositoryID(t)
	ctx := t.Context()
	for _, tc := range []struct {
		name, query string
		arg         string
		want        apierrors.Code
	}{
		{"maintenance", `UPDATE infra.nodes SET maintenance_mode=true WHERE id=$1`, w.node, apierrors.NodeMaintenance},
		{"offline", `UPDATE infra.nodes SET maintenance_mode=false,last_seen_at=NULL WHERE id=$1`, w.node, apierrors.NodeOffline},
		{"no-snapshot", `UPDATE backups.backups SET snapshot_id=NULL WHERE id=$1`, b.Id, apierrors.BackupNotReady},
		{"deleting", `UPDATE backups.backups SET deletion_state='pending' WHERE id=$1`, b.Id, apierrors.BackupNotReady},
		{"repository-deleting", `UPDATE backups.repositories SET delete_requested=true WHERE id=$1`, repo, apierrors.BackupRepositoryBusy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := w.p.Pool.Exec(ctx, `UPDATE infra.nodes SET maintenance_mode=false,last_seen_at=$2 WHERE id=$1`, w.node, w.p.Clock.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.backups SET snapshot_id=$2,deletion_state=NULL WHERE id=$1`, b.Id, strings.Repeat("b", 64)); err != nil {
				t.Fatal(err)
			}
			if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.repositories SET delete_requested=false WHERE id=$1`, repo); err != nil {
				t.Fatal(err)
			}
			if _, err := w.p.Pool.Exec(ctx, tc.query, tc.arg); err != nil {
				t.Fatal(err)
			}
			if _, err := w.s.CreateComparison(ctx, w.subj, w.server, b.Id); problem.CodeOf(err) != tc.want {
				t.Fatalf("refusal: %v", err)
			}
		})
	}
	sub := authz.NewKeySubject(w.subj.UserID, ids.New(ids.Key), authz.AccountKey, []string{"server.details.read", "server.backups.read"}, true)
	if _, err := w.s.CreateComparison(ctx, sub, w.server, b.Id); problem.CodeOf(err) != apierrors.Forbidden {
		t.Fatalf("create permission: %v", err)
	}
	if _, err := w.s.Comparison(ctx, sub, w.server, b.Id); problem.CodeOf(err) != apierrors.Forbidden {
		t.Fatalf("read permission: %v", err)
	}
	var count int
	if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM backups.comparisons WHERE server_id=$1`, w.server).Scan(&count); err != nil || count != 0 {
		t.Fatal("refusal created a comparison")
	}
}

// Task: TASK-0452 AC-02
func TestComparisonMalformedResultAndDeadline(t *testing.T) {
	w := opsWorld(t, 5)
	b := safetyTarget(t, w)
	for _, malformed := range []bool{true, false} {
		c, err := w.s.CreateComparison(t.Context(), w.subj, w.server, b.Id)
		if err != nil {
			t.Fatal(err)
		}
		cmd := comparisonCommand(t, w, c.Id)
		if malformed {
			result := paneltest.ResultMsg(cmd.CommandId, "")
			result.CompletedAt = timestamppb.New(w.p.Clock.Now())
			result.CompareBackup = &daemonv1.CompareBackupOutcome{TopLevel: []*daemonv1.CompareTopLevel{{Name: "../hostile"}}}
			if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}); err != nil {
				t.Fatal(err)
			}
		} else {
			if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, paneltest.Accepted(cmd.CommandId, w.p.Clock.Now().Add(time.Minute))); err != nil {
				t.Fatal(err)
			}
			w.p.Clock.Advance(61 * time.Second)
			if err := w.s.SweepOperations(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		got, err := w.s.Comparison(t.Context(), w.subj, w.server, b.Id)
		if err != nil || got.State != "failed" || got.Result != nil || got.ErrorType == nil {
			t.Fatalf("invalid/expired comparison: %+v %v", got, err)
		}
		want := "urn:halvo:problem:backup_failed"
		if !malformed {
			want = "urn:halvo:problem:command_expired"
		}
		if *got.ErrorType != want {
			t.Fatalf("error %s, want %s", *got.ErrorType, want)
		}
	}
}

// Task: TASK-0452 AC-02
func TestComparisonQueuedDeletionDoesNotLeakLease(t *testing.T) {
	w := opsWorld(t, 5)
	b := safetyTarget(t, w)
	c, err := w.s.CreateComparison(t.Context(), w.subj, w.server, b.Id)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.Delete(t.Context(), w.subj, w.server, b.Id, false); err != nil {
		t.Fatal(err)
	}
	var command string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT id FROM backups.operation_commands WHERE operation_id=$1`, c.Id).Scan(&command); err != nil {
		t.Fatal(err)
	}
	sender := &operationSender{}
	w.s.Sender = sender
	if err := w.s.DeliverOperation(t.Context(), command); err != nil {
		t.Fatal(err)
	}
	got, err := w.s.Comparison(t.Context(), w.subj, w.server, b.Id)
	if err != nil || got.State != "failed" || got.ErrorType == nil || *got.ErrorType != "urn:halvo:problem:backup_not_ready" {
		t.Fatalf("queued deletion refusal: %+v %v", got, err)
	}
	var leases int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM backups.repository_leases WHERE attempt_id=$1`, command).Scan(&leases); err != nil {
		t.Fatal(err)
	}
	if leases != 0 || sender.cmd != nil {
		t.Fatalf("refusal left %d leases or sent a command", leases)
	}
}

// Task: TASK-0452 AC-01
func TestSafetyMigrationUpDown(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 112); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := provider.UpTo(ctx, 114); err != nil {
			t.Fatal(err)
		}
		var table *string
		if err := pool.QueryRow(ctx, `SELECT to_regclass('backups.comparisons')::text`).Scan(&table); err != nil || table == nil {
			t.Fatal("comparison schema missing", err)
		}
		if _, err := provider.DownTo(ctx, 112); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `SELECT to_regclass('backups.comparisons')::text`).Scan(&table); err != nil || table != nil {
			t.Fatal("comparison schema remains", err)
		}
	}
}
