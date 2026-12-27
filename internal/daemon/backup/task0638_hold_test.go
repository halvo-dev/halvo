package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"google.golang.org/protobuf/proto"
)

// gatedRunner runs every command until its gate opens.
type gatedRunner struct {
	*fakeRunner
	gate  chan struct{}
	calls int
}

func (r *gatedRunner) wait(ctx context.Context) error {
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()
	select {
	case <-r.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (r *gatedRunner) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}
func (r *gatedRunner) Backup(ctx context.Context, repo restic.Repo, o restic.BackupOptions, p func(restic.Progress)) (restic.Summary, error) {
	if err := r.wait(ctx); err != nil {
		return restic.Summary{}, err
	}
	return r.fakeRunner.Backup(ctx, repo, o, p)
}
func (r *gatedRunner) EnumerateUnknown(ctx context.Context, repo restic.Repo, known map[string]bool, cursor string, limit int) (restic.SnapshotPage, error) {
	if err := r.wait(ctx); err != nil {
		return restic.SnapshotPage{}, err
	}
	return r.fakeRunner.EnumerateUnknown(ctx, repo, known, cursor, limit)
}
func (r *gatedRunner) Dump(ctx context.Context, _ restic.Repo, _, _ string, w io.Writer) error {
	if err := r.wait(ctx); err != nil {
		return err
	}
	_, err := w.Write([]byte("snapshot"))
	return err
}

func gatedFixture(t *testing.T) (*fixture, *gatedRunner) {
	t.Helper()
	f := newFixture(t)
	r := &gatedRunner{fakeRunner: f.r, gate: make(chan struct{})}
	f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) { return r, func() {}, nil }
	if err := f.db.RegisterBackupRepository(t.Context(), f.repo.RepositoryId); err != nil {
		t.Fatal(err)
	}
	return f, r
}

func (f *fixture) scan(t *testing.T) *daemonv1.Command {
	t.Helper()
	return f.command(t, &daemonv1.ListSnapshots{Repository: f.repo, Limit: 1000})
}

type heldRepository struct {
	release func()
	err     error
}

func (f *fixture) hold(ctx context.Context) <-chan heldRepository {
	out := make(chan heldRepository, 1)
	go func() {
		release, err := f.s.HoldTransferRepository(ctx, f.repo.RepositoryId)
		out <- heldRepository{release, err}
	}()
	return out
}

// TASK-0638 AC-01: a transfer waits for every kind of command that already
// runs on its repository, and gets the repository as soon as it ends.
func TestTASK0638HoldWaitsForTheRunningCommand(t *testing.T) {
	for name, start := range map[string]func(t *testing.T, f *fixture) (end func(t *testing.T)){
		"management": func(t *testing.T, f *fixture) func(*testing.T) {
			c := f.scan(t)
			if _, err := f.s.Submit(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			return func(t *testing.T) {
				f.s.wg.Wait()
				if row, err := f.db.Command(t.Context(), c.CommandId); err != nil || row.Outcome != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
					t.Fatal(row, err)
				}
			}
		},
		"backup": func(t *testing.T, f *fixture) func(*testing.T) {
			c, b := f.attempt(t)
			root, done := backupRoot(t), make(chan error, 1)
			go func() {
				r, err := f.s.Execute(t.Context(), c, b, root)
				done <- errors.Join(err, codeError(r))
			}()
			return func(t *testing.T) {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
		},
		"download": func(t *testing.T, f *fixture) func(*testing.T) {
			b := prepareDownload(t, f, ids.New(ids.Server), 3600).GetPrepareBackupDownload()
			done := make(chan error, 1)
			go func() {
				done <- f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) {}, func() {})
			}()
			return func(t *testing.T) {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, r := gatedFixture(t)
				end := start(t, f)
				synctest.Wait()
				if r.count() != 1 {
					t.Fatal("the command does not run")
				}
				held := f.hold(t.Context())
				synctest.Sleep(transferHoldWait - time.Second)
				select {
				case h := <-held:
					t.Fatal("the transfer did not wait:", h.err)
				default:
				}
				close(r.gate)
				begin := time.Now()
				h := <-held
				if h.err != nil || time.Since(begin) != 0 {
					t.Fatal(h.err, time.Since(begin))
				}
				end(t)
				h.release()
			})
		})
	}
}

func codeError(r *daemonv1.CommandResult) error {
	if r.GetOutcome() == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		return nil
	}
	return runtime.Failure(r.GetErrorCode())
}

