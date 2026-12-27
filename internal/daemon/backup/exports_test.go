package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// exportRunner dumps fixed bytes and counts the dumps. dump, when set, writes
// them instead.
type exportRunner struct {
	*fakeRunner
	tar   []byte
	size  uint64
	dumps atomic.Int32
	dump  func(context.Context, io.Writer) error
	stats func(context.Context) error
}

func (r *exportRunner) Stats(ctx context.Context, _ restic.Repo, _ string, _ restic.StatsMode) (restic.Stats, error) {
	if r.stats != nil {
		if err := r.stats(ctx); err != nil {
			return restic.Stats{}, err
		}
	}
	return restic.Stats{TotalBytes: r.size}, nil
}

func (r *exportRunner) Dump(ctx context.Context, _ restic.Repo, _, _ string, w io.Writer) error {
	r.dumps.Add(1)
	if r.dump != nil {
		return r.dump(ctx, w)
	}
	_, err := w.Write(r.tar)
	return err
}

func newExportFixture(t *testing.T) (*fixture, *exportRunner) {
	t.Helper()
	f := newFixture(t)
	r := &exportRunner{fakeRunner: f.r, tar: restoreTar(t, "world/level.dat", "snapshot bytes"), size: 14}
	f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) { return r, func() {}, nil }
	return f, r
}

func resumable(b *daemonv1.PrepareBackupDownload) { b.ResumableExport = true }

// sameBackup asks for the backup and snapshot of an earlier download.
func sameBackup(of *daemonv1.PrepareBackupDownload) func(*daemonv1.PrepareBackupDownload) {
	return func(b *daemonv1.PrepareBackupDownload) {
		b.ServerId, b.BackupId, b.SnapshotId = of.ServerId, of.BackupId, of.SnapshotId
	}
}

// nextPrepare is the panel's second Prepare of a download: the same grant and
// lease with a new token.
func nextPrepare(b *daemonv1.PrepareBackupDownload, export bool) *daemonv1.Command {
	next := proto.CloneOf(b)
	next.TokenJti = strings.TrimPrefix(ids.New(ids.Command), "cmd_")[:22]
	next.ExpiresAt = timestamppb.New(time.Now().Add(10 * time.Minute))
	next.ResumableExport = export
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_PrepareBackupDownload{PrepareBackupDownload: next}}
}

func (f *fixture) prepareNext(t *testing.T, b *daemonv1.PrepareBackupDownload, export bool) *daemonv1.PrepareBackupDownload {
	t.Helper()
	c := nextPrepare(b, export)
	report, err := f.s.PrepareDownload(t.Context(), c)
	if err != nil || report.GetCommandResult().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal("second Prepare", report, err)
	}
	return c.GetPrepareBackupDownload()
}

// joinDownloads waits until no download waits for an export any more.
func (f *fixture) joinDownloads(t *testing.T) {
	t.Helper()
	f.s.mu.Lock()
	var done []chan struct{}
	for _, g := range f.s.downloads {
		if g.exporting {
			done = append(done, g.done)
		}
	}
	f.s.mu.Unlock()
	for _, d := range done {
		<-d
	}
}

// joinDownload waits until b does not wait for its export any more.
func (f *fixture) joinDownload(b *daemonv1.PrepareBackupDownload) {
	f.s.mu.Lock()
	g := f.s.downloads[b.TokenJti]
	f.s.mu.Unlock()
	if g != nil {
		<-g.done
	}
}

func (f *fixture) downloadEvents(t *testing.T, b *daemonv1.PrepareBackupDownload) (names []string, ready *daemonv1.BackupExportReady, failure string) {
	t.Helper()
	events, err := f.db.OperationEvents(t.Context(), 0, 128)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		switch {
		case e.GetExportProgress().GetDownloadId() == b.DownloadId:
			names = append(names, "progress")
		case e.GetExportReady().GetDownloadId() == b.DownloadId:
			names = append(names, "ready")
			ready = e.GetExportReady()
		case e.GetDownload().GetDownloadId() == b.DownloadId:
			names = append(names, "outcome")
			failure = e.GetDownload().GetErrorCode()
		case e.GetLease().GetAttemptId() == b.DownloadId:
			names = append(names, strings.ToLower(strings.TrimPrefix(e.GetLease().GetKind().String(), "LEASE_EVENT_KIND_")))
		}
	}
	return names, ready, failure
}

func (f *fixture) exportNames(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.dir, "backups", exportsDir))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func (f *fixture) setExportBudget(t *testing.T, bytes uint64) {
	t.Helper()
	if err := f.db.SetNodeSettings(t.Context(), &daemonv1.NodeSettings{BackupExportMaxBytes: &bytes}); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) reservedBytes() uint64 {
	f.s.exports.mu.Lock()
	defer f.s.exports.mu.Unlock()
	return f.s.exports.reserved
}

