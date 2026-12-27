package backups

import (
	"context"

	"github.com/halvo/halvo/internal/shared/restic"
)

// reasonSnapshotDamaged is the log code of a repository that frees no space
// because restic cannot read a snapshot that it lists: prune fails until it is
// removed (TASK-0663).
const reasonSnapshotDamaged = "snapshot_damaged"

func snapshotPath(snapshot string) string { return "snapshots/" + snapshot }

// forgetSnapshot deletes one snapshot from a gateway repository. restic forget
// skips a snapshot that it cannot read and succeeds; then the damaged file goes
// here (restic.RemoveDamaged). The caller holds the exclusive lease of the
// repository from the forget to the end, so no other command runs in between.
func (s *Service) forgetSnapshot(ctx context.Context, t Target, r Repository, repo Repo, snapshot string) error {
	if !snapshotID(snapshot) {
		return unavailable()
	}
	if err := s.Runner.Forget(ctx, repo, []string{snapshot}); err != nil {
		return err
	}
	if left, err := s.listed(ctx, repo, snapshot); err != nil || !left {
		return err
	}
	if s.Backend == nil {
		return unavailable()
	}
	if err := restic.RemoveDamaged(snapshot,
		func() (string, error) { return s.Backend.SnapshotDigest(ctx, t, r, snapshot) },
		func() error { return s.Backend.DeletePath(ctx, t, r, snapshotPath(snapshot)) }); err != nil {
		return err
	}
	// A storage may accept the removal and keep the object all the same.
	if left, err := s.listed(ctx, repo, snapshot); err != nil {
		return err
	} else if left {
		return unavailable()
	}
	s.Logger.WarnContext(ctx, "Removed a damaged backup snapshot", "repository_id", r.ID, "snapshot_id", snapshot)
	return nil
}

func (s *Service) listed(ctx context.Context, repo Repo, snapshot string) (found bool, err error) {
	err = s.Runner.ListSnapshotIDs(ctx, repo, func(id string) error {
		found = found || id == snapshot
		return nil
	})
	return found, err
}

// logDamaged names the snapshots, and the backups they belong to, so that an
// admin can delete them.
func (s *Service) logDamaged(ctx context.Context, repository string, damaged []string) {
	if len(damaged) == 0 {
		return
	}
	var owners []string
	if err := s.Pool.QueryRow(ctx, `SELECT coalesce(array_agg(id ORDER BY id),'{}') FROM backups.backups WHERE repository_id=$1 AND snapshot_id=ANY($2) AND deleted_at IS NULL`, repository, damaged).Scan(&owners); err != nil {
		owners = nil
	}
	s.Logger.ErrorContext(ctx, "Backup repository frees no space: a snapshot is damaged", "repository_id", repository, "code", reasonSnapshotDamaged, "snapshot_ids", damaged, "backup_ids", owners)
}
