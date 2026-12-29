package app

import (
	"context"
	"time"

	"github.com/riverqueue/river"

	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/notifications"
	notificationshttp "github.com/halvo/halvo/internal/panel/notifications/http"
	servershttp "github.com/halvo/halvo/internal/panel/servers/http"
	"github.com/halvo/halvo/internal/shared/version"
)

// SPEC-0013 in-app notifications and banners (TASK-0123): the notification
// OutboxWriter of the Recorder, the system-state sources and the handlers.

// nodeOfflineAfter is the node offline threshold of the system-state
// notifications (the health check's, SPEC-0010).
const nodeOfflineAfter = 5 * time.Minute

// newInApp creates the notification service and registers its outbox
// writer; the collaborators that do not exist yet are set by wireInApp.
func (a *App) newInApp(o Options) error {
	a.InApp = &notifications.Service{Pool: o.Pool, Clock: o.Clock, Logger: o.Logger}
	return a.Recorder.RegisterOutbox(notifications.OutboxNotifications, &notifications.Outbox{Service: a.InApp})
}

// wireInApp sets the authorizer, the memberships and the system sources.
func (a *App) wireInApp(o Options) {
	a.InApp.Authz, a.InApp.Subusers = a.Authz, a.Subusers
	sys := notifications.System{
		MailPaused: func(ctx context.Context) (bool, error) {
			st, err := a.MailDelivery.Status(ctx)
			return st.Failures > 0 && st.ErrorType != "", err
		},
		RecoveryMissing: func(ctx context.Context) (bool, error) {
			var missing bool
			err := o.Pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM backups.recovery_config)`).Scan(&missing)
			return missing, err
		},
		// A decommissioned node (TASK-0218) is gone for the admin until it
		// is deleted or re-enrolled, so it raises no node notifications.
		Nodes: func(ctx context.Context) ([]notifications.NodeState, error) {
			rows, err := o.Pool.Query(ctx, `SELECT id, name, last_seen_at, COALESCE(daemon_version, ''),
 last_seen_at IS NULL OR last_seen_at < $1, daemon_version IS DISTINCT FROM $2 OR contract_version IS DISTINCT FROM $3,
 ARRAY(SELECT a->>'id' FROM jsonb_array_elements(COALESCE(runtime_advisories, '[]'::jsonb)) WITH ORDINALITY AS t(a, i) ORDER BY i)
 FROM infra.nodes WHERE enrollment_epoch > 0 AND decommissioned_at IS NULL ORDER BY id`, o.Clock.Now().Add(-nodeOfflineAfter), version.Version, infra.ContractVersion)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			var out []notifications.NodeState
			for rows.Next() {
				var n notifications.NodeState
				if err := rows.Scan(&n.ID, &n.Name, &n.LastSeen, &n.Version, &n.Offline, &n.Outdated, &n.Advisories); err != nil {
					return nil, err
				}
				out = append(out, n)
			}
			return out, rows.Err()
		},
	}
	if u := a.Updates; u != nil {
		sys.Updates = func(ctx context.Context) (notifications.UpdateState, error) {
			st, err := u.Status(ctx)
			return notifications.UpdateState{Maintenance: u.Maintenance(), OpenRun: st.OpenRun, ReleaseKeysMissing: st.ReleaseKeysMissing,
				IndexExpired: st.IndexExpired, IndexExpiredSince: st.IndexExpiredSince, Available: st.Available}, err
		}
	}
	a.InApp.System = sys
}

// registerInAppJobs adds the system-state evaluation.
func (a *App) registerInAppJobs(workers *river.Workers, periodic *[]*river.PeriodicJob) {
	notifications.Register(workers, a.InApp)
	*periodic = append(*periodic, notifications.Periodic()...)
}

// serversHandlers are the servers module's handlers with the
// notification operations wired.
func (a *App) serversHandlers(o Options) *servershttp.Handlers {
	h := servershttp.New(a.Servers, a.Authz, o.Logger)
	h.SetAvatars(a.Avatars.Addresses)
	h.SetNotifications(notificationshttp.New(a.InApp, a.Authz, a.Recorder, o.Logger))
	return h
}
