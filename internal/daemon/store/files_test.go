package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// D38, D44: the manifest records a name durably before creation, refuses a
// recorded name, confirms identities, tags the owner of the entry (D48) and
// survives a restart.
func TestManifestRecordsConfirmsOwnsAndSurvivesRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	m := s.Manifest()
	ctx := context.Background()
	if err := m.Reserve(WithTempOwner(ctx, "fop_1"), "root", "extract-1", fs.TempStaging); err != nil {
		t.Fatal(err)
	}
	if err := m.Reserve(ctx, "root", "extract-1", fs.TempStaging); !errors.Is(err, fs.ErrExists) {
		t.Fatal("recorded name reserved twice", err)
	}
	if err := m.Reserve(ctx, "root", "upload-1", fs.TempFile); err != nil {
		t.Fatal(err)
	}
	created := time.Now()
	if err := m.Confirm(ctx, "root", "extract-1", "1-2", "1-1", created); err != nil {
		t.Fatal(err)
	}
	if err := m.Confirm(ctx, "root", "missing", "1-2", "1-1", created); err == nil {
		t.Fatal("confirm of an unrecorded name")
	}
	_ = s.Close()
	s = openTest(t, dir, 1)
	m = s.Manifest()
	all, err := m.List(ctx, "root")
	if err != nil || len(all) != 2 || !all[0].Confirmed() || all[0].ID != "1-2" || all[0].ParentID != "1-1" || !all[0].Created.Equal(created) || all[1].Confirmed() {
		t.Fatal(all, err)
	}
	owned, err := m.Owned(ctx, "root", "fop_1")
	if err != nil || len(owned) != 1 || owned[0].Name != "extract-1" {
		t.Fatal("owner tag", owned, err)
	}
	if none, _ := m.Owned(ctx, "root", ""); len(none) != 0 {
		t.Fatal("empty owner matched")
	}
	if err = m.Forget(ctx, "root", "extract-1"); err != nil {
		t.Fatal(err)
	}
	if all, _ = m.List(ctx, "root"); len(all) != 1 {
		t.Fatal(all)
	}
}

// A new enrollment epoch starts the revocation state over (the next Hello
// catches up from 0); the same epoch keeps it.
func TestRevocationStateResetsOnANewEpoch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	ctx := context.Background()
	if _, _, err := s.ApplyRevocations(ctx, []RevocationEntry{{Seq: 1, UserID: "u", AuthVersion: 3}, {Seq: 3, UserID: "u", AuthVersion: 4}}, 0, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s = openTest(t, dir, 1)
	w, err := s.Watermark(ctx)
	if err != nil || w.Cursor != 1 || w.MaxSeen != 3 || len(w.Seen) != 1 || w.Users["u"] != 4 {
		t.Fatal(w, err)
	}
	_ = s.Close()
	s = openTest(t, dir, 2)
	if w, _ = s.Watermark(ctx); w.Cursor != 0 || w.MaxSeen != 0 || len(w.Seen) != 0 || len(w.Users) != 0 || !w.Restarted {
		t.Fatal("not reset", w)
	}
}

// Prune: finished operations after 24 h, revocation commands after 7 days,
// watermark rows 30 days after their last change.
func TestPruneFilesRetention(t *testing.T) {
	t.Parallel()
	s := openTest(t, t.TempDir(), 1)
	ctx := context.Background()
	now := time.Now()
	old := &FileOperation{ID: "fop_old", ServerID: "s", State: OpSucceeded, CreatedAt: now.Add(-48 * time.Hour), FinishedAt: now.Add(-25 * time.Hour)}
	recent := &FileOperation{ID: "fop_new", ServerID: "s", State: OpFailed, CreatedAt: now, FinishedAt: now}
	for _, op := range []*FileOperation{old, recent} {
		if err := s.UpdateFileOperation(ctx, op); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.ApplyRevocations(ctx, []RevocationEntry{{Seq: 1, UserID: "u", AuthVersion: 2}}, 0, nil, now.Add(-31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	if op, _ := s.FileOperation(ctx, "fop_old"); op != nil {
		t.Fatal("finished operation kept")
	}
	if op, _ := s.FileOperation(ctx, "fop_new"); op == nil {
		t.Fatal("recent operation pruned")
	}
	if w, _ := s.Watermark(ctx); len(w.Users) != 0 {
		t.Fatal("old watermark kept")
	}
}

// Review S3 (D49): a used download jti survives a daemon restart until its
// token can no longer verify; expired entries are pruned.
func TestSingleUseSurvivesRestartUntilExpiry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	ctx := context.Background()
	if err := s.SingleUse().Record(ctx, "jti-live", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.SingleUse().Record(ctx, "jti-old", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s = openTest(t, dir, 1)
	if err := s.SingleUse().Record(ctx, "jti-live", time.Now().Add(time.Hour)); !errors.Is(err, tokens.ErrReplay) {
		t.Fatal("replay after a restart accepted", err)
	}
	if err := s.SingleUse().Record(ctx, "jti-old", time.Now().Add(time.Hour)); err != nil {
		t.Fatal("expired entry not pruned", err)
	}
}
