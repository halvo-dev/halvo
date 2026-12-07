package backup

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/restic"
)

func TestRestoreOrphanSettlementPreservesLivePolicy(t *testing.T) {
	f := newRestoreFixture(t)
	_, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	f.s.Close()
	f.g.left, f.g.fail = []string{b.RestoreId}, true
	s, err := New(t.Context(), f.s.o)
	if err != nil {
		t.Fatal(err)
	}
	f.s = s
	f.configure(t)
	if err = s.RecoverRestores(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.Close()
	f.g.fail = false
	s, err = New(t.Context(), s.o)
	if err != nil {
		t.Fatal(err)
	}
	f.s = s
	t.Cleanup(s.Close)
	f.configure(t)
	f.tracked = restoreTestLimit
	if err = s.RecoverRestores(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.tracked != restoreTestLimit {
		t.Fatal("orphan recovery tracked an absent original limit", f.tracked)
	}
	if _, err = s.ResumeRestore(t.Context(), b.ServerId); err != nil {
		t.Fatal(err)
	}
	if n, host := f.identity.Policy.Get(); n != restoreTestLimit || !host {
		t.Fatal("orphan changed live policy", n, host)
	}
	if f.tracked != restoreTestLimit {
		t.Fatal("orphan replaced normal admission commitment", f.tracked)
	}
	r, err := s.o.Restore.OpenRoot(t.Context(), b.ServerId, restoreTestLimit)
	if err != nil {
		t.Fatal("settled server cannot open its root", err)
	}
	_ = r.Close(t.Context())
}

func foreignPublishMarker(t *testing.T, f *restoreFixture, server string) {
	t.Helper()
	if err := f.db.Manifest().Reserve(t.Context(), server, "foreign-publish-marker", fs.TempKind("restore-publishing-v1:replace:rst_other")); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreForeignMarkerNeverPromotesFreshStaging(t *testing.T) {
	for _, point := range []string{"verify", "purge"} {
		t.Run(point, func(t *testing.T) {
			f := newRestoreFixture(t)
			c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
			if err := os.WriteFile(filepath.Join(f.data, "old"), []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			if point == "verify" {
				foreignPublishMarker(t, f, b.ServerId)
			} else {
				f.s.o.Hook = func(p string) error {
					if p == "restore:verified" {
						foreignPublishMarker(t, f, b.ServerId)
					}
					return nil
				}
			}
			r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
			if err != nil || r.GetErrorCode() != "restore_verification_failed" || r.GetRestore().GetPhaseReached() >= daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING {
				t.Fatal(r, err)
			}
			if j, e := f.db.RestoreFence(t.Context(), b.ServerId); e != nil || j != nil {
				t.Fatal("foreign marker permanently fenced fresh restore", j, e)
			}
			if got, e := os.ReadFile(filepath.Join(f.data, "old")); e != nil || string(got) != "original" {
				t.Fatal(string(got), e)
			}
			if n, host := f.identity.Policy.Get(); n != restoreTestLimit || !host {
				t.Fatal(n, host)
			}
		})
	}
}

func TestRestoreDeleteLeavesUnprovenStagingForWholeRootPurge(t *testing.T) {
	f, h := verifiedRestoreForPublication(t)
	f.s.o.Hook = nil
	j := h.journal
	// Replace the staged inode after its manifest identity was recorded.
	path := filepath.Join(f.recovery, j.Stage.Name)
	if err := os.Rename(path, path+"-unproven"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := f.s.DeleteRestore(t.Context(), j.ServerID); err != nil {
		t.Fatal("unproven staging blocked deletion", err)
	}
	if row, err := f.db.RestoreFence(t.Context(), j.ServerID); err != nil || row != nil {
		t.Fatal(row, err)
	}
	if _, err := os.Stat(path + "-unproven"); err != nil {
		t.Fatal("cleanup followed unproven evidence", err)
	}
	release, err := f.identity.Gate.Enter(t.Context(), 0)
	if err != nil {
		t.Fatal("owner not released", err)
	}
	release()
}

func TestRestoreForeignPurgeMarkerCrashKeepsPrePublishProof(t *testing.T) {
	f := newRestoreFixture(t)
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	if err := os.WriteFile(filepath.Join(f.data, "old"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	f.s.o.Hook = func(point string) error {
		if point == "restore:verified" {
			foreignPublishMarker(t, f, b.ServerId)
		}
		if point == "restore:foreign-publish-marker" {
			return ErrCrash
		}
		return nil
	}
	if _, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit); !errors.Is(err, ErrCrash) {
		t.Fatal("no crash after durable pre-publish proof", err)
	}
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
	if j, e := f.db.RestoreFence(t.Context(), b.ServerId); e != nil || j != nil {
		t.Fatal("foreign marker crash retained permanent fence", j, e)
	}
	if got, e := os.ReadFile(filepath.Join(f.data, "old")); e != nil || string(got) != "original" {
		t.Fatal(string(got), e)
	}
}

func TestRestoreCompletedPublishCheckpointPersistsCursor(t *testing.T) {
	f, h := verifiedRestoreForPublication(t)
	c, err := f.db.Command(t.Context(), h.journal.CommandID)
	if err != nil {
		t.Fatal(err)
	}
	work, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.s.o.Hook = func(point string) error {
		if point == "restore:funding-checkpoint" && h.journal.PurgeDone {
			cancel()
			return errors.New("injected checkpoint failure after publication")
		}
		return nil
	}
	err = f.s.publishRestore(work, h.journal, c, h)
	if runtime.Code(err) != "backup_failed" {
		t.Fatal(err)
	}
	j, err := f.db.RestoreFence(t.Context(), c.ServerID)
	if err != nil || !j.Published || len(j.PublishCursor) == 0 || j.Step != "publish-step" {
		t.Fatal("completed effect cursor was lost", j, err)
	}
	if got, e := os.ReadFile(filepath.Join(f.data, "new")); e != nil || string(got) != "restored" {
		t.Fatal(string(got), e)
	}
}

type zeroSource struct{}

func (zeroSource) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type fullSlackRunner struct{ *fakeRunner }

func (*fullSlackRunner) Dump(_ context.Context, _ restic.Repo, _, _ string, out io.Writer) error {
	w := tar.NewWriter(out)
	const size = 8 + (64 << 20)
	if err := w.WriteHeader(&tar.Header{Name: "data/full", Mode: 0600, Size: size}); err != nil {
		return err
	}
	if _, err := io.CopyN(w, zeroSource{}, size); err != nil {
		return err
	}
	return w.Close()
}
func TestRestoreSealAllowanceBeyondFullPayloadSlack(t *testing.T) {
	f := newRestoreFixture(t)
	f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) { return &fullSlackRunner{f.r}, func() {}, nil }
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
	if err != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal("seal metadata exhausted payload slack", r, err)
	}
	info, err := os.Stat(filepath.Join(f.data, "full"))
	if err != nil || info.Size() != 8+(64<<20) {
		t.Fatal(info, err)
	}
}
