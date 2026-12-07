package backup

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// AC: SPEC-0006 AC-49
func TestMeasuredGrowthMonitorStopsWriterAtMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		c, b := f.attempt(t)
		root := backupRoot(t)
		if err := f.db.SetNodeSettings(t.Context(), &daemonv1.NodeSettings{BackupLocalMaxBytes: 1 << 20}); err != nil {
			t.Fatal(err)
		}
		f.r.block = true
		f.s.o.Hook = func(p string) error {
			if p == "before:backup" {
				return f.s.root.WriteFile(filepath.Join(f.repo.RepositoryId, "partial-pack"), make([]byte, 2<<20), 0600)
			}
			return nil
		}
		start := time.Now()
		out, err := f.s.Execute(t.Context(), c, b, root)
		if err != nil || out.GetErrorCode() != "backup_storage_limit" || time.Since(start) != time.Minute {
			t.Fatal(out, err, time.Since(start))
		}
		if len(f.g.fenced) == 0 {
			t.Fatal("growth stop did not fence")
		}
		// Leftover partial packs are charged; a retry cannot reset accounting.
		c, b = f.attempt(t)
		out, err = f.s.Execute(t.Context(), c, b, root)
		if err != nil || out.GetErrorCode() != "backup_storage_limit" {
			t.Fatal(out, err)
		}
	})
}

// AC: SPEC-0006 AC-14
// AC: SPEC-0006 AC-49
func TestGrowthReservationAndUsageReports(t *testing.T) {
	f := newFixture(t)
	if err := f.db.SetNodeSettings(t.Context(), &daemonv1.NodeSettings{BackupLocalMaxBytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.root.Mkdir(f.repo.RepositoryId, 0700); err != nil {
		t.Fatal(err)
	}
	if err := f.s.root.WriteFile(filepath.Join(f.repo.RepositoryId, "unknown-evidence"), make([]byte, 1234), 0600); err != nil {
		t.Fatal(err)
	}
	u, err := f.s.Measure(t.Context())
	if err != nil || u.UsedBytes < 1234 || u.MaxBytes != 1<<20 || u.QuotaEnforced || u.RepositoryCount != 1 {
		t.Fatal(u, err)
	}
	if reports := f.s.Reports(t.Context()); len(reports) != 1 || reports[0].GetBackupsDirUsage() == nil {
		t.Fatal("usage report absent")
	}
	if reports := f.s.Reports(t.Context()); len(reports) != 0 {
		t.Fatal("usage sampled too frequently")
	}
	f.s.o.Reserve = 1 << 62
	if _, err = f.s.admit(t.Context(), f.repo.RepositoryId, 1); runtime.Code(err) != "disk_reserve_exceeded" {
		t.Fatal(err)
	}
}

// AC: SPEC-0006 AC-15
// AC: SPEC-0006 AC-57
func TestManagementImplicitDeadlineAndNodeBinding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		if err := f.db.RegisterBackupRepository(t.Context(), f.repo.RepositoryId); err != nil {
			t.Fatal(err)
		}
		cmd := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Second)), Action: &daemonv1.Command_PruneRepository{PruneRepository: &daemonv1.PruneRepository{Repository: f.repo}}}
		f.r.block = true
		if _, err := f.s.Submit(t.Context(), cmd); err != nil {
			t.Fatal(err)
		}
		f.s.wg.Wait()
		row, err := f.db.Command(t.Context(), cmd.CommandId)
		if err != nil || row.Phase != "done" || row.Result().GetErrorCode() != "backup_timeout" {
			t.Fatal(row, err)
		}
		events, err := f.db.OperationEvents(t.Context(), 0, 128)
		if err != nil || len(events) != 2 || events[1].GetLease().GetAttemptId() != cmd.CommandId || events[1].GetLease().GetLeaseId() != "" || events[1].GetLease().GetKind() != daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE {
			t.Fatal(events, err)
		}
		if !events[1].GetLease().GetProcessEnded() || !slices.Contains(f.g.fenced, cmd.CommandId) {
			t.Fatal("expired prune reported before its process was fenced")
		}
		// The next exclusive operation can run only after the expired worker
		// returned and its durable process-end proof was recorded above.
		f.r.block = false
		next := proto.Clone(cmd).(*daemonv1.Command)
		next.CommandId = ids.New(ids.Command)
		next.ExpiresAt = timestamppb.New(time.Now().Add(time.Minute))
		if _, err := f.s.Submit(t.Context(), next); err != nil {
			t.Fatal(err)
		}
		f.s.wg.Wait()
		completed, err := f.db.Command(t.Context(), next.CommandId)
		if err != nil || completed.Phase != "done" || completed.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal("next prune did not complete after deadline fencing", completed, err)
		}
		other := proto.Clone(f.repo).(*daemonv1.RepositoryAccess)
		other.RepositoryId = ids.New(ids.BackupRepository)
		cmd.CommandId = ids.New(ids.Command)
		cmd.ExpiresAt = timestamppb.New(time.Now().Add(time.Minute))
		cmd.Action = &daemonv1.Command_PruneRepository{PruneRepository: &daemonv1.PruneRepository{Repository: other}}
		if _, err = f.s.Submit(t.Context(), cmd); runtime.Code(err) != "backup_wrong_node" {
			t.Fatal(err)
		}
	})
}

