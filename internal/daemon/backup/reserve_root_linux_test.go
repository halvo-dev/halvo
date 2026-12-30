//go:build linux && halvo_root && halvo_restic

package backup

import (
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/testfs"
)

// restic itself writes to a real disk while the server is larger than it was
// when it was measured. The file systems count what is not on the disk yet in
// their own way, so both of them run.
// Task: TASK-0770 AC-01, AC-02
// Rule: S-06
func TestRootBackupEndsInFrontOfTheReserve(t *testing.T) {
	const (
		reserve = 128 << 20
		room    = 48 << 20  // free above the reserve
		grown   = 160 << 20 // fits on the disk, but not above the reserve
		perSec  = 16 << 20  // what restic may write, and as much at once
	)
	for _, kind := range []string{testfs.Ext4, testfs.XFS} {
		t.Run(kind, func(t *testing.T) {
			mount := testfs.Filesystem(t, kind, 512<<20)
			free := func() int64 {
				t.Helper()
				var st unix.Statfs_t
				if err := unix.Statfs(mount, &st); err != nil {
					t.Fatal(err)
				}
				return int64(st.Bavail) * st.Bsize //nolint:gosec // 512 MiB
			}
			root := backupRoot(t)
			write := func(name string, bytes int64) {
				t.Helper()
				if err := root.WriteFile(t.Context(), name, io.LimitReader(rand.NewChaCha8([32]byte{name[0]}), bytes), bytes, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var grow bool
			var left int64
			f := newFixture(t)
			dir := filepath.Join(mount, "backups")
			s, err := newRootService(t.Context(), t, Options{Store: f.db, BackupsDir: dir, ResticPath: pinnedRestic(t), Reserve: reserve, Hook: func(point string) error {
				switch {
				case point == "before:backup" && grow:
					write("grown.dat", grown)
				case point == "before:remove-written" && left == 0:
					left = free()
				}
				return nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			f.s = s
			if row := f.run(t, f.command(t, &daemonv1.InitRepository{Repository: f.repo})); row.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
				t.Fatal(row.Result())
			}
			write("world.dat", 1<<20)
			if code := f.backupOf(t, root, 0); code != "" {
				t.Fatal(code)
			}
			files := (&diskRunner{repo: filepath.Join(dir, f.repo.RepositoryId)}).files
			before := files(t)

			filler, err := os.CreateTemp(mount, "filler-")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = filler.Close() }()
			if err = unix.Fallocate(int(filler.Fd()), 0, 0, free()-reserve-room); err != nil {
				t.Fatal(err)
			}
			grow = true
			if code := f.backupOf(t, root, perSec>>10); code != "disk_reserve_exceeded" {
				t.Fatalf("code %q", code)
			}
			t.Logf("%.1f MiB of the reserve were in use when the backup had ended", float64(reserve-left)/(1<<20))
			if left >= reserve || left < reserve-4*perSec {
				t.Fatalf("%d bytes free when it had ended, the reserve is %d", left, reserve)
			}
			if after := files(t); !maps.Equal(before, after) {
				t.Fatalf("before %v\nafter %v", before, after)
			}
			check := func(snapshots int) {
				t.Helper()
				path := filepath.Join(dir, f.repo.RepositoryId)
				if n := len(resticTrees(t, path, f.repo.Password)); n != snapshots {
					t.Fatalf("%d snapshots, want %d", n, snapshots)
				}
				cmd := exec.CommandContext(t.Context(), "restic", "--no-cache", "check", "--read-data") // the PATH of resticTrees
				cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+path, "RESTIC_PASSWORD="+f.repo.Password)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
			}
			check(1)

			// There is room again.
			grow = false
			if err = filler.Truncate(0); err != nil {
				t.Fatal(err)
			}
			waitForSpace(t, mount, (reserve+grown+room)/4096)
			if code := f.backupOf(t, root, 0); code != "" {
				t.Fatalf("the next backup: %s", code)
			}
			check(2)
		})
	}
}