func readExport(t *testing.T, s *Service, id string) []byte {
	t.Helper()
	r, err := s.OpenExport(id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(io.NewSectionReader(r, 0, 1<<40))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Task: TASK-0551 AC-01
func TestSupportsExports(t *testing.T) {
	for contract, want := range map[string]bool{"v1.9": false, "v1.11": false, "v1.12": false, "v1.13": true, "v1.14": true, "v2.0": true, "": false, "v1": false, "vx.y": false} {
		if SupportsExports(contract) != want {
			t.Errorf("%q: want %v", contract, want)
		}
	}
}

// An export has exactly the bytes of the stream, is announced with its size
// and digest under its lease, and opens only with the token prepared for it.
//
// Task: TASK-0551 AC-01 AC-02 (SPEC-0006 AC-70)
func TestExportHasTheStreamsBytesAndItsOwnToken(t *testing.T) {
	f, r := newExportFixture(t)
	first := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
	f.joinDownloads(t)
	names, ready, _ := f.downloadEvents(t, first)
	if !slices.Equal(names, []string{"progress", "started", "ready", "ended"}) {
		t.Fatal(names)
	}
	var stream bytes.Buffer
	s := prepareDownload(t, f, first.ServerId, 3600, sameBackup(first)).GetPrepareBackupDownload()
	if export, _, err := f.s.ExchangeExport(s.ServerId, s.BackupId, s.TokenJti); export != nil || err != nil {
		t.Fatal("a streamed download was exchanged", export, err)
	}
	if err := f.s.Download(t.Context(), s.ServerId, s.BackupId, s.TokenJti, &stream, func(string) {}, func() {}); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(stream.Bytes())
	got := readExport(t, f.s, ready.GetExportId())
	if !bytes.Equal(got, stream.Bytes()) || ready.GetSizeBytes() != uint64(len(got)) || ready.GetSha256() != hex.EncodeToString(sum[:]) || len(ready.GetExportId()) > 64 {
		t.Fatal("the export differs from the stream", ready, len(got), stream.Len())
	}
	if st, err := os.Stat(filepath.Join(f.dir, "backups", exportsDir)); err != nil || st.Mode().Perm() != 0700 {
		t.Fatal(st, err)
	}
	if st, err := os.Stat(filepath.Join(f.dir, "backups", exportPath(ready.GetExportId()))); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal(st, err)
	}
	if f.reservedBytes() != 0 {
		t.Fatal("the build kept its reservation")
	}

	// The token of the first Prepare opens nothing.
	if export, _, err := f.s.ExchangeExport(first.ServerId, first.BackupId, first.TokenJti); export != nil || runtime.Code(err) != "not_found" {
		t.Fatal(export, err)
	}
	// A second Prepare gets the export of its download only for the same
	// server, backup and snapshot.
	for _, change := range []func(*daemonv1.PrepareBackupDownload){
		func(b *daemonv1.PrepareBackupDownload) { b.ServerId = ids.New(ids.Server) },
		func(b *daemonv1.PrepareBackupDownload) { b.BackupId = ids.New(ids.Backup) },
		func(b *daemonv1.PrepareBackupDownload) { b.SnapshotId = strings.Repeat("e", 64) },
	} {
		c := nextPrepare(first, true)
		change(c.GetPrepareBackupDownload())
		if _, err := f.s.PrepareDownload(t.Context(), c); runtime.Code(err) != "operation_interrupted" {
			t.Fatal("a foreign Prepare got the export", err)
		}
	}
	next := f.prepareNext(t, first, true)
	for _, id := range [][3]string{{ids.New(ids.Server), next.BackupId, next.TokenJti}, {next.ServerId, ids.New(ids.Backup), next.TokenJti}, {next.ServerId, next.BackupId, first.TokenJti}} {
		if export, _, err := f.s.ExchangeExport(id[0], id[1], id[2]); export != nil || runtime.Code(err) != "not_found" {
			t.Fatal("foreign token", export, err)
		}
	}
	if err := f.s.Download(t.Context(), next.ServerId, next.BackupId, next.TokenJti, io.Discard, func(string) { t.Error("streamed an export token") }, func() {}); runtime.Code(err) != "not_found" {
		t.Fatal(err)
	}
	export, release, err := f.s.ExchangeExport(next.ServerId, next.BackupId, next.TokenJti)
	if err != nil || export.ID != ready.GetExportId() || export.SHA256 != ready.GetSha256() || export.Size != int64(len(got)) || export.LimitKiB != 17 || export.Name != first.ServerId+"-"+first.BackupId+".tar.gz" {
		t.Fatal(export, err)
	}
	release()
	if export, _, err := f.s.ExchangeExport(next.ServerId, next.BackupId, next.TokenJti); export != nil || runtime.Code(err) != "token_invalid" {
		t.Fatal("a token was exchanged twice", export, err)
	}
	// The second Prepare neither renews the lease nor reads the repository.
	if names, _, _ = f.downloadEvents(t, first); len(names) != 4 || r.dumps.Load() != 2 {
		t.Fatal(names, r.dumps.Load())
	}
}

// Task: TASK-0551 AC-01 AC-02 (SPEC-0006 AC-70)
func TestExportIsReusedOnlyForItsOwnBackup(t *testing.T) {
	f, r := newExportFixture(t)
	first := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
	f.joinDownloads(t)
	_, built, _ := f.downloadEvents(t, first)
	again := prepareDownload(t, f, first.ServerId, 3600, resumable, sameBackup(first)).GetPrepareBackupDownload()
	f.joinDownloads(t)
	names, ready, _ := f.downloadEvents(t, again)
	if ready.GetExportId() != built.GetExportId() || ready.GetSha256() != built.GetSha256() || !slices.Equal(names, []string{"progress", "started", "ready", "ended"}) || r.dumps.Load() != 1 {
		t.Fatal("the export was not reused", names, ready, r.dumps.Load())
	}
	f.setExportBudget(t, 0)
	off := prepareDownload(t, f, first.ServerId, 3600, resumable, sameBackup(first)).GetPrepareBackupDownload()
	if names, _, _ = f.downloadEvents(t, off); !slices.Equal(names, []string{"started"}) {
		t.Fatal("exports are off, but one was reused", names)
	}
	f.setExportBudget(t, 1<<30)
	for name, change := range map[string]func(*daemonv1.PrepareBackupDownload){
		"server":   func(b *daemonv1.PrepareBackupDownload) { b.ServerId = ids.New(ids.Server) },
		"backup":   func(b *daemonv1.PrepareBackupDownload) { b.BackupId = ids.New(ids.Backup) },
		"snapshot": func(b *daemonv1.PrepareBackupDownload) { b.SnapshotId = strings.Repeat("d", 64) },
	} {
		other := prepareDownload(t, f, first.ServerId, 3600, resumable, sameBackup(first), change).GetPrepareBackupDownload()
		f.joinDownloads(t)
		if _, ready, _ = f.downloadEvents(t, other); ready == nil || ready.GetExportId() == built.GetExportId() {
			t.Errorf("another %s got the export of the first: %v", name, ready)
		}
	}
}

// Without room for an export the download streams: at once when exports are
// off, else after the build ended with a code the panel answers with a
// stream. Nothing of the build is left.
//
// Task: TASK-0551 AC-01 (SPEC-0006 AC-70)
func TestExportFallsBackToTheStream(t *testing.T) {
	noise := func(n int) []byte {
		b := make([]byte, n)
		_, _ = rand.Read(b)
		return b
	}
	for name, c := range map[string]struct {
		setup func(*testing.T, *fixture, *exportRunner)
		code  string // "": the first Prepare already streams
	}{
		"exports off": {func(t *testing.T, f *fixture, _ *exportRunner) { f.setExportBudget(t, 0) }, ""},
		"snapshot over the budget": {func(t *testing.T, f *fixture, r *exportRunner) {
			f.setExportBudget(t, exportWindow)
			r.size = exportWindow + 1
			r.dump = func(context.Context, io.Writer) error { t.Error("dumped a snapshot that cannot fit"); return nil }
		}, "backup_storage_limit"},
		"build over the budget": {func(t *testing.T, f *fixture, _ *exportRunner) {
			f.setExportBudget(t, exportWindow-1)
		}, "backup_storage_limit"},
		"disk reserve": {func(_ *testing.T, f *fixture, _ *exportRunner) { f.s.o.Reserve = 1 << 60 }, "disk_reserve_exceeded"},
		"no hard links, found at start": {func(_ *testing.T, f *fixture, _ *exportRunner) {
			f.s.exports.link = func(string, string) error { return unix.EPERM }
			f.s.probeExportLinks()
		}, ""},
		"no hard links, found by the build": {func(_ *testing.T, f *fixture, _ *exportRunner) {
			f.s.exports.link = func(string, string) error { return unix.EPERM }
		}, "backup_storage_limit"},
		"larger than its snapshot": {func(_ *testing.T, _ *fixture, r *exportRunner) {
			r.size, r.tar = 1<<20, noise(18<<20)
		}, "backup_storage_limit"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, r := newExportFixture(t)
				c.setup(t, f, r)
				b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
				f.joinDownloads(t)
				names, _, code := f.downloadEvents(t, b)
				if c.code == "" {
					if !slices.Equal(names, []string{"started"}) {
						t.Fatal(names)
					}
				} else {
					if code != c.code || !slices.Equal(names, []string{"progress", "started", "outcome", "ended"}) {
						t.Fatal(names, code)
					}
					b.Lease.LeaseId = ids.New(ids.RepositoryLease)
					b = f.prepareNext(t, b, false)
				}
				if left := f.exportNames(t); len(left) != 0 || f.reservedBytes() != 0 {
					t.Fatal("the build left", left, f.reservedBytes())
				}
				r.dump = nil
				var out bytes.Buffer
				if err := f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, &out, func(string) {}, func() {}); err != nil || out.Len() == 0 {
					t.Fatal("no stream", out.Len(), err)
				}
			})
		})
	}
}

