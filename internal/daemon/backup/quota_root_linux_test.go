//go:build linux && halvo_root && halvo_restic

package backup

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/testfs"
)

// AC: SPEC-0006 AC-49
func TestRootRepositoryProjectStopsResticAtBound(t *testing.T) {
	for _, kind := range []string{testfs.XFS, testfs.Ext4} {
		t.Run(kind, func(t *testing.T) {
			mount := testfs.Filesystem(t, kind, 0)
			if err := unix.Chmod(mount, 0700); err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(t.Context(), t.TempDir(), 1)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			q, _, err := quota.Detect(t.Context(), quota.Config{ServersDir: mount, FirstID: 2000000, LastID: 2001000, Store: ProjectStore{db}, BackupRepositories: true, MinFreeBytes: 1})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = q.Close() }()
			if q.Mode() == quota.ModeMeasured {
				t.Fatal("quota test filesystem did not enforce projects")
			}
			if err = db.SetNodeSettings(t.Context(), &daemonv1.NodeSettings{BackupLocalMaxBytes: 8 << 20}); err != nil {
				t.Fatal(err)
			}
			s, err := newRootService(t.Context(), t, Options{Store: db, BackupsDir: mount, ResticPath: pinnedRestic(t), Quota: q})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			fake := newFixture(t)
			c, b := fake.attempt(t)
			init := fake.command(t, &daemonv1.InitRepository{Repository: b.Repository})
			if _, err = s.Submit(t.Context(), init); err != nil {
				t.Fatal(err)
			}
			s.wg.Wait()
			initialized, err := db.Command(t.Context(), init.CommandId)
			if err != nil || initialized.Result().GetManagement().GetServerKeyId() == "" {
				t.Fatal("management init failed", initialized, err)
			}
			c.Backup.Deadline = time.Now().Add(30 * time.Second)
			c.ExecutionDeadline = c.Backup.Deadline
			if _, _, err = db.Accept(t.Context(), c, c.ReceivedAt.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			root := backupRoot(t)
			// Incompressible deterministic data exceeds the repository budget.
			var data strings.Builder
			state := sha256.Sum256([]byte("project-bound"))
			for data.Len() < 24<<20 {
				state = sha256.Sum256(state[:])
				data.Write(state[:])
			}
			if err = root.WriteFile(t.Context(), "world.dat", strings.NewReader(data.String()), int64(data.Len()), 0600); err != nil {
				t.Fatal(err)
			}
			out, err := s.Execute(t.Context(), c, b, root)
			if err != nil || out.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED {
				t.Fatal(out, err)
			}
			used, limit, err := q.Usage(t.Context(), b.Repository.RepositoryId)
			if err != nil || used > limit || limit > 8<<20 {
				t.Fatal(used, limit, err)
			}
			u, err := s.Measure(t.Context())
			if err != nil || !u.QuotaEnforced {
				t.Fatal(u, err)
			}
			if c.Backup.ExitCode == nil || c.Backup.ExitStatus == nil || out.GetBackup().GetReceipt() == nil {
				t.Fatal("failed restic exit status missing")
			}
			// Only this test's empty repository is released after its contents
			// were explicitly deleted; the loop filesystem is then unmounted.
			cleanupCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for {
				err = s.deleteRepository(cleanupCtx, b.Repository.RepositoryId)
				if err == nil {
					break
				}
				if !errors.Is(err, quota.ErrReleasePending) {
					t.Fatal(err)
				}
				select {
				case <-cleanupCtx.Done():
					t.Fatal(err)
				case <-tick.C:
				}
			}
			if _, err = os.Stat(filepath.Join(mount, b.Repository.RepositoryId)); !os.IsNotExist(err) {
				t.Fatal(err)
			}
		})
	}
}
