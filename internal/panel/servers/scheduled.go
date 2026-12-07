package servers

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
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

// ScheduledConsole queues the control-channel command with a durable intent.
// Replaying its command ID on the daemon never repeats a stdin write.
func (s *Service) ScheduledConsole(ctx context.Context, sub authz.Subject, server, line, effectID string, link func(pgx.Tx) error) error {
	if !ids.Valid(ids.Command, effectID) || link == nil || line == "" || len(line) > 1024 || !utf8.ValidString(line) || strings.ContainsFunc(line, unicode.IsControl) {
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
		if srv.RuntimeState != "running" {
			return problem.New(apierrors.ServerNotRunning, "")
		}
		node, err := s.Infra.GetNode(ctx, tx, srv.NodeID)
		if err != nil {
			return err
		}
		if !node.Online(s.Clock.Now()) {
			return problem.New(apierrors.NodeOffline, "")
		}
		now := s.Clock.Now()
		if err := s.insertCommand(ctx, tx, effectID, srv, "console", now.Add(PowerExpiry), now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE servers.commands SET console_line=$2 WHERE id=$1`, effectID, line); err != nil {
			return err
		}
		// SPEC-0008 D9, D39: the panel records a scheduled console command
		// in the step's command transaction, with its length and source
		// only, never the line.
		return s.recordServer(ctx, tx, sub, srv, genactivity.ServerConsoleCommand, map[string]any{"command_id": effectID, "length": int64(len(line)), "source": "schedule"})
	})
}