// Every window is reserved before it is written, and a build that cannot get
// the next one writes no byte of it (S-06).
//
// Task: TASK-0551 AC-01 (SPEC-0006 AC-70)
func TestExportReservesBeforeItWrites(t *testing.T) {
	f, r := newExportFixture(t)
	f.setExportBudget(t, 2*exportWindow)
	r.size, r.tar = 3*exportWindow/2, make([]byte, 3*exportWindow/2)
	_, _ = rand.Read(r.tar)
	windows := 0
	f.s.o.Hook = func(point string) error {
		if point != "export:reserve" {
			return nil
		}
		windows++
		entries := f.exportNames(t)
		st, err := os.Stat(filepath.Join(f.dir, "backups", exportsDir, entries[0]))
		if err != nil || uint64(max(st.Size(), 0)) > f.reservedBytes() {
			t.Error("written without a reservation", st.Size(), f.reservedBytes(), err)
		}
		if windows == 2 {
			f.setExportBudget(t, exportWindow)
		}
		return nil
	}
	b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
	f.joinDownloads(t)
	if _, _, code := f.downloadEvents(t, b); code != "backup_storage_limit" || windows != 2 {
		t.Fatal(code, windows)
	}
	if left := f.exportNames(t); len(left) != 0 || f.reservedBytes() != 0 {
		t.Fatal("the build left", left, f.reservedBytes())
	}
}

// A restart ends a build and removes its file; a complete export survives it
// together with its download. Files the journal does not know, and exports of
// an earlier enrollment, go at start.
//
// Task: TASK-0551 AC-01 (SPEC-0006 AC-70)
func TestExportRestart(t *testing.T) {
	f, r := newExportFixture(t)
	done := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
	f.joinDownloads(t)
	_, ready, _ := f.downloadEvents(t, done)
	want := readExport(t, f.s, ready.GetExportId())
	entered := make(chan struct{})
	r.dump = func(ctx context.Context, w io.Writer) error {
		_, _ = w.Write(make([]byte, 1<<20))
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}
	command := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable)
	running := command.GetPrepareBackupDownload()
	<-entered
	if left := f.exportNames(t); len(left) != 2 {
		t.Fatal(left)
	}
	f.s.Close()
	// The daemon died: neither the end of the build nor its cleanup happened.
	old, err := f.db.Command(t.Context(), command.CommandId)
	if err != nil {
		t.Fatal(err)
	}
	old.Backup.Fenced = false
	if err = f.db.CommitOperation(t.Context(), old, nil); err != nil {
		t.Fatal(err)
	}
	area := filepath.Join(f.dir, "backups", exportsDir)
	for _, name := range []string{"0123.partial", strings.Repeat("0", 32) + ".tar.gz"} {
		if err = os.WriteFile(filepath.Join(area, name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	options := f.s.o
	if f.s, err = New(t.Context(), options); err != nil {
		t.Fatal(err)
	}
	if left := f.exportNames(t); !slices.Equal(left, []string{ready.GetExportId() + ".tar.gz"}) {
		t.Fatal(left)
	}
	if names, _, code := f.downloadEvents(t, running); code != "operation_interrupted" || names[len(names)-1] != "ended" {
		t.Fatal(names, code)
	}
	next := f.prepareNext(t, done, true)
	export, release, err := f.s.ExchangeExport(next.ServerId, next.BackupId, next.TokenJti)
	if err != nil || !bytes.Equal(readExport(t, f.s, export.ID), want) {
		t.Fatal("the export did not survive", err)
	}
	release()

	// A new enrollment starts without exports.
	f.s.Close()
	if err = f.db.Close(); err != nil {
		t.Fatal(err)
	}
	if f.db, err = store.Open(t.Context(), filepath.Join(f.dir, "state"), 2); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Close() })
	options.Store = f.db
	if f.s, err = New(t.Context(), options); err != nil {
		t.Fatal(err)
	}
	if left := f.exportNames(t); len(left) != 0 {
		t.Fatal("exports of an earlier enrollment", left)
	}
}

// One build per server and two per node; a waiting download of the same
// backup takes the finished export instead of building it again.
//
// Task: TASK-0551 AC-02 (SPEC-0006 AC-70)
func TestExportBuildLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := newExportFixture(t)
		started, finish := make(chan struct{}, 8), make(chan struct{})
		r.dump = func(ctx context.Context, w io.Writer) error {
			started <- struct{}{}
			select {
			case <-finish:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		running := func() int { synctest.Wait(); return len(started) }
		first := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
		synctest.Wait()
		same := prepareDownload(t, f, first.ServerId, 3600, resumable, sameBackup(first)).GetPrepareBackupDownload()
		prepareDownload(t, f, first.ServerId, 3600, resumable)
		if n := running(); n != 1 {
			t.Fatalf("%d builds of one server", n)
		}
		prepareDownload(t, f, ids.New(ids.Server), 3600, resumable)
		synctest.Wait()
		last := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
		if n := running(); n != 2 {
			t.Fatalf("%d builds on the node", n)
		}
		// A server's deletion ends its waiting download.
		if err := f.s.CancelDownloads(t.Context(), last.ServerId); err != nil {
			t.Fatal(err)
		}
		if _, _, code := f.downloadEvents(t, last); code != "operation_canceled" {
			t.Fatal(code)
		}
		close(finish)
		f.joinDownloads(t)
		_, a, _ := f.downloadEvents(t, first)
		_, b, _ := f.downloadEvents(t, same)
		if a == nil || a.GetExportId() != b.GetExportId() || running() != 3 {
			t.Fatal(a, b, running())
		}
	})
}

// Two servers whose builds take hours do not hold up a third: it waits only
// exportSlotWait for a slot and then streams, and so does another backup of a
// server that builds already. A build that ends in time is waited for.
//
// Task: TASK-0551 AC-01 (SPEC-0006 AC-70)
func TestExportSlotIsNotWaitedForLong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := newExportFixture(t)
		build := 5 * time.Hour
		r.dump = func(ctx context.Context, w io.Writer) error {
			select {
			case <-time.After(build):
			case <-ctx.Done():
				return ctx.Err()
			}
			_, err := w.Write(r.tar)
			return err
		}
		ended := func(b *daemonv1.PrepareBackupDownload) (string, time.Duration) {
			start := time.Now()
			f.joinDownload(b)
			_, _, code := f.downloadEvents(t, b)
			return code, time.Since(start)
		}
		var slots []*daemonv1.PrepareBackupDownload
		for range exportBuildsPerNode {
			slots = append(slots, prepareDownload(t, f, ids.New(ids.Server), 6*3600, resumable).GetPrepareBackupDownload())
			synctest.Wait()
		}
		for _, server := range []string{ids.New(ids.Server), slots[0].ServerId} {
			b := prepareDownload(t, f, server, 6*3600, resumable).GetPrepareBackupDownload()
			if code, took := ended(b); code != "backup_storage_limit" || took != exportSlotWait {
				t.Fatal(code, took)
			}
			// The panel prepares the same download as a stream.
			dump := r.dump
			r.dump = nil
			b = f.prepareNext(t, b, false)
			var out bytes.Buffer
			if err := f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, &out, func(string) {}, func() {}); err != nil || out.Len() == 0 {
				t.Fatal(out.Len(), err)
			}
			r.dump = dump
		}
		f.joinDownloads(t)
		if left := f.exportNames(t); len(left) != len(slots) {
			t.Fatal("the builds with a slot", left)
		}
		build = exportSlotWait - time.Second
		server := ids.New(ids.Server)
		prepareDownload(t, f, server, 3600, resumable)
		synctest.Wait()
		b := prepareDownload(t, f, server, 3600, resumable).GetPrepareBackupDownload()
		if code, _ := ended(b); code != "" {
			t.Fatal("did not wait for a short build", code)
		}
	})
}

