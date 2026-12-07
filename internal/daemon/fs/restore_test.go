//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// AC: SPEC-0006 AC-44
func TestRestoreStagingLinksModesDepthAndVerification(t *testing.T) {
	r, dir, _, s := restoreFixture(t, RestoreLimits{})
	ctx := context.Background()
	must(t, s.Mkdir(ctx, "folder", os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0750))
	must(t, s.CreateFile(ctx, "folder/file", strings.NewReader("content"), 7, os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0640))
	must(t, s.Link(ctx, "folder/file", "hard"))
	must(t, s.Symlink(ctx, "../hard", "folder/link"))
	deep := strings.Repeat("d/", 255) + "f"
	must(t, s.CreateFile(ctx, deep, strings.NewReader("x"), 1, 0600))
	wantError(t, s.CreateFile(ctx, "d/"+deep, strings.NewReader("x"), 1, 0600), ErrLimitExceeded)
	wantError(t, s.CreateFile(ctx, strings.Repeat("x", 256), strings.NewReader("x"), 1, 0600), ErrLimitExceeded)
	must(t, s.CreateFile(ctx, strings.Repeat("x", 255), strings.NewReader("x"), 1, 0600))
	stats, err := r.VerifyTree(ctx, s.Record(), VerifyLimits{})
	must(t, err)
	if stats.Bytes != 9 || stats.Files != 4 || stats.Symlinks != 1 || stats.Directories != 256 {
		t.Fatal(stats)
	}
	for _, name := range []string{"folder", "folder/file"} {
		var st unix.Stat_t
		must(t, unix.Lstat(recoveryPath(dir, s.Record().Name, name), &st))
		if st.Mode&07000 != 0 || int(st.Uid) != r.cfg.Options.Owner.UID || int(st.Gid) != r.cfg.Options.Owner.GID {
			t.Fatal(st)
		}
	}
	// Accounting survives the private anchor's extra level, independently of
	// the public depth-64 path policy.
	_, err = r.DiskUsage(ctx)
	must(t, err)
	_, err = r.Open(ctx, deep, 0)
	wantError(t, err, ErrLimitExceeded)
	must(t, s.Discard(ctx))
	must(t, s.Discard(ctx))
	if len(names(t, r.cfg.RecoveryDir)) != 0 {
		t.Fatal("staging not discarded")
	}
}

// AC: SPEC-0006 AC-44
func TestAttackRestoreNamesAndLinkIdentity(t *testing.T) {
	r, dir, _, s := restoreFixture(t, RestoreLimits{})
	ctx := context.Background()
	outside := t.TempDir()
	must(t, os.WriteFile(filepath.Join(outside, "sentinel"), []byte("safe"), 0600))
	for _, name := range []string{"../outside", "/absolute", "a/../../outside", "a//b", "a/./b", "back\\slash", "nul\x00", "\xff", ""} {
		if err := s.CreateFile(ctx, name, strings.NewReader("bad"), 3, 0600); err == nil {
			t.Fatal(name)
		}
	}
	for _, target := range []string{"../outside", "/etc/passwd", "a/../../outside", "nul\x00", "back\\slash"} {
		if err := s.Symlink(ctx, target, "link"); err == nil {
			t.Fatal(target)
		}
	}
	wantError(t, s.Link(ctx, "live", "hard"), ErrHardlinkRefused)
	must(t, s.CreateFile(ctx, "file", strings.NewReader("x"), 1, 0600))
	must(t, s.Mkdir(ctx, "parent", 0755))
	stage := recoveryPath(dir, s.Record().Name)
	must(t, os.Rename(filepath.Join(stage, "parent"), filepath.Join(stage, "old-parent")))
	must(t, os.Symlink(outside, filepath.Join(stage, "parent")))
	if err := s.CreateFile(ctx, "parent/escape", strings.NewReader("bad"), 3, 0600); err == nil {
		t.Fatal("planted parent followed")
	}
	must(t, os.Rename(filepath.Join(stage, "file"), filepath.Join(stage, "old-file")))
	must(t, os.WriteFile(filepath.Join(stage, "file"), []byte("foreign"), 0600))
	wantError(t, s.Link(ctx, "file", "hard"), ErrIdentityUnproven)
	if len(names(t, outside)) != 1 {
		t.Fatal("wrote outside staging")
	}
	// A symlink placed directly by a fault seam is independently refused by
	// VerifyTree, even when no extractor/staging check saw its creation.
	_, err := r.VerifyTree(ctx, s.Record(), VerifyLimits{})
	if err == nil {
		t.Fatal("verify accepted unsafe tree")
	}
	must(t, s.Discard(ctx))
}

