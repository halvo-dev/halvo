package auth

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// DashboardVisit identifies the previous visit and the latest debounced mark.
type DashboardVisit struct {
	LastVisitAt     *time.Time
	DashboardSeenAt time.Time
}

// MarkDashboardSeen marks only the authenticated session's own user. The
// user lock serializes marks across sessions and panel processes; the clock
// is sampled after locking. A view marker deliberately emits no activity.
func (s *Service) MarkDashboardSeen(ctx context.Context, sess Session) (DashboardVisit, error) {
	var out DashboardVisit
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		u, err := q.LockAccountForUpdate(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		now := s.clock.Now().UTC().Truncate(time.Microsecond)
		if err := Admit(permissions.ClassAccountSettings, sess, now); err != nil {
			return err
		}
		if err := s.requireSession(ctx, tx, sess, u.AuthVersion, now); err != nil {
			return err
		}
		v, err := q.GetDashboardVisit(ctx, u.ID)
		if err != nil {
			return err
		}
		out.LastVisitAt = v.LastVisitAt
		if v.DashboardSeenAt != nil {
			out.DashboardSeenAt = *v.DashboardSeenAt
			if now.Sub(*v.DashboardSeenAt) < 5*time.Minute {
				return nil
			}
			if now.Sub(*v.DashboardSeenAt) >= 30*time.Minute {
				out.LastVisitAt = v.DashboardSeenAt
			}
		}
		out.DashboardSeenAt = now
		return q.SetDashboardVisit(ctx, store.SetDashboardVisitParams{ID: u.ID, LastVisitAt: out.LastVisitAt, DashboardSeenAt: &now})
	})
	if err != nil {
		return DashboardVisit{}, fmt.Errorf("auth: dashboard visit: %w", err)
	}
	return out, nil
}
