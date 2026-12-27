//go:build linux || darwin

package transfer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// scanGroups are the attempt cgroups of a backup service without restic.
type scanGroups struct{ dir string }

func (g scanGroups) Open(context.Context, string) (*os.File, error) { return os.Open(g.dir) }
func (scanGroups) Fence(context.Context, string) error              { return nil }
func (scanGroups) Leftovers(context.Context) ([]string, error)      { return nil, nil }

// scanRunner is restic during the snapshot scan after a backup: it runs until
// finish and writes to the repository before it ends.
type scanRunner struct {
	backup.Runner
	started, finish, ended chan struct{}
	file                   string
}

func (r *scanRunner) EnumerateUnknown(context.Context, restic.Repo, map[string]bool, string, int) (restic.SnapshotPage, error) {
	defer close(r.ended)
	close(r.started)
	<-r.finish
	return restic.SnapshotPage{}, os.WriteFile(r.file, []byte("written by restic"), 0600)
}

// TASK-0638 AC-02: a transfer starts while a backup command of the panel (the
// snapshot scan after a backup) runs on the repository it takes along. The
// first attempt succeeds and carries what the command wrote. Without the hold
// the source measures first and the command makes the repository grow, so the
// attempt fails with archive_limit_exceeded.
func TestTASK0638TransferWaitsForBackupManagement(t *testing.T) {
	f := newFixture(t)
	f.tree(t)
	f.repository(t, 4096)
	ctx := context.Background()
	dir := filepath.Join(f.src.dir, "repos")
	runner := &scanRunner{started: make(chan struct{}), finish: make(chan struct{}), ended: make(chan struct{}), file: filepath.Join(dir, f.repoID, "data/00/written")}
	finish := sync.OnceFunc(func() { close(runner.finish) })
	backups, err := backup.New(ctx, backup.Options{Store: f.src.db, BackupsDir: dir, Groups: scanGroups{t.TempDir()}, Owner: owner(),
		Factory: func(backup.Mounts, *os.File) (backup.Runner, func(), error) { return runner, func() {}, nil }})
	must(t, err)
	t.Cleanup(func() { finish(); backups.Close() })
	must(t, f.src.db.RegisterBackupRepository(ctx, f.repoID))
	scan := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(5 * time.Minute)), Action: &daemonv1.Command_ListSnapshots{ListSnapshots: &daemonv1.ListSnapshots{
		Repository: &daemonv1.RepositoryAccess{RepositoryId: f.repoID, Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL, Password: "repo-key"}, Limit: 1000}}}
	_, err = backups.Submit(ctx, scan)
	must(t, err)
	<-runner.started
	// The command ends once the transfer asks for the repository, or, for a
	// transfer that never asks, between its measurement and its stream.
	f.src.holdFn = func(ctx context.Context, id string) (func(), error) {
		finish()
		return backups.HoldTransferRepository(ctx, id)
	}
	f.src.peer = func(ctx context.Context, url string, spki []byte) (Doer, error) {
		finish()
		<-runner.ended
		return pinnedPeer(ctx, url, spki)
	}
	wait, err := f.claim(t, f.prepare(1, 600000, true))
	must(t, err)
	if _, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, true), f.limit); err != nil {
		t.Fatal("attempt 1:", err)
	}
	if got := <-wait; got.err != nil || got.outcome.GetAttempt() != 1 {
		t.Fatal(got)
	}
	if b, err := os.ReadFile(filepath.Join(repositories{f.dst}.path(f.repoID), "data/00/written")); err != nil || string(b) != "written by restic" {
		t.Fatal("the target misses what the command wrote:", err)
	}
	if got := f.src.repoHoldState(); got != [2]int{1, 1} {
		t.Fatalf("granted and ended holds: %v", got)
	}
}

