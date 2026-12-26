//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRestorePublishLargeTreeBoundedSteps(t *testing.T) {
	r, dir, owner, stage := restoreFixture(t, RestoreLimits{})
	const count = 2048
	for i := 0; i < count; i++ {
		name := recoveryPath(dir, stage.Record().Name, fmt.Sprintf("file-%04d", i))
		must(t, os.WriteFile(name, []byte("x"), 0600))
		must(t, os.Chown(name, r.cfg.Options.Owner.UID, r.cfg.Options.Owner.GID))
	}
	sealTestTree(t, r, stage.Record())
	old := restoreVerifyVisit
	t.Cleanup(func() { restoreVerifyVisit = old })
	visits := 0
	restoreVerifyVisit = func() { visits++ }
	// The limit fails every step that takes longer, not only one that hangs.
	// It is generous because one fsync on a busy CI disk can take more than a
	// second. The visits below prove that no step reads the whole tree.
	r.cfg.Limits.Duration = 10 * time.Second
	var cursor PublishCursor
	steps := 0
	for {
		before := cursor.Visited()
		next, done, err := r.PublishTree(t.Context(), owner, stage.Record(), PublishReplace, cursor, Budget{Entries: 7})
		must(t, err)
		if next.Visited()-before > 7 {
			t.Fatal("step exceeded entry budget")
		}
		cursor = next
		steps++
		if done {
			break
		}
		if steps > count {
			t.Fatal("publication stuck")
		}
	}
	if steps < count/7 || visits != 0 || len(names(t, dir)) != count {
		t.Fatal("whole-tree verification ran in a step", steps, visits)
	}
}

func TestRestorePublishHardlinksIgnoreOddAndLargeLiveTree(t *testing.T) {
	r, dir, owner, stage := restoreFixture(t, RestoreLimits{MaxEntries: 3})
	must(t, stage.CreateFile(t.Context(), "a", strings.NewReader("x"), 1, 0600))
	must(t, stage.Link(t.Context(), "a", "b"))
	must(t, stage.CreateFile(t.Context(), "c", strings.NewReader("y"), 1, 0600))
	sealTestTree(t, r, stage.Record())
	must(t, os.WriteFile(filepath.Join(dir, `mod\cache`), []byte("keep"), 0600))
	for i := 0; i < 32; i++ {
		must(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("live-%d", i)), nil, 0600))
	}
	r.cfg.ScanBudget.MaxEntries = 1 // live exceeds both the source limit and scan budget
	var cursor PublishCursor
	for {
		next, done, err := r.PublishTree(t.Context(), owner, stage.Record(), PublishOverwrite, cursor, Budget{Entries: 1})
		must(t, err)
		cursor = next
		if done {
			break
		}
	}
	if string(readRestoreFixture(t, dir, `mod\cache`)) != "keep" || string(readRestoreFixture(t, dir, "a"))+string(readRestoreFixture(t, dir, "b")) != "xx" {
		t.Fatal("live names obstructed hardlink replay")
	}
}

func TestAttackRestoreSealedTreeRefusesWritesAndNewHardlinks(t *testing.T) {
	r, dir, owner, stage := restoreFixture(t, RestoreLimits{})
	must(t, stage.CreateFile(t.Context(), "file", strings.NewReader("x"), 1, 0600))
	sealTestTree(t, r, stage.Record())
	wantError(t, stage.CreateFile(t.Context(), "late", strings.NewReader("x"), 1, 0600), ErrRestoreSealed)
	wantError(t, stage.Mkdir(t.Context(), "late", 0750), ErrRestoreSealed)
	wantError(t, stage.Link(t.Context(), "file", "late"), ErrRestoreSealed)
	must(t, os.Link(recoveryPath(dir, stage.Record().Name, "file"), filepath.Join(t.TempDir(), "external")))
	_, _, err := r.PublishTree(t.Context(), owner, stage.Record(), PublishReplace, PublishCursor{}, Budget{})
	wantError(t, err, ErrHardlinkRefused)
}