// The build of an export holds its repository like every other command: a
// transfer waits for it, and a repository in transfer refuses a build. A
// finished export needs no repository.
//
// Task: TASK-0551 AC-01, TASK-0638 AC-01
func TestExportBuildAndTransferExcludeEachOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := newExportFixture(t)
		finish := make(chan struct{})
		r.dump = func(ctx context.Context, w io.Writer) error {
			select {
			case <-finish:
			case <-ctx.Done():
				return ctx.Err()
			}
			_, err := w.Write(r.tar)
			return err
		}
		b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
		synctest.Wait()
		held := f.hold(t.Context())
		synctest.Wait()
		if len(held) != 0 {
			t.Fatal("a transfer streams the repository of a running build")
		}
		close(finish)
		f.joinDownload(b)
		transfer := <-held
		_, ready, code := f.downloadEvents(t, b)
		if ready == nil || transfer.err != nil {
			t.Fatal(code, transfer.err)
		}
		readExport(t, f.s, ready.GetExportId())
		refused := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
		f.joinDownload(refused)
		if _, ready, code := f.downloadEvents(t, refused); ready != nil || code != "backup_repository_busy" || r.dumps.Load() != 1 {
			t.Fatal("a build during the transfer", code, r.dumps.Load())
		}
		transfer.release()
		again := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
		f.joinDownload(again)
		if _, ready, code := f.downloadEvents(t, again); ready == nil {
			t.Fatal("a build after the transfer", code)
		}
	})
}

// An export that fails after it got its name leaves no file, journal entry or
// budget behind; one that cannot be removed yet stays counted until it can.
//
// Task: TASK-0551 AC-01 (S-06)
func TestExportThatFailsAfterItsLinkIsRemoved(t *testing.T) {
	for name, stuck := range map[string]bool{"removed at once": false, "removed later": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, r := newExportFixture(t)
				var blocker string
				f.s.o.Hook = func(point string) error {
					if point != "export:published" {
						return nil
					}
					if name := f.exportNames(t)[0]; stuck {
						// A directory with an entry cannot be removed like a file.
						blocker = filepath.Join(f.dir, "backups", exportsDir, name, "entry")
						if err := errors.Join(os.Remove(filepath.Dir(blocker)), os.Mkdir(filepath.Dir(blocker), 0700), os.WriteFile(blocker, nil, 0600)); err != nil {
							t.Error(err)
						}
					}
					return errors.New("disk trouble")
				}
				b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
				f.joinDownloads(t)
				if _, ready, code := f.downloadEvents(t, b); ready != nil || code != "backup_failed" {
					t.Fatal(ready, code)
				}
				f.s.o.Hook = nil
				if stuck {
					if room, err := f.s.exportRoom(t.Context()); err != nil || len(f.exportNames(t)) != 1 {
						t.Fatal(room, err, f.exportNames(t))
					}
					f.setExportBudget(t, exportWindow) // all of it, once the leftover is evicted
					r.size = 1
					again := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
					f.joinDownloads(t)
					if _, _, code := f.downloadEvents(t, again); code != "backup_storage_limit" {
						t.Fatal("the leftover does not count", code)
					}
					if err := os.Remove(blocker); err != nil {
						t.Fatal(err)
					}
					synctest.Sleep(time.Minute + time.Second)
				}
				listed, err := f.db.BackupExports(t.Context())
				if left := f.exportNames(t); len(left) != 0 || len(listed) != 0 || err != nil || f.reservedBytes() != 0 {
					t.Fatal(left, listed, err, f.reservedBytes())
				}
			})
		})
	}
}

// An export area that cannot be recovered does not stop the daemon: downloads
// stream until the next start, and the log names the directory.
//
// Task: TASK-0551 AC-01
func TestExportAreaFailureKeepsTheDaemonRunning(t *testing.T) {
	f, r := newExportFixture(t)
	done := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
	f.joinDownloads(t)
	_, ready, _ := f.downloadEvents(t, done)
	f.s.Close()
	area := filepath.Join(f.dir, "backups", exportsDir)
	if err := errors.Join(os.Rename(area, area+".aside"), os.WriteFile(area, nil, 0600)); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	options := f.s.o
	var err error
	if f.s, err = New(t.Context(), options); err != nil {
		t.Fatal(err)
	}
	if text := logs.String(); !strings.Contains(text, "level=ERROR") || !strings.Contains(text, area) || !strings.Contains(text, "no budget counts") {
		t.Fatal(text)
	}
	before := r.dumps.Load()
	b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
	if err = f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) {}, func() {}); err != nil || r.dumps.Load() != before+1 {
		t.Fatal(err)
	}
	// The next start has them again.
	f.s.Close()
	if err = errors.Join(os.Remove(area), os.Rename(area+".aside", area)); err != nil {
		t.Fatal(err)
	}
	if f.s, err = New(t.Context(), options); err != nil {
		t.Fatal(err)
	}
	if len(readExport(t, f.s, ready.GetExportId())) == 0 {
		t.Fatal("the export did not survive")
	}
}

// While the file of an export is deleted, or a drop waits for a canceled
// build, other servers prepare downloads and read their exports. The export
// itself is found by nobody any more, but counts until it is gone.
//
// Task: TASK-0551 AC-02 (S-08)
func TestExportDeletionHoldsUpNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := newExportFixture(t)
		build := func(server string) *daemonv1.BackupExportReady {
			b := prepareDownload(t, f, server, 3600, resumable).GetPrepareBackupDownload()
			f.joinDownload(b)
			_, ready, code := f.downloadEvents(t, b)
			if ready == nil {
				t.Fatal(code)
			}
			return ready
		}
		server := ids.New(ids.Server)
		b := prepareDownload(t, f, server, 3600, resumable).GetPrepareBackupDownload()
		f.joinDownloads(t)
		_, dropped, _ := f.downloadEvents(t, b)
		f.ownServer(t, server)
		slow := make(chan struct{})
		var removals atomic.Int32
		f.s.o.Hook = func(point string) error {
			if point == "export:remove" {
				removals.Add(1)
				<-slow
			}
			return nil
		}
		drops := make(chan error, 2)
		for range cap(drops) {
			go func() {
				c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_DropBackupExport{DropBackupExport: &daemonv1.DropBackupExport{ServerId: server, BackupId: b.BackupId}}}
				_, err := f.s.Submit(t.Context(), c)
				drops <- err
			}()
		}
		synctest.Wait()
		if _, err := f.s.OpenExport(dropped.GetExportId()); runtime.Code(err) != "not_found" {
			t.Fatal("an export is opened while it is deleted", err)
		}
		if f.s.findExport(server, b.BackupId, b.SnapshotId) != nil {
			t.Fatal("an export is reused while it is deleted")
		}
		other := build(ids.New(ids.Server))
		readExport(t, f.s, other.GetExportId())
		if len(drops) != 0 || len(f.exportNames(t)) != 2 {
			t.Fatal("the deletion did not wait", len(drops), f.exportNames(t))
		}
		close(slow)
		for range cap(drops) {
			if err := <-drops; err != nil {
				t.Fatal(err)
			}
		}
		if left := f.exportNames(t); removals.Load() != 1 || !slices.Equal(left, []string{other.GetExportId() + ".tar.gz"}) {
			t.Fatal(removals.Load(), left)
		}

		// A canceled build that ends slowly.
		end := make(chan struct{})
		r.dump = func(ctx context.Context, _ io.Writer) error {
			<-ctx.Done()
			<-end
			return ctx.Err()
		}
		b = prepareDownload(t, f, server, 3600, resumable).GetPrepareBackupDownload()
		synctest.Wait()
		go func() { f.dropExport(t, server, b.BackupId); drops <- nil }()
		synctest.Wait()
		r.dump = nil
		build(ids.New(ids.Server))
		if len(drops) != 0 {
			t.Fatal("the drop did not wait for the build")
		}
		close(end)
		if err := <-drops; err != nil {
			t.Fatal(err)
		}
	})
}

