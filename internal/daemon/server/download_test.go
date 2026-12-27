package server

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// AC: SPEC-0006 AC-15
func TestDownloadPreparationNodeBindingAndLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, false)
		defer h.close()
		b, err := backup.New(t.Context(), backup.Options{Store: h.s, BackupsDir: t.TempDir(), Groups: restoreGroups{t.TempDir()}, Factory: func(backup.Mounts, *os.File) (backup.Runner, func(), error) {
			t.Error("prepare started restic")
			return nil, func() {}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		h.m.options.Backups = b
		makeCommand := func(server string) *daemonv1.Command {
			return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_PrepareBackupDownload{PrepareBackupDownload: &daemonv1.PrepareBackupDownload{ServerId: server, BackupId: ids.New(ids.Backup), DownloadId: ids.New(ids.BackupDownload), TokenJti: strings.Repeat("a", 22), SnapshotId: strings.Repeat("b", 64), Repository: &daemonv1.RepositoryAccess{RepositoryId: ids.New(ids.BackupRepository), Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL, Password: "public-test"}, ExpiresAt: timestamppb.New(time.Now().Add(10 * time.Minute)), Lease: &daemonv1.RepositoryLease{LeaseId: ids.New(ids.RepositoryLease), DurationSeconds: 3600}}}}
		}
		if _, err = h.m.Submit(t.Context(), makeCommand(ids.New(ids.Server))); runtime.Code(err) != "backup_wrong_node" {
			t.Fatal(err)
		}
		h.m.mu.Lock()
		a := h.m.actors[h.spec.ServerId]
		if a == nil {
			a = h.m.newActor(&store.Server{ID: h.spec.ServerId, VolumeReady: true, DataDir: true})
			h.m.start(a)
		}
		h.m.mu.Unlock()
		if report, e := h.m.Submit(t.Context(), makeCommand(h.spec.ServerId)); e != nil || report.GetCommandResult().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal(report, e)
		}
		h.spec.Suspended = true
		if _, err = h.m.Submit(t.Context(), makeCommand(h.spec.ServerId)); runtime.Code(err) != "server_suspended" {
			t.Fatal(err)
		}
		h.spec.Suspended = false
		if err = h.s.SaveRestore(t.Context(), &store.RestoreJournal{ServerID: h.spec.ServerId, Failed: true}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err = h.m.Submit(t.Context(), makeCommand(h.spec.ServerId)); runtime.Code(err) != "server_restoring" {
			t.Fatal(err)
		}
	})
}

func TestDeletionPassesUnreadableRestoreFence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newDeleteHarness(t, false)
		defer h.close()
		h.m.Close()
		_ = h.s.Close()
		dir := t.TempDir()
		var err error
		h.s, err = store.Open(t.Context(), dir, 1)
		if err != nil {
			t.Fatal(err)
		}
		h.o.Store = h.s
		b, err := backup.New(t.Context(), backup.Options{Store: h.s, BackupsDir: t.TempDir(), Groups: restoreGroups{t.TempDir()}, Factory: func(backup.Mounts, *os.File) (backup.Runner, func(), error) { return nil, func() {}, nil }})
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		h.o.Backups = b
		h.m, err = New(t.Context(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		h.send(t, "create")
		raw, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = raw.Close() }()
		if _, err = raw.ExecContext(t.Context(), "INSERT INTO write_fences(server_id,data) VALUES (?,?)", h.spec.ServerId, "{"); err != nil {
			t.Fatal(err)
		}
		c := h.deleteNow(t, h.spec.ServerId)
		if c.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal(c.Result())
		}
		if j, e := h.s.RestoreFence(t.Context(), h.spec.ServerId); e != nil || j != nil {
			t.Fatal(j, e)
		}
	})
}

