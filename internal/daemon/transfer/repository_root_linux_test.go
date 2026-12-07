//go:build linux && halvo_root && halvo_restic

package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/binaries/binariestest"
)

// The restic sandbox re-executes the running binary (halvod restic-sandbox);
// in this test binary the hook stands in for halvod's main.
func init() {
	if len(os.Args) > 1 && os.Args[1] == "restic-sandbox" {
		if err := backup.RunSandbox(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(91)
		}
		os.Exit(0)
	}
}

// pinnedRestic is the verified restic of `go run ./tools/binaries fetch`.
func pinnedRestic(t *testing.T) string {
	t.Helper()
	return binariestest.Pinned(t, "restic", filepath.Join("..", "..", "..", ".cache", "binaries", "restic"))
}

// restic runs the pinned restic on a host repository (fixture setup and
// the independent check of the result; the daemon runs it sandboxed).
func runRestic(t *testing.T, bin, repo, password string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, append([]string{"--no-cache", "--repo", repo}, args...)...) // #nosec G204 -- root test only, pinned binary, test-owned paths.
	cmd.Env = append(os.Environ(), "RESTIC_PASSWORD="+password)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("restic %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// treeDigest maps every regular file below dir to its SHA-256.
func treeDigest(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	must(t, filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p) //nolint:gosec // test temp dir
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		rel, _ := filepath.Rel(dir, p)
		out[rel] = hex.EncodeToString(sum[:])
		return nil
	}))
	return out
}

// SPEC-0011 D26, D47 as root: a transfer that takes a node-local restic
// repository with one snapshot goes from the source's --backups-dir through
// the real fs staging in the target's <backups-dir>/.halvo-transfer/<id>
// into the quota-provisioned repository directory (the backup quota
// manager's self bind mount, with and without project quotas), passes the
// sandboxed restic check, reports verified and commits; the received
// repository is the source's, byte for byte, and restic reads its snapshot.
// A reverted transfer removes it again.
func TestRootTransferNodeLocalRepository(t *testing.T) {
	bin := pinnedRestic(t)
	for _, kind := range []string{testfs.XFS, testfs.Ext4NoProject} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			f := newFixture(t)
			f.tree(t)
			// The source: a restic repository with one snapshot in its
			// backups directory.
			srcBackups := filepath.Join(f.src.dir, "backups")
			must(t, os.MkdirAll(srcBackups, 0700))
			src, err := newBackupService(ctx, t, backup.Options{Store: f.src.db, BackupsDir: srcBackups, ResticPath: bin, Ledger: f.src.ledger, Owner: owner()})
			must(t, err)
			t.Cleanup(src.Close)
			f.src.repos = backupRepositories{b: src, manifest: f.src.db.Manifest()}
			f.src.restart()
			repo := filepath.Join(srcBackups, f.repoID)
			runRestic(t, bin, repo, "repo-key", "init")
			snapData := t.TempDir()
			state := sha256.Sum256([]byte("transfer-repository"))
			var data bytes.Buffer
			for data.Len() < 3<<20 {
				state = sha256.Sum256(state[:])
				data.Write(state[:])
			}
			must(t, os.WriteFile(filepath.Join(snapData, "world.dat"), data.Bytes(), 0600))
			runRestic(t, bin, repo, "repo-key", "backup", "--host", "halvo", snapData)
			want := treeDigest(t, repo)
			var size int64
			for rel := range want {
				st, err := os.Stat(filepath.Join(repo, rel))
				must(t, err)
				size += st.Size()
			}
			// The target: its backups directory on its own filesystem, with
			// the backup quota manager.
			mount := testfs.Filesystem(t, kind, 0)
			must(t, unix.Chmod(mount, 0700))
			q, _, err := quota.Detect(ctx, quota.Config{ServersDir: mount, FirstID: 2000000, LastID: 2001000, Store: backup.ProjectStore{DB: f.dst.db}, BackupRepositories: true, MinFreeBytes: 1})
			must(t, err)
			t.Cleanup(func() { _ = q.Close() })
			if (q.Mode() == quota.ModeMeasured) != (kind == testfs.Ext4NoProject) {
				t.Fatalf("%s: quota mode %v", kind, q.Mode())
			}
			dst, err := newBackupService(ctx, t, backup.Options{Store: f.dst.db, BackupsDir: mount, ResticPath: bin, Ledger: f.dst.ledger, Reserve: 1, Quota: q, Owner: owner()})
			must(t, err)
			t.Cleanup(dst.Close)
			f.dst.repos = backupRepositories{b: dst, manifest: f.dst.db.Manifest()}
			f.dst.restart()

			p := f.prepare(1, 600000, true)
			p.ExpectedRepositoryBytes = uint64(size)
			wait, err := f.claim(t, p)
			must(t, err)
			out, err := f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, true), f.limit)
			must(t, err)
			got := <-wait
			must(t, got.err)
			if out.GetRepositoryBytes() != uint64(size) || got.outcome.GetPhaseReached() != daemonv1.TransferPhase_TRANSFER_PHASE_VERIFIED {
				t.Fatalf("source %+v, target %+v", out, got.outcome)
			}
			if f.dst.held() != 0 {
				t.Fatalf("%d bytes of data funding still held", f.dst.held())
			}
			// The staging area is empty; the repository is the source's.
			if entries, err := os.ReadDir(filepath.Join(mount, ".halvo-transfer", f.repoID)); err != nil || len(entries) != 0 {
				t.Fatalf("staging left: %v %v", entries, err)
			}
			received := filepath.Join(mount, f.repoID)
			gotTree := treeDigest(t, received)
			if len(gotTree) != len(want) {
				t.Fatalf("received %d files, want %d", len(gotTree), len(want))
			}
			for k, v := range want {
				if gotTree[k] != v {
					t.Fatalf("%s differs", k)
				}
			}
			_, _, err = f.dst.svc.Commit(ctx, commitOf(f, 1))
			must(t, err)
			runRestic(t, bin, received, "repo-key", "check", "--read-data")
			if snaps := runRestic(t, bin, received, "repo-key", "snapshots", "--json"); strings.Count(snaps, `"short_id"`) != 1 {
				t.Fatalf("snapshots: %s", snaps)
			}
			// D37: a reverted transfer removes the repository it brought.
			must(t, f.dst.svc.Registered(ctx, f.serverID, f.transferID))
			must(t, f.dst.svc.MarkReverted(ctx, f.serverID, f.transferID))
			must(t, f.dst.svc.DeleteServer(ctx, f.serverID))
			if exists, err := dst.TransferRepositoryExists(f.repoID); err != nil || exists {
				t.Fatal("reverted repository kept", err)
			}
		})
	}
}
