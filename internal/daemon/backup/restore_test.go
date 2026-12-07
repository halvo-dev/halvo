package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const restoreTestLimit int64 = 256 << 20

type dumpRunner struct {
	*fakeRunner
	tar []byte
	err error
}

func (r *dumpRunner) Dump(_ context.Context, _ restic.Repo, _ string, path string, w io.Writer) error {
	if path != "/data" {
		return errors.New("unexpected dump path")
	}
	if r.err != nil {
		return r.err
	}
	_, err := w.Write(r.tar)
	return err
}

type restoreFixture struct {
	*fixture
	data, recovery string
	identity       datadir.Identity
	kernel         int64
	tracked        int64
	dump           *dumpRunner
}

func newRestoreFixture(t *testing.T) *restoreFixture {
	t.Helper()
	f := &restoreFixture{fixture: newFixture(t), data: filepath.Join(t.TempDir(), "data"), recovery: filepath.Join(t.TempDir(), "recovery"), kernel: restoreTestLimit}
	for _, dir := range []string{f.data, f.recovery} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.dump = &dumpRunner{fakeRunner: f.r, tar: restoreTar(t, "new", "restored")}
	f.s.o.Factory = func(m Mounts, _ *os.File) (Runner, func(), error) {
		if m.Data != nil || m.Meta != nil {
			t.Error("restore runner received a live data mount")
		}
		return f.dump, func() {}, nil
	}
	f.configure(t)
	return f
}

func (f *restoreFixture) configure(t *testing.T) {
	t.Helper()
	f.identity = datadir.Identity{Policy: fs.NewQuotaPolicy(restoreTestLimit, true), Gate: fs.NewRepairGate()}
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		uid, gid = 988, 988
		if err := os.Chown(f.data, uid, gid); err != nil {
			t.Fatal(err)
		}
	}
	f.s.ConfigureRestore(RestoreOptions{Lock: new(sync.Mutex), AccountPath: func(string) string { return f.data }, Identity: func(string, int64) datadir.Identity { return f.identity }, TrackLimit: func(_ string, n int64) { f.tracked = n }, SetLimit: func(_ context.Context, _ string, n int64) error { f.kernel = n; return nil }, OpenRoot: func(ctx context.Context, id string, _ int64) (*fs.Root, error) {
		return fs.New(ctx, f.data, fs.Config{RootID: id, RecoveryDir: f.recovery, TempManifest: f.db.Manifest(), Ledger: f.s.o.Ledger, Policy: f.identity.Policy, Gate: f.identity.Gate, HostReserveBytes: 1, Options: fs.Options{Owner: fs.Owner{UID: uid, GID: gid}}})
	}})
}

