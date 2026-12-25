package server

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// fakeDeleter counts the deletions; with block set they run until it is
// closed or the command is canceled.
type fakeDeleter struct {
	mu      sync.Mutex
	calls   [][]string
	servers []string
	results []fileops.DeletedPath
	err     error
	block   chan struct{}
}

func (f *fakeDeleter) DeleteFiles(ctx context.Context, id string, paths []string) ([]fileops.DeletedPath, error) {
	f.mu.Lock()
	f.calls, f.servers = append(f.calls, slices.Clone(paths)), append(f.servers, id)
	block := f.block
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.results != nil || f.err != nil {
		return f.results, f.err
	}
	out := make([]fileops.DeletedPath, len(paths))
	for i := range out {
		out[i].Deleted = 1
	}
	return out, nil
}

func (f *fakeDeleter) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

func deleteFilesCommand(server string, paths ...string) *daemonv1.Command {
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)),
		Action: &daemonv1.Command_DeleteServerFiles{DeleteServerFiles: &daemonv1.DeleteServerFiles{ServerId: server, Paths: paths}}}
}

func deleteFilesHarness(t *testing.T) (*harness, *fakeDeleter) {
	t.Helper()
	h, f := newHarness(t, true), &fakeDeleter{}
	h.o.DeleteFiles = f
	h.o.Activity = &activity.Recorder{Sink: h.s}
	h.reopen(t)
	h.send(t, "create")
	return h, f
}

// reopen starts a new manager on the same journal.
func (h *harness) reopen(t *testing.T) {
	t.Helper()
	h.m.Close()
	m, err := New(context.Background(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	h.m = m
	synctest.Wait()
}

// refused submits c and expects its refusal before anything is journaled.
func (h *harness) refused(t *testing.T, c *daemonv1.Command, code string) {
	t.Helper()
	if _, err := h.m.Submit(t.Context(), c); runtime.Code(err) != code {
		t.Fatalf("refused with %v, want %s", err, code)
	}
}

// open reports how Hello and the reconnect reports show a command.
func (h *harness) open(t *testing.T, c *daemonv1.Command) bool {
	t.Helper()
	hello, err := h.m.HelloSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	reports, err := h.m.Reports(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range hello.GetCommands() {
		if s.GetCommandId() != c.GetCommandId() {
			continue
		}
		for _, r := range reports {
			accepted, result := r.GetCommandAccepted().GetCommandId() == s.GetCommandId(), r.GetCommandResult().GetCommandId() == s.GetCommandId()
			if (accepted || result) && accepted != s.GetOpen() {
				t.Fatal("Hello and the reports differ", s, r)
			}
		}
		if s.GetOpen() == (s.GetResult() != nil) {
			t.Fatal("an open command with a result", s)
		}
		return s.GetOpen()
	}
	t.Fatal("Hello omits the command")
	return false
}

// The paths go to the file operations once, the outcome has one entry per
// path in order, and a redelivery answers with the journal, also after a
// restart and also when it names other paths.
//
// Task: TASK-0622 AC-01 AC-06
func TestDeleteServerFiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, f := deleteFilesHarness(t)
		defer h.close()
		id := h.spec.GetServerId()
		f.block = make(chan struct{})
		f.results = []fileops.DeletedPath{{Deleted: 3}, {Code: apierrors.NotFound}, {Code: apierrors.FileDenied, Partial: true, Deleted: 2, Kept: 1}, {Code: apierrors.FileDenied}}
		paths := []string{"logs", "gone", "world", "secret.yml"}
		c := deleteFilesCommand(id, paths...)
		reply, err := h.m.Submit(t.Context(), c)
		if err != nil || reply.GetCommandAccepted().GetCommandId() != c.GetCommandId() || reply.GetCommandAccepted().GetExecutionDeadline() == nil {
			t.Fatal(reply, err)
		}
		synctest.Wait()

		// While it runs it is open everywhere, and its redelivery changes
		// nothing.
		if !h.open(t, c) || h.result(t, c).Phase != "accepted" {
			t.Fatal("a running deletion is reported as finished")
		}
		must(t, h.s.Prune(t.Context(), time.Now().Add(365*24*time.Hour)))
		if reply, err = h.m.Submit(t.Context(), c); err != nil || reply.GetCommandAccepted() == nil {
			t.Fatal(reply, err)
		}
		close(f.block)
		synctest.Wait()

		want := &daemonv1.DeleteServerFilesOutcome{Results: []*daemonv1.DeletedServerPath{
			{DeletedEntries: 3}, {ErrorCode: "not_found"}, {ErrorCode: "file_denied", Partial: true, DeletedEntries: 2, KeptEntries: 1}, {ErrorCode: "file_denied"}}}
		result := h.result(t, c).Result()
		if result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || result.GetErrorCode() != "" || !proto.Equal(result.GetDeleteServerFiles(), want) {
			t.Fatal(result)
		}
		if h.open(t, c) {
			t.Fatal("a finished deletion is reported as open")
		}
		other := proto.Clone(c).(*daemonv1.Command)
		other.GetDeleteServerFiles().Paths = []string{"plugins"}
		for _, restart := range []bool{false, true} {
			if restart {
				h.reopen(t)
			}
			for _, again := range []*daemonv1.Command{c, other} {
				if reply, err = h.m.Submit(t.Context(), again); err != nil || !proto.Equal(reply.GetCommandResult(), result) {
					t.Fatal(reply, err)
				}
			}
			synctest.Wait()
		}
		if f.count() != 1 || !slices.Equal(f.calls[0], paths) || f.servers[0] != id {
			t.Fatal("deleted again", f.calls)
		}

		// One activity event names the paths of which something was deleted.
		batch, _, err := h.s.ActivityBatch(t.Context())
		if err != nil || len(batch.GetEvents()) != 1 {
			t.Fatal(batch, err)
		}
		if ev := batch.GetEvents()[0]; ev.GetEvent() != string(gen.ServerFileDelete) || ev.GetServerId() != id || ev.GetUserId() != "" {
			t.Fatal(ev)
		}
	})
}