// AC: SPEC-0006 AC-14
func TestDeleteKeepsUnknownEvidenceAndIsIdempotent(t *testing.T) {
	f := newFixture(t)
	if err := f.s.root.Mkdir(f.repo.RepositoryId, 0700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(f.repo.RepositoryId, "unknown-evidence")
	if err := f.s.root.WriteFile(p, []byte("evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.s.deleteRepository(t.Context(), f.repo.RepositoryId); err == nil {
		t.Fatal("deleted unknown evidence")
	}
	if b, err := f.s.root.ReadFile(p); err != nil || string(b) != "evidence" {
		t.Fatal("evidence lost", err)
	}
	if err := f.s.root.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := f.s.root.Mkdir(filepath.Join(f.repo.RepositoryId, "snapshots"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := f.s.root.WriteFile(filepath.Join(f.repo.RepositoryId, "snapshots", strings.Repeat("a", 64)), []byte("snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.s.deleteRepository(t.Context(), f.repo.RepositoryId); err != nil {
		t.Fatal(err)
	}
	if err := f.s.deleteRepository(t.Context(), f.repo.RepositoryId); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "backups", f.repo.RepositoryId)); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestManagementDelegatesBoundedSnapshotsAndSample(t *testing.T) {
	f := newFixture(t)
	if err := f.s.root.Mkdir(f.repo.RepositoryId, 0700); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RegisterBackupRepository(t.Context(), f.repo.RepositoryId); err != nil {
		t.Fatal(err)
	}
	f.r.page = restic.SnapshotPage{Snapshots: []restic.Snapshot{{ID: strings.Repeat("a", 64), Time: time.Now()}}, Truncated: true, NextCursor: "opaque", CursorReset: true}
	row := f.run(t, f.command(t, &daemonv1.ListSnapshots{Repository: f.repo, Limit: 1000}))
	out := row.Result().GetSnapshots()
	if out == nil || !out.Truncated || !out.CursorReset || out.NextCursor != "opaque" || len(out.Snapshots) != 1 {
		t.Fatal(row.Result())
	}
	cmd := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_SampleRestore{SampleRestore: &daemonv1.SampleRestore{Repository: f.repo, SnapshotId: strings.Repeat("a", 64)}}}
	row = f.run(t, cmd)
	if !row.Result().GetManagement().GetSampleOk() || row.Result().GetManagement().GetSampleFiles() != 1 {
		t.Fatal(row.Result())
	}
}

func TestSnapshotCommandPaginates2500WithoutDroppingCursor(t *testing.T) {
	f := newFixture(t)
	if err := f.s.root.Mkdir(f.repo.RepositoryId, 0700); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RegisterBackupRepository(t.Context(), f.repo.RepositoryId); err != nil {
		t.Fatal(err)
	}
	for page := 0; page < 3; page++ {
		count := 1000
		if page == 2 {
			count = 500
		}
		p := restic.SnapshotPage{Truncated: page < 2}
		if page < 2 {
			p.NextCursor = fmt.Sprintf("cursor-%d", page+1)
		}
		for i := 0; i < count; i++ {
			p.Snapshots = append(p.Snapshots, restic.Snapshot{ID: fmt.Sprintf("%064x", page*1000+i), Time: time.Now()})
		}
		f.r.pages = append(f.r.pages, p)
	}
	cursor := ""
	total := 0
	for range 3 {
		row := f.run(t, f.command(t, &daemonv1.ListSnapshots{Repository: f.repo, Limit: 1000, Cursor: cursor}))
		if row.Result().GetErrorCode() != "" {
			t.Fatal(row.Result())
		}
		p := row.Result().GetSnapshots()
		total += len(p.GetSnapshots())
		cursor = p.GetNextCursor()
	}
	if total != 2500 || cursor != "" || len(f.r.cursors) != 3 || f.r.cursors[0] != "" || f.r.cursors[1] != "cursor-1" || f.r.cursors[2] != "cursor-2" {
		t.Fatal(total, cursor, f.r.cursors)
	}
}
