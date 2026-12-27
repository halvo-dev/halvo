package backups_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// AC: SPEC-0006 AC-27
func TestBackupReadResponsesDoNotExposeRepositorySecrets(t *testing.T) {
	w := opsWorld(t, 10)
	b := w.createBackup(t, false)
	cmd := w.deliverBackup(t, b)
	w.succeedBackup(t, b, cmd, false)
	access := cmd.GetBackupServer().GetRepository()
	if access.GetPassword() == "" || access.GetCredential() == "" {
		t.Fatal("secret scan requires both repository and gateway credentials")
	}
	for _, path := range []string{
		"/api/client/servers/" + w.server + "/backups",
		"/api/client/servers/" + w.server + "/backups/" + b.Id,
		"/api/application/backups",
		"/api/application/backups/" + b.Id + "/description",
		"/api/application/backups/suspicious",
		"/api/application/backup-targets",
		"/api/application/backup-targets/" + w.target,
		"/api/application/recovery",
	} {
		response := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: w.cookie})
		if response.Status != http.StatusOK {
			t.Fatalf("%s: %d", path, response.Status)
		}
		for _, secret := range []string{access.GetPassword(), access.GetCredential()} {
			if strings.Contains(string(response.Body), secret) || strings.Contains(w.p.Logs.String(), secret) {
				t.Fatalf("repository secret escaped through %s or logs", path)
			}
		}
	}
}

type verificationRunner struct {
	*runner
	sampleErr error
	sampled   []string
}

func (r *verificationRunner) VerifySample(_ context.Context, _ backups.Repo, snapshot string) error {
	r.sampled = append(r.sampled, snapshot)
	return r.sampleErr
}

// AC: SPEC-0006 AC-19
// AC: SPEC-0006 AC-56
func TestMonthlyVerificationSchedulingAndRecordedOutcomes(t *testing.T) {
	w := opsWorld(t, 10)
	r := w.repository(t)
	ctx := t.Context()
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	snapshot := strings.Repeat("a", 64)
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,created_at) VALUES($1,$2,$3,'sample','succeeded',$4,$5)`, ids.New(ids.Backup), r.ID, w.server, snapshot, w.p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	w.runner.snapshots[snapshot] = backups.Snapshot{ID: snapshot}
	runner := &verificationRunner{runner: w.runner}
	w.s.Runner = runner
	for _, operation := range []string{"check", "sample"} {
		for _, failed := range []bool{false, true} {
			runner.sampleErr = nil
			w.runner.checkErr = nil
			if failed {
				runner.sampleErr = errors.New("verification fault")
				w.runner.checkErr = map[string]error{"1/32": errors.New("check fault")}
			}
			err := w.s.Work(ctx, backups.JobArgs{Operation: operation, RepositoryID: r.ID})
			if (err != nil) != failed {
				t.Fatalf("%s failed=%v: %v", operation, failed, err)
			}
			var ok bool
			var checked time.Time
			if err := w.p.Pool.QueryRow(ctx, `SELECT ok,checked_at FROM backups.maintenance_results WHERE repository_id=$1 AND operation=$2`, r.ID, operation).Scan(&ok, &checked); err != nil || ok == failed || !checked.Equal(w.p.Clock.Now()) {
				t.Fatalf("%s outcome ok=%v at=%v: %v", operation, ok, checked, err)
			}
			var projected *bool
			if err := w.p.Pool.QueryRow(ctx, `SELECT CASE WHEN $2='sample' THEN last_sample_ok ELSE last_check_ok END FROM backups.repositories WHERE id=$1`, r.ID, operation).Scan(&projected); err != nil || projected == nil || *projected == failed {
				t.Fatalf("%s repository projection: %v", operation, err)
			}
		}
	}
	if len(runner.sampled) != 2 || runner.sampled[0] != snapshot || runner.sampled[1] != snapshot {
		t.Fatal("sample did not verify the recorded snapshot", runner.sampled)
	}
	countJobs := func() int {
		t.Helper()
		var count int
		if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind='backups.infrastructure' AND args->>'repository_id'=$1 AND args->>'operation' IN ('check','sample')`, r.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	before := countJobs()
	if err := w.s.Sweep(ctx); err != nil || countJobs() != before {
		t.Fatal("fresh verification was scheduled again", err)
	}
	w.p.Clock.Advance(30 * 24 * time.Hour)
	if err := w.s.Sweep(ctx); err != nil || countJobs() != before+2 {
		t.Fatal("monthly verification was not scheduled at its boundary", err)
	}
}

// AC: SPEC-0006 AC-19
func TestConcurrentExclusiveAdmissionsHaveOneWinner(t *testing.T) {
	w := setup(t)
	r := w.repository(t)
	start := make(chan struct{})
	done := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			done <- db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
				_, err := w.s.AcquireLeaseTx(t.Context(), tx, backups.Lease{RepositoryID: r.ID, NodeID: w.node, Epoch: 1, Kind: "exclusive", AttemptID: ids.New(ids.Command), Duration: backups.ExclusiveDuration("prune"), CommandExpiresAt: w.p.Clock.Now()})
				return err
			})
		}()
	}
	close(start)
	winners := 0
	for range 2 {
		if err := <-done; err == nil {
			winners++
		} else if problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatalf("%d concurrent prunes admitted", winners)
	}
}

// AC: SPEC-0006 AC-57
func TestPruneWaitsForOldEpochLeaseUntilFenced(t *testing.T) {
	w := opsWorld(t, 10)
	r := w.repository(t)
	ctx := t.Context()
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	attempt := ids.New(ids.BackupAttempt)
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		_, err := w.s.AcquireLeaseTx(ctx, tx, backups.Lease{RepositoryID: r.ID, NodeID: w.node, Epoch: 1, Kind: "backup", AttemptID: attempt, Duration: time.Hour, CommandExpiresAt: w.p.Clock.Now().Add(time.Minute)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	oldCredential := append([]byte{}, r.Credential...)
	restarted, err := backups.NewService(w.s.Deps)
	if err != nil {
		t.Fatal(err)
	}
	for _, reenroll := range []bool{false, true} {
		if reenroll {
			if _, err := w.p.Pool.Exec(ctx, `UPDATE infra.nodes SET enrollment_epoch=2 WHERE id=$1`, w.node); err != nil {
				t.Fatal(err)
			}
			if err := restarted.Work(ctx, backups.JobArgs{Operation: "epoch_rotate", RepositoryID: r.ID}); err != nil {
				t.Fatal(err)
			}
			updated, err := restarted.Repository(ctx, nil, r.ID)
			if err != nil || string(oldCredential) == string(updated.Credential) {
				t.Fatal("re-enrollment did not rotate the credential", err)
			}
		}
		if err := restarted.Work(ctx, backups.JobArgs{Operation: "prune", RepositoryID: r.ID}); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
			t.Fatalf("old lease stopped blocking after restart/reenroll=%v: %v", reenroll, err)
		}
	}
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return restarted.FenceAttemptTx(ctx, tx, w.node, 2, "", attempt) }); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Work(ctx, backups.JobArgs{Operation: "prune", RepositoryID: r.ID}); err != nil {
		t.Fatal("fence proof did not unblock prune", err)
	}
}