// A replayed command ID never answers with the journal of another server or
// of another action, and the action of the first command stays.
//
// Task: TASK-0622 AC-02 AC-06
func TestAttackDeleteServerFilesReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, f := deleteFilesHarness(t)
		defer h.close()
		id := h.spec.GetServerId()
		c := h.submit(t, deleteFilesCommand(id, "a"))
		foreign := deleteFilesCommand(ids.New(ids.Server), "a")
		foreign.CommandId = c.GetCommandId()
		h.refused(t, foreign, "not_found")
		console := consoleCommand(id, "say hi", "key")
		console.CommandId = c.GetCommandId()
		h.refused(t, console, "validation_failed")
		stop := h.send(t, "stop")
		reused := deleteFilesCommand(id, "a")
		reused.CommandId = stop.GetCommandId()
		h.refused(t, reused, "validation_failed")
		if f.count() != 1 {
			t.Fatal(f.calls)
		}
	})
}

// The whole command is refused before the first path, without a journal entry
// and without an outcome.
//
// Task: TASK-0622 AC-02
func TestAttackDeleteServerFilesRefused(t *testing.T) {
	many := make([]string, MaxDeletePaths+1)
	for i := range many {
		many[i] = "f"
	}
	synctest.Test(t, func(t *testing.T) {
		h, f := deleteFilesHarness(t)
		defer h.close()
		id := h.spec.GetServerId()
		h.refused(t, deleteFilesCommand(id), "validation_failed")
		h.refused(t, deleteFilesCommand(id, many...), "validation_failed")
		h.refused(t, deleteFilesCommand("../"+id, "a"), "validation_failed")
		h.refused(t, &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)), Action: &daemonv1.Command_DeleteServerFiles{}}, "validation_failed")
		// S-04: a server this node does not have.
		h.refused(t, deleteFilesCommand(ids.New(ids.Server), "a"), "not_found")
		late := deleteFilesCommand(id, "a")
		late.ExpiresAt = timestamppb.New(time.Now().Add(-time.Second))
		h.refused(t, late, "command_expired")

		h.spec.Suspended = true
		h.refused(t, deleteFilesCommand(id, "a"), "server_suspended")
		h.spec.Suspended = false

		// The panel does not answer: the state is unknown, nothing is deleted.
		get := h.m.options.GetSpec
		h.m.options.GetSpec = func(context.Context, string) (*daemonv1.ServerSpec, error) {
			return nil, runtime.Failure("network_unavailable")
		}
		h.refused(t, deleteFilesCommand(id, "a"), "network_unavailable")
		// The panel answers after the link has reported the command as failed.
		slow, cancel := context.WithCancel(t.Context())
		h.m.options.GetSpec = func(ctx context.Context, server string) (*daemonv1.ServerSpec, error) {
			cancel()
			return get(ctx, server)
		}
		if _, err := h.m.Submit(slow, deleteFilesCommand(id, "a")); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		synctest.Wait()
		h.m.options.GetSpec = get

		// Without file operations the command has no handler.
		h.m.EnableDeleteFiles(nil)
		h.refused(t, deleteFilesCommand(id, "a"), "not_implemented")
		h.m.EnableDeleteFiles(f)

		must(t, h.s.SaveRestore(t.Context(), &store.RestoreJournal{ServerID: id, FenceID: ids.New(ids.Restore), Phase: int32(daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING)}, nil))
		h.refused(t, deleteFilesCommand(id, "a"), "server_restoring")

		if f.count() != 0 {
			t.Fatal("deleted", f.calls)
		}
	})

	t.Run("transfer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d, _ := transferHarness(t)
			defer d.close()
			f := &fakeDeleter{}
			d.m.EnableDeleteFiles(f)
			d.running(t)
			d.submit(t, transferCommand(&daemonv1.TransferOut{TransferId: ids.New(ids.Transfer), Attempt: 1, ServerId: d.spec.GetServerId(), TargetNodeId: ids.New(ids.Node), TargetUrl: "https://target:8443", TargetSpkiSha256: make([]byte, 32), Token: "t"}))
			settle()
			d.refused(t, deleteFilesCommand(d.spec.GetServerId(), "a"), "server_transferring")
			if f.count() != 0 {
				t.Fatal("deleted", f.calls)
			}
		})
	})

	t.Run("install", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEggHarness(t, true)
			defer e.close()
			f := &fakeDeleter{block: make(chan struct{})}
			e.m.EnableDeleteFiles(f)
			e.send(t, "create")
			install := installCommand(e.spec.GetServerId(), false)
			e.submit(t, install)
			if e.result(t, install).Phase == "done" {
				t.Fatal("the installation does not run")
			}
			e.refused(t, deleteFilesCommand(e.spec.GetServerId(), "a"), "server_installing")
			if f.count() != 0 {
				t.Fatal("deleted", f.calls)
			}
		})
	})
}

