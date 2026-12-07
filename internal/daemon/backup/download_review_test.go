package backup

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type reviewDownloadRunner struct {
	*fakeRunner
	dump  func(context.Context, io.Writer) error
	prune func(context.Context) error
}

func (r reviewDownloadRunner) Dump(ctx context.Context, _ restic.Repo, _, _ string, out io.Writer) error {
	if r.dump != nil {
		return r.dump(ctx, out)
	}
	_, err := io.WriteString(out, "snapshot")
	return err
}
func (r reviewDownloadRunner) Prune(ctx context.Context, _ restic.Repo) error {
	if r.prune != nil {
		return r.prune(ctx)
	}
	return nil
}

func awaitReviewCommand(t *testing.T, f *fixture, id string) *store.Command {
	t.Helper()
	for {
		c, err := f.db.Command(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if c != nil && c.Phase == "done" {
			return c
		}
		select {
		case <-f.db.Wake:
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
	}
}
func pruneReviewCommand(f *fixture) *daemonv1.Command {
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(5 * time.Minute)), Action: &daemonv1.Command_PruneRepository{PruneRepository: &daemonv1.PruneRepository{Repository: f.repo}}}
}

func TestDownloadRepositoryAdmissionBothDirections(t *testing.T) {
	for _, first := range []string{"download", "management"} {
		t.Run(first, func(t *testing.T) {
			f := newFixture(t)
			entered := make(chan struct{})
			r := reviewDownloadRunner{fakeRunner: f.r}
			if first == "download" {
				r.dump = func(ctx context.Context, _ io.Writer) error { close(entered); <-ctx.Done(); return ctx.Err() }
			} else {
				r.prune = func(ctx context.Context) error { close(entered); <-ctx.Done(); return ctx.Err() }
			}
			f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) { return r, func() {}, nil }
			b := prepareDownload(t, f, ids.New(ids.Server), 3600).GetPrepareBackupDownload()
			if first == "download" {
				work, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() {
					done <- f.s.Download(work, b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) {}, func() {})
				}()
				<-entered
				cmd := pruneReviewCommand(f)
				if _, err := f.s.Submit(t.Context(), cmd); err != nil {
					t.Fatal(err)
				}
				if c := awaitReviewCommand(t, f, cmd.CommandId); c.ErrorCode != "backup_repository_busy" {
					t.Fatal("management admitted an active repository reader", c.Result())
				}
				cancel()
				if err := <-done; err == nil {
					t.Fatal("canceled stream succeeded")
				}
			} else {
				if err := f.db.RegisterBackupRepository(t.Context(), f.repo.RepositoryId); err != nil {
					t.Fatal(err)
				}
				if _, err := f.s.Submit(t.Context(), pruneReviewCommand(f)); err != nil {
					t.Fatal(err)
				}
				<-entered
				header := false
				err := f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) { header = true }, func() {})
				if runtime.Code(err) != "backup_repository_busy" || header {
					t.Fatal("download passed exclusive admission or wrote 200", err, header)
				}
			}
		})
	}
}

func TestDownloadSetupFailureDoesNotWriteHeader(t *testing.T) {
	f := newFixture(t)
	f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) { return nil, func() {}, binaries.ErrRequirement }
	b := prepareDownload(t, f, ids.New(ids.Server), 3600).GetPrepareBackupDownload()
	header := false
	err := f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) { header = true }, func() {})
	if runtime.Code(err) != "host_requirement_failed" || header {
		t.Fatal(err, header)
	}
}

type delayedDownloadGroups struct {
	*fakeGroups
	entered, release chan struct{}
	once             sync.Once
}

func (g *delayedDownloadGroups) Fence(ctx context.Context, id string) error {
	g.once.Do(func() { close(g.entered); <-g.release })
	return g.fakeGroups.Fence(ctx, id)
}
func TestDownloadFinishedBeforeDeadlineKeepsEndedAfterFencing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		g := &delayedDownloadGroups{fakeGroups: f.g, entered: make(chan struct{}), release: make(chan struct{})}
		f.s.o.Groups = g
		f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) {
			return reviewDownloadRunner{fakeRunner: f.r}, func() {}, nil
		}
		cmd := prepareDownload(t, f, ids.New(ids.Server), 1)
		b := cmd.GetPrepareBackupDownload()
		done := make(chan error, 1)
		go func() {
			done <- f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) {}, func() {})
		}()
		<-g.entered
		synctest.Sleep(2 * time.Second)
		close(g.release)
		if err := <-done; err != nil {
			t.Fatal("completed stream reclassified after fencing", err)
		}
		events, err := f.db.OperationEvents(t.Context(), 0, 128)
		if err != nil || len(events) != 3 || !events[1].GetDownload().GetCompleted() || events[2].GetLease().GetKind() != daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED {
			t.Fatal(events, err)
		}
		c, err := f.db.Command(t.Context(), cmd.CommandId)
		if err != nil || c.Backup.LeaseEndKind != daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED {
			t.Fatal("journal lost execution classification", c, err)
		}
	})
}