// A build whose room is being freed by the deletion of another export waits
// for it instead of falling back.
//
// Task: TASK-0551 AC-01
func TestExportBudgetWaitsForADeletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, _ := newExportFixture(t)
		f.setExportBudget(t, exportWindow)
		b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
		f.joinDownloads(t)
		_, ready, _ := f.downloadEvents(t, b)
		slow := make(chan struct{})
		f.s.o.Hook = func(point string) error {
			if point == "export:remove" {
				<-slow
			}
			return nil
		}
		deleted := make(chan error, 1)
		go func() { deleted <- f.s.CancelDownloads(t.Context(), b.ServerId) }()
		synctest.Wait()
		next := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
		synctest.Wait()
		close(slow)
		f.joinDownloads(t)
		if _, second, code := f.downloadEvents(t, next); second == nil || <-deleted != nil || slices.Contains(f.exportNames(t), ready.GetExportId()+".tar.gz") {
			t.Fatal(code, f.exportNames(t))
		}
	})
}

// The tokens of one server cannot fill the node's table of prepared downloads:
// each counts until it expires, also after its exchange.
//
// Task: TASK-0551 AC-02 (S-08)
func TestExportTokensPerServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, _ := newExportFixture(t)
		server := ids.New(ids.Server)
		built := func(server string) *daemonv1.PrepareBackupDownload {
			b := prepareDownload(t, f, server, 3600, resumable).GetPrepareBackupDownload()
			f.joinDownloads(t)
			return b
		}
		waiting := built(server)
		for range exportTokensPerServer {
			b := f.prepareNext(t, built(server), true)
			_, release, err := f.s.ExchangeExport(b.ServerId, b.BackupId, b.TokenJti)
			if err != nil {
				t.Fatal(err)
			}
			release()
		}
		if _, err := f.s.PrepareDownload(t.Context(), nextPrepare(waiting, true)); runtime.Code(err) != "rate_limited" {
			t.Fatal("one token too many", err)
		}
		f.prepareNext(t, built(ids.New(ids.Server)), true)
		prepareDownload(t, f, server, 3600) // a stream has its own limits
		synctest.Sleep(10*time.Minute + 6*time.Second)
		f.prepareNext(t, built(server), true)
	})
}

// A backup over the whole budget falls back to the stream at once, not after
// the builds of others.
//
// Task: TASK-0551 AC-01 (SPEC-0006 AC-70)
func TestExportThatNeverFitsDoesNotQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := newExportFixture(t)
		f.setExportBudget(t, 1<<30)
		finish := make(chan struct{})
		r.dump = func(ctx context.Context, _ io.Writer) error {
			select {
			case <-finish:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		for range exportBuildsPerNode {
			prepareDownload(t, f, ids.New(ids.Server), 3600, resumable)
			synctest.Wait()
		}
		r.size = 1<<30 + 1
		b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
		synctest.Wait()
		if names, _, code := f.downloadEvents(t, b); code != "backup_storage_limit" || names[len(names)-1] != "ended" || r.dumps.Load() != exportBuildsPerNode {
			t.Fatal("still waiting for a slot", names, code)
		}
		close(finish)
		f.joinDownloads(t)
	})
}

// All downloads of one server, exports and streams, share one pace; another
// server has its own.
//
// Task: TASK-0551 AC-02
func TestDownloadsOfAServerShareOnePace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := newExportFixture(t)
		exchange := func(server string) (*Export, func()) {
			b := prepareDownload(t, f, server, 3600, resumable).GetPrepareBackupDownload()
			f.joinDownloads(t)
			b = f.prepareNext(t, b, true)
			export, release, err := f.s.ExchangeExport(b.ServerId, b.BackupId, b.TokenJti)
			if err != nil {
				t.Fatal(err)
			}
			return export, release
		}
		open := func(e *Export) ExportReader {
			r, err := f.s.OpenExport(e.ID)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		server := ids.New(ids.Server)
		a, releaseA := exchange(server)
		b, releaseB := exchange(server)
		other, releaseOther := exchange(ids.New(ids.Server))
		ra, rb, ro := open(a), open(b), open(other)
		if ra.Pace() == nil || ra.Pace() != rb.Pace() || ra.Pace() == ro.Pace() {
			t.Fatal("paces", ra.Pace(), rb.Pace(), ro.Pace())
		}
		// 170 KiB of a session, then streams of 170 KiB, all at 17 KiB/s.
		r.tar = make([]byte, 170<<10)
		_, _ = rand.Read(r.tar)
		stream := func(server string) time.Duration {
			c := prepareDownload(t, f, server, 3600).GetPrepareBackupDownload()
			start := time.Now()
			if err := f.s.Download(t.Context(), c.ServerId, c.BackupId, c.TokenJti, io.Discard, func(string) {}, func() {}); err != nil {
				t.Fatal(err)
			}
			return time.Since(start).Round(time.Second)
		}
		if err := ra.Pace().Wait(t.Context(), 170<<10, 17); err != nil {
			t.Fatal(err)
		}
		if took := stream(other.Name[:len(server)]); took != 10*time.Second {
			t.Fatal("the stream of another server took", took)
		}
		if err := ra.Pace().Wait(t.Context(), 170<<10, 17); err != nil {
			t.Fatal(err)
		}
		if took := stream(server); took != 20*time.Second {
			t.Fatal("a stream next to a session took", took)
		}
		// A response outlives the 10 minutes of its session, and the next
		// session shares the limit with it.
		_ = rb.Close()
		synctest.Sleep(10*time.Minute + 6*time.Second)
		releaseA()
		releaseB()
		c, releaseC := exchange(server)
		rc := open(c)
		start := time.Now()
		for _, r := range []ExportReader{ra, rc, ra} {
			if err := r.Pace().Wait(t.Context(), 170<<10, 17); err != nil {
				t.Fatal(err)
			}
		}
		if took := time.Since(start).Round(time.Second); took != 20*time.Second {
			t.Fatal("a session next to an older response took", took)
		}
		// Between two responses the session keeps the debt of the first.
		_, _ = ra.Close(), rc.Close()
		rc = open(c)
		start = time.Now()
		if err := rc.Pace().Wait(t.Context(), 1, 17); err != nil || time.Since(start).Round(time.Second) != 10*time.Second {
			t.Fatal("the next response of a session waited", time.Since(start), err)
		}
		_, _ = rc.Close(), ro.Close()
		releaseC()
		releaseOther()
		f.s.mu.Lock()
		defer f.s.mu.Unlock()
		if len(f.s.paces) != 0 {
			t.Fatal("paces left", len(f.s.paces))
		}
	})
}

// Progress comes at most every five seconds, and a build that outlives its
// lease is killed with it.
//
// Task: TASK-0551 AC-01 (SPEC-0006 AC-70)
func TestExportProgressAndDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := newExportFixture(t)
		r.size = 1 << 30
		r.dump = func(ctx context.Context, w io.Writer) error {
			noise := make([]byte, 64<<10)
			_, _ = rand.Read(noise)
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Second):
				}
				if _, err := w.Write(noise); err != nil {
					return err
				}
			}
		}
		b := prepareDownload(t, f, ids.New(ids.Server), 121, resumable).GetPrepareBackupDownload()
		f.joinDownloads(t)
		events, err := f.db.OperationEvents(t.Context(), 0, 128)
		if err != nil {
			t.Fatal(err)
		}
		var last uint64
		count := 0
		for _, e := range events {
			if p := e.GetExportProgress(); p != nil {
				if count++; count > 1 && p.GetBytes() <= last {
					t.Fatal("progress went back", last, p.GetBytes())
				}
				last = p.GetBytes()
			}
		}
		names, _, code := f.downloadEvents(t, b)
		if count < 10 || count > 25 || code != "backup_timeout" || names[len(names)-1] != "killed_at_deadline" {
			t.Fatal(count, code, names)
		}
		if left := f.exportNames(t); len(left) != 0 {
			t.Fatal(left)
		}
	})
}

