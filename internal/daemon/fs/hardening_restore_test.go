//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAttackRestoreReplaceRequiresEmptyRoot(t *testing.T) {
	r, dir, owner, s := restoreFixture(t, RestoreLimits{})
	must(t, os.WriteFile(filepath.Join(dir, "unpurged"), []byte("old"), 0600))
	must(t, s.CreateFile(t.Context(), "new", strings.NewReader("x"), 1, 0600))
	_, _, err := r.PublishTree(t.Context(), owner, s.Record(), PublishReplace, PublishCursor{}, Budget{})
	wantError(t, err, ErrNotEmpty)
	if string(readRestoreFixture(t, dir, "unpurged")) != "old" || len(names(t, dir)) != 1 {
		t.Fatal("replace without purge changed live tree")
	}
}

func TestAttackRestorePublishRechecksDescendants(t *testing.T) {
	for _, mode := range []os.FileMode{os.ModeSetuid | 0600, os.ModeSetgid | 0600, os.ModeSticky | 0600} {
		t.Run(mode.String(), func(t *testing.T) {
			r, dir, owner, s := restoreFixture(t, RestoreLimits{})
			must(t, s.CreateFile(t.Context(), "sub/file", strings.NewReader("x"), 1, 0600))
			_, err := r.VerifyTree(t.Context(), s.Record(), VerifyLimits{})
			must(t, err)
			must(t, os.Chmod(recoveryPath(dir, s.Record().Name, "sub/file"), mode))
			sealTestTree(t, r, s.Record())
			_, _, err = r.PublishTree(t.Context(), owner, s.Record(), PublishOverwrite, PublishCursor{}, Budget{})
			wantError(t, err, ErrNotRegular)
			if _, e := os.Stat(filepath.Join(dir, "sub/file")); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("published unsafe descendant", e)
			}
		})
	}
}

func TestAttackRestoreSymlinkChainEscape(t *testing.T) {
	_, _, _, s := restoreFixture(t, RestoreLimits{})
	must(t, s.Mkdir(t.Context(), "a", 0750))
	must(t, s.Symlink(t.Context(), "..", "a/l"))
	wantError(t, s.Symlink(t.Context(), "a/l/..", "m"), ErrOutsideRoot)
}

func TestRestoreFundingCallbackOutsideMetadataGate(t *testing.T) {
	r, _, owner, funding := restoreFundingFixture(t, 16<<20, 1<<20, 8<<20)
	calls := 0
	must(t, r.BindRestoreFunding(t.Context(), owner, RestoreFundingOptions{Reservation: funding, Progress: func(RestoreFundingProgress) error {
		calls++
		select {
		case r.gate <- struct{}{}:
			<-r.gate
		default:
			t.Error("metadata gate held during progress callback")
		}
		return nil
	}}))
	s, err := r.OpenRestoreStaging(context.Background(), owner, RestoreLimits{})
	must(t, err)
	must(t, s.Mkdir(t.Context(), "nested/dir", 0750))
	must(t, s.CreateFile(t.Context(), "nested/file", strings.NewReader("x"), 1, 0600))
	must(t, s.Symlink(t.Context(), "file", "nested/link"))
	sealTestTree(t, r, s.Record())
	_, _, err = r.PublishTree(t.Context(), owner, s.Record(), PublishOverwrite, PublishCursor{}, Budget{})
	must(t, err)
	if calls < 5 {
		t.Fatal("missing checkpoints", calls)
	}
}

func TestRestoreMemoryBudgets(t *testing.T) {
	_, _, _, stage := restoreFixture(t, RestoreLimits{MaxMemoryBytes: restoreEntryMemory + 1})
	must(t, stage.CreateFile(t.Context(), "a", strings.NewReader("x"), 1, 0600))
	err := stage.CreateFile(t.Context(), "b", strings.NewReader("x"), 1, 0600)
	var memory *RestoreMemoryError
	if !errors.As(err, &memory) || !errors.Is(err, ErrLimitExceeded) {
		t.Fatal("missing typed memory refusal", err)
	}
	r, _, _, stage := restoreFixture(t, RestoreLimits{})
	must(t, stage.CreateFile(t.Context(), "a", strings.NewReader("x"), 1, 0600))
	// Single-link files require no retained inode map.
	_, err = r.VerifyTree(t.Context(), stage.Record(), VerifyLimits{MaxMemoryBytes: 1})
	must(t, err)
	r, _, _, stage = restoreFixture(t, RestoreLimits{})
	must(t, stage.CreateFile(t.Context(), "a", strings.NewReader("x"), 1, 0600))
	must(t, stage.Link(t.Context(), "a", "b"))
	_, err = r.VerifyTree(t.Context(), stage.Record(), VerifyLimits{MaxMemoryBytes: restoreLinkMemory - 1})
	if !errors.As(err, &memory) {
		t.Fatal("hardlink map did not enforce byte budget", err)
	}
	_, err = r.VerifyTree(t.Context(), stage.Record(), VerifyLimits{MaxMemoryBytes: restoreLinkMemory})
	must(t, err)
}

