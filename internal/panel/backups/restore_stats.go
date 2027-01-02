package backups

import (
	"context"
	"errors"
	"math"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/restic"
)

type restoreStatsRunner interface {
	RestoreSize(context.Context, Repo, string) (int64, error)
}

func restoreDuration(size int64) time.Duration {
	return min(48*time.Hour, max(time.Hour, time.Duration(size/(20<<20))*3*time.Second))
}

// prepareRestoreSize runs outside the admission transaction under a shared
// repository lease, before the restore receives its own explicit lease.
func (s *Service) prepareRestoreSize(ctx context.Context, c operationCommand) error {
	var size *int64
	var snapshot string
	if err := s.Pool.QueryRow(ctx, `SELECT r.restore_size_bytes,b.snapshot_id FROM backups.restores r JOIN backups.backups b ON b.id=r.backup_id WHERE r.id=$1`, c.op).Scan(&size, &snapshot); err != nil {
		return err
	}
	if size != nil {
		return nil
	}
	r, err := s.Repository(ctx, nil, c.repo)
	if err != nil {
		return err
	}
	t, err := s.Target(ctx, nil, r.TargetID)
	if err != nil {
		return err
	}
	var measured int64
	if t.View.Kind == "node_local" {
		access, err := s.nodeAccess(ctx, r)
		if err != nil {
			return err
		}
		res, err := s.nodeEffect(ctx, r, restoreSizeEffect+c.op, "stats", func(cmd *daemonv1.Command) error {
			cmd.Action = &daemonv1.Command_RepositoryStats{RepositoryStats: &daemonv1.RepositoryStats{Repository: access, SnapshotId: snapshot, Mode: daemonv1.StatsMode_STATS_MODE_RESTORE_SIZE}}
			return nil
		})
		var putOff *putOffError
		if errors.As(err, &putOff) {
			return busy() // a user waits for the restore, not for the transfer
		}
		if err != nil {
			return err
		}
		n := res.GetManagement().GetRestoreSizeBytes()
		if n > math.MaxInt64 {
			return unavailable()
		}
		measured = int64(n)
	} else {
		runner, ok := s.Runner.(restoreStatsRunner)
		if !ok {
			return unavailable()
		}
		repo, err := s.FullAccess(ctx, r)
		if err != nil {
			return err
		}
		defer repo.Close()
		lease, err := s.beginRead(ctx, r, "stats")
		if err != nil {
			return err
		}
		run, cancel := context.WithTimeout(ctx, ExclusiveDuration("stats"))
		measured, err = runner.RestoreSize(run, repo, snapshot)
		cancel()
		finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		_, endErr := s.Pool.Exec(finish, `UPDATE backups.repository_leases SET state='ended',ended_at=$2 WHERE id=$1`, lease, s.Clock.Now())
		if err != nil {
			return err
		}
		if endErr != nil {
			return endErr
		}
	}
	if measured < 0 {
		return unavailable()
	}
	_, err = s.Pool.Exec(ctx, `UPDATE backups.restores SET restore_size_bytes=$2 WHERE id=$1 AND restore_size_bytes IS NULL`, c.op, measured)
	return err
}

// RestoreSize measures the actual snapshot restore size through the verified
// shared restic wrapper; compressed/deduplicated byte counts are not used.
func (r SharedRunner) RestoreSize(ctx context.Context, p Repo, snapshot string) (size int64, err error) {
	err = r.call(func(s *restic.Runner) error {
		stats, err := s.Stats(ctx, sharedRepo(p), snapshot, restic.StatsRestoreSize)
		if err != nil {
			return err
		}
		if stats.TotalBytes > math.MaxInt64 {
			return unavailable()
		}
		size = int64(stats.TotalBytes)
		return nil
	})
	return
}
