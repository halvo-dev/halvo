//go:build linux && halvo_root

package transfer

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
)

// gatewayDump is a restic runner whose only call is the restore's dump of a
// gateway snapshot taken on the source node; the gateway I/O is not under
// test, the target's published data directory is.
type gatewayDump struct {
	tar  []byte
	repo restic.Repo
}

var errUnused = errors.New("unused runner call")

func (*gatewayDump) Init(context.Context, restic.Repo) error { return errUnused }
func (*gatewayDump) KeyList(context.Context, restic.Repo) ([]restic.Key, error) {
	return nil, errUnused
}
func (*gatewayDump) KeyAdd(context.Context, restic.Repo, secret.Secret, string) (string, error) {
	return "", errUnused
}
func (*gatewayDump) KeyRemove(context.Context, restic.Repo, string) error { return errUnused }
func (*gatewayDump) Backup(context.Context, restic.Repo, restic.BackupOptions, func(restic.Progress)) (restic.Summary, error) {
	return restic.Summary{}, errUnused
}
func (*gatewayDump) Stats(context.Context, restic.Repo, string, restic.StatsMode) (restic.Stats, error) {
	return restic.Stats{}, errUnused
}
func (*gatewayDump) Forget(context.Context, restic.Repo, []string) error { return errUnused }
func (*gatewayDump) Prune(context.Context, restic.Repo) error            { return errUnused }
func (*gatewayDump) Unlock(context.Context, restic.Repo) error           { return errUnused }
func (*gatewayDump) EnumerateUnknown(context.Context, restic.Repo, map[string]bool, string, int) (restic.SnapshotPage, error) {
	return restic.SnapshotPage{}, errUnused
}
func (*gatewayDump) Undescribed(context.Context, restic.Repo, string) (bool, error) {
	return false, errUnused
}
func (*gatewayDump) VerifySample(context.Context, restic.Repo, string, restic.SampleSelection) (restic.SampleReport, error) {
	return restic.SampleReport{}, errUnused
}
func (d *gatewayDump) Dump(_ context.Context, repo restic.Repo, _, path string, w io.Writer) error {
	if path != "/data" {
		return errors.New("unexpected dump path")
	}
	d.repo = repo
	_, err := w.Write(d.tar)
	return err
}

type fileGroups struct{ dir string }

func (g fileGroups) Open(context.Context, string) (*os.File, error) { return os.Open(g.dir) }
func (fileGroups) Fence(context.Context, string) error              { return nil }
func (fileGroups) Leftovers(context.Context) ([]string, error)      { return nil, nil }

func gatewaySnapshot(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	must(t, w.WriteHeader(&tar.Header{Name: "data/", Typeflag: tar.TypeDir, Mode: 0755}))
	must(t, w.WriteHeader(&tar.Header{Name: "data/server.properties", Size: int64(len("motd=backup\n")), Mode: 0600}))
	_, err := w.Write([]byte("motd=backup\n"))
	must(t, err)
	must(t, w.Close())
	return b.Bytes()
}

// A gateway backup taken on the source node restores in replace mode on the
// target after the server's transfer (TASK-0110 two-node E2E). The transfer
// publication must not leave a publication marker in the target root: the
// restore's verification refuses any foreign one (restore_verification_failed).
func TestRootRestoreGatewayBackupAfterTransfer(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	ctx := context.Background()
	f := newFixture(t)
	f.tree(t)
	wait, err := f.claim(t, f.prepare(1, 600000, false))
	must(t, err)
	_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, false), f.limit)
	must(t, err)
	must(t, (<-wait).err)
	_, _, err = f.dst.svc.Commit(ctx, commitOf(f, 1))
	must(t, err)
	must(t, f.dst.svc.Registered(ctx, f.serverID, f.transferID))

	dump := &gatewayDump{tar: gatewaySnapshot(t)}
	svc, err := backup.New(ctx, backup.Options{Store: f.dst.db, BackupsDir: filepath.Join(f.dst.dir, "backups"), Ledger: f.dst.ledger, Groups: fileGroups{t.TempDir()}, Owner: owner(),
		Factory: func(m backup.Mounts, _ *os.File) (backup.Runner, func(), error) {
			if m.Data != nil || m.Meta != nil || m.Repository != nil {
				t.Error("gateway restore runner received a host mount")
			}
			return dump, func() {}, nil
		}})
	must(t, err)
	t.Cleanup(svc.Close)
	identity := datadir.Identity{Policy: fs.NewQuotaPolicy(f.limit, false), Gate: f.dst.gate(f.serverID)}
	svc.ConfigureRestore(backup.RestoreOptions{Lock: new(sync.Mutex), AccountPath: func(string) string { return f.dst.dir },
		Identity: func(string, int64) datadir.Identity { return identity }, TrackLimit: func(string, int64) {},
		SetLimit: func(context.Context, string, int64) error { return nil },
		OpenRoot: func(ctx context.Context, id string, _ int64) (*fs.Root, error) {
			return fs.New(ctx, f.dst.dataDir(id), fs.Config{RootID: id, RecoveryDir: filepath.Join(f.dst.dir, id, "recovery"), TempManifest: f.dst.db.Manifest(), Ledger: f.dst.ledger,
				Policy: identity.Policy, Gate: identity.Gate, HostReserveBytes: 1, Options: fs.Options{MinFreeBytes: 1, Owner: owner()}})
		}})

	repoID := ids.New(ids.BackupRepository)
	b := &daemonv1.RestoreBackup{RestoreId: ids.New(ids.Restore), ServerId: f.serverID, BackupId: ids.New(ids.Backup), SnapshotId: strings.Repeat("c", 64), Mode: daemonv1.RestoreMode_RESTORE_MODE_REPLACE, RestoreSize: 4096,
		Repository: &daemonv1.RepositoryAccess{RepositoryId: repoID, Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_GATEWAY, Url: "https://10.20.30.40:8000/" + repoID + "/", User: repoID, Credential: "rotated-target-credential", Password: "public-test-password"},
		Lease:      &daemonv1.RepositoryLease{LeaseId: ids.New(ids.RepositoryLease), DurationSeconds: 3600}}
	now := time.Now()
	c := &store.Command{ID: ids.New(ids.Command), ServerID: f.serverID, Action: "restore", ReceivedAt: now, ExecutionDeadline: now.Add(time.Hour),
		Backup: &store.BackupAttempt{ID: b.RestoreId, RepositoryID: repoID, LeaseID: b.Lease.LeaseId, Epoch: 1, Deadline: now.Add(time.Hour)}}
	c, _, err = f.dst.db.Accept(ctx, c, now.Add(time.Minute))
	must(t, err)
	result, err := svc.ExecuteRestore(ctx, c, b, f.limit)
	if err != nil || result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatalf("restore after transfer: %v %v", result, err)
	}
	if dump.repo.Location != "rest:"+b.Repository.Url || dump.repo.Pass.Reveal() != "rotated-target-credential" {
		t.Fatal("restore did not read the gateway repository with the target credential")
	}
	live := f.dst.dataDir(f.serverID)
	liveRoot, err := os.OpenRoot(live)
	must(t, err)
	defer func() { _ = liveRoot.Close() }()
	content, err := liveRoot.ReadFile("server.properties")
	must(t, err)
	if string(content) != "motd=backup\n" {
		t.Fatalf("restored content %q", content)
	}
	if _, err = liveRoot.Lstat("world"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("replace restore kept a transferred entry", err)
	}
}
