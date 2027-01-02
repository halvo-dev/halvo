package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
)

// stepRunner stops in every restic command until the test lets it go on.
type stepRunner struct {
	*fakeRunner
	running []string
	gates   map[string]chan struct{}
}

func (r *stepRunner) step(ctx context.Context, name string) error {
	r.mu.Lock()
	r.running = append(r.running, name)
	gate := make(chan struct{})
	r.gates[name] = gate
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.running = slices.DeleteFunc(r.running, func(s string) bool { return s == name })
		r.mu.Unlock()
	}()
	select {
	case <-gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// finish lets the running command name end.
func (r *stepRunner) finish(t *testing.T, name string) {
	t.Helper()
	r.mu.Lock()
	gate := r.gates[name]
	delete(r.gates, name)
	r.mu.Unlock()
	if gate == nil {
		t.Fatalf("no %s runs", name)
	}
	close(gate)
	synctest.Wait()
}

func (r *stepRunner) now() string {
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(slices.Sorted(slices.Values(r.running)), " ")
}

func (r *stepRunner) Backup(ctx context.Context, repo restic.Repo, o restic.BackupOptions, p func(restic.Progress)) (restic.Summary, error) {
	if err := r.step(ctx, "backup"); err != nil {
		return restic.Summary{}, err
	}
	return r.fakeRunner.Backup(ctx, repo, o, p)
}

func (r *stepRunner) EnumerateUnknown(ctx context.Context, repo restic.Repo, known map[string]bool, cursor string, limit int) (restic.SnapshotPage, error) {
	if err := r.step(ctx, "scan"); err != nil {
		return restic.SnapshotPage{}, err
	}
	return r.fakeRunner.EnumerateUnknown(ctx, repo, known, cursor, limit)
}

func (r *stepRunner) Stats(ctx context.Context, repo restic.Repo, snapshot string, mode restic.StatsMode) (restic.Stats, error) {
	if snapshot == "" && len(r.options.Tags) != 0 {
		return r.fakeRunner.Stats(ctx, repo, snapshot, mode) // the end of a backup
	}
	if err := r.step(ctx, "stats"); err != nil {
		return restic.Stats{}, err
	}
	return r.fakeRunner.Stats(ctx, repo, snapshot, mode)
}

func (r *stepRunner) Prune(ctx context.Context, repo restic.Repo) error {
	if err := r.step(ctx, "prune"); err != nil {
		return err
	}
	return r.fakeRunner.Prune(ctx, repo)
}

func (r *stepRunner) Dump(ctx context.Context, _ restic.Repo, _, _ string, w io.Writer) error {
	if err := r.step(ctx, "download"); err != nil {
		return err
	}
	_, err := w.Write([]byte("snapshot"))
	return err
}

func stepFixture(t *testing.T) (*fixture, *stepRunner) {
	t.Helper()
	f := newFixture(t)
	f.repository(t)
	r := &stepRunner{fakeRunner: f.r, gates: map[string]chan struct{}{}}
	f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) { return r, func() {}, nil }
	return f, r
}

func (f *fixture) submit(t *testing.T, c *daemonv1.Command) *daemonv1.Command {
	t.Helper()
	if _, err := f.s.Submit(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	return c
}

func (f *fixture) startDownload(t *testing.T) <-chan error {
	t.Helper()
	b := prepareDownload(t, f, ids.New(ids.Server), 3600).GetPrepareBackupDownload()
	done := make(chan error, 1)
	go func() {
		done <- f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) {}, func() {})
	}()
	synctest.Wait()
	return done
}

func (f *fixture) startBackup(t *testing.T) <-chan error {
	t.Helper()
	c, b := f.attempt(t)
	root, done := backupRoot(t), make(chan error, 1)
	go func() {
		r, err := f.s.Execute(t.Context(), c, b, root)
		done <- errors.Join(err, codeError(r))
	}()
	synctest.Wait()
	return done
}

func (f *fixture) wantOutcome(t *testing.T, c *daemonv1.Command, code string) {
	t.Helper()
	synctest.Wait()
	row, err := f.db.Command(t.Context(), c.CommandId)
	if err != nil || row == nil || row.Phase != "done" || row.ErrorCode != code {
		t.Fatalf("%+v %v, want code %q", row, err, code)
	}
}

// readCommands are the commands of the panel that only read a repository, by
// the restic command of stepRunner.
func (f *fixture) readCommands() map[string]func(*testing.T) *daemonv1.Command {
	return map[string]func(*testing.T) *daemonv1.Command{
		"scan": f.scan,
		"stats": func(t *testing.T) *daemonv1.Command {
			return f.command(t, &daemonv1.RepositoryStats{Repository: f.repo, Mode: daemonv1.StatsMode_STATS_MODE_RAW_DATA})
		},
	}
}