// An installation waits for a running deletion; the server's deletion ends it.
//
// Task: TASK-0622 AC-02 AC-06
func TestDeleteServerFilesAgainstOtherCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDeleteHarness(t, true)
		defer d.close()
		f := &fakeDeleter{block: make(chan struct{})}
		d.m.EnableDeleteFiles(f)
		d.running(t)
		id := d.spec.GetServerId()
		c := d.submit(t, deleteFilesCommand(id, "a", "b"))
		d.refused(t, lifecycleCommand(id, "install", 1), "server_busy")
		want(t, d.deleteNow(t, id), "done", "")
		want(t, d.result(t, c), "done", "server_deleting")
		if d.result(t, c).Result().GetDeleteServerFiles() != nil {
			t.Fatal("an outcome of an interrupted deletion")
		}
		d.refused(t, deleteFilesCommand(id, "a"), "server_deleting")
		if f.count() != 1 {
			t.Fatal(f.calls)
		}
	})
}

// A failure before the first path and the end of the execution window fail
// the command without an outcome.
//
// Task: TASK-0622 AC-06
func TestDeleteServerFilesFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, f := deleteFilesHarness(t)
		defer h.close()
		for _, tc := range []struct {
			err  error
			code string
		}{
			{fileops.ErrDeleting, "server_deleting"},
			{runtime.Failure("server_restoring"), "server_restoring"},
			{errors.New("disk"), "runtime_failed"},
		} {
			f.err = tc.err
			c := h.submit(t, deleteFilesCommand(h.spec.GetServerId(), "a"))
			if r := h.result(t, c).Result(); r.GetErrorCode() != tc.code || r.GetDeleteServerFiles() != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED {
				t.Fatal(r)
			}
		}
		f.err, f.block = nil, make(chan struct{})
		c := h.submit(t, deleteFilesCommand(h.spec.GetServerId(), "a"))
		synctest.Sleep(deleteFilesExecution)
		if r := h.result(t, c).Result(); r.GetErrorCode() != "file_operation_timeout" || r.GetDeleteServerFiles() != nil {
			t.Fatal(r)
		}
	})
}

// A daemon that stops during a deletion, or between the last path and the
// write of the result, fails the command with operation_interrupted and never
// deletes again.
//
// Task: TASK-0622 AC-06
func TestAttackDeleteServerFilesCrash(t *testing.T) {
	for _, tc := range []struct {
		name, hook string
		calls      int
	}{
		{"after the acceptance", "after:accepted", 0},
		{"during the deletion", "", 1},
		{"before the result", "before:done", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, f := deleteFilesHarness(t)
				defer h.close()
				if tc.hook == "" {
					f.block = make(chan struct{})
				}
				h.m.options.Hook = func(p string, c *store.Command) error {
					if p == tc.hook && c.Action == store.ActionDeleteFiles {
						return ErrCrash
					}
					return nil
				}
				c := deleteFilesCommand(h.spec.GetServerId(), "a", "b")
				if _, err := h.m.Submit(t.Context(), c); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if f.count() != tc.calls || h.result(t, c).Phase != "accepted" {
					t.Fatal(f.calls, h.result(t, c))
				}
				h.reopen(t)
				want(t, h.result(t, c), "done", "operation_interrupted")
				result := h.result(t, c).Result()
				if result.GetDeleteServerFiles() != nil || result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || h.open(t, c) {
					t.Fatal(result)
				}
				reply, err := h.m.Submit(t.Context(), c)
				if err != nil || !proto.Equal(reply.GetCommandResult(), result) {
					t.Fatal(reply, err)
				}
				synctest.Wait()
				if f.count() != tc.calls {
					t.Fatal("deleted again", f.calls)
				}
				// The server is not stuck: it takes other commands.
				h.send(t, "start")
				if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
					t.Fatal("the server does not start")
				}
			})
		})
	}
}