// The wait is bounded and ends with the transfer and with the daemon; nothing
// of it stays: the repository then takes commands again.
func TestTASK0638HoldWaitEnds(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(f *fixture, cancel func())
		is   func(error) bool
		wait time.Duration
	}{
		{"limit", func(*fixture, func()) {}, func(err error) bool { return runtime.Code(err) == "backup_repository_busy" }, transferHoldWait},
		{"transfer canceled", func(_ *fixture, cancel func()) { cancel() }, func(err error) bool { return errors.Is(err, context.Canceled) }, 0},
		{"daemon stops", func(f *fixture, _ func()) { f.s.cancel() }, func(err error) bool { return runtime.Code(err) == "operation_canceled" }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t)
				// A command that outlives every wait of this test.
				f.s.active[f.repo.RepositoryId] = "cmd_running"
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				begin := time.Now()
				held := f.hold(ctx)
				synctest.Wait()
				tc.end(f, cancel)
				h := <-held
				if h.release != nil || !tc.is(h.err) || time.Since(begin) != tc.wait {
					t.Fatal(h.err, time.Since(begin))
				}
				if len(f.s.transferHolds) != 0 {
					t.Fatal("an ended wait still refuses commands")
				}
			})
		})
	}
}

// TASK-0638 AC-01, AC-03: while a transfer has the repository, every command
// of it ends at once with backup_repository_busy and never reaches restic; a
// backup of another repository runs. The release is safe to repeat.
func TestTASK0638HoldRefusesOnlyItsRepository(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRestoreFixture(t)
		r := &gatedRunner{fakeRunner: f.r, gate: make(chan struct{})}
		close(r.gate)
		f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) { return r, func() {}, nil }
		if err := f.db.RegisterBackupRepository(t.Context(), f.repo.RepositoryId); err != nil {
			t.Fatal(err)
		}
		held := <-f.hold(t.Context())
		if held.err != nil {
			t.Fatal(held.err)
		}
		const busy = "backup_repository_busy"
		begin := time.Now()
		if row := f.run(t, f.scan(t)); row.ErrorCode != busy {
			t.Fatal("management:", row.ErrorCode)
		}
		c, b := f.fixture.attempt(t)
		if res, err := f.s.Execute(t.Context(), c, b, backupRoot(t)); err != nil || res.GetErrorCode() != busy {
			t.Fatal("backup:", res, err)
		}
		rc, rb := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
		if res, err := f.s.ExecuteRestore(t.Context(), rc, rb, restoreTestLimit); err != nil || res.GetErrorCode() != busy {
			t.Fatal("restore:", res, err)
		}
		d := prepareDownload(t, f.fixture, ids.New(ids.Server), 3600).GetPrepareBackupDownload()
		if err := f.s.Download(t.Context(), d.ServerId, d.BackupId, d.TokenJti, io.Discard, func(string) {}, func() {}); runtime.Code(err) != busy {
			t.Fatal("download:", err)
		}
		if second := <-f.hold(t.Context()); runtime.Code(second.err) != busy {
			t.Fatal("second transfer:", second.err)
		}
		if r.count() != 0 || time.Since(begin) != 0 {
			t.Fatal("a command ran or waited", r.count(), time.Since(begin))
		}
		other := proto.Clone(f.repo).(*daemonv1.RepositoryAccess)
		other.RepositoryId = ids.New(ids.BackupRepository)
		c, b = f.fixture.attempt(t)
		b.Repository, c.Backup.RepositoryID = other, other.RepositoryId
		if res, err := f.s.Execute(t.Context(), c, b, backupRoot(t)); err != nil || res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal("backup of another repository:", res, err)
		}
		// A repeated release of an ended hold does not end the next one.
		held.release()
		next := <-f.hold(t.Context())
		if next.err != nil {
			t.Fatal(next.err)
		}
		held.release()
		if row := f.run(t, f.scan(t)); row.ErrorCode != busy {
			t.Fatal("an old release ended the next hold:", row.ErrorCode)
		}
		next.release()
		if row := f.run(t, f.scan(t)); row.Outcome != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal("after the release:", row.ErrorCode)
		}
	})
}

// A transfer that waits is next: a command that arrives meanwhile is refused
// and does not delay it.
func TestTASK0638WaitingTransferIsNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := gatedFixture(t)
		if _, err := f.s.Submit(t.Context(), f.scan(t)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		held := f.hold(t.Context())
		synctest.Wait()
		late := f.scan(t)
		if _, err := f.s.Submit(t.Context(), late); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		close(r.gate)
		h := <-held
		if h.err != nil {
			t.Fatal(h.err)
		}
		f.s.wg.Wait()
		if row, err := f.db.Command(t.Context(), late.CommandId); err != nil || row.ErrorCode != "backup_repository_busy" || r.count() != 1 {
			t.Fatal(row, err, r.count())
		}
		h.release()
	})
}

// A restart of the daemon ends the hold of the transfer it interrupted.
func TestTASK0638RestartEndsTheHold(t *testing.T) {
	f, r := gatedFixture(t)
	close(r.gate)
	if h := <-f.hold(t.Context()); h.err != nil {
		t.Fatal(h.err)
	}
	f.s.Close()
	s, err := New(t.Context(), f.s.o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	f.s = s
	if row := f.run(t, f.scan(t)); row.Outcome != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(row.ErrorCode)
	}
}