func TestRestoreMarkerSurvivesReopenAndRejectsForeignBindings(t *testing.T) {
	r, dir, owner, stage := restoreFixture(t, RestoreLimits{})
	for _, name := range []string{"one", "two", "three"} {
		must(t, stage.CreateFile(t.Context(), name, strings.NewReader("x"), 1, 0600))
	}
	sealTestTree(t, r, stage.Record())
	_, _, err := r.PublishTree(t.Context(), owner, stage.Record(), PublishReplace, PublishCursor{}, Budget{Entries: 1})
	must(t, err)
	other, err := r.OpenRestoreStaging(t.Context(), owner, RestoreLimits{})
	must(t, err)
	_, _, err = r.PublishTree(t.Context(), owner, other.Record(), PublishReplace, PublishCursor{}, Budget{})
	wantError(t, err, ErrPublishStarted)
	_, _, err = r.PublishTree(t.Context(), owner, stage.Record(), PublishOverwrite, PublishCursor{}, Budget{})
	wantError(t, err, ErrPublishCursor)
	config := r.cfg
	config.Gate = NewRepairGate()
	owner.Release()
	must(t, r.Close(t.Context()))
	reopened, err := New(t.Context(), dir, config)
	must(t, err)
	defer func() { _ = reopened.Close(context.Background()) }()
	foreign, err := config.Gate.AcquireFence(t.Context(), "foreign-fence", reopened)
	must(t, err)
	_, _, err = reopened.PublishTree(t.Context(), foreign, stage.Record(), PublishReplace, PublishCursor{}, Budget{})
	wantError(t, err, ErrPublishCursor)
	_, _, err = reopened.PurgeFenced(t.Context(), foreign, PurgeCursor{}, Budget{})
	wantError(t, err, ErrPublishStarted)
	foreign.Release()
	next, err := config.Gate.AcquireFence(t.Context(), "rst-test", reopened)
	must(t, err)
	defer next.Release()
	_, done, err := reopened.PublishTree(t.Context(), next, stage.Record(), PublishReplace, PublishCursor{}, Budget{})
	must(t, err)
	if !done || len(names(t, dir)) != 3 {
		t.Fatal("restart lost published data")
	}
	_, _, foreignOwner, _ := restoreFixture(t, RestoreLimits{})
	_, _, err = reopened.PublishTree(t.Context(), foreignOwner, stage.Record(), PublishReplace, PublishCursor{}, Budget{})
	wantError(t, err, ErrFenceMismatch)
}

func TestRestoreIncompletePurgeAndMarkerCrash(t *testing.T) {
	r, dir, owner, stage := restoreFixture(t, RestoreLimits{})
	must(t, os.WriteFile(filepath.Join(dir, "old-a"), []byte("old"), 0600))
	must(t, os.WriteFile(filepath.Join(dir, "old-b"), []byte("old"), 0600))
	must(t, stage.CreateFile(t.Context(), "new", strings.NewReader("x"), 1, 0600))
	sealTestTree(t, r, stage.Record())
	cursor, done, err := r.PurgeFenced(t.Context(), owner, PurgeCursor{}, Budget{Entries: 1})
	must(t, err)
	if done {
		t.Fatal("purge unexpectedly completed")
	}
	_, _, err = r.PublishTree(t.Context(), owner, stage.Record(), PublishReplace, PublishCursor{}, Budget{})
	wantError(t, err, ErrNotEmpty)
	_, done, err = r.PurgeFenced(t.Context(), owner, cursor, Budget{})
	must(t, err)
	if !done {
		t.Fatal("purge unfinished")
	}
	manifest := r.cfg.TempManifest.(*memManifest)
	manifest.failConfirm = errors.New("marker confirm failure")
	_, _, err = r.PublishTree(t.Context(), owner, stage.Record(), PublishReplace, PublishCursor{}, Budget{})
	wantError(t, err, ErrIO)
	if len(names(t, dir)) != 0 {
		t.Fatal("effect preceded durable marker")
	}
	_, _, err = r.PurgeFenced(t.Context(), owner, PurgeCursor{}, Budget{})
	wantError(t, err, ErrPublishStarted)
	manifest.failConfirm = nil
	_, done, err = r.PublishTree(t.Context(), owner, stage.Record(), PublishReplace, PublishCursor{}, Budget{})
	must(t, err)
	if !done || string(readRestoreFixture(t, dir, "new")) != "x" {
		t.Fatal("unconfirmed marker did not resume")
	}
}

