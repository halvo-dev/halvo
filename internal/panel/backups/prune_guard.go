package backups

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
)

// Integrity refusal reasons (backups.repositories.integrity_refusal, T-K01).
const (
	// A succeeded, undeleted backup's snapshot is absent from the repository.
	IntegritySnapshotMissing = "snapshot_missing"
	// restic cannot read a snapshot that it lists: prune fails until the
	// snapshot is deleted (TASK-0663).
	IntegritySnapshotDamaged = "snapshot_damaged"
	// restic check (index, packs and snapshot trees) found errors.
	IntegrityCheckFailed = "check_failed"
	// The index lists a blob more than once and reading every pack failed.
	IntegrityReadDataFailed = "read_data_failed"
)

// errPruneRefused marks a settled refusal: the repository is flagged and the
// admin health check alerts. Retrying immediately cannot change the outcome.
var errPruneRefused = errors.New("backups: prune refused by the integrity guard")

// WriteFreezer refuses a repository's node uploads at the gateway proxy. The
// production GatewayFiles implements it; a gateway without it cannot be pruned.
type WriteFreezer interface {
	FreezeWrites(ctx context.Context, t Target, repository string, until time.Time) error
	ThawWrites(t Target, repository string) error
}

// freezeDrain bounds the wait for uploads admitted before the freeze. No node
// backup holds a lease during an exclusive operation, so only a node that
// ignores leases keeps an upload open this long; prune is then retried.
const freezeDrain = 10 * time.Minute

// guardedPrune is the only way the panel prunes a gateway repository (T-K01).
//
// The node holds the repository password and may POST index and data objects.
// A forged index can list a known blob a second time, in a pack of matching
// size whose bytes are not that blob; restic prune keeps either copy of a
// duplicate and deletes the pack of the other, and restic check without
// --read-data reports no error. So node uploads are frozen first, then the
// repository is verified against the panel's records and by restic check, and
// any duplicate blob requires every pack to be read before prune may run.
func (s *Service) guardedPrune(ctx context.Context, t Target, r Repository, repo Repo) (err error) {
	freezer, ok := s.Gateway.(WriteFreezer)
	if !ok {
		return unavailable()
	}
	// The marker's expiry is the operation's own wall-clock deadline.
	until, ok := ctx.Deadline()
	if !ok {
		until = time.Now().Add(ExclusiveDuration("prune"))
	}
	defer func() {
		if thawErr := freezer.ThawWrites(t, r.ID); thawErr != nil && err == nil {
			err = unavailable()
		}
	}()
	drain, cancel := context.WithTimeout(ctx, freezeDrain)
	err = freezer.FreezeWrites(drain, t, r.ID, until)
	cancel()
	if err != nil {
		return err
	}
	if err := s.verifyBeforePrune(ctx, r, repo); err != nil {
		return err
	}
	return s.Runner.Prune(ctx, repo)
}

func (s *Service) verifyBeforePrune(ctx context.Context, r Repository, repo Repo) error {
	// Snapshots the panel recorded as restorable and never asked to forget.
	rows, err := s.Pool.Query(ctx, `SELECT snapshot_id FROM backups.backups WHERE repository_id=$1 AND state='succeeded' AND snapshot_id IS NOT NULL AND deleted_at IS NULL AND deletion_state IS NULL`, r.ID)
	if err != nil {
		return err
	}
	expected := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		expected[id] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if err := s.Runner.ListSnapshotIDs(ctx, repo, func(id string) error {
		delete(expected, id)
		return nil
	}); err != nil {
		return err
	}
	if len(expected) > 0 {
		return s.refusePrune(ctx, r, IntegritySnapshotMissing)
	}
	if err := s.Runner.Check(ctx, repo, restic.CheckStructure); err != nil {
		reason := IntegrityCheckFailed
		// The refusal stands without it, so a failure here only costs the reason.
		if damaged, readErr := s.Runner.DamagedSnapshots(ctx, repo); readErr == nil && len(damaged) > 0 {
			reason = IntegritySnapshotDamaged
			s.logDamaged(ctx, r.ID, damaged)
		}
		return s.checkRefusal(ctx, r, reason, err)
	}
	duplicate, err := s.Runner.DuplicateBlobs(ctx, repo)
	if err != nil {
		return err
	}
	if duplicate {
		// Legitimate duplicates exist too (an interrupted prune, parallel
		// writers). When every copy decrypts to its ID, any choice is safe.
		if err := s.Runner.Check(ctx, repo, restic.CheckAllData); err != nil {
			return s.checkRefusal(ctx, r, IntegrityReadDataFailed, err)
		}
	}
	return clearRefusal(ctx, s.Pool, r.ID)
}