func restoreTar(t *testing.T, name, content string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	if err := w.WriteHeader(&tar.Header{Name: "data/", Typeflag: tar.TypeDir, Mode: 0755}); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteHeader(&tar.Header{Name: "data/" + name, Size: int64(len(content)), Mode: 0644}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func (f *restoreFixture) attempt(t *testing.T, mode daemonv1.RestoreMode) (*store.Command, *daemonv1.RestoreBackup) {
	t.Helper()
	b := &daemonv1.RestoreBackup{RestoreId: ids.New(ids.Restore), ServerId: ids.New(ids.Server), BackupId: ids.New(ids.Backup), SnapshotId: strings.Repeat("c", 64), Repository: f.repo, Mode: mode, RestoreSize: 8, Lease: &daemonv1.RepositoryLease{LeaseId: ids.New(ids.RepositoryLease), DurationSeconds: 3600}}
	now := time.Now()
	c := &store.Command{ID: ids.New(ids.Command), ServerID: b.ServerId, Action: "restore", ReceivedAt: now, ExecutionDeadline: now.Add(time.Hour), Backup: &store.BackupAttempt{ID: b.RestoreId, RepositoryID: f.repo.RepositoryId, LeaseID: b.Lease.LeaseId, Epoch: 1, Deadline: now.Add(time.Hour)}}
	c, _, err := f.db.Accept(t.Context(), c, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	return c, b
}

func TestRestoreMergeAndReplace(t *testing.T) {
	for _, mode := range []daemonv1.RestoreMode{daemonv1.RestoreMode_RESTORE_MODE_MERGE, daemonv1.RestoreMode_RESTORE_MODE_REPLACE} {
		t.Run(mode.String(), func(t *testing.T) {
			f := newRestoreFixture(t)
			if err := os.WriteFile(filepath.Join(f.data, "old"), []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.data, "new"), []byte("overwrite"), 0600); err != nil {
				t.Fatal(err)
			}
			c, b := f.attempt(t, mode)
			r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
			if err != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || r.GetRestore().GetPhaseReached() != daemonv1.RestorePhase_RESTORE_PHASE_DONE {
				t.Fatalf("%v: %v", r, err)
			}
			content, err := os.ReadFile(filepath.Join(f.data, "new"))
			if err != nil || string(content) != "restored" {
				t.Fatal(string(content), err)
			}
			_, err = os.Stat(filepath.Join(f.data, "old"))
			if mode == daemonv1.RestoreMode_RESTORE_MODE_REPLACE && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("replace retained old file", err)
			}
			if mode == daemonv1.RestoreMode_RESTORE_MODE_MERGE && err != nil {
				t.Fatal("merge removed old file", err)
			}
			if f.kernel != restoreTestLimit {
				t.Fatal("kernel limit not restored", f.kernel)
			}
			if n, _ := f.identity.Policy.Get(); n != restoreTestLimit {
				t.Fatal("policy not restored", n)
			}
			if j, e := f.db.RestoreFence(t.Context(), b.ServerId); e != nil || j != nil {
				t.Fatal("fence leaked", j, e)
			}
		})
	}
}

func TestRestoreBeforePublishFailurePreservesData(t *testing.T) {
	f := newRestoreFixture(t)
	if err := os.WriteFile(filepath.Join(f.data, "old"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	f.dump.tar = restoreTar(t, "../escape", "unsafe")
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
	if err != nil || r.GetErrorCode() != "restore_verification_failed" {
		t.Fatal(r, err)
	}
	content, err := os.ReadFile(filepath.Join(f.data, "old"))
	if err != nil || string(content) != "original" {
		t.Fatal(string(content), err)
	}
	if j, e := f.db.RestoreFence(t.Context(), b.ServerId); e != nil || j != nil {
		t.Fatal(j, e)
	}
	if f.kernel != restoreTestLimit {
		t.Fatal(f.kernel)
	}
}

// AC: SPEC-0006 AC-50
func TestRestoreCrashRecoveryAtEveryJournalBoundary(t *testing.T) {
	for _, point := range []string{"fence-intent", "ledger-intent", "ledger-done", "policy-intent", "policy-done", "kernel-intent", "kernel-done", "extracting", "verified", "publishing", "purge-step", "publish-step", "cleanup-done", "kernel-undo-intent", "kernel-undo-done", "policy-undo-intent", "policy-undo-done", "released", "quota-restored", "receipt"} {
		t.Run(point, func(t *testing.T) {
			f := newRestoreFixture(t)
			f.s.o.Restore.PublishBudget = fs.Budget{Entries: 2, Duration: time.Second}
			f.dump.tar = restoreMultiTar(t, 25)
			if err := os.WriteFile(filepath.Join(f.data, "old"), []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
			hit := false
			f.s.o.Hook = func(p string) error {
				if p == "restore:"+point {
					hit = true
					return ErrCrash
				}
				return nil
			}
			_, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
			if !hit || !errors.Is(err, ErrCrash) {
				t.Fatal("crash not injected", hit, err)
			}
			f.s.Close()
			o := f.s.o
			o.Hook = nil
			s, e := New(t.Context(), o)
			if e != nil {
				t.Fatal(e)
			}
			f.s = s
			t.Cleanup(s.Close)
			f.configure(t)
			if e = recoverAndResume(t, s); e != nil {
				t.Fatal(e)
			}
			row, e := f.db.Command(t.Context(), c.ID)
			if e != nil || row.Phase != "done" {
				t.Fatal(row, e)
			}
			j, e := f.db.RestoreFence(t.Context(), b.ServerId)
			if e != nil || j != nil {
				t.Fatal(j, e)
			}
			if f.kernel != restoreTestLimit {
				t.Fatal("window leaked", f.kernel)
			}
			if f.tracked != restoreTestLimit {
				t.Fatal("normal admission commitment not restored", f.tracked)
			}
			if point == "publishing" || point == "purge-step" || point == "publish-step" || point == "cleanup-done" || strings.Contains(point, "undo") || point == "released" || point == "quota-restored" || point == "receipt" {
				if row.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
					t.Fatal(row.Result())
				}
				assertPublishedTree(t, f, 25)
			} else {
				if row.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED {
					t.Fatal(row.Result())
				}
				if content, e := os.ReadFile(filepath.Join(f.data, "old")); e != nil || string(content) != "original" {
					t.Fatal(string(content), e)
				}
			}
		})
	}
}

// AC: SPEC-0006 AC-50
func TestRestorePublishingFailureRetainsFenceAndSameBackupRetries(t *testing.T) {
	f := newRestoreFixture(t)
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	f.s.o.Hook = func(p string) error {
		if p == "restore:publishing" {
			return runtime.Failure("restore_timeout")
		}
		return nil
	}
	r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
	if err != nil || r.GetErrorCode() != "restore_timeout" {
		t.Fatal(r, err)
	}
	j, err := f.db.RestoreFence(t.Context(), b.ServerId)
	if err != nil || j == nil || !j.Failed {
		t.Fatal(j, err)
	}
	h := f.s.restores[b.ServerId]
	if err = h.root.WriteFile(t.Context(), "blocked", strings.NewReader("x"), 1, 0600); !errors.Is(err, fs.ErrFenced) {
		t.Fatal(err)
	}
	f.s.o.Hook = nil
	c2, b2 := f.attempt(t, b.Mode)
	c2.ServerID = b.ServerId
	b2.ServerId = b.ServerId
	b2.BackupId = b.BackupId
	r, err = f.s.ExecuteRestore(t.Context(), c2, b2, restoreTestLimit)
	if err != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(r, err)
	}
}

func TestRestoreDeletionReleasesRetainedOwnerWithoutQuotaShrink(t *testing.T) {
	f := newRestoreFixture(t)
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	f.s.o.Hook = func(p string) error {
		if p == "restore:publishing" {
			return runtime.Failure("restore_timeout")
		}
		return nil
	}
	r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
	if err != nil || r.GetErrorCode() != "restore_timeout" {
		t.Fatal(r, err)
	}
	f.s.o.Hook = nil
	f.s.o.Restore.SetLimit = func(context.Context, string, int64) error {
		t.Error("deletion must purge before removing project quota")
		return errors.New("shrink refused")
	}
	if err = f.s.DeleteRestore(t.Context(), b.ServerId); err != nil {
		t.Fatal(err)
	}
	if rows, e := f.db.Manifest().List(t.Context(), b.ServerId); e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
	if j, e := f.db.RestoreFence(t.Context(), b.ServerId); e != nil || j != nil {
		t.Fatal(j, e)
	}
}

// AC: SPEC-0006 AC-50
func TestRestoreFailedPublicationSurvivesRestartWithImmutableReceipt(t *testing.T) {
	f := newRestoreFixture(t)
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	f.s.o.Hook = func(p string) error {
		if p == "restore:publishing" {
			return runtime.Failure("restore_timeout")
		}
		return nil
	}
	r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
	if err != nil || r.GetErrorCode() != "restore_timeout" {
		t.Fatal(r, err)
	}
	receipt := bytes.Clone(c.Backup.Result)
	f.s.Close()
	o := f.s.o
	o.Hook = nil
	s, err := New(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	f.s = s
	t.Cleanup(s.Close)
	f.configure(t)
	if err = recoverAndResume(t, s); err != nil {
		t.Fatal(err)
	}
	old, err := f.db.Command(t.Context(), c.ID)
	if err != nil || !old.Backup.Fenced || !bytes.Equal(receipt, old.Backup.Result) {
		t.Fatal("recovery must preserve the receipt and journal cgroup fencing", old, err)
	}
	c2, b2 := f.attempt(t, b.Mode)
	c2.ServerID = b.ServerId
	b2.ServerId = b.ServerId
	b2.BackupId = b.BackupId
	r, err = s.ExecuteRestore(t.Context(), c2, b2, restoreTestLimit)
	if err != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(r, err)
	}
}

func verifiedRestoreForPublication(t *testing.T) (*restoreFixture, *restoreHandle) {
	t.Helper()
	f := newRestoreFixture(t)
	if err := os.WriteFile(filepath.Join(f.data, "old"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	f.s.o.Hook = func(point string) error {
		if point == "restore:verified" {
			return ErrCrash
		}
		return nil
	}
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	if _, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit); !errors.Is(err, ErrCrash) {
		t.Fatal("did not stop after verification", err)
	}
	h := f.s.restores[b.ServerId]
	if h == nil || h.journal.Phase != int32(daemonv1.RestorePhase_RESTORE_PHASE_VERIFIED) {
		t.Fatal("missing verified staging fence")
	}
	return f, h
}

func TestRestoreReplaceRequiresCompletedPurge(t *testing.T) {
	f, h := verifiedRestoreForPublication(t)
	_, done, err := h.root.PublishTree(t.Context(), h.owner, h.journal.Stage, fs.PublishReplace, fs.PublishCursor{}, fs.Budget{Entries: 10000})
	if !errors.Is(err, fs.ErrNotEmpty) || done {
		t.Fatal("replace published before completed purge", done, err)
	}
	if content, err := os.ReadFile(filepath.Join(f.data, "old")); err != nil || string(content) != "original" {
		t.Fatal("refused publication changed live data", string(content), err)
	}
	if _, err := os.Stat(filepath.Join(f.data, "new")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("refused publication exposed staging", err)
	}
}

func TestRestorePublishRechecksVerifiedRules(t *testing.T) {
	f, h := verifiedRestoreForPublication(t)
	// Fault seam: a staged inode becomes unsafe after successful verification.
	if err := os.Chmod(filepath.Join(f.recovery, h.journal.Stage.Name, "new"), os.ModeSetuid|0644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.root.VerifyTree(t.Context(), h.journal.Stage, fs.VerifyLimits{}); err == nil {
		t.Fatal("fault seam did not violate verification rules")
	}
	_, done, err := h.root.PublishTree(t.Context(), h.owner, h.journal.Stage, fs.PublishOverwrite, fs.PublishCursor{}, fs.Budget{Entries: 10000})
	if !errors.Is(err, fs.ErrNotRegular) || done {
		t.Fatal("publication accepted an unsafe verified inode", done, err)
	}
	if _, err := os.Stat(filepath.Join(f.data, "new")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unsafe staging reached live data", err)
	}
}

func TestRestoreValidation(t *testing.T) {
	f := newRestoreFixture(t)
	_, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	wire := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_RestoreBackup{RestoreBackup: b}}
	if _, action, _, err := Validate(wire); err != nil || action != "restore" {
		t.Fatal(action, err)
	}
	b.SnapshotId = "--host-path"
	if _, _, _, err := Validate(wire); err == nil {
		t.Fatal("unsafe snapshot accepted")
	}
}

func TestRestoreDrainDeadlineFailsWithoutLeavingANewFence(t *testing.T) {
	f := newRestoreFixture(t)
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	f.s.o.Restore.Drain = func(context.Context, string) error { return context.DeadlineExceeded }
	r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
	if err != nil || r.GetErrorCode() != "restore_timeout" || r.GetRestore().GetPhaseReached() != daemonv1.RestorePhase_RESTORE_PHASE_STOPPED {
		t.Fatal(r, err)
	}
	if j, e := f.db.RestoreFence(t.Context(), b.ServerId); e != nil || j != nil {
		t.Fatal(j, e)
	}
	if f.kernel != restoreTestLimit {
		t.Fatal(f.kernel)
	}
}

func TestRestoreProgressUsesSnapshotSize(t *testing.T) {
	f := newRestoreFixture(t)
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	verified, release := make(chan struct{}), make(chan struct{})
	f.s.o.Hook = func(point string) error {
		if point == "restore:verified" {
			close(verified)
			<-release
		}
		return nil
	}
	done := make(chan error, 1)
	go func() { _, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit); done <- err }()
	<-verified
	f.s.mu.Lock()
	p := f.s.progress[c.ID]
	f.s.mu.Unlock()
	if p.GetBytesTotal() != 8 || p.GetBytesDone() != 8 || p.GetPermille() != 1000 {
		t.Error("progress must use the snapshot, not the quota", p)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRestoreUnlimitedPolicyIsRestored(t *testing.T) {
	f := newRestoreFixture(t)
	f.identity.Policy.Set(fs.NoQuota, true)
	f.kernel = -1
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	r, err := f.s.ExecuteRestore(t.Context(), c, b, -1)
	if err != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(r, err)
	}
	if n, host := f.identity.Policy.Get(); n != fs.NoQuota || !host || f.kernel != -1 || f.tracked != -1 {
		t.Fatal(n, host, f.kernel, f.tracked)
	}
}

// AC: SPEC-0006 AC-50
func TestRestoreClosesReconnectedWriterAfterGateBecomesPending(t *testing.T) {
	f := newRestoreFixture(t)
	release, err := f.identity.Gate.Enter(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	closed := 0
	f.s.o.Restore.CloseSessions = func(string) {
		closed++
		_, e := f.identity.Gate.Enter(t.Context(), 0)
		if !errors.Is(e, fs.ErrFenced) {
			t.Error("sessions closed before public write refusal", e)
		}
		release()
	}
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r, err := f.s.ExecuteRestore(ctx, c, b, restoreTestLimit)
	if err != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || closed != 1 {
		t.Fatal(r, err, closed)
	}
}

func TestRestoreAdmissionRefusesBeforeStaging(t *testing.T) {
	for _, kind := range []string{"too-large", "merge", "reserve"} {
		t.Run(kind, func(t *testing.T) {
			f := newRestoreFixture(t)
			c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_MERGE)
			want := "backup_too_large"
			switch kind {
			case "too-large":
				b.RestoreSize = uint64(restoreTestLimit) + 1
			case "merge":
				if err := os.WriteFile(filepath.Join(f.data, "old"), []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
				b.RestoreSize = uint64(restoreTestLimit)
				want = "restore_space_insufficient"
			case "reserve":
				f.s.o.Reserve = 1 << 62
				want = "restore_space_insufficient"
			}
			r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
			if err != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || r.GetErrorCode() != want {
				t.Fatal(r, err)
			}
			rows, err := f.db.Manifest().List(t.Context(), b.ServerId)
			if err != nil || len(rows) != 0 {
				t.Fatal(rows, err)
			}
			if f.kernel != restoreTestLimit {
				t.Fatal(f.kernel)
			}
		})
	}
}

func TestAttackRestoreRestartRefusesReplacedRoot(t *testing.T) {
	f := newRestoreFixture(t)
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	f.s.o.Hook = func(p string) error {
		if p == "restore:publishing" {
			return ErrCrash
		}
		return nil
	}
	if _, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit); !errors.Is(err, ErrCrash) {
		t.Fatal(err)
	}
	f.s.Close()
	if err := os.Rename(f.data, f.data+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.data, 0700); err != nil {
		t.Fatal(err)
	}
	o := f.s.o
	o.Hook = nil
	s, err := New(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	f.s = s
	t.Cleanup(s.Close)
	f.configure(t)
	if err = recoverAndResume(t, s); err != nil {
		t.Fatal(err)
	}
	if j, err := f.db.RestoreFence(t.Context(), b.ServerId); err != nil || j == nil || !j.Blocked {
		t.Fatal(j, err)
	}
}