func TestAttackRestoreMarkerBindsRootAndStageIdentity(t *testing.T) {
	r, _, owner, stage := restoreFixture(t, RestoreLimits{})
	for _, name := range []string{"a", "b"} {
		must(t, stage.CreateFile(t.Context(), name, strings.NewReader("x"), 1, 0600))
	}
	sealTestTree(t, r, stage.Record())
	_, _, err := r.PublishTree(t.Context(), owner, stage.Record(), PublishReplace, PublishCursor{}, Budget{Entries: 1})
	must(t, err)
	manifest := r.cfg.TempManifest.(*memManifest)
	records, err := manifest.List(t.Context(), r.cfg.RootID)
	must(t, err)
	for _, record := range records {
		if record.Name == restoreStartedName(stage.Record()) {
			original := record
			for _, mutate := range []func(*TempRecord){func(p *TempRecord) { p.ParentID = "foreign-root" }, func(p *TempRecord) { p.ID = "foreign-stage" }} {
				record = original
				mutate(&record)
				manifest.put(record)
				_, _, err = r.PublishTree(t.Context(), owner, stage.Record(), PublishReplace, PublishCursor{}, Budget{})
				wantError(t, err, ErrPublishCursor)
			}
			manifest.put(original)
		}
	}
}

func TestRestoreCheckpointShrinkFailuresKeepCompletedEffect(t *testing.T) {
	for _, release := range []bool{false, true} {
		t.Run(fmt.Sprint(release), func(t *testing.T) {
			r, _, owner, funding := restoreFundingFixture(t, 16<<20, 1<<20, 8<<20)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			trigger := false
			must(t, r.BindRestoreFunding(ctx, owner, RestoreFundingOptions{Reservation: funding, Progress: func(RestoreFundingProgress) error {
				if trigger {
					if release {
						funding.Release()
					} else {
						cancel()
					}
				}
				return nil
			}}))
			stage, err := r.OpenRestoreStaging(ctx, owner, RestoreLimits{})
			must(t, err)
			trigger = true
			err = stage.Mkdir(ctx, "made", 0750)
			var checkpoint *RestoreCheckpointError
			if !errors.As(err, &checkpoint) || !checkpoint.OperationCompleted {
				t.Fatal("completed effect lost", err)
			}
			if release {
				wantError(t, err, ErrClosed)
			} else {
				wantError(t, err, context.Canceled)
			}
		})
	}
}

func TestRestoreConcurrentCheckpointDoesNotHoldMetadataGate(t *testing.T) {
	r, _, owner, funding := restoreFundingFixture(t, 16<<20, 1<<20, 8<<20)
	entered, unblock := make(chan struct{}), make(chan struct{})
	once := false
	must(t, r.BindRestoreFunding(t.Context(), owner, RestoreFundingOptions{Reservation: funding, Progress: func(p RestoreFundingProgress) error {
		if p.PayloadBytes > 0 && !once {
			once = true
			close(entered)
			<-unblock
		}
		return nil
	}}))
	stage, err := r.OpenRestoreStaging(t.Context(), owner, RestoreLimits{})
	must(t, err)
	stream := make(chan error, 1)
	go func() { stream <- stage.CreateFile(t.Context(), "file", strings.NewReader("x"), 1, 0600) }()
	<-entered
	_, err = r.VerifyTree(t.Context(), stage.Record(), VerifyLimits{})
	wantError(t, err, ErrBusy)
	allocated := make(chan struct{})
	manifest := r.cfg.TempManifest.(*memManifest)
	manifest.mu.Lock()
	manifest.onReserve = func(string) { close(allocated) }
	manifest.mu.Unlock()
	other := make(chan error, 1)
	go func() { _, e := r.OpenRestoreStaging(t.Context(), owner, RestoreLimits{}); other <- e }()
	<-allocated
	// A transport-style deadline guards a regression hang; no sleep or timing
	// comparison determines success: the read must finish while the callback waits.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	_, readErr := r.ReadDir(ctx, ".", 0, 1)
	cancel()
	close(unblock)
	must(t, <-stream)
	must(t, <-other)
	must(t, readErr)
}

