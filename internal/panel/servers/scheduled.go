package servers

import (
	"context"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// ScheduledPower queues the ordinary power operation and the caller's durable
// step link in the same transaction, retaining node/allocation/server ordering.
func (s *Service) ScheduledPower(ctx context.Context, sub authz.Subject, server, action, effectID string, link func(pgx.Tx) error) error {
	if !ids.Valid(ids.Command, effectID) || link == nil {
		return problem.Validation(problem.Field("/effect_id", apierrors.ValidationFailed))
	}
	// SPEC-0014 D1, D67 (TASK-0136): a schedule never defeats the crash
	// lock; its start or restart step of a crash-locked server is skipped
	// with crash_locked and never sent (only a manual start clears it).
	// This read is a fast path; power decides again on the locked row.
	if action == ActionStart || action == ActionRestart {
		var locked bool
		if err := s.Pool.QueryRow(ctx, `SELECT crash_locked FROM servers.servers WHERE id = $1`, server).Scan(&locked); err != nil && !db.IsNoRows(err) {
			return err
		}
		if locked {
			return ErrCrashLocked
		}
	}
	_, err := s.power(ctx, sub, server, action, effectID, link, false)
	return err
}

// ErrCrashLocked refuses a scheduled start of a crash-locked server
// (SPEC-0014 D67).
var ErrCrashLocked = problem.New(apierrors.CrashLocked, "The server is crash-locked; start it manually.")

// Online reports whether the server is up for a schedule and for a console
// command: running, or still starting without an open start command, for
// example because its started line never matches (SPEC-0007 D81).
func Online(ctx context.Context, q db.DBTX, server string) (bool, error) {
	var online bool
	err := q.QueryRow(ctx, `SELECT s.runtime_state='running' OR s.runtime_state='starting' AND NOT EXISTS(SELECT 1 FROM servers.commands c WHERE c.server_id=s.id AND c.action IN ('start','restart') AND c.status IN ('pending','sent','accepted')) FROM servers.servers s WHERE s.id=$1`, server).Scan(&online)
	return online, err
}

// ScheduledConsole queues the control-channel command with a durable intent.
// Replaying its command ID on the daemon never repeats a stdin write.
func (s *Service) ScheduledConsole(ctx context.Context, sub authz.Subject, server, line, effectID string, link func(pgx.Tx) error) error {
	if !ids.Valid(ids.Command, effectID) || link == nil || !validConsoleLine(line) {
		return problem.Validation(problem.Field("/command", apierrors.ValidationFailed))
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		srv, err := s.lockAndLoad(ctx, tx, server)
		if err != nil {
			return err
		}
		if err := link(tx); err != nil {
			return err
		}
		if err := s.recheckClient(ctx, tx, sub, srv, permissions.ServerConsoleCommand); err != nil {
			return err
		}
		if err := restoreConflict(ctx, tx, server, false); err != nil {
			return err
		}
		if srv.InstallState == InstallPending || srv.InstallState == InstallRunning {
			return problem.New(apierrors.ServerInstalling, "")
		}
		online, err := Online(ctx, tx, srv.ID)
		if err != nil {
			return dbErr("server online", err)
		}
		if !online {
			return problem.New(apierrors.ServerNotRunning, "")
		}
		node, err := s.Infra.GetNode(ctx, tx, srv.NodeID)
		if err != nil {
			return err
		}
		if !node.Online(s.Clock.Now()) {
			return problem.New(apierrors.NodeOffline, "")
		}
		return s.queueConsole(ctx, tx, sub, srv, effectID, line, "schedule", PowerExpiry)
	})
}