// Task: TASK-0551 AC-02 (SPEC-0006 AC-70)
func TestExportRetention(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, _ := newExportFixture(t)
		build := func() (*daemonv1.PrepareBackupDownload, string) {
			b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
			f.joinDownloads(t)
			_, ready, _ := f.downloadEvents(t, b)
			return b, ready.GetExportId()
		}
		exists := func(id string) bool {
			synctest.Wait()
			return slices.Contains(f.exportNames(t), id+".tar.gz")
		}
		// A canceled download: the panel sends no token for the export.
		_, canceled := build()
		synctest.Sleep(exportUnclaimed - time.Second)
		if !exists(canceled) {
			t.Fatal("removed before its token could arrive")
		}
		synctest.Sleep(2 * time.Second)
		if exists(canceled) {
			t.Fatal("the export of a canceled download stayed")
		}
		// A reused export waits for the token of its new download.
		b, reused := build()
		synctest.Sleep(exportUnclaimed - time.Second)
		prepareDownload(t, f, b.ServerId, 3600, resumable, sameBackup(b))
		f.joinDownloads(t)
		synctest.Sleep(exportUnclaimed)
		if !exists(reused) {
			t.Fatal("a reused export went before its token could arrive")
		}
		// A prepared token that is never used expires after 10 min; the
		// export goes an hour later.
		b, unused := build()
		f.prepareNext(t, b, true)
		synctest.Sleep(10*time.Minute + 6*time.Second + exportIdle - 2*time.Second)
		if !exists(unused) {
			t.Fatal("removed within an hour of its last use")
		}
		synctest.Sleep(3 * time.Second)
		if exists(unused) {
			t.Fatal("an unused export stayed over an hour")
		}
		// In use it stays beyond a day, but a day is the end once it is free.
		b, used := build()
		next := f.prepareNext(t, b, true)
		_, release, err := f.s.ExchangeExport(next.ServerId, next.BackupId, next.TokenJti)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(2 * exportIdle)
		build() // its removal sweeps the area
		synctest.Sleep(exportMaxAge - 2*exportIdle + time.Minute)
		if !exists(used) {
			t.Fatal("removed while in use")
		}
		if e := f.s.findExport(b.ServerId, b.BackupId, b.SnapshotId); e != nil {
			t.Fatal("reused after its last day")
		}
		release()
		synctest.Sleep(time.Minute + time.Second)
		if exists(used) {
			t.Fatal("an export older than a day stayed")
		}
	})
}

// The journal follows the uses of an export once a minute and at the end of a
// session, not with every request of it.
//
// Task: TASK-0551 AC-02 (S-08)
func TestExportUseIsJournaledRarely(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, _ := newExportFixture(t)
		b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
		f.joinDownloads(t)
		stored := func() time.Time {
			t.Helper()
			listed, err := f.db.BackupExports(t.Context())
			if err != nil || len(listed) != 1 {
				t.Fatal(listed, err)
			}
			return listed[0].LastUsedAt
		}
		if !stored().IsZero() {
			t.Fatal("used before its token")
		}
		next := f.prepareNext(t, b, true)
		start := time.Now()
		export, release, err := f.s.ExchangeExport(next.ServerId, next.BackupId, next.TokenJti)
		if err != nil || !stored().Equal(start) {
			t.Fatal("the first use was not journaled", stored(), err)
		}
		request := func() {
			t.Helper()
			r, err := f.s.OpenExport(export.ID)
			if err != nil {
				t.Fatal(err)
			}
			_ = r.Close()
		}
		for range 59 {
			synctest.Sleep(time.Second)
			request()
		}
		if got := stored(); !got.Equal(start) {
			t.Fatal("a request wrote to the journal", got.Sub(start))
		}
		synctest.Sleep(time.Second)
		request()
		if got := stored(); got.Sub(start) != time.Minute {
			t.Fatal("no use journaled for a minute", got.Sub(start))
		}
		synctest.Sleep(10 * time.Second)
		release()
		if got := stored(); got.Sub(start) != 70*time.Second {
			t.Fatal("the end of the session was not journaled", got.Sub(start))
		}
		// The retention counts from the last use, not from the last write.
		synctest.Sleep(30 * time.Second)
		request()
		synctest.Sleep(exportIdle - time.Second)
		if left := f.exportNames(t); len(left) != 1 {
			t.Fatal("removed within an hour of its last use")
		}
		synctest.Sleep(2 * time.Second)
		if left := f.exportNames(t); len(left) != 0 {
			t.Fatal("stayed over an hour", left)
		}
	})
}

// A new export evicts the ones unused for the longest time, never one in use
// or one whose token is on its way.
//
// Task: TASK-0551 AC-01 (SPEC-0006 AC-70)
func TestExportEviction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := newExportFixture(t)
		r.size, r.tar = 1<<20, make([]byte, 1<<20)
		_, _ = rand.Read(r.tar)
		// Room for one build next to one export.
		f.setExportBudget(t, exportWindow+3<<19)
		build := func() (string, string) {
			b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
			f.joinDownloads(t)
			_, ready, code := f.downloadEvents(t, b)
			return ready.GetExportId(), code
		}
		a, _ := build()
		synctest.Sleep(2 * time.Second)
		b, _ := build()
		if _, code := build(); code != "backup_storage_limit" {
			t.Fatal("evicted an export before its token could arrive", code)
		}
		synctest.Sleep(exportHandover)
		e, release := f.s.useExport(a, false)
		if e == nil {
			t.Fatal("no export")
		}
		c, code := build()
		if left := f.exportNames(t); code != "" || len(left) != 2 || !slices.Contains(left, a+".tar.gz") || !slices.Contains(left, c+".tar.gz") {
			t.Fatal("evicted", left, "want without", b, code)
		}
		release()
	})
}

// A build that does not fit without the unused exports either evicts none of
// them (S-08).
//
// Task: TASK-0551 AC-02
func TestExportEvictsNothingInVain(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(*testing.T, *fixture, *exportRunner, *exportFile)
		code  string // of the second build; "" evicts the first export
	}{
		"disk below its reserve": {func(_ *testing.T, f *fixture, _ *exportRunner, _ *exportFile) {
			f.s.o.Reserve = 1 << 60
		}, "disk_reserve_exceeded"},
		"disk too small": {func(t *testing.T, f *fixture, r *exportRunner, e *exportFile) {
			r.size = 2 << 30
			leaveFree(t, f, e.ID, 1<<30)
		}, "disk_reserve_exceeded"},
		"disk large enough": {func(t *testing.T, f *fixture, r *exportRunner, e *exportFile) {
			r.size, e.Size = 2<<30, 4<<30
			leaveFree(t, f, e.ID, 1<<30)
		}, ""},
		"budget too small": {func(t *testing.T, f *fixture, _ *exportRunner, _ *exportFile) {
			f.setExportBudget(t, exportWindow-1)
		}, "backup_storage_limit"},
		"budget large enough": {func(t *testing.T, f *fixture, _ *exportRunner, _ *exportFile) {
			f.setExportBudget(t, exportWindow)
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, r := newExportFixture(t)
				f.setExportBudget(t, 8<<30)
				build := func() (*daemonv1.BackupExportReady, string) {
					b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
					f.joinDownloads(t)
					_, ready, code := f.downloadEvents(t, b)
					return ready, code
				}
				first, _ := build()
				synctest.Sleep(exportHandover)
				f.s.exports.mu.Lock()
				e := f.s.exports.files[first.GetExportId()]
				c.setup(t, f, r, e)
				f.s.exports.mu.Unlock()
				_, code := build()
				if kept := slices.Contains(f.exportNames(t), e.ID+".tar.gz"); code != c.code || kept != (code != "") {
					t.Fatalf("code %q, first export kept: %v", code, kept)
				}
			})
		})
	}
}