func TestRestoreCheckpointErrorPreservesCompletedEffects(t *testing.T) {
	r, dir, owner, funding := restoreFundingFixture(t, 16<<20, 1<<20, 8<<20)
	fail := false
	must(t, r.BindRestoreFunding(t.Context(), owner, RestoreFundingOptions{Reservation: funding, Progress: func(RestoreFundingProgress) error {
		if fail {
			return errors.New("private host path /never/render")
		}
		return nil
	}}))
	stage, err := r.OpenRestoreStaging(t.Context(), owner, RestoreLimits{})
	must(t, err)
	fail = true
	err = stage.Mkdir(t.Context(), "made", 0750)
	var checkpoint *RestoreCheckpointError
	if !errors.As(err, &checkpoint) || !checkpoint.OperationCompleted || strings.Contains(err.Error(), "/never/render") {
		t.Fatal("effect misreported", err)
	}
	if _, err = os.Stat(recoveryPath(dir, stage.Record().Name, "made")); err != nil {
		t.Fatal(err)
	}
	fail = false
	must(t, stage.CreateFile(t.Context(), "file", strings.NewReader("x"), 1, 0600))
	sealTestTree(t, r, stage.Record())
	fail = true
	cursor, done, err := r.PublishTree(t.Context(), owner, stage.Record(), PublishOverwrite, PublishCursor{}, Budget{})
	if !errors.As(err, &checkpoint) || !checkpoint.OperationCompleted || !done || cursor.IsZero() {
		t.Fatal("completed publication lost", cursor, done, err)
	}
	if string(readRestoreFixture(t, dir, "file")) != "x" {
		t.Fatal("publication was undone")
	}
}

func TestAttackRestoreForwardLinkAndLoop(t *testing.T) {
	r, dir, _, stage := restoreFixture(t, RestoreLimits{})
	must(t, stage.Symlink(t.Context(), "a/l/..", "m"))
	must(t, stage.Mkdir(t.Context(), "a", 0750))
	must(t, stage.Symlink(t.Context(), "..", "a/l"))
	_, err := r.VerifyTree(t.Context(), stage.Record(), VerifyLimits{})
	wantError(t, err, ErrOutsideRoot)
	// A loop planted by a fault seam cannot make verification unbounded.
	must(t, os.Symlink("loop", recoveryPath(dir, stage.Record().Name, "loop")))
	must(t, stage.Symlink(t.Context(), "loop", "other"))
}

func TestRestoreReplaceLostFirstCursorUsesDurableMarker(t *testing.T) {
	r, dir, owner, stage := restoreFixture(t, RestoreLimits{})
	for _, name := range []string{"one", "two", "three"} {
		must(t, stage.CreateFile(t.Context(), name, strings.NewReader("x"), 1, 0600))
	}
	sealTestTree(t, r, stage.Record())
	purge, done, err := r.PurgeFenced(t.Context(), owner, PurgeCursor{}, Budget{})
	must(t, err)
	if !done {
		t.Fatal("purge unfinished")
	}
	_, _, err = r.PublishTree(t.Context(), owner, stage.Record(), PublishReplace, PublishCursor{}, Budget{Entries: 1})
	must(t, err)
	_, _, err = r.PurgeFenced(t.Context(), owner, PurgeCursor{}, Budget{})
	wantError(t, err, ErrPublishStarted)
	_, _, err = r.PurgeFenced(t.Context(), owner, purge, Budget{})
	wantError(t, err, ErrPublishStarted)
	_, done, err = r.PublishTree(t.Context(), owner, stage.Record(), PublishReplace, PublishCursor{}, Budget{})
	must(t, err)
	if !done || len(names(t, dir)) != 3 {
		t.Fatal("lost-cursor replay lost data")
	}
}

func sealTestTree(t testing.TB, r *Root, rec TempRecord) {
	t.Helper()
	if seal, err := r.readRestoreSeal(context.Background(), rec); err == nil {
		_ = seal.file.Close()
		return
	}
	limit := r.QuotaBytes()
	if limit == NoQuota {
		limit = math.MaxInt64
	}
	_, err := r.VerifyTree(context.Background(), rec, VerifyLimits{MaxTotalBytes: limit})
	must(t, err)
}

func TestRestorePublishUnlimitedRootKeepsExplicitExtractionBound(t *testing.T) {
	r, dir, owner, stage := restoreFixture(t, RestoreLimits{MaxTotalBytes: 10})
	must(t, stage.CreateFile(t.Context(), "file", strings.NewReader("x"), 1, 0600))
	r.usageState.policy = NewQuotaPolicy(NoQuota, true)
	_, err := r.VerifyTree(t.Context(), stage.Record(), VerifyLimits{MaxTotalBytes: 10})
	must(t, err)
	_, done, err := r.PublishTree(t.Context(), owner, stage.Record(), PublishOverwrite, PublishCursor{}, Budget{})
	must(t, err)
	if !done || string(readRestoreFixture(t, dir, "file")) != "x" {
		t.Fatal("unlimited-root publication failed")
	}
}