func TestRestoreCheckpointFailureAtOpenAndDuringStream(t *testing.T) {
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprint(during), func(t *testing.T) {
			r, dir, owner, funding := restoreFundingFixture(t, 16<<20, 1<<20, 8<<20)
			must(t, r.BindRestoreFunding(t.Context(), owner, RestoreFundingOptions{Reservation: funding, Progress: func(p RestoreFundingProgress) error {
				if !during || p.PayloadBytes > 0 {
					return context.Canceled
				}
				return nil
			}}))
			stage, err := r.OpenRestoreStaging(t.Context(), owner, RestoreLimits{})
			if during {
				must(t, err)
				err = stage.CreateFile(t.Context(), "partial", strings.NewReader("x"), 1, 0600)
			}
			var checkpoint *RestoreCheckpointError
			if stage == nil || !errors.As(err, &checkpoint) || checkpoint.OperationCompleted == during {
				t.Fatal("wrong completed-effect result", stage, err)
			}
			if during {
				if _, e := os.Stat(recoveryPath(dir, stage.Record().Name, "partial")); !errors.Is(e, os.ErrNotExist) {
					t.Fatal("partial file survived", e)
				}
			}
		})
	}
}

func TestRestoreUnresolvableAndLiveSymlinksAreSafe(t *testing.T) {
	r, dir, owner, stage := restoreFixture(t, RestoreLimits{})
	must(t, stage.Symlink(t.Context(), "b", "a"))
	must(t, stage.Symlink(t.Context(), "a", "b"))
	must(t, stage.CreateFile(t.Context(), "file", strings.NewReader("x"), 1, 0600))
	must(t, stage.Symlink(t.Context(), "file/child", "not-directory"))
	must(t, stage.Symlink(t.Context(), "file/../child", "not-directory-dotdot"))
	must(t, stage.Symlink(t.Context(), "absent/child", "missing-parent"))
	must(t, stage.Symlink(t.Context(), "live/child", "through-live"))
	must(t, os.Symlink("/etc", filepath.Join(dir, "live")))
	sealTestTree(t, r, stage.Record())
	_, done, err := r.PublishTree(t.Context(), owner, stage.Record(), PublishOverwrite, PublishCursor{}, Budget{})
	must(t, err)
	if !done {
		t.Fatal("harmless link obstructed publication")
	}
}

func TestRestoreSealedIndexMultipleGroupsAndCorruption(t *testing.T) {
	for _, offset := range []int64{-1, 0, restoreSealHeader + restoreSealEntry + 32} {
		t.Run(fmt.Sprint(offset), func(t *testing.T) {
			r, dir, owner, stage := restoreFixture(t, RestoreLimits{})
			for i := 0; i < 3; i++ {
				name := fmt.Sprintf("group-%d", i)
				must(t, stage.CreateFile(t.Context(), name, strings.NewReader("x"), 1, 0600))
				must(t, stage.Link(t.Context(), name, name+"-alias"))
			}
			sealTestTree(t, r, stage.Record())
			if offset >= 0 {
				file, err := os.OpenFile(filepath.Join(r.cfg.RecoveryDir, restoreSealName(stage.Record())), os.O_RDWR, 0)
				must(t, err)
				defer func() { _ = file.Close() }()
				b := make([]byte, 1)
				_, err = file.ReadAt(b, offset)
				must(t, err)
				b[0] ^= 128
				_, err = file.WriteAt(b, offset)
				must(t, err)
				must(t, file.Sync())
				_, _, err = r.PublishTree(t.Context(), owner, stage.Record(), PublishReplace, PublishCursor{}, Budget{})
				wantError(t, err, ErrIdentityUnproven)
				if len(names(t, dir)) != 0 {
					t.Fatal("corrupt provenance published data")
				}
				return
			}
			var cursor PublishCursor
			for {
				next, done, err := r.PublishTree(t.Context(), owner, stage.Record(), PublishReplace, cursor, Budget{Entries: 1})
				must(t, err)
				cursor = next
				if done {
					break
				}
			}
			if len(names(t, dir)) != 6 {
				t.Fatal("hardlink index lost a group")
			}
		})
	}
}