// leaveFree commits the disk except for free bytes while the export exists.
func leaveFree(t *testing.T, f *fixture, export string, free int64) {
	t.Helper()
	dir := filepath.Join(f.dir, "backups")
	f.s.o.Ledger.SetCommitments(dir, func(context.Context) (int64, error) {
		if _, err := os.Stat(filepath.Join(dir, exportPath(export))); errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		var st unix.Statfs_t
		if err := unix.Statfs(dir, &st); err != nil {
			return 0, err
		}
		return int64(min(st.Bavail*uint64(max(st.Bsize, 0)), 1<<62)) - free, nil
	})
}

// An export goes with its backup, its repository and its server, also while
// it is read.
//
// Task: TASK-0551 AC-02 (SPEC-0006 AC-70)
func TestExportIsDeletedWithItsBackup(t *testing.T) {
	for name, remove := range map[string]func(*testing.T, *fixture, *daemonv1.PrepareBackupDownload){
		"backup": func(t *testing.T, f *fixture, b *daemonv1.PrepareBackupDownload) {
			c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_ForgetSnapshots{ForgetSnapshots: &daemonv1.ForgetSnapshots{Repository: f.repo, SnapshotIds: []string{b.SnapshotId}}}}
			if err := f.db.RegisterBackupRepository(t.Context(), f.repo.RepositoryId); err != nil {
				t.Fatal(err)
			}
			if row := f.run(t, c); row.Outcome != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
				t.Fatal(row.ErrorCode)
			}
		},
		"gateway backup": func(t *testing.T, f *fixture, b *daemonv1.PrepareBackupDownload) {
			if b.Repository.Kind != daemonv1.RepositoryKind_REPOSITORY_KIND_GATEWAY {
				t.Fatal("not a gateway backup")
			}
			// Another server's or another backup's export stays, and a
			// repeated command succeeds again.
			neighbor := ids.New(ids.Server)
			f.ownServer(t, b.ServerId)
			f.ownServer(t, neighbor)
			for _, id := range [][2]string{{neighbor, b.BackupId}, {b.ServerId, ids.New(ids.Backup)}} {
				f.dropExport(t, id[0], id[1])
				if left := f.exportNames(t); len(left) != 2 {
					t.Fatal("a foreign command dropped an export", left)
				}
			}
			c := f.dropExport(t, b.ServerId, b.BackupId)
			if _, err := f.s.Submit(t.Context(), c); err != nil {
				t.Fatal(err)
			}
		},
		"server": func(t *testing.T, f *fixture, b *daemonv1.PrepareBackupDownload) {
			if err := f.s.CancelDownloads(t.Context(), b.ServerId); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := newExportFixture(t)
			b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable, func(b *daemonv1.PrepareBackupDownload) {
				if name == "gateway backup" {
					b.Repository = gatewayAccess(f.repo)
				}
			}).GetPrepareBackupDownload()
			other := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable, func(b *daemonv1.PrepareBackupDownload) { b.SnapshotId = strings.Repeat("d", 64) }).GetPrepareBackupDownload()
			f.joinDownloads(t)
			_, ready, _ := f.downloadEvents(t, b)
			_, kept, _ := f.downloadEvents(t, other)
			reader, err := f.s.OpenExport(ready.GetExportId())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reader.Close() }()
			remove(t, f, b)
			if _, err = reader.ReadAt(make([]byte, 1), 0); err == nil {
				t.Error("a removed export is still read")
			}
			if _, err = f.s.OpenExport(ready.GetExportId()); runtime.Code(err) != "not_found" {
				t.Error(err)
			}
			if left := f.exportNames(t); !slices.Equal(left, []string{kept.GetExportId() + ".tar.gz"}) {
				t.Error(left)
			}
			if name == "server" {
				return
			}
			// A token that arrives late starts no build without a lease.
			if _, err = f.s.PrepareDownload(t.Context(), nextPrepare(b, true)); runtime.Code(err) != "operation_interrupted" {
				t.Error(err)
			}
		})
	}
}

func gatewayAccess(r *daemonv1.RepositoryAccess) *daemonv1.RepositoryAccess {
	return &daemonv1.RepositoryAccess{RepositoryId: r.RepositoryId, Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_GATEWAY, Url: "https://10.20.30.40:8000/" + r.RepositoryId + "/", User: r.RepositoryId, Credential: "public-gateway-fixture", Password: r.Password}
}

// ownServer makes server one of this node.
func (f *fixture) ownServer(t *testing.T, server string) {
	t.Helper()
	if err := f.db.Commit(t.Context(), &store.Server{ID: server, VolumeReady: true, DataDir: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) dropExport(t *testing.T, server, backup string) *daemonv1.Command {
	t.Helper()
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_DropBackupExport{DropBackupExport: &daemonv1.DropBackupExport{ServerId: server, BackupId: backup}}}
	if report, err := f.s.Submit(t.Context(), c); err != nil || report.GetCommandResult().GetCommandId() != c.CommandId || report.GetCommandResult().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(report, err)
	}
	return c
}

// Dropping the export of a backup cancels its download that still builds one,
// so nothing is published afterwards; the build of another backup goes on.
//
// Task: TASK-0551 AC-02 (SPEC-0006 AC-70)
func TestDropExportCancelsTheBuild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := newExportFixture(t)
		release := make(chan struct{})
		r.dump = func(ctx context.Context, w io.Writer) error {
			select {
			case <-release:
				_, err := w.Write(r.tar)
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
		other := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
		synctest.Wait()
		f.ownServer(t, b.ServerId)
		f.dropExport(t, b.ServerId, b.BackupId)
		close(release)
		f.joinDownloads(t)
		if names, ready, code := f.downloadEvents(t, b); ready != nil || code == "" {
			t.Error("the build was not canceled", names, code)
		}
		_, ready, _ := f.downloadEvents(t, other)
		if left := f.exportNames(t); ready == nil || !slices.Equal(left, []string{ready.GetExportId() + ".tar.gz"}) {
			t.Error(left, ready)
		}
	})
}

