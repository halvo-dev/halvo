//go:build linux && halvo_root

package fs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRootRestoreMappedOwnerAndNoMountCrossing(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	ctx := context.Background()
	dir := t.TempDir()
	gate := NewRepairGate()
	mapped := Owner{UID: 101000, GID: 102000}
	r, _ := recoveryFixture(t, dir, newManifest(), Config{Gate: gate, Options: Options{Owner: mapped, MinFreeBytes: 1}})
	o, err := gate.AcquireFence(ctx, "root-restore", r)
	must(t, err)
	defer o.Release()
	s, err := r.OpenRestoreStaging(ctx, o, RestoreLimits{MaxTotalBytes: 1 << 20})
	must(t, err)
	must(t, s.Mkdir(ctx, "mode-zero", 0))
	must(t, s.CreateFile(ctx, "mode-zero/file", strings.NewReader("x"), 1, os.ModeSetuid|os.ModeSticky|0640))
	must(t, s.Link(ctx, "mode-zero/file", "hard"))
	must(t, s.Symlink(ctx, "hard", "link"))
	for _, name := range []string{"mode-zero", "mode-zero/file", "hard", "link"} {
		var st unix.Stat_t
		must(t, unix.Lstat(recoveryPath(dir, s.Record().Name, name), &st))
		if int(st.Uid) != mapped.UID || int(st.Gid) != mapped.GID || st.Mode&07000 != 0 {
			t.Fatal(name, st)
		}
	}
	must(t, s.Mkdir(ctx, "mount", 0750))
	_, err = r.VerifyTree(ctx, s.Record(), VerifyLimits{})
	must(t, err)
	outside := t.TempDir()
	must(t, os.Chown(outside, mapped.UID, mapped.GID))
	target := recoveryPath(dir, s.Record().Name, "mount")
	must(t, unix.Mount(outside, target, "", unix.MS_BIND, ""))
	unmounted := false
	t.Cleanup(func() {
		if !unmounted {
			_ = unix.Unmount(target, 0)
		}
	})
	wantError(t, s.CreateFile(ctx, "mount/escape", strings.NewReader("bad"), 3, 0600), ErrRestoreSealed)
	_, err = r.VerifyTree(ctx, s.Record(), VerifyLimits{})
	wantError(t, err, ErrOutsideRoot)
	if len(names(t, outside)) != 0 {
		t.Fatal("restore crossed bind mount")
	}
	must(t, unix.Unmount(target, 0))
	unmounted = true
	var c PublishCursor
	for {
		var done bool
		c, done, err = r.PublishTree(ctx, o, s.Record(), PublishReplace, c, Budget{Entries: 1})
		must(t, err)
		if done {
			break
		}
	}
	must(t, r.DiscardRestoreStaging(ctx, o, s.Record()))
	var st unix.Stat_t
	must(t, unix.Lstat(filepath.Join(dir, "mode-zero/file"), &st))
	if st.Mode&07777 != 0640 || st.Nlink != 2 {
		t.Fatal(st)
	}
}

func TestRootPublishRechecksMappedOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	r, dir, owner, stage := restoreFixture(t, RestoreLimits{})
	must(t, stage.CreateFile(t.Context(), "sub/file", strings.NewReader("x"), 1, 0600))
	_, err := r.VerifyTree(t.Context(), stage.Record(), VerifyLimits{})
	must(t, err)
	must(t, os.Chown(recoveryPath(dir, stage.Record().Name, "sub/file"), 123456, 123456))
	_, _, err = r.PublishTree(t.Context(), owner, stage.Record(), PublishOverwrite, PublishCursor{}, Budget{})
	wantError(t, err, ErrPermission)
	if _, e := os.Stat(filepath.Join(dir, "sub/file")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("published foreign-owned descendant", e)
	}
}