func TestDownloadRetriesFailedTerminalTransaction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) {
			return reviewDownloadRunner{fakeRunner: f.r}, func() {}, nil
		}
		cmd := prepareDownload(t, f, ids.New(ids.Server), 1)
		b := cmd.GetPrepareBackupDownload()
		raw, err := sql.Open("sqlite", "file:"+filepath.Join(f.dir, "state", "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = raw.Close() }()
		if _, err = raw.ExecContext(t.Context(), "CREATE TRIGGER fail_download_terminal BEFORE INSERT ON operation_events BEGIN SELECT RAISE(FAIL,'temporary terminal failure'); END"); err != nil {
			t.Fatal(err)
		}
		failed := make(chan struct{})
		var once sync.Once
		f.s.o.Hook = func(point string) error {
			if point == "download:settlement-failed" {
				once.Do(func() { close(failed) })
			}
			return nil
		}
		done := make(chan error, 1)
		go func() {
			done <- f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) {}, func() {})
		}()
		<-failed
		c, err := f.db.Command(t.Context(), cmd.CommandId)
		if err != nil || c.Backup.Fenced {
			t.Fatal("failed commit claimed durable termination", c, err)
		}
		events, err := f.db.OperationEvents(t.Context(), 0, 128)
		if err != nil || len(events) != 1 {
			t.Fatal("partial terminal transaction", events, err)
		}
		if _, err = raw.ExecContext(t.Context(), "DROP TRIGGER fail_download_terminal"); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(2 * time.Second)
		select {
		case err = <-done:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("terminal commit was not retried")
		}
		events, err = f.db.OperationEvents(t.Context(), 0, 128)
		if err != nil || len(events) != 3 || !events[1].GetDownload().GetCompleted() || events[2].GetLease().GetKind() != daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED {
			t.Fatal(events, err)
		}
		c, err = f.db.Command(t.Context(), cmd.CommandId)
		if err != nil || !c.Backup.Fenced || c.Backup.LeaseEndKind != daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED {
			t.Fatal(c, err)
		}
	})
}

func TestDownloadClaimExpiryWhileRenewerIsDelayed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		defer once.Do(func() { close(release) })
		f.s.o.Hook = func(point string) error {
			if point == "download:before-renew" {
				close(entered)
				<-release
			}
			return nil
		}
		b := prepareDownload(t, f, ids.New(ids.Server), 3600, func(b *daemonv1.PrepareBackupDownload) { b.ExpiresAt = timestamppb.New(time.Now().Add(time.Minute)) }).GetPrepareBackupDownload()
		synctest.Sleep(time.Minute)
		<-entered
		synctest.Sleep(6 * time.Second)
		done := make(chan error, 1)
		go func() {
			done <- f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) {}, func() {})
		}()
		synctest.Wait()
		select {
		case err := <-done:
			if runtime.Code(err) != "not_found" {
				t.Fatal(err)
			}
		default:
			t.Fatal("expired claim reached the delayed renewer")
		}
		once.Do(func() { close(release) })
	})
}

func TestDownloadClaimRefusesDeletionBeforeGrantCancellation(t *testing.T) {
	f := newFixture(t)
	f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) {
		return reviewDownloadRunner{fakeRunner: f.r}, func() {}, nil
	}
	b := prepareDownload(t, f, ids.New(ids.Server), 3600).GetPrepareBackupDownload()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	f.s.o.Hook = func(point string) error {
		if point == "download:deletion-fenced" {
			close(entered)
			<-release
		}
		return nil
	}
	deleted := make(chan error, 1)
	go func() { deleted <- f.s.CancelDownloads(t.Context(), b.ServerId) }()
	<-entered
	if err := f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) {}, func() {}); runtime.Code(err) != "not_found" {
		t.Fatal("deletion fence lost check/claim race", err)
	}
	once.Do(func() { close(release) })
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
}

func TestDownloadPreparationDoesNotBlockOtherClaims(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) {
			return reviewDownloadRunner{fakeRunner: f.r}, func() {}, nil
		}
		b := prepareDownload(t, f, ids.New(ids.Server), 3600).GetPrepareBackupDownload()
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		defer once.Do(func() { close(release) })
		f.s.o.Hook = func(point string) error {
			if point == "download:prepare-accepted" {
				close(entered)
				<-release
			}
			return nil
		}
		prepared := make(chan struct{})
		go func() { prepareDownload(t, f, ids.New(ids.Server), 3600); close(prepared) }()
		<-entered
		// Mutex waits are not durable synctest blocking points. Check the
		// held-Prepare interleaving directly before exercising the claim.
		if !f.s.mu.TryLock() {
			t.Fatal("Prepare held the admission mutex across persistence")
		}
		f.s.mu.Unlock()
		if err := f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) {}, func() {}); err != nil {
			t.Fatal(err)
		}
		once.Do(func() { close(release) })
		<-prepared
	})
}
