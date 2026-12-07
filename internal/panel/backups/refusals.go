package backups

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// RefusalReader reads only bounded local gateway state, without network I/O.
type RefusalReader interface {
	Refusals(context.Context, Target) (gatewayproxy.RefusalJournal, error)
}

// ClassifyGatewayFailure correlates a generic failed receipt with exact local
// 507 evidence. Other repositories and refusals outside the attempt never match.
func ClassifyGatewayFailure(events []gatewayproxy.Refusal, repository string, started, finished time.Time, fallback apierrors.Code) apierrors.Code {
	for _, event := range events {
		if event.RepositoryID == repository && !event.At.Before(started) && !event.At.After(finished) {
			return apierrors.BackupStorageLimit
		}
	}
	return fallback
}

func (s *Service) readRefusals(ctx context.Context, t Target) (gatewayproxy.RefusalJournal, error) {
	reader, ok := s.Gateway.(RefusalReader)
	if !ok {
		return gatewayproxy.RefusalJournal{}, nil
	}
	journal, err := reader.Refusals(ctx, t)
	if err != nil {
		return gatewayproxy.RefusalJournal{}, unavailable()
	}
	return journal, nil
}

func insertRefusal(ctx context.Context, tx pgx.Tx, target, journal string, event gatewayproxy.Refusal) error {
	_, err := tx.Exec(ctx, `INSERT INTO backups.gateway_refusals(target_id,journal_id,sequence,repository_id,at,at_unix_nano)
 SELECT $1,$2,$3,id,$5,$6 FROM backups.repositories WHERE id=$4 AND target_id=$1 ON CONFLICT DO NOTHING`, target, journal, event.Sequence, event.RepositoryID, event.At, event.At.UnixNano())
	return err
}

// ClassifyFailedAttemptTx is the TASK-0057 failed-result hook. The caller holds
// its node/server/repository locks and persists the returned code on that exact
// attempt. Reading the local journal here does not perform network I/O; matching
// evidence is saved in the same transaction so delayed/replayed receipts work.
// No state lookup ever upgrades an attempt to success.
func (s *Service) ClassifyFailedAttemptTx(ctx context.Context, tx pgx.Tx, repository string, started, finished time.Time, fallback apierrors.Code) (apierrors.Code, error) {
	if started.Year() < 1970 || finished.Year() > 2261 || finished.Before(started) || finished.Sub(started) > 54*time.Hour {
		return fallback, validation("/attempt_window")
	}
	var locked string
	if err := tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, repository).Scan(&locked); err != nil {
		return fallback, domainError(err)
	}
	r, err := s.Repository(ctx, tx, repository)
	if err != nil {
		return fallback, err
	}
	t, err := s.Target(ctx, tx, r.TargetID)
	if err != nil {
		return fallback, err
	}
	if t.View.Kind == "node_local" {
		return fallback, nil
	}
	// Gateway capacity classification belongs to durable panel evidence, never
	// to the remote error string. Node-local monitors retain their own code.
	if fallback == apierrors.BackupStorageLimit {
		fallback = apierrors.BackupFailed
	}
	journal, err := s.readRefusals(ctx, t)
	if err != nil {
		return fallback, err
	}
	for _, event := range journal.Events {
		if event.RepositoryID == repository {
			if err := insertRefusal(ctx, tx, t.View.Id, journal.ID, event); err != nil {
				return fallback, err
			}
		}
	}
	var refused bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.gateway_refusals WHERE repository_id=$1 AND at_unix_nano BETWEEN $2 AND $3) OR EXISTS(SELECT 1 FROM backups.backups WHERE repository_id=$1 AND state='failed' AND error_code='backup_storage_limit' AND started_at=$4 AND finished_at=$5)`, repository, started.UnixNano(), finished.UnixNano(), started, finished).Scan(&refused); err != nil {
		return fallback, err
	}
	if refused {
		return apierrors.BackupStorageLimit, nil
	}
	return fallback, nil
}

// ImportGatewayRefusals durably drains the bounded journal before acknowledging
// its sequence in budgets.json. Probe namespaces without a DB repository are
// deliberately skipped. A failed import leaves the gateway journal untouched.
func (s *Service) ImportGatewayRefusals(ctx context.Context, target string) error {
	t, err := s.Target(ctx, nil, target)
	if err != nil {
		return err
	}
	if t.View.Kind == "node_local" {
		return nil
	}
	journal, err := s.readRefusals(ctx, t)
	if err != nil {
		return err
	}
	if journal.ID == "" {
		return nil
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// Take repository locks before an INSERT can acquire a refusal PK lock.
		// Otherwise a result holding the repository could wait for that PK while
		// the importer waits for its foreign-key check against the same repository.
		var incoming []string
		for _, event := range journal.Events {
			incoming = append(incoming, event.RepositoryID)
		}
		locked, err := tx.Query(ctx, `SELECT r.id FROM backups.repositories r WHERE r.target_id=$1 AND
 (r.id=ANY($2::text[]) OR EXISTS(SELECT 1 FROM backups.gateway_refusals e WHERE e.repository_id=r.id AND e.target_id=$1)) ORDER BY r.id FOR KEY SHARE`, target, incoming)
		if err != nil {
			return err
		}
		for locked.Next() {
			var id string
			if err := locked.Scan(&id); err != nil {
				locked.Close()
				return err
			}
		}
		err = locked.Err()
		locked.Close()
		if err != nil {
			return err
		}
		for _, event := range journal.Events {
			if err := insertRefusal(ctx, tx, target, journal.ID, event); err != nil {
				return err
			}
		}
		// A replayed failed receipt may precede the periodic import. Preserve exact
		// attempt windows and only change failed rows; success/active rows stay put.
		if _, err := tx.Exec(ctx, `UPDATE backups.backups b SET error_code='backup_storage_limit'
 WHERE b.state='failed' AND b.started_at IS NOT NULL AND b.finished_at IS NOT NULL
 AND b.error_code IS DISTINCT FROM 'backup_storage_limit'
 AND EXISTS(SELECT 1 FROM backups.gateway_refusals e WHERE e.repository_id=b.repository_id AND e.target_id=$1
 AND e.at_unix_nano BETWEEN (extract(epoch FROM b.started_at)*1000000000)::bigint AND (extract(epoch FROM b.finished_at)*1000000000)::bigint)`, target); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE backups.targets SET refusal_journal_id=$2,refusal_ack_sequence=CASE WHEN refusal_journal_id=$2 THEN greatest(refusal_ack_sequence,$3) ELSE $3 END,gateway_config_version=gateway_config_version+1
 WHERE id=$1 AND (refusal_journal_id<>$2 OR refusal_ack_sequence<$3)`, target, journal.ID, journal.Through)
		if err != nil {
			return err
		}
		// Completed/no-job evidence can age out after 24 h. Open/uncertain attempts
		// retain their window indefinitely, including long partitions/lost results.
		if _, err := tx.Exec(ctx, `DELETE FROM backups.gateway_refusals e WHERE e.target_id=$1 AND e.at<$2
 AND NOT EXISTS(SELECT 1 FROM backups.backups b WHERE b.repository_id=e.repository_id AND b.state IN ('pending','running','uncertain') AND (b.started_at IS NULL OR b.started_at<=e.at))`, target, s.Clock.Now().Add(-24*time.Hour)); err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			return s.enqueue(ctx, tx, JobArgs{Operation: "gateway_sync", TargetID: target})
		}
		return nil
	})
}
