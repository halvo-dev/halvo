package databases

import (
	"context"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/jackc/pgx/v5"
)

// RetryOrphan advances the existing pinned delete immediately. A running
// operation is busy; it never creates a second cleanup effect or password.
func (s *Service) RetryOrphan(ctx context.Context, sub authz.Subject, id string) (Operation, error) {
	var out Operation
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.check(ctx, tx, sub); err != nil {
			return err
		}
		d, err := readDatabase(ctx, tx, id, true)
		if err != nil {
			return err
		}
		// Every detached row is an orphan, whatever state its last cleanup
		// attempt left (contract: failed or orphaned never block cleanup).
		if d.ServerID != nil {
			return missing()
		}
		if d.CurrentOperationID != nil {
			o, err := readOperation(ctx, tx, *d.CurrentOperationID)
			if err != nil {
				return err
			}
			if o.State == "running" {
				return busy()
			}
			if o.Kind == "delete" && !terminal(o.State) {
				if _, err := tx.Exec(ctx, `UPDATE databases.operations SET next_attempt_at=NULL WHERE id=$1`, o.ID); err != nil {
					return err
				}
				if err := s.Inserter.InsertTx(ctx, tx, OperationArgs{OperationID: o.ID}, nil); err != nil {
					return err
				}
				o.NextAttemptAt = nil
				out = o
				return s.recordCleanup(ctx, tx, sub, d)
			}
		}
		// A pending or unknown create/rotate left on the row is superseded.
		if err := s.cancelForDelete(ctx, tx, d, "delete"); err != nil {
			return err
		}
		h, err := readHost(ctx, tx, d.HostID, false)
		if err != nil {
			return err
		}
		out, err = s.newOperation(ctx, tx, d, h, "delete")
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE databases.databases SET state='orphaned',orphaned_at=coalesce(orphaned_at,$2) WHERE id=$1`, d.ID, s.now()); err != nil {
			return err
		}
		return s.recordCleanup(ctx, tx, sub, d)
	})
	return out, err
}

// recordCleanup records admin:database.cleanup (D56) of the orphan d.
func (s *Service) recordCleanup(ctx context.Context, tx pgx.Tx, sub authz.Subject, d Database) error {
	return s.recordAdmin(ctx, tx, sub, genactivity.AdminDatabaseCleanup, map[string]any{"schema": d.Schema},
		genactivity.Subject{Type: "database", ID: d.ID}, hostSubject(d.HostID))
}