func clearRefusal(ctx context.Context, q db.DBTX, repository string) error {
	_, err := q.Exec(ctx, `UPDATE backups.repositories SET integrity_refused_at=NULL,integrity_refusal=NULL WHERE id=$1 AND integrity_refused_at IS NOT NULL`, repository)
	return err
}

// flagRefusal keeps the time of the first refusal in a row.
func (s *Service) flagRefusal(ctx context.Context, q db.DBTX, repository, reason string) error {
	_, err := q.Exec(ctx, `UPDATE backups.repositories SET integrity_refused_at=coalesce(integrity_refused_at,$2),integrity_refusal=$3 WHERE id=$1`, repository, s.Clock.Now(), reason)
	return err
}

// checkRefusal flags the repository only when restic itself reported errors
// (exit 1). An unreachable target, a timeout or a restic lock is not evidence
// of tampering and only fails this attempt.
func (s *Service) checkRefusal(ctx context.Context, r Repository, reason string, err error) error {
	var failure *restic.Error
	if !errors.As(err, &failure) || failure.Code != apierrors.BackupFailed {
		return err
	}
	return s.refusePrune(ctx, r, reason)
}

func (s *Service) refusePrune(ctx context.Context, r Repository, reason string) error {
	if err := s.flagRefusal(ctx, s.Pool, r.ID, reason); err != nil {
		return err
	}
	s.Logger.ErrorContext(ctx, "Backup repository failed its integrity check; prune refused", "repository_id", r.ID, "code", reason)
	return errors.Join(errPruneRefused, problem.New(apierrors.BackupRepositoryBusy, "The repository failed its integrity check; prune was refused."))
}

// FreezeWrites publishes the proxy's freeze marker, then waits until no upload
// admitted earlier is in flight (T-K01; see gatewayproxy.FreezeDirectory).
func (g *GatewayFiles) FreezeWrites(ctx context.Context, t Target, repository string, until time.Time) error {
	if !filepath.IsAbs(g.Directory) || !filepath.IsAbs(g.StateDirectory) || !ids.Valid(ids.BackupTarget, t.View.Id) || !ids.Valid(ids.BackupRepository, repository) {
		return unavailable()
	}
	if err := gatewayproxy.WriteFreeze(filepath.Join(g.Directory, t.View.Id), repository, until); err != nil {
		return unavailable()
	}
	state := filepath.Join(g.StateDirectory, t.View.Id+".json")
	for {
		n, err := gatewayproxy.InFlight(state, repository)
		if err != nil {
			return unavailable()
		}
		if n == 0 {
			return nil
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return busy()
		case <-timer.C:
		}
	}
}

// ThawWrites removes the marker; the marker's own expiry covers a crash.
func (g *GatewayFiles) ThawWrites(t Target, repository string) error {
	if !filepath.IsAbs(g.Directory) || !ids.Valid(ids.BackupTarget, t.View.Id) {
		return unavailable()
	}
	if err := gatewayproxy.RemoveFreeze(filepath.Join(g.Directory, t.View.Id), repository); err != nil {
		return unavailable()
	}
	return nil
}