// After a rollback during a deletion, v1.0.0-beta.1 reads the row without the
// new field: finished and failed. Its actor starts, the server takes commands
// and nothing is deleted.
//
// Task: TASK-0622 AC-06
func TestDeleteServerFilesRollbackDuringTheDeletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		h, f := newHarness(t, true), &fakeDeleter{block: make(chan struct{})}
		h.close()
		s, err := store.Open(context.Background(), dir, 1)
		must(t, err)
		h.s, h.o.Store, h.o.DeleteFiles = s, s, f
		h.reopen(t)
		defer func() { h.close() }()
		h.send(t, "create")
		c := h.submit(t, deleteFilesCommand(h.spec.GetServerId(), "a"))
		h.close()

		// The older daemon ignores the field, so removing it gives its view.
		db, err := sql.Open("sqlite", filepath.Join(dir, "daemon.db"))
		must(t, err)
		r, err := db.ExecContext(t.Context(), "UPDATE commands SET data=json_remove(data,'$.DeleteFiles') WHERE id=? AND completed=0 AND json_type(data,'$.DeleteFiles')='object'", c.GetCommandId())
		must(t, err)
		if n, e := r.RowsAffected(); e != nil || n != 1 {
			t.Fatal("no open row with the field", n, e)
		}
		must(t, db.Close())

		s, err = store.Open(context.Background(), dir, 1)
		must(t, err)
		h.s, h.o.Store, h.o.DeleteFiles = s, s, nil
		h.reopen(t)
		want(t, h.result(t, c), "done", "operation_interrupted")
		if h.open(t, c) {
			t.Fatal("reported as open")
		}
		h.send(t, "start")
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || f.count() != 1 {
			t.Fatal("the server does not start", f.calls)
		}
	})
}

func restoreCommand(id string) *daemonv1.Command {
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_RestoreBackup{RestoreBackup: &daemonv1.RestoreBackup{ServerId: id, RestoreId: ids.New(ids.Restore), BackupId: ids.New(ids.Backup), SnapshotId: strings.Repeat("a", 64), Mode: daemonv1.RestoreMode_RESTORE_MODE_REPLACE, RestoreSize: 8, Repository: &daemonv1.RepositoryAccess{RepositoryId: ids.New(ids.BackupRepository), Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL, Password: "public-test-password"}, Lease: &daemonv1.RepositoryLease{LeaseId: ids.New(ids.RepositoryLease), DurationSeconds: 3600}}}}
}

// A restore is refused while a deletion runs, so no deletion of the old tree
// goes on in the restored one. The deletion is the only reason: afterwards the
// same restore is accepted.
//
// Task: TASK-0622 AC-02
func TestAttackRestoreRefusedDuringDeleteServerFiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, f := deleteFilesHarness(t)
		defer h.close()
		id := h.spec.GetServerId()
		b, err := backup.New(t.Context(), backup.Options{Store: h.s, BackupsDir: t.TempDir(), Groups: restoreGroups{t.TempDir()}, Factory: func(backup.Mounts, *os.File) (backup.Runner, func(), error) { return nil, func() {}, nil }})
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		h.o.Backups = b
		h.m.Close()
		spec, err := proto.Marshal(h.spec)
		if err != nil {
			t.Fatal(err)
		}
		if err = h.s.Commit(t.Context(), &store.Server{ID: id, Spec: spec, State: daemonv1.ServerState_SERVER_STATE_OFFLINE, VolumeReady: true, DataDir: true}, nil, nil); err != nil {
			t.Fatal(err)
		}
		h.reopen(t)
		f.block = make(chan struct{})
		h.submit(t, deleteFilesCommand(id, "world"))
		h.refused(t, restoreCommand(id), "server_busy")
		close(f.block)
		synctest.Wait()
		if _, err = h.m.Submit(t.Context(), restoreCommand(id)); err != nil {
			t.Fatal("restore after the deletion", err)
		}
		synctest.Wait()
	})
}
