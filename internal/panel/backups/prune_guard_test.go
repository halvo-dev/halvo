package backups_test

import (
	"slices"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
)

// T-K01: every panel prune of a gateway repository runs under a node-upload
// freeze, after the repository matched the panel's records and restic check;
// a duplicate blob requires every pack to be read. A refusal flags the
// repository, never prunes and is settled (the job does not fail); an
// unreachable target is not evidence and only fails the attempt.
func TestPruneGuardRefusesUnverifiedRepository(t *testing.T) {
	w := setup(t)
	r := w.repository(t)
	ctx := t.Context()
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	g := w.s.Gateway.(*gateway)
	known := strings.Repeat("d", 64)
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,created_at) VALUES($1,$2,$3,'known','succeeded',$4,$5)`, ids.New(ids.Backup), r.ID, w.server, known, w.p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	// A forgotten backup's snapshot is not expected in the repository.
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,created_at,deletion_state) VALUES($1,$2,$3,'forgotten','succeeded',$4,$5,'pending')`, ids.New(ids.Backup), r.ID, w.server, strings.Repeat("f", 64), w.p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	flag := func() (reason *string) {
		t.Helper()
		if err := w.p.Pool.QueryRow(ctx, `SELECT integrity_refusal FROM backups.repositories WHERE id=$1`, r.ID).Scan(&reason); err != nil {
			t.Fatal(err)
		}
		return reason
	}
	pruneOK := func() (ok bool) {
		t.Helper()
		if err := w.p.Pool.QueryRow(ctx, `SELECT ok FROM backups.maintenance_results WHERE repository_id=$1 AND operation='prune'`, r.ID).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	run := func(t *testing.T, wantCalls []string, wantErr bool) {
		t.Helper()
		w.runner.calls, g.frozen = nil, nil
		err := w.s.Work(ctx, backups.JobArgs{Operation: "prune", RepositoryID: r.ID})
		if (err != nil) != wantErr {
			t.Fatalf("prune job: %v", err)
		}
		if !slices.Equal(w.runner.calls, wantCalls) {
			t.Fatalf("calls %q, want %q", w.runner.calls, wantCalls)
		}
		// The freeze precedes every check and ends after prune, also on refusal.
		if !slices.Equal(g.frozen, []string{"freeze:" + r.ID, "thaw:" + r.ID}) {
			t.Fatalf("freeze %q", g.frozen)
		}
	}
	verified := []string{"check:", "list-blobs", "prune"}

	t.Run("known snapshot missing", func(t *testing.T) {
		run(t, nil, false)
		if got := flag(); got == nil || *got != backups.IntegritySnapshotMissing || pruneOK() {
			t.Fatalf("flag %v", got)
		}
	})
	w.runner.snapshots[known] = backups.Snapshot{ID: known}
	t.Run("verified prune clears the flag", func(t *testing.T) {
		run(t, verified, false)
		if got := flag(); got != nil || !pruneOK() {
			t.Fatalf("flag %v", *got)
		}
	})
	t.Run("structural check fails", func(t *testing.T) {
		w.runner.checkErr = map[string]error{restic.CheckStructure: &restic.Error{Code: apierrors.BackupFailed, ExitCode: 1}}
		run(t, []string{"check:"}, false)
		if got := flag(); got == nil || *got != backups.IntegrityCheckFailed || pruneOK() {
			t.Fatalf("flag %v", got)
		}
	})
	t.Run("duplicate blob, every pack verified", func(t *testing.T) {
		w.runner.checkErr, w.runner.duplicate = nil, true
		run(t, []string{"check:", "list-blobs", "check:all", "prune"}, false)
		if got := flag(); got != nil || !pruneOK() {
			t.Fatalf("flag %v", *got)
		}
	})
	t.Run("duplicate blob, a pack is not what the index claims", func(t *testing.T) {
		prunes := w.runner.prunes
		w.runner.checkErr = map[string]error{restic.CheckAllData: &restic.Error{Code: apierrors.BackupFailed, ExitCode: 1}}
		run(t, []string{"check:", "list-blobs", "check:all"}, false)
		if got := flag(); got == nil || *got != backups.IntegrityReadDataFailed || pruneOK() || w.runner.prunes != prunes {
			t.Fatalf("flag %v", got)
		}
	})
	t.Run("unreachable target is no evidence", func(t *testing.T) {
		w.runner.checkErr = map[string]error{restic.CheckAllData: &restic.Error{Code: apierrors.BackupTargetUnavailable, ExitCode: 10}}
		run(t, []string{"check:", "list-blobs", "check:all"}, true)
		// The earlier refusal stays until a verification passes.
		if got := flag(); got == nil || *got != backups.IntegrityReadDataFailed {
			t.Fatalf("flag %v", got)
		}
	})
	t.Run("repository deletion prunes only after the guard", func(t *testing.T) {
		w.runner.checkErr = map[string]error{restic.CheckAllData: &restic.Error{Code: apierrors.BackupFailed, ExitCode: 1}}
		w.runner.calls, g.frozen = nil, nil
		if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.backups SET deleted_at=now(),deletion_state=NULL WHERE repository_id=$1`, r.ID); err != nil {
			t.Fatal(err)
		}
		delete(w.runner.snapshots, known)
		if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.repositories SET delete_requested=true WHERE id=$1`, r.ID); err != nil {
			t.Fatal(err)
		}
		if err := w.s.Work(ctx, backups.JobArgs{Operation: "delete_repository", RepositoryID: r.ID}); err == nil {
			t.Fatal("repository deleted although prune was refused")
		}
		if slices.Contains(w.runner.calls, "prune") || !slices.Equal(g.frozen, []string{"freeze:" + r.ID, "thaw:" + r.ID}) {
			t.Fatalf("calls %q freeze %q", w.runner.calls, g.frozen)
		}
		var exists bool
		if err := w.p.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.repositories WHERE id=$1)`, r.ID).Scan(&exists); err != nil || !exists {
			t.Fatal("repository row removed")
		}
	})
}