func TestRestoreBudgetsAndQuotaRefuseBeforeRead(t *testing.T) {
	ctx := context.Background()
	_, _, _, s := restoreFixture(t, RestoreLimits{MaxEntries: 2, MaxTotalBytes: 2})
	must(t, s.CreateFile(ctx, "one", strings.NewReader("xx"), 2, 0600))
	wantError(t, s.CreateFile(ctx, "two", strings.NewReader("x"), 1, 0600), ErrLimitExceeded)
	must(t, s.Mkdir(ctx, "two", 0755))
	wantError(t, s.Mkdir(ctx, "three", 0755), ErrLimitExceeded)
	wantError(t, s.CreateFile(ctx, "overrun", strings.NewReader("xxx"), 1, 0600), ErrLimitExceeded)
	r, _, _, stage := restoreFixture(t, RestoreLimits{MaxTotalBytes: 1 << 20})
	r.cfg.Policy = NewQuotaPolicy(4096, false)
	r.usageState.policy = r.cfg.Policy
	called := false
	err := stage.CreateFile(ctx, "file", restoreReaderFunc(func([]byte) (int, error) { called = true; return 0, io.EOF }), 1<<20, 0600)
	wantError(t, err, ErrQuotaExceeded)
	if called {
		t.Fatal("source read before quota admission")
	}
}

// AC: SPEC-0006 AC-09
func TestRestorePublishResumesAndNeverFollowsLiveSymlink(t *testing.T) {
	for _, mode := range []PublishMode{PublishReplace, PublishOverwrite} {
		t.Run(string(mode), func(t *testing.T) {
			r, dir, o, s := restoreFixture(t, RestoreLimits{})
			ctx := context.Background()
			outside := t.TempDir()
			must(t, os.WriteFile(filepath.Join(outside, "sentinel"), []byte("safe"), 0600))
			must(t, os.Symlink(outside, filepath.Join(dir, "folder")))
			must(t, os.WriteFile(filepath.Join(dir, "keep"), []byte("old"), 0600))
			must(t, s.CreateFile(ctx, "folder/file", strings.NewReader("new"), 3, 0600))
			must(t, s.CreateFile(ctx, "plain", strings.NewReader("value"), 5, 0644))
			must(t, s.Symlink(ctx, "plain", "link"))
			_, err := r.VerifyTree(ctx, s.Record(), VerifyLimits{})
			must(t, err)
			if mode == PublishReplace {
				var c PurgeCursor
				for step := 0; ; step++ {
					if step > 100 {
						t.Fatal("purge stuck")
					}
					var finished bool
					c, finished, err = r.PurgeFenced(ctx, o, c, Budget{Entries: 1})
					must(t, err)
					if finished {
						break
					}
				}
			}
			var cursor PublishCursor
			for step := 0; ; step++ {
				if step > 100 {
					t.Fatal("publish stuck")
				}
				var finished bool
				cursor, finished, err = r.PublishTree(ctx, o, s.Record(), mode, cursor, Budget{Entries: 1})
				must(t, err)
				data, e := cursor.MarshalBinary()
				must(t, e)
				must(t, cursor.UnmarshalBinary(data))
				if finished {
					break
				}
			}
			if got := readRestoreFixture(t, dir, "folder/file"); string(got) != "new" {
				t.Fatal(string(got))
			}
			if got := readRestoreFixture(t, outside, "sentinel"); string(got) != "safe" {
				t.Fatal(string(got))
			}
			_, err = os.Stat(filepath.Join(outside, "file"))
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("followed live link", err)
			}
			_, err = os.Stat(filepath.Join(dir, "keep"))
			if mode == PublishReplace && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if mode == PublishOverwrite {
				must(t, err)
			}
			_, finished, err := r.PublishTree(ctx, o, s.Record(), mode, cursor, Budget{})
			must(t, err)
			if !finished {
				t.Fatal("completion not replayable")
			}
		})
	}
}

