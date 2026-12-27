package servers_test

import (
	"net/http"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// digestBuild lets the source build the export of the backup for its digest.
func (w *repoWorld) digestBuild() (lease string) {
	w.t.Helper()
	download, command, lease := ids.New(ids.BackupDownload), ids.New(ids.Command), ids.New(ids.RepositoryLease)
	now := w.p.Clock.Now()
	w.exec(`INSERT INTO backups.digest_builds (backup_id, created_at, next_at, attempts, download_id) VALUES ($1, $2, $2, 1, $3)`, w.backup, now, download)
	w.exec(`INSERT INTO backups.repository_leases (id, repository_id, kind, node_id, epoch, attempt_id, max_duration_seconds, command_expires_at, confirmed_deadline, state, created_at)
 VALUES ($1, $2, 'download', $3, 1, $4, 21600, $5, $6, 'started', $5)`, lease, w.repo, w.src.NodeID, download, now, now.Add(6*time.Hour))
	w.exec(`INSERT INTO backups.operation_commands (id, repository_id, server_id, node_id, epoch, operation, operation_id, attempt_id, state, lease_id, expires_at, created_at, completed_at, for_digest)
 VALUES ($1, $2, $3, $4, 1, 'download', $5, $5, 'succeeded', $6, $7, $7, $7, true)`, command, w.repo, w.srv, w.src.NodeID, download, lease, now)
	return lease
}

// Nobody asked for a digest, so it does not hold up a transfer for hours: the
// start that it refuses stops it, and the next one succeeds. A transfer that a
// user's download refuses stops nothing.
//
// Task: TASK-0637 AC-02
func TestTransferStopsTheDigestBuild(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]func(w *repoWorld) (busy bool, err error){
		"one server": func(w *repoWorld) (bool, error) {
			err := w.transfer(w.p.App.Servers)
			return problem.CodeOf(err) == apierrors.ServerBusy, err
		},
		"batch": func(w *repoWorld) (bool, error) {
			res := w.batch(true)
			if res.Status == http.StatusAccepted {
				return false, nil
			}
			return res.Status == http.StatusConflict, problem.New(apierrors.Internal, string(res.Body))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newRepoWorld(t)
			drops := func() int { return w.n(`SELECT count(*) FROM backups.export_drops`) }
			lease := w.digestBuild()
			other := ids.New(ids.RepositoryLease)
			w.exec(`INSERT INTO backups.repository_leases (id, repository_id, kind, node_id, epoch, attempt_id, max_duration_seconds, command_expires_at, state, created_at)
 SELECT $2, repository_id, kind, node_id, epoch, $2, max_duration_seconds, command_expires_at, state, created_at FROM backups.repository_leases WHERE id=$1`, lease, other)
			if busy, err := start(w); !busy || drops() != 0 {
				t.Fatalf("beside a download: %v, %d commands", err, drops())
			}
			w.exec(`UPDATE backups.repository_leases SET ended_at=now() WHERE id=$1`, other)
			if busy, err := start(w); !busy || drops() != 1 {
				t.Fatalf("beside a build: %v, %d commands", err, drops())
			}
			w.exec(`UPDATE backups.repository_leases SET ended_at=now() WHERE id=$1`, lease)
			if _, err := start(w); err != nil {
				t.Fatalf("after the build: %v", err)
			}
		})
	}
}

// The work of an admin and of a user stops a build in a node-local repository,
// routine maintenance waits for it.
//
// Task: TASK-0637 AC-02
func TestWhatStopsADigestBuildOnTheNode(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	w.digestBuild()
	for name, want := range map[string]int{"suspicious": 1, "forget": 1, "recovery": 1, "prune": 0, "measure": 0, "sample": 0, "scan": 0} {
		w.exec(`DELETE FROM backups.export_drops`)
		if err := w.p.App.Backups.Work(t.Context(), w.jobs[name]); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
			t.Errorf("%s: %v", name, err)
		}
		if n := w.n(`SELECT count(*) FROM backups.export_drops`); n != want {
			t.Errorf("%s: %d commands, want %d", name, n, want)
		}
	}
}
