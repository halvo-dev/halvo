package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type actorComparisonRunner struct {
	backup.Runner
	release <-chan struct{}
}

func (r actorComparisonRunner) Ls(ctx context.Context, _ restic.Repo, _ string, _ int, visit func(restic.ListEntry) error) error {
	if r.release != nil {
		select {
		case <-r.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return visit(restic.ListEntry{Path: "/data/old", Type: "file", Size: 7})
}

func actorComparisonCommand(server, repository string) *daemonv1.Command {
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)), Action: &daemonv1.Command_CompareBackup{CompareBackup: &daemonv1.CompareBackup{ComparisonId: "bcm_" + strings.TrimPrefix(ids.New(ids.Command), "cmd_"), ServerId: server, BackupId: ids.New(ids.Backup), SnapshotId: strings.Repeat("a", 64), Repository: &daemonv1.RepositoryAccess{RepositoryId: repository, Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL, Password: "public-test-password"}, Lease: &daemonv1.RepositoryLease{LeaseId: ids.New(ids.RepositoryLease), DurationSeconds: 3600}, MaxEntries: 1_000_000}}}
}

// Task: TASK-0453 AC-02
// Task: TASK-0453 AC-04
func TestComparisonDispatchReadOnlyAndJournalReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, false)
		defer h.close()
		data, repos := t.TempDir(), t.TempDir()
		repoID := ids.New(ids.BackupRepository)
		if err := os.Mkdir(filepath.Join(repos, repoID), 0700); err != nil {
			t.Fatal(err)
		}
		release := make(chan struct{})
		svc, err := backup.New(t.Context(), backup.Options{Store: h.s, BackupsDir: repos, Groups: restoreGroups{t.TempDir()}, Factory: func(m backup.Mounts, _ *os.File) (backup.Runner, func(), error) {
			if m.Data != nil || m.Meta != nil || !m.ReadOnlyRepository {
				t.Error("comparison has writable repository or live data")
			}
			return actorComparisonRunner{release: release}, func() {}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		defer svc.Close()
		h.m.options.Backups = svc
		owner := fs.Owner{UID: os.Getuid(), GID: os.Getgid()}
		if owner.UID == 0 {
			owner = fs.Owner{UID: 988, GID: 988}
		}
		h.m.options.Egg.Roots = func(ctx context.Context, _ string, _ int64) (*fs.Root, error) {
			return fs.New(ctx, data, fs.Config{QuotaBytes: 64 << 20, Options: fs.Options{Owner: owner}})
		}
		if _, err = h.m.Submit(t.Context(), actorComparisonCommand(ids.New(ids.Server), repoID)); runtime.Code(err) != "backup_wrong_node" {
			t.Fatal(err)
		}
		h.m.mu.Lock()
		a := h.m.newActor(&store.Server{ID: h.spec.ServerId, VolumeReady: true, DataDir: true})
		h.m.actors[h.spec.ServerId] = a
		h.m.start(a)
		h.m.mu.Unlock()
		cmd := actorComparisonCommand(h.spec.ServerId, repoID)
		accepted, err := h.m.Submit(t.Context(), cmd)
		if err != nil || accepted.GetCommandAccepted() == nil || time.Until(accepted.GetCommandAccepted().GetExecutionDeadline().AsTime()) != time.Minute {
			t.Fatal(accepted, err)
		}
		synctest.Wait()
		if duplicate, e := h.m.Submit(t.Context(), cmd); e != nil || !proto.Equal(accepted, duplicate) {
			t.Fatal(duplicate, e)
		}
		if _, err = h.m.Submit(t.Context(), actorComparisonCommand(h.spec.ServerId, repoID)); runtime.Code(err) != "rate_limited" {
			t.Fatal(err)
		}
		release <- struct{}{}
		synctest.Wait()
		row := h.result(t, cmd)
		if row.Phase != "done" || row.Backup.ID != cmd.CommandId || row.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || !row.Result().GetCompareBackup().GetComplete() || row.Result().GetCompareBackup().GetOnlyInBackup() != 1 {
			t.Fatal(row.Result())
		}
		if result, e := h.m.Submit(t.Context(), cmd); e != nil || !proto.Equal(result.GetCommandResult(), row.Result()) {
			t.Fatal(result, e)
		}
		hello, err := h.m.HelloSnapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, status := range hello.Commands {
			if status.CommandId == cmd.CommandId {
				found = status.AttemptId == cmd.CommandId && proto.Equal(status.Result, row.Result())
			}
		}
		if !found {
			t.Fatal("comparison receipt missing from Hello")
		}
		h.spec.Suspended = true
		if _, err = h.m.Submit(t.Context(), actorComparisonCommand(h.spec.ServerId, repoID)); runtime.Code(err) != "server_suspended" {
			t.Fatal(err)
		}
		h.spec.Suspended = false
		if err = h.s.SaveRestore(t.Context(), &store.RestoreJournal{ServerID: h.spec.ServerId, Failed: true}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err = h.m.Submit(t.Context(), actorComparisonCommand(h.spec.ServerId, repoID)); runtime.Code(err) != "server_restoring" {
			t.Fatal(err)
		}
		if err = h.s.ClearRestore(t.Context(), h.spec.ServerId, ""); err != nil {
			t.Fatal(err)
		}
		pending := actorComparisonCommand(h.spec.ServerId, repoID)
		if _, err = h.m.Submit(t.Context(), pending); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err = a.call(t.Context(), func() error { a.record.State = daemonv1.ServerState_SERVER_STATE_OFFLINE; return nil }); err != nil {
			t.Fatal(err)
		}
		restore := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_RestoreBackup{RestoreBackup: &daemonv1.RestoreBackup{ServerId: h.spec.ServerId, RestoreId: ids.New(ids.Restore), BackupId: ids.New(ids.Backup), SnapshotId: strings.Repeat("a", 64), Repository: proto.Clone(cmd.GetCompareBackup().Repository).(*daemonv1.RepositoryAccess), Mode: daemonv1.RestoreMode_RESTORE_MODE_MERGE, RestoreSize: 1, Lease: &daemonv1.RepositoryLease{LeaseId: ids.New(ids.RepositoryLease), DurationSeconds: 3600}}}}
		if accepted, err = h.m.Submit(t.Context(), restore); err != nil || accepted.GetCommandAccepted() == nil {
			t.Fatalf("read-only comparison blocked restore: %v %v", accepted, err)
		}
		synctest.Wait()
		interrupted := h.result(t, pending).Result()
		if interrupted.GetErrorCode() != "operation_canceled" || interrupted.GetCompareBackup() == nil {
			t.Fatalf("restore did not cancel its stale comparison: %v", interrupted)
		}
	})
}