// AC: SPEC-0006 AC-09
func TestRestorePublishCrashAtEveryEffect(t *testing.T) {
	for failAt := 1; failAt <= 16; failAt++ {
		t.Run(fmt.Sprint(failAt), func(t *testing.T) {
			r, dir, o, s := restoreFixture(t, RestoreLimits{})
			ctx := context.Background()
			must(t, os.MkdirAll(filepath.Join(dir, "merge/deep"), 0750))
			must(t, os.WriteFile(filepath.Join(dir, "merge/keep"), []byte("keep"), 0600))
			must(t, os.WriteFile(filepath.Join(dir, "merge/deep/file"), []byte("old"), 0600))
			must(t, os.MkdirAll(filepath.Join(dir, "collision/deep"), 0750))
			must(t, os.WriteFile(filepath.Join(dir, "collision/deep/old"), []byte("old"), 0600))
			must(t, s.CreateFile(ctx, "merge/deep/file", strings.NewReader("new"), 3, 0600))
			must(t, s.CreateFile(ctx, "collision", strings.NewReader("flat"), 4, 0600))
			must(t, s.CreateFile(ctx, "other", strings.NewReader("value"), 5, 0600))
			_, err := r.VerifyTree(ctx, s.Record(), VerifyLimits{})
			must(t, err)
			old := restorePublishEffect
			t.Cleanup(func() { restorePublishEffect = old })
			calls := 0
			restorePublishEffect = func(string) error {
				calls++
				if calls == failAt {
					return errors.New("injected crash")
				}
				return nil
			}
			_, _, _ = r.PublishTree(ctx, o, s.Record(), PublishOverwrite, PublishCursor{}, Budget{})
			restorePublishEffect = old
			// Simulate a lost cursor update and a reconstructed in-memory owner.
			o.Release()
			next, err := r.usageState.repair.AcquireFence(ctx, "rst-test", r)
			must(t, err)
			defer next.Release()
			var c PublishCursor
			for step := 0; ; step++ {
				if step > 100 {
					t.Fatal("resume stuck")
				}
				var finished bool
				c, finished, err = r.PublishTree(ctx, next, s.Record(), PublishOverwrite, c, Budget{Entries: 1})
				must(t, err)
				if finished {
					break
				}
			}
			for name, want := range map[string]string{"merge/deep/file": "new", "merge/keep": "keep", "collision": "flat", "other": "value"} {
				got := readRestoreFixture(t, dir, name)
				if string(got) != want {
					t.Fatal(name, string(got))
				}
			}
		})
	}
}

func TestAttackRestorePublishCursorAndVerification(t *testing.T) {
	r, dir, o, s := restoreFixture(t, RestoreLimits{})
	ctx := context.Background()
	must(t, s.CreateFile(ctx, "one", strings.NewReader("x"), 1, 0600))
	must(t, s.CreateFile(ctx, "two", strings.NewReader("y"), 1, 0600))
	sealTestTree(t, r, s.Record())
	c, finished, err := r.PublishTree(ctx, o, s.Record(), PublishOverwrite, PublishCursor{}, Budget{Entries: 1})
	must(t, err)
	if finished {
		t.Fatal("step budget ignored")
	}
	encoded, err := c.MarshalBinary()
	must(t, err)
	for i := range encoded {
		bad := append([]byte{}, encoded...)
		bad[i] ^= 1
		var decoded PublishCursor
		wantError(t, decoded.UnmarshalBinary(bad), ErrPublishCursor)
	}
	_, _, err = r.PublishTree(ctx, o, s.Record(), PublishReplace, c, Budget{})
	wantError(t, err, ErrPublishCursor)
	if len(names(t, dir)) != 1 {
		t.Fatal("bad cursor mutated live tree")
	}
	// Verify counts hardlink names to reject even a same-size external alias.
	_, _, _, other := restoreFixture(t, RestoreLimits{})
	must(t, other.CreateFile(ctx, "file", strings.NewReader("x"), 1, 0600))
	must(t, os.Link(filepath.Join(other.root.cfg.RecoveryDir, other.Record().Name, "file"), filepath.Join(t.TempDir(), "outside")))
	_, err = other.root.VerifyTree(ctx, other.Record(), VerifyLimits{})
	wantError(t, err, ErrHardlinkRefused)
}

func TestRestoreQuotaAndEDQUOTDoNotPublish(t *testing.T) {
	r, dir, o, s := restoreFixture(t, RestoreLimits{})
	ctx := context.Background()
	original := writeContent
	t.Cleanup(func() { writeContent = original })
	writeContent = func(*os.File, []byte) (int, error) { return 0, unix.EDQUOT }
	wantError(t, s.CreateFile(ctx, "file", strings.NewReader("data"), 4, 0600), ErrQuotaExceeded)
	if len(names(t, recoveryPath(dir, s.Record().Name))) != 0 {
		t.Fatal("EDQUOT left partial file")
	}
	writeContent = original
	must(t, s.CreateFile(ctx, "file", strings.NewReader("data"), 4, 0600))
	sealTestTree(t, r, s.Record())
	_, used, _ := r.UsageState()
	r.usageState.policy = NewQuotaPolicy(used-1, false)
	_, _, err := r.PublishTree(ctx, o, s.Record(), PublishOverwrite, PublishCursor{}, Budget{})
	wantError(t, err, ErrQuotaExceeded)
	if len(names(t, dir)) != 0 {
		t.Fatal("quota refusal published data")
	}
	// Cleanup remains available even above quota and after a daemon restart
	// has lost the original RestoreStaging handle.
	must(t, r.DiscardRestoreStaging(ctx, o, s.Record()))
	_, _, err = r.PublishTree(ctx, o, s.Record(), PublishOverwrite, PublishCursor{}, Budget{})
	if err == nil {
		t.Fatal("discarded staging was mistaken for completed publish")
	}
}