// The node serves a download while the panel lists the snapshots or measures
// the repository, whichever came first, and both finish.
//
// Task: TASK-0774 AC-01
func TestDownloadBesideARead(t *testing.T) {
	for _, op := range []string{"scan", "stats"} {
		for _, first := range []string{op, "download"} {
			t.Run(op+"/"+first+" first", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					f, r := stepFixture(t)
					var read *daemonv1.Command
					var download <-chan error
					if first == "download" {
						download = f.startDownload(t)
						read = f.submit(t, f.readCommands()[op](t))
					} else {
						read = f.submit(t, f.readCommands()[op](t))
						download = f.startDownload(t)
					}
					if got, want := r.now(), strings.Join(slices.Sorted(slices.Values([]string{op, "download"})), " "); got != want {
						t.Fatalf("%q run, want %q", got, want)
					}
					r.finish(t, op)
					f.wantOutcome(t, read, "")
					r.finish(t, "download")
					if err := <-download; err != nil {
						t.Fatal(err)
					}
				})
			})
		}
	}
}

// A backup and a read use the same place for the one writer of the node, so a
// read never adds a restic process to those of a backup, a restore or another
// repository. The backup waits for the read and then runs.
//
// Task: TASK-0774 AC-01
func TestBackupWaitsForARead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := stepFixture(t)
		read := f.submit(t, f.scan(t))
		second := f.submit(t, f.readCommands()["stats"](t))
		if got := r.now(); got != "scan" {
			t.Fatalf("%q run", got)
		}
		r.finish(t, "scan")
		f.wantOutcome(t, read, "")
		if got := r.now(); got != "stats" {
			t.Fatalf("%q run", got)
		}
		backup := f.startBackup(t)
		if got := r.now(); got != "stats" {
			t.Fatalf("%q run beside the read", got)
		}
		r.finish(t, "stats")
		f.wantOutcome(t, second, "")
		if got := r.now(); got != "backup" {
			t.Fatalf("%q run after the read", got)
		}
		r.finish(t, "backup")
		if err := <-backup; err != nil {
			t.Fatal(err)
		}
	})
}

// The node itself keeps a change and every reader apart, whatever the panel
// asked for: beside a download nothing changes the repository, also when a read
// ran and ended meanwhile, and beside a change no download starts.
//
// Task: TASK-0774 AC-02
func TestChangesAndReadersExcludeEachOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const busy = "backup_repository_busy"
		f, r := stepFixture(t)
		changes := func() map[string]*daemonv1.Command {
			return map[string]*daemonv1.Command{
				"prune":  f.command(t, &daemonv1.PruneRepository{Repository: f.repo}),
				"forget": f.command(t, &daemonv1.ForgetSnapshots{Repository: f.repo, SnapshotIds: []string{strings.Repeat("c", 64)}}),
				"key":    f.command(t, &daemonv1.RemoveKey{Repository: f.repo, KeyId: strings.Repeat("b", 64)}),
			}
		}
		download := f.startDownload(t)
		read := f.submit(t, f.scan(t))
		r.finish(t, "scan")
		f.wantOutcome(t, read, "")
		for name, c := range changes() {
			f.submit(t, c)
			if got := r.now(); got != "download" {
				t.Fatalf("%s: %q run", name, got)
			}
			f.wantOutcome(t, c, busy)
		}
		r.finish(t, "download")
		if err := <-download; err != nil {
			t.Fatal(err)
		}

		// A change that arrives during a read waits for the writer's place.
		read = f.submit(t, f.scan(t))
		prune := f.submit(t, changes()["prune"])
		if got := r.now(); got != "scan" {
			t.Fatalf("%q run", got)
		}
		r.finish(t, "scan")
		f.wantOutcome(t, read, "")
		if got := r.now(); got != "prune" {
			t.Fatalf("%q run", got)
		}
		refused := f.startDownload(t)
		if err := <-refused; err == nil || r.now() != "prune" {
			t.Fatal("a download runs beside a prune:", err)
		}
		r.finish(t, "prune")
		f.wantOutcome(t, prune, "")
	})
}

// A transfer that takes the repository along waits for the read, too.
//
// Task: TASK-0774 AC-02
func TestTransferWaitsForARead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := stepFixture(t)
		f.submit(t, f.readCommands()["stats"](t))
		held := f.hold(t.Context())
		synctest.Sleep(time.Second)
		select {
		case h := <-held:
			t.Fatal("the transfer did not wait:", h.err)
		default:
		}
		r.finish(t, "stats")
		h := <-held
		if h.err != nil {
			t.Fatal(h.err)
		}
		h.release()
	})
}

// A download that ends while the node measures the size takes the lock file of
// its restic with it. Only the repository itself has to be there.
//
// Task: TASK-0774 AC-01
func TestMeasurementBesideAVanishingLock(t *testing.T) {
	f := newFixture(t)
	f.repository(t)
	id := f.repo.RepositoryId
	if err := f.s.root.MkdirAll(path.Join(id, "locks"), 0o700); err != nil {
		t.Fatal(err)
	}
	stop, stopped := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				stopped <- nil
				return
			default:
			}
			lock := path.Join(id, "locks", "a")
			if err := errors.Join(f.s.root.WriteFile(lock, nil, 0o600), f.s.root.Remove(lock)); err != nil {
				stopped <- err
				return
			}
		}
	}()
	for range 2000 {
		if _, err := treeBytes(t.Context(), f.s.root, id); err != nil {
			t.Error(err)
			break
		}
	}
	close(stop)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if _, err := treeBytes(t.Context(), f.s.root, ids.New(ids.BackupRepository)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a repository that is missing was measured:", err)
	}
}
