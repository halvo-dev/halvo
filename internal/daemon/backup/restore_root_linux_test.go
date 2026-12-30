//go:build linux && halvo_root && halvo_restic

package backup

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/restic"
	"golang.org/x/sys/unix"
)

// waitForSpace returns when the file system at mount has that many blocks free.
// XFS frees the blocks of a removed file in the background, some milliseconds
// after the removal.
func waitForSpace(t *testing.T, mount string, blocks uint64) {
	t.Helper()
	late := time.NewTimer(30 * time.Second)
	defer late.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		var stat unix.Statfs_t
		if err := unix.Statfs(mount, &stat); err != nil {
			t.Fatal(err)
		}
		if stat.Bavail >= blocks {
			return
		}
		select {
		case <-tick.C:
		case <-late.C:
			t.Fatalf("only %d blocks are free 30 s after the file that filled the disk was removed, want %d", stat.Bavail, blocks)
		}
	}
}

// AC: SPEC-0006 AC-12
// AC: SPEC-0006 AC-51
func TestRootRestoreAdmissionRealQuotaAndRestic(t *testing.T) {
	for _, kind := range []string{testfs.XFS, testfs.Ext4} {
		t.Run(kind, func(t *testing.T) {
			mount := testfs.Filesystem(t, kind, 0)
			if err := unix.Chmod(mount, 0700); err != nil {
				t.Fatal(err)
			}
			f := newRestoreFixture(t)
			c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
			serverID := b.ServerId
			q, _, err := quota.Detect(t.Context(), quota.Config{ServersDir: mount, Store: f.db, FirstID: 1200000, LastID: 1201000, Owner: idmap.IDs{UID: 988, GID: 988}, MinFreeBytes: 1})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = q.Close() }()
			if q.Mode() == quota.ModeMeasured {
				t.Fatal("test filesystem must enforce project quotas")
			}
			if err = q.Provision(t.Context(), b.ServerId, restoreTestLimit); err != nil {
				t.Fatal(err)
			}
			f.data = filepath.Join(q.Dir(b.ServerId), "data")
			f.recovery = filepath.Join(q.Dir(b.ServerId), "recovery")
			for _, dir := range []string{f.data, f.recovery} {
				if err = os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err = os.Chown(f.data, 988, 988); err != nil {
				t.Fatal(err)
			}
			configure := func() {
				f.identity = datadir.Identity{Policy: fs.NewQuotaPolicy(restoreTestLimit, false), Gate: fs.NewRepairGate()}
				f.s.ConfigureRestore(RestoreOptions{Lock: new(sync.Mutex), AccountPath: func(string) string { return mount }, Identity: func(string, int64) datadir.Identity { return f.identity }, SetLimit: q.SetLimit, OpenRoot: func(ctx context.Context, id string, _ int64) (*fs.Root, error) {
					return fs.New(ctx, f.data, fs.Config{RootID: id, RecoveryDir: f.recovery, TempManifest: f.db.Manifest(), Ledger: f.s.o.Ledger, Policy: f.identity.Policy, Gate: f.identity.Gate, HostReserveBytes: 1, Options: fs.Options{Owner: fs.Owner{UID: 988, GID: 988}}})
				}})
			}
			configure()
			f.s.o.Reserve = 1
			// A real almost-full filesystem must reject the entire admitted
			// window before extraction or either quota limit changes.
			var stat unix.Statfs_t
			if err = unix.Statfs(mount, &stat); err != nil {
				t.Fatal(err)
			}
			blocks := stat.Bavail
			if blocks > math.MaxInt64 {
				t.Fatal("filesystem free count overflow")
				return
			}
			if stat.Bavail > 1<<32 || stat.Bsize < 1 || stat.Bsize > 1<<20 {
				t.Fatal("invalid test filesystem size")
			}
			mountAnchor, err := os.OpenRoot(mount)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = mountAnchor.Close() }()
			filler, err := mountAnchor.Create("owned-fill")
			if err != nil {
				t.Fatal(err)
			}
			fill := int64(blocks)*stat.Bsize - (48 << 20)
			if err = unix.Fallocate(int(filler.Fd()), 0, 0, fill); err != nil {
				t.Fatal(err)
			}
			result, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
			if err != nil || result.GetErrorCode() != "restore_space_insufficient" {
				t.Fatal(result, err)
			}
			if err = filler.Close(); err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(filepath.Join(mount, "owned-fill")); err != nil {
				t.Fatal(err)
			}
			waitForSpace(t, mount, blocks-blocks/10)
			// Crash between the software-policy and kernel-limit effects.
			c, b = f.attempt(t, b.Mode)
			c.ServerID = serverID
			b.ServerId = c.ServerID
			f.s.o.Hook = func(point string) error {
				if point != "restore:policy-done" {
					return nil
				}
				_, kernel, e := q.Usage(t.Context(), b.ServerId)
				if e != nil || kernel != restoreTestLimit {
					t.Fatal(kernel, e)
				}
				if policy, _ := f.identity.Policy.Get(); policy <= restoreTestLimit {
					t.Fatal("policy must already be raised", policy)
				}
				return ErrCrash
			}
			// Ensure usage makes the temporary window larger than the normal
			// limit without violating restore-size <= normal limit.
			b.RestoreSize = uint64(restoreTestLimit)
			if result, err = f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit); !errors.Is(err, ErrCrash) {
				t.Fatal(result, err)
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
			configure()
			if err = recoverAndResume(t, s); err != nil {
				t.Fatal(err)
			}
			if _, limit, e := q.Usage(t.Context(), b.ServerId); e != nil || limit != restoreTestLimit {
				t.Fatal(limit, e)
			}
			// Use the actual pinned restic and sandbox for a complete backup
			// and restore. The fake dump above cannot satisfy this assertion.
			s.o.Groups = rootCgroups(t)
			s.o.Factory = func(m Mounts, g *os.File) (Runner, func(), error) {
				box := NewSandbox(m, g)
				r, e := restic.New(restic.Config{BinaryPath: pinnedRestic(t), Command: box.Command})
				return &sandboxedRunner{r, box}, box.Close, e
			}
			init := f.command(t, &daemonv1.InitRepository{Repository: f.repo})
			f.run(t, init)
			root, e := s.o.Restore.OpenRoot(t.Context(), b.ServerId, restoreTestLimit)
			if e != nil {
				t.Fatal(e)
			}
			if e = root.WriteFile(t.Context(), "world.dat", strings.NewReader("restored"), 8, 0644); e != nil {
				t.Fatal(e)
			}
			backupCommand, request := f.fixture.attempt(t)
			out, e := s.Execute(t.Context(), backupCommand, request, root)
			if e != nil || out.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
				t.Fatal(out, e)
			}
			if e = root.WriteFile(t.Context(), "world.dat", strings.NewReader("changed"), 7, 0644); e != nil {
				t.Fatal(e)
			}
			if e = root.Close(t.Context()); e != nil {
				t.Fatal(e)
			}
			c, b = f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
			c.ServerID = serverID
			b.ServerId = c.ServerID
			b.SnapshotId = out.GetBackup().GetSnapshotId()
			result, e = s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
			if e != nil || result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
				t.Fatal(result, e)
			}
			content, e := os.ReadFile(filepath.Join(f.data, "world.dat"))
			if e != nil || string(content) != "restored" {
				t.Fatal(string(content), e)
			}
		})
	}
}