// The hold covers the measurement and the stream and ends with the attempt,
// however it ends.
func TestTASK0638HoldEndsWithTheAttempt(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *fixture)
		code  string
	}{
		{"success", func(*testing.T, *fixture) {}, ""},
		{"target refuses the stream", func(_ *testing.T, f *fixture) {
			f.dst.checkFn = func(string, secret.Secret) error { return runtime.Failure("backup_failed") }
		}, "transfer_verification_failed"},
		{"no connection", func(_ *testing.T, f *fixture) {
			f.src.peer = func(context.Context, string, []byte) (Doer, error) { return nil, errors.New("refused") }
		}, "transfer_target_unavailable"},
		{"repository cannot be opened", func(t *testing.T, f *fixture) {
			must(t, os.Rename(repositories{f.src}.path(f.repoID), filepath.Join(f.src.dir, "elsewhere")))
		}, "storage_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.tree(t)
			f.repository(t, 4096)
			tc.setup(t, f)
			inner := f.src.peer
			f.src.peer = func(ctx context.Context, url string, spki []byte) (Doer, error) {
				if got := f.src.repoHoldState(); got != [2]int{1, 0} {
					t.Errorf("granted and ended holds before the stream: %v", got)
				}
				return inner(ctx, url, spki)
			}
			_, err := f.claim(t, f.prepare(1, 600000, true))
			must(t, err)
			_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, true), f.limit)
			if code := codeOf(err); code != tc.code {
				t.Fatalf("code %q, want %q", code, tc.code)
			}
			if got := f.src.repoHoldState(); got != [2]int{1, 1} {
				t.Fatalf("granted and ended holds: %v", got)
			}
		})
	}
	t.Run("repository stays busy", func(t *testing.T) {
		f := newFixture(t)
		f.tree(t)
		f.repository(t, 4096)
		f.src.holdFn = func(context.Context, string) (func(), error) {
			return nil, runtime.Failure("backup_repository_busy")
		}
		_, err := f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, true), f.limit)
		if runtime.Code(err) != "backup_repository_busy" || f.peer.requests != 0 {
			t.Fatal(err, f.peer.requests)
		}
	})
	t.Run("without the repository", func(t *testing.T) {
		f := newFixture(t)
		f.tree(t)
		_, err := f.claim(t, f.prepare(1, 600000, false))
		must(t, err)
		_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, false), f.limit)
		must(t, err)
		if got := f.src.repoHoldState(); got != [2]int{} {
			t.Fatalf("a transfer that leaves the repository holds it: %v", got)
		}
	})
}

// A canceled transfer ends the hold while it streams, and the wait for it.
func TestTASK0638CancelEndsTheHold(t *testing.T) {
	ctx := context.Background()
	for _, waiting := range []bool{false, true} {
		t.Run(map[bool]string{false: "streaming", true: "waiting"}[waiting], func(t *testing.T) {
			f := newFixture(t)
			f.tree(t)
			f.repository(t, 4096)
			_, err := f.claim(t, f.prepare(1, 600000, true))
			must(t, err)
			peer := stallingDoer{ready: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{})}
			close(peer.release)
			f.src.peer = func(context.Context, string, []byte) (Doer, error) { return peer, nil }
			want, busy := [2]int{1, 1}, peer.ready
			if waiting {
				want, busy = [2]int{}, make(chan struct{})
				f.src.holdFn = func(ctx context.Context, _ string) (func(), error) {
					close(busy)
					<-ctx.Done()
					return nil, ctx.Err()
				}
			}
			out := make(chan error, 1)
			go func() {
				_, err := f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, true), f.limit)
				out <- err
			}()
			<-busy
			if o, err := f.src.svc.CancelSource(ctx, f.serverID, f.transferID); err != nil || !o.GetFenceReleased() {
				t.Fatal(o, err)
			}
			if err := <-out; runtime.Code(err) != "transfer_target_unavailable" {
				t.Fatal(err)
			}
			if got := f.src.repoHoldState(); got != want {
				t.Fatalf("granted and ended holds: %v, want %v", got, want)
			}
		})
	}
}