func TestRestoreOrphanRemountPreservesSpecLimit(t *testing.T) {
	h, _, _, release := restoreStartupFixture(t, true)
	defer release()
	j, err := h.s.RestoreFence(t.Context(), h.spec.ServerId)
	if err != nil {
		t.Fatal(err)
	}
	j.OriginalLimit, j.OriginalPolicy, j.Budget, j.Window = 0, 0, 0, 0
	if err = h.s.SaveRestore(t.Context(), j, nil); err != nil {
		t.Fatal(err)
	}
	v := &restoreVolumes{}
	h.o.Egg.Volumes = v
	h.m, err = New(t.Context(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	defer h.close()
	if v.limit != 256<<20 {
		t.Fatal("orphan remounted zero quota", v.limit)
	}
}

type lifecycleDownloadRunner struct {
	backup.Runner
	entered chan struct{}
}

func (r lifecycleDownloadRunner) Dump(ctx context.Context, _ restic.Repo, _, _ string, out io.Writer) error {
	close(r.entered)
	if _, err := io.WriteString(out, "active stream"); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

// AC: SPEC-0006 AC-15
func TestDeleteServerJoinsActiveBackupDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newDeleteHarness(t, false)
		defer h.close()
		entered := make(chan struct{})
		b, err := backup.New(t.Context(), backup.Options{Store: h.s, BackupsDir: t.TempDir(), Groups: restoreGroups{t.TempDir()}, Factory: func(backup.Mounts, *os.File) (backup.Runner, func(), error) {
			return lifecycleDownloadRunner{entered: entered}, func() {}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		h.m.options.Backups = b
		h.send(t, "create")
		h.m.mu.Lock()
		a := h.m.actors[h.spec.ServerId]
		h.m.mu.Unlock()
		if err = a.call(t.Context(), func() error { a.record.VolumeReady, a.record.DataDir = true, true; return a.commit(nil, nil) }); err != nil {
			t.Fatal(err)
		}
		d := &daemonv1.PrepareBackupDownload{ServerId: h.spec.ServerId, BackupId: ids.New(ids.Backup), DownloadId: ids.New(ids.BackupDownload), TokenJti: strings.Repeat("z", 22), SnapshotId: strings.Repeat("c", 64), Repository: &daemonv1.RepositoryAccess{RepositoryId: ids.New(ids.BackupRepository), Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL, Password: "public-test"}, ExpiresAt: timestamppb.New(time.Now().Add(10 * time.Minute)), Lease: &daemonv1.RepositoryLease{LeaseId: ids.New(ids.RepositoryLease), DurationSeconds: 3600}}
		wire := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_PrepareBackupDownload{PrepareBackupDownload: d}}
		if _, err = h.m.Submit(t.Context(), wire); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			done <- h.m.Download(t.Context(), d.ServerId, d.BackupId, d.TokenJti, io.Discard, func(string) {}, func() {})
		}()
		<-entered
		deleted := h.deleteNow(t, d.ServerId)
		if deleted.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal(deleted.Result())
		}
		select {
		case err = <-done:
			if err == nil {
				t.Fatal("deleted download completed")
			}
		default:
			t.Fatal("deletion returned before joining the download")
		}
		events, err := h.s.OperationEvents(t.Context(), 0, 128)
		if err != nil {
			t.Fatal(err)
		}
		var ended bool
		for _, e := range events {
			if e.GetLease().GetAttemptId() == d.DownloadId && e.GetLease().GetProcessEnded() {
				ended = true
			}
		}
		if !ended {
			t.Fatal("deletion purged before stream fencing", events)
		}
	})
}

// DropBackupExport reaches only the exports of servers on this node (S-04), in
// every lifecycle state, and an unknown backup succeeds.
//
// Task: TASK-0551 AC-02 (SPEC-0006 AC-70)
func TestDropBackupExportIsBoundToTheNode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newDeleteHarness(t, false)
		defer h.close()
		b, err := backup.New(t.Context(), backup.Options{Store: h.s, BackupsDir: t.TempDir(), Groups: restoreGroups{t.TempDir()}, Factory: func(backup.Mounts, *os.File) (backup.Runner, func(), error) {
			return nil, func() {}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		lifetime := time.Minute
		drop := func(server, id string) error {
			c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(lifetime)), Action: &daemonv1.Command_DropBackupExport{DropBackupExport: &daemonv1.DropBackupExport{ServerId: server, BackupId: id}}}
			report, err := h.m.Submit(t.Context(), c)
			if err == nil && (report.GetCommandResult().GetCommandId() != c.CommandId || report.GetCommandResult().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED) {
				t.Error(report)
			}
			return err
		}
		h.m.options.Backups = nil
		if err := drop(h.spec.ServerId, ids.New(ids.Backup)); runtime.Code(err) != "not_implemented" {
			t.Error(err)
		}
		h.m.options.Backups = b
		h.send(t, "create")
		h.m.mu.Lock()
		a := h.m.actors[h.spec.ServerId]
		h.m.mu.Unlock()
		if err = a.call(t.Context(), func() error { a.record.VolumeReady, a.record.DataDir = true, true; return a.commit(nil, nil) }); err != nil {
			t.Fatal(err)
		}
		h.spec.Suspended = true
		for _, tc := range []struct{ server, backup, code string }{
			{h.spec.ServerId, ids.New(ids.Backup), ""},
			{ids.New(ids.Server), ids.New(ids.Backup), "backup_wrong_node"},
			{h.spec.ServerId, "", "validation_failed"},
			{"", ids.New(ids.Backup), "validation_failed"},
			{h.spec.ServerId, "../" + ids.New(ids.Backup), "validation_failed"},
		} {
			if err := drop(tc.server, tc.backup); tc.code == "" && err != nil || tc.code != "" && runtime.Code(err) != tc.code {
				t.Errorf("%q %q: %v, want %q", tc.server, tc.backup, err, tc.code)
			}
		}
		for _, lifetime = range []time.Duration{0, time.Hour} {
			if err := drop(h.spec.ServerId, ids.New(ids.Backup)); runtime.Code(err) != "validation_failed" {
				t.Errorf("a command that expires in %v: %v", lifetime, err)
			}
		}
	})
}