// Exports have a budget of their own and never count against the one of the
// node-local repositories.
//
// Task: TASK-0551 AC-01 (SPEC-0006 AC-70)
func TestExportsAreOutsideTheRepositoryBudget(t *testing.T) {
	f, r := newExportFixture(t)
	before, err := f.s.Measure(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	r.size, r.tar = 1<<20, make([]byte, 1<<20)
	_, _ = rand.Read(r.tar)
	b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
	f.joinDownloads(t)
	if _, ready, _ := f.downloadEvents(t, b); ready.GetSizeBytes() < 1<<20 {
		t.Fatal(ready)
	}
	after, err := f.s.Measure(t.Context())
	if err != nil || after.UsedBytes >= before.UsedBytes+1<<20 {
		t.Fatal(before.UsedBytes, after.UsedBytes, err)
	}
}

// Task: TASK-0551 AC-01
func TestExportWithoutItsEndProofReportsNothing(t *testing.T) {
	f, r := newExportFixture(t)
	r.dump = func(context.Context, io.Writer) error { return errors.New("repository unavailable") }
	b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
	f.joinDownloads(t)
	if names, _, code := f.downloadEvents(t, b); code != "backup_failed" || names[len(names)-1] != "ended" {
		t.Fatal(names, code)
	}
	r.dump = func(context.Context, io.Writer) error {
		f.g.mu.Lock()
		f.g.fail = true
		f.g.mu.Unlock()
		return nil
	}
	b = prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
	f.joinDownloads(t)
	if names, _, _ := f.downloadEvents(t, b); !slices.Equal(names, []string{"progress", "started"}) {
		t.Fatal("claimed an end without a fence", names)
	}
}

// Downloads measure their snapshots two at a time on the whole node and one at
// a time per server. One that gets no turn in time streams, and the wait is
// the same one as for a build.
//
// Task: TASK-0551 AC-01 (S-08)
func TestExportSizesAreMeasuredInTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := newExportFixture(t)
		var running, most, all atomic.Int32
		measure := make(chan struct{})
		r.stats = func(ctx context.Context) error {
			all.Add(1)
			defer running.Add(-1)
			if n := running.Add(1); n > most.Load() {
				most.Store(n)
			}
			select {
			case <-measure:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		first := ids.New(ids.Server)
		var downloads []*daemonv1.PrepareBackupDownload
		for i := range 20 {
			server := first
			if i >= 10 {
				server = ids.New(ids.Server)
			}
			downloads = append(downloads, prepareDownload(t, f, server, 3600, resumable).GetPrepareBackupDownload())
		}
		synctest.Wait()
		if n := running.Load(); n != exportBuildsPerNode {
			t.Fatalf("%d snapshots are measured at once", n)
		}
		synctest.Sleep(exportSlotWait)
		streams := 0
		for _, b := range downloads {
			if _, _, code := f.downloadEvents(t, b); code == "backup_storage_limit" {
				streams++
			}
		}
		if streams != len(downloads)-exportBuildsPerNode || all.Load() != exportBuildsPerNode {
			t.Fatal("waiting downloads", streams, all.Load())
		}
		close(measure)
		f.joinDownloads(t)
		if n := len(f.exportNames(t)); n != exportBuildsPerNode || most.Load() != exportBuildsPerNode {
			t.Fatal("exports", n, most.Load())
		}
		// The slots are free again.
		b := prepareDownload(t, f, first, 3600, resumable).GetPrepareBackupDownload()
		f.joinDownloads(t)
		if _, ready, code := f.downloadEvents(t, b); ready == nil {
			t.Fatal(code)
		}
	})
}

// A build that ends while its lease is renewed succeeds: the end cancels the
// renewal, and that is no failure of the build.
//
// Task: TASK-0551 AC-01
func TestExportThatEndsDuringARenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := newExportFixture(t)
		finish := make(chan struct{})
		r.dump = func(ctx context.Context, w io.Writer) error {
			select {
			case <-finish:
			case <-ctx.Done():
				return ctx.Err()
			}
			_, err := w.Write(r.tar)
			return err
		}
		f.s.o.Hook = func(point string) error {
			if point == "operation:before-renew" {
				close(finish)
				synctest.Wait() // the build has ended and waits for this renewal
			}
			return nil
		}
		b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
		f.joinDownloads(t)
		if names, ready, code := f.downloadEvents(t, b); ready == nil {
			t.Fatal(names, code)
		}
	})
}

// An export whose file cannot be removed does not stop the evictions: the next
// one goes instead, and the first stays in the budget until it can be removed.
//
// Task: TASK-0551 AC-01 (S-06)
func TestExportEvictionPassesAStuckFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := newExportFixture(t)
		build := func() (string, string) {
			b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
			f.joinDownloads(t)
			_, ready, code := f.downloadEvents(t, b)
			synctest.Sleep(time.Second)
			return ready.GetExportId(), code
		}
		r.tar = make([]byte, 1<<20)
		_, _ = rand.Read(r.tar)
		stuck, _ := build()
		next, _ := build()
		synctest.Sleep(exportHandover)
		f.setExportBudget(t, exportWindow+3<<19) // a build and one of the two
		var free atomic.Bool
		f.s.o.Hook = func(point string) error {
			f.s.exports.mu.Lock()
			defer f.s.exports.mu.Unlock()
			if e := f.s.exports.files[stuck]; point == "export:remove" && !free.Load() && e != nil && e.removing != nil {
				return errors.New("busy")
			}
			return nil
		}
		third, code := build()
		if third == "" {
			t.Fatal("the stuck export stopped the eviction", code)
		}
		left := f.exportNames(t)
		if !slices.Contains(left, stuck+".tar.gz") || slices.Contains(left, next+".tar.gz") {
			t.Fatal(left)
		}
		if len(readExport(t, f.s, stuck)) == 0 {
			t.Fatal("the export that stayed cannot be read")
		}
		free.Store(true)
		synctest.Sleep(exportMaxAge)
		if left := f.exportNames(t); len(left) != 0 {
			t.Fatal("left after the retention", left)
		}
	})
}

// While the area is not recovered, nobody knows whether a file of a dropped
// export is left: the drop fails, so the panel sends it again.
//
// Task: TASK-0551 AC-02
func TestDropExportFailsWithoutARecoveredArea(t *testing.T) {
	f, _ := newExportFixture(t)
	b := prepareDownload(t, f, ids.New(ids.Server), 3600, resumable).GetPrepareBackupDownload()
	f.joinDownloads(t)
	f.ownServer(t, b.ServerId)
	f.s.Close()
	area := filepath.Join(f.dir, "backups", exportsDir)
	if err := errors.Join(os.Rename(area, area+".aside"), os.WriteFile(area, nil, 0600)); err != nil {
		t.Fatal(err)
	}
	options := f.s.o
	var err error
	if f.s, err = New(t.Context(), options); err != nil {
		t.Fatal(err)
	}
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_DropBackupExport{DropBackupExport: &daemonv1.DropBackupExport{ServerId: b.ServerId, BackupId: b.BackupId}}}
	if report, err := f.s.Submit(t.Context(), c); runtime.Code(err) != "backup_failed" {
		t.Fatal("the drop reports success", report, err)
	}
	f.s.Close()
	if err = errors.Join(os.Remove(area), os.Rename(area+".aside", area)); err != nil {
		t.Fatal(err)
	}
	if f.s, err = New(t.Context(), options); err != nil {
		t.Fatal(err)
	}
	f.dropExport(t, b.ServerId, b.BackupId)
	if left := f.exportNames(t); len(left) != 0 {
		t.Fatal(left)
	}
}

// The unfinished file of a failed build counts against the budget until it can
// be removed.
//
// Task: TASK-0551 AC-01 (S-06)
func TestPartialExportThatStaysIsCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := newExportFixture(t)
		r.dump = func(_ context.Context, w io.Writer) error {
			noise := make([]byte, 1<<20)
			_, _ = rand.Read(noise)
			_, err := w.Write(noise)
			return errors.Join(err, errors.New("repository trouble"))
		}
		var free atomic.Bool
		f.s.o.Hook = func(point string) error {
			if (point == "export:discard" || point == "export:remove") && !free.Load() {
				return errors.New("busy")
			}
			return nil
		}
		prepareDownload(t, f, ids.New(ids.Server), 3600, resumable)
		f.joinDownloads(t)
		left := f.exportNames(t)
		if len(left) != 1 || !strings.HasSuffix(left[0], ".partial") || f.reservedBytes() != 0 {
			t.Fatal(left, f.reservedBytes())
		}
		st, err := os.Stat(filepath.Join(f.dir, "backups", exportsDir, left[0]))
		if err != nil || st.Size() == 0 {
			t.Fatal(st, err)
		}
		f.setExportBudget(t, 1<<30)
		if room, err := f.s.exportRoom(t.Context()); err != nil || int64(room) != 1<<30-st.Size() { //nolint:gosec // at most the budget
			t.Fatal("the partial file does not count", room, err)
		}
		free.Store(true)
		synctest.Sleep(exportUnclaimed)
		if left := f.exportNames(t); len(left) != 0 {
			t.Fatal("not removed later", left)
		}
		if room, err := f.s.exportRoom(t.Context()); err != nil || room != 1<<30 {
			t.Fatal(room, err)
		}
	})
}
