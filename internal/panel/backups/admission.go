package backups

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// AdmitStorageTx is the pre-backup bound check used by TASK-0057 after taking
// the repository lock. The gateway still enforces every upload independently.
func (s *Service) AdmitStorageTx(ctx context.Context, tx pgx.Tx, repo string) error {
	var used, targetUsed *int64
	var bound int64
	var max, min *int64
	var root *string
	var kind string
	err := tx.QueryRow(ctx, `SELECT r.used_bytes,r.bound_bytes,t.used_bytes,t.max_bytes,t.kind,t.root,t.min_free_bytes FROM backups.repositories r JOIN backups.targets t ON t.id=r.target_id WHERE r.id=$1`, repo).Scan(&used, &bound, &targetUsed, &max, &kind, &root, &min)
	if err != nil {
		return domainError(err)
	}
	if used != nil && *used >= bound || max != nil && targetUsed != nil && *targetUsed >= *max {
		return problem.New(apierrors.BackupStorageLimit, "The backup storage limit has been reached.")
	}
	if kind == "gateway_disk" {
		if root == nil {
			return unavailable()
		}
		var stat unix.Statfs_t
		if unix.Statfs(*root, &stat) != nil || stat.Bsize < 1 {
			return unavailable()
		}
		minimum := int64(0)
		if min != nil {
			minimum = *min
		} else {
			var err error
			minimum, err = filesystemBytes(stat.Blocks/20, stat.Bsize)
			if err != nil {
				return err
			}
		}
		free, err := filesystemBytes(stat.Bavail, stat.Bsize)
		if err != nil {
			return err
		}
		if free <= minimum {
			return problem.New(apierrors.BackupStorageLimit, "The backup storage reserve has been reached.")
		}
	}
	return nil
}

// RefreshBoundsTx updates existing repositories after feature/disk limit changes.
// The caller holds the server row; repository and target updates are ordered.
func (s *Service) RefreshBoundsTx(ctx context.Context, tx pgx.Tx, server string) error {
	rows, err := tx.Query(ctx, `SELECT r.id,r.target_id,(s.backup_limit::bigint+1)*s.disk_mib::bigint*1048576 FROM backups.repositories r JOIN servers.servers s ON s.id=r.server_id WHERE s.id=$1 ORDER BY r.id FOR UPDATE OF r`, server)
	if err != nil {
		return err
	}
	type change struct {
		id, target string
		bound      int64
	}
	var changes []change
	for rows.Next() {
		var c change
		if err := rows.Scan(&c.id, &c.target, &c.bound); err != nil {
			rows.Close()
			return err
		}
		changes = append(changes, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	targets := map[string]bool{}
	for _, c := range changes {
		if _, err := tx.Exec(ctx, `UPDATE backups.repositories SET bound_bytes=$2 WHERE id=$1`, c.id, c.bound); err != nil {
			return err
		}
		targets[c.target] = true
	}
	var sorted []string
	for target := range targets {
		sorted = append(sorted, target)
	}
	sort.Strings(sorted)
	for _, target := range sorted {
		if _, err := tx.Exec(ctx, `UPDATE backups.targets SET gateway_config_version=gateway_config_version+1 WHERE id=$1`, target); err != nil {
			return err
		}
		if err := s.enqueue(ctx, tx, JobArgs{Operation: "gateway_sync", TargetID: target}); err != nil {
			return err
		}
	}
	return nil
}

// AfterBackupTx queues bounded suspicious enumeration and real usage measurement
// in the result's transaction. Neither job ever settles a snapshot-only backup.
func (s *Service) AfterBackupTx(ctx context.Context, tx pgx.Tx, repo string) error {
	rows, err := tx.Query(ctx, `SELECT b.id FROM backups.backups b JOIN backups.restores r ON r.pre_backup_id=b.id WHERE b.repository_id=$1 AND r.safety_waiting AND (b.state NOT IN ('pending','running') OR b.deletion_state IS NOT NULL OR b.deleted_at IS NOT NULL) ORDER BY b.id LIMIT 1000`, repo)
	if err != nil {
		return err
	}
	var pending []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range pending {
		if err := s.settleSafetyBackupTx(ctx, tx, id); err != nil {
			return err
		}
	}
	var target string
	if err := tx.QueryRow(ctx, `SELECT target_id FROM backups.repositories WHERE id=$1`, repo).Scan(&target); err != nil {
		return domainError(err)
	}
	if err := s.enqueue(ctx, tx, JobArgs{Operation: "gateway_refusals", TargetID: target}); err != nil {
		return err
	}
	if err := s.enqueue(ctx, tx, JobArgs{Operation: "scan", RepositoryID: repo}); err != nil {
		return err
	}
	return s.enqueue(ctx, tx, JobArgs{Operation: "measure", RepositoryID: repo})
}

// RecordForgetTx preserves successful, known-ID forget evidence independently of
// throttle tombstone retention. TASK-0057 calls this only after terminal proof.
func (s *Service) RecordForgetTx(ctx context.Context, tx pgx.Tx, repo, snapshot string) error {
	if len(snapshot) != 64 || strings.Trim(snapshot, "0123456789abcdef") != "" {
		return validation("/snapshot_id")
	}
	var known bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.backups WHERE repository_id=$1 AND snapshot_id=$2)`, repo, snapshot).Scan(&known); err != nil {
		return err
	}
	if !known {
		return missing()
	}
	_, err := tx.Exec(ctx, `INSERT INTO backups.maintenance_results(repository_id,operation,checked_at,ok) VALUES($1,$2,$3,true) ON CONFLICT DO NOTHING`, repo, "forget/"+snapshot, s.Clock.Now())
	if err != nil {
		return err
	}
	return s.pruneIfDueTx(ctx, tx, repo)
}

func (s *Service) pruneIfDueTx(ctx context.Context, tx pgx.Tx, repo string) error {
	var count int64
	var oldest *time.Time
	if err := tx.QueryRow(ctx, `SELECT count(*),min(checked_at) FROM backups.maintenance_results WHERE repository_id=$1 AND operation LIKE 'forget/%' AND event_seq>coalesce((SELECT event_seq FROM backups.maintenance_results WHERE repository_id=$1 AND operation='prune' AND ok),0)`, repo).Scan(&count, &oldest); err != nil {
		return err
	}
	if count >= 10 || count > 0 && oldest != nil && !oldest.Add(24*time.Hour).After(s.Clock.Now()) {
		return s.enqueue(ctx, tx, JobArgs{Operation: "prune", RepositoryID: repo})
	}
	return nil
}

// Statfs uses uint32 block sizes on Darwin and int64 on Linux.
func filesystemBytes[B ~uint32 | ~int64](blocks uint64, blockSize B) (int64, error) {
	size := int64(blockSize)
	if blocks > math.MaxInt64 || size < 1 {
		return 0, unavailable()
	}
	count := int64(blocks)
	if count > math.MaxInt64/size {
		return 0, unavailable()
	}
	return count * size, nil
}