func TestRestoreHardlinkChargesAndVerifyUnsafeTypes(t *testing.T) {
	r, dir, _, s := restoreFixture(t, RestoreLimits{})
	ctx := context.Background()
	must(t, s.CreateFile(ctx, "file", strings.NewReader(strings.Repeat("x", 64<<10)), 64<<10, 0600))
	_, used, _ := r.UsageState()
	r.usageState.policy = NewQuotaPolicy(used+16<<10, false)
	wantError(t, s.Link(ctx, "file", "alias"), ErrQuotaExceeded)
	if _, err := os.Lstat(recoveryPath(dir, s.Record().Name, "alias")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	file := recoveryPath(dir, s.Record().Name, "file")
	must(t, os.Chmod(file, os.ModeSetuid|0600))
	_, err := r.VerifyTree(ctx, s.Record(), VerifyLimits{})
	wantError(t, err, ErrNotRegular)
	must(t, os.Chmod(file, 0600))
	must(t, unix.Mkfifo(recoveryPath(dir, s.Record().Name, "fifo"), 0600))
	must(t, os.Chown(recoveryPath(dir, s.Record().Name, "fifo"), r.cfg.Options.Owner.UID, r.cfg.Options.Owner.GID))
	_, err = r.VerifyTree(ctx, s.Record(), VerifyLimits{})
	wantError(t, err, ErrNotRegular)
	must(t, s.Discard(ctx))
}

func TestRestoreFenceCoversLegacyStagingAndDefaultGate(t *testing.T) {
	dir := t.TempDir()
	r, _ := recoveryFixture(t, dir, newManifest(), Config{})
	ctx := context.Background()
	rec, err := r.CreateStaging(ctx, "public")
	must(t, err)
	o, err := r.usageState.repair.AcquireFence(ctx, "default", r)
	must(t, err)
	wantError(t, r.StagingCreate(ctx, rec, "file", strings.NewReader("x"), 1, 0600), ErrFenced)
	wantError(t, r.StagingMkdirAll(ctx, rec, "a/b", 0755), ErrFenced)
	wantError(t, r.PublishStaging(ctx, rec, "out"), ErrFenced)
	_, err = r.RemoveRecovery(ctx, rec)
	wantError(t, err, ErrFenced)
	o.Release()
	must(t, r.StagingCreate(ctx, rec, "file", strings.NewReader("x"), 1, 0600))
}

func TestRestorePublishAfterActualReopen(t *testing.T) {
	ctx := context.Background()
	r, dir, o, s := restoreFixture(t, RestoreLimits{})
	must(t, s.CreateFile(ctx, "a", strings.NewReader("a"), 1, 0600))
	must(t, s.CreateFile(ctx, "b", strings.NewReader("b"), 1, 0600))
	sealTestTree(t, r, s.Record())
	c, _, err := r.PublishTree(ctx, o, s.Record(), PublishOverwrite, PublishCursor{}, Budget{Entries: 1})
	must(t, err)
	encoded, err := c.MarshalBinary()
	must(t, err)
	cfg := r.cfg
	cfg.Gate = NewRepairGate()
	o.Release()
	must(t, r.Close(ctx))
	reopened, err := New(ctx, dir, cfg)
	must(t, err)
	defer func() { _ = reopened.Close(ctx) }()
	next, err := cfg.Gate.AcquireFence(ctx, "rst-test", reopened)
	must(t, err)
	defer next.Release()
	must(t, c.UnmarshalBinary(encoded))
	for {
		var finished bool
		c, finished, err = reopened.PublishTree(ctx, next, s.Record(), PublishOverwrite, c, Budget{Entries: 1})
		must(t, err)
		if finished {
			break
		}
	}
	must(t, reopened.DiscardRestoreStaging(ctx, next, s.Record()))
	if string(readRestoreFixture(t, dir, "a"))+string(readRestoreFixture(t, dir, "b")) != "ab" {
		t.Fatal("reopen lost data")
	}
}

func TestRestoreLimitBoundaries(t *testing.T) {
	l, err := NormalizeRestoreLimits(RestoreLimits{MaxEntries: 10_000_000, MaxTotalBytes: 1}, 1)
	must(t, err)
	if l.MaxEntries != 10_000_000 || l.MaxDepth != 256 || l.MaxPathBytes != 4096 || l.MaxNameBytes != 255 || l.MaxLinkBytes != 4096 {
		t.Fatal(l)
	}
	_, err = NormalizeRestoreLimits(RestoreLimits{MaxEntries: 10_000_001, MaxTotalBytes: 1}, 1)
	wantError(t, err, ErrInvalidArgument)
	_, err = NormalizeRestoreLimits(RestoreLimits{}, NoQuota)
	wantError(t, err, ErrInvalidArgument)
	at := strings.Repeat(strings.Repeat("a", 255)+"/", 15) + strings.Repeat("b", 254) + "/c"
	if len(at) != 4096 {
		t.Fatal(len(at))
	}
	must(t, restorePath(at, l))
	wantError(t, restorePath(at+"x", l), ErrLimitExceeded)
	target := strings.Repeat("./", 2047) + "xx"
	if len(target) != 4096 {
		t.Fatal(len(target))
	}
	must(t, restoreTarget(target, "link", l))
	wantError(t, restoreTarget(target+"x", "link", l), ErrLimitExceeded)
}

func TestAttackRestoreCompletedCursorRefusesNewSourceEntries(t *testing.T) {
	r, dir, o, s := restoreFixture(t, RestoreLimits{})
	ctx := context.Background()
	must(t, s.CreateFile(ctx, "file", strings.NewReader("x"), 1, 0600))
	sealTestTree(t, r, s.Record())
	c, finished, err := r.PublishTree(ctx, o, s.Record(), PublishOverwrite, PublishCursor{}, Budget{})
	must(t, err)
	if !finished {
		t.Fatal("publish not finished")
	}
	wantError(t, s.CreateFile(ctx, "late", strings.NewReader("y"), 1, 0600), ErrRestoreSealed)
	must(t, os.WriteFile(recoveryPath(dir, s.Record().Name, "late"), []byte("y"), 0600))
	_, _, err = r.PublishTree(ctx, o, s.Record(), PublishOverwrite, c, Budget{})
	wantError(t, err, ErrPublishCursor)
	if len(names(t, dir)) != 1 {
		t.Fatal("completed cursor published new source entries")
	}
}

func TestRestorePublishDoesNotScanTwoFullTrees(t *testing.T) {
	r, dir, o, s := restoreFixture(t, RestoreLimits{})
	ctx := context.Background()
	must(t, os.WriteFile(filepath.Join(dir, "old-one"), []byte("old"), 0600))
	must(t, os.WriteFile(filepath.Join(dir, "old-two"), []byte("old"), 0600))
	must(t, s.CreateFile(ctx, "new-one", strings.NewReader("x"), 1, 0600))
	must(t, s.CreateFile(ctx, "new-two", strings.NewReader("y"), 1, 0600))
	sealTestTree(t, r, s.Record())
	// Each final tree fits this budget; the temporary union and its anchor
	// do not. Destructive replay must not need a union-tree rescan.
	r.cfg.ScanBudget.MaxEntries = 2
	var purgeCursor PurgeCursor
	for {
		var done bool
		var err error
		purgeCursor, done, err = r.PurgeFenced(ctx, o, purgeCursor, Budget{Entries: 1})
		must(t, err)
		if done {
			break
		}
	}
	known, _, _ := r.UsageState()
	if known {
		t.Fatal("purge did not invalidate conservative usage")
	}
	var c PublishCursor
	for {
		var done bool
		var err error
		c, done, err = r.PublishTree(ctx, o, s.Record(), PublishReplace, c, Budget{Entries: 1})
		must(t, err)
		if done {
			break
		}
	}
	must(t, s.Discard(ctx))
	known, _, _ = r.UsageState()
	if !known {
		t.Fatal("final cleanup did not reconcile usage")
	}
}

type restoreReaderFunc func([]byte) (int, error)

func (f restoreReaderFunc) Read(p []byte) (int, error) { return f(p) }

func readRestoreFixture(t testing.TB, dir, name string) []byte {
	t.Helper()
	r, err := os.OpenRoot(dir)
	must(t, err)
	defer func() { _ = r.Close() }()
	b, err := r.ReadFile(name)
	must(t, err)
	return b
}
