package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/admin/health"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Exit codes of `halvo health` (SPEC-0010 D15): 0 every check ok, 1 a
// warning, 2 a failed check, stale results (older than 15 minutes, or
// none: serve refreshes every 5 minutes) or no database.
const (
	HealthExitOK      = 0
	HealthExitWarning = 1
	HealthExitFailed  = 2
)

// runHealth prints the stored health report (the last refresh of serve)
// and returns its exit code (D15, D50).
func runHealth(ctx context.Context, args []string, std IO) int {
	cfg, err := config.ParseHealth(args, std.Env, flagSet("health", std))
	if err != nil {
		_, _ = fmt.Fprintln(std.Stderr, err)
		return HealthExitFailed
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		_, _ = fmt.Fprintln(std.Stderr, "health: the database is not reachable")
		return HealthExitFailed
	}
	defer pool.Close()
	code, err := writeHealthSummary(ctx, pool, std.Clock, std.Stdout, true)
	if err != nil {
		_, _ = fmt.Fprintln(std.Stderr, "health: the health results cannot be read")
		return HealthExitFailed
	}
	return code
}

// writeHealthSummary writes the health part of `halvo health` and `halvo
// info` (D50): the overall status, the refresh time and, with checks, one
// line per check (ID, status, message key; never details beyond the
// stored facts). It returns the exit code of the status.
func writeHealthSummary(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, w io.Writer, checks bool) (int, error) {
	if clk == nil {
		clk = clock.System{}
	}
	rep, err := (&health.Service{Pool: pool, Clock: clk}).Report(ctx)
	if err != nil {
		return HealthExitFailed, err
	}
	refreshed := "never"
	if rep.RefreshedAt != nil {
		refreshed = rep.RefreshedAt.UTC().Format(time.RFC3339)
	}
	code := HealthExitOK
	switch {
	case rep.FailedCount > 0 || rep.Stale:
		code = HealthExitFailed
	case rep.WarningCount > 0:
		code = HealthExitWarning
	}
	status := string(rep.Status)
	if rep.Stale {
		status += " (stale)"
	}
	_, _ = fmt.Fprintf(w, "health: %s, %d failed, %d warnings, refreshed %s\n", status, rep.FailedCount, rep.WarningCount, refreshed)
	if checks {
		for _, c := range rep.Checks {
			_, _ = fmt.Fprintf(w, "  %-20s %-8s %s\n", c.ID, c.Status, c.MessageKey)
		}
	}
	return code, nil
}

// runHealthTokenRotate generates the /health token, stores only its
// SHA-256 and prints it once on stdout (D35, D49); it records
// admin:health.token-rotate with actor system and logs the OS user.
func runHealthTokenRotate(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	cfg, err := config.ParseHealth(args, std.Env, flagSet("health token rotate", std))
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	act, err := app.NewCLIActivity(ctx, pool, std.Clock, secret.Secret{}, settings.Env(std.Env), logger)
	if err != nil {
		return err
	}
	clk := std.Clock
	if clk == nil {
		clk = clock.System{}
	}
	var created secret.Secret
	err = db.InTx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		if created, err = health.RotateTokenTx(ctx, tx, clk.Now().UTC().Truncate(time.Second)); err != nil {
			return err
		}
		return act.Recorder.Record(ctx, tx, activity.With(activity.Origin(ctx, authz.Subject{}), genactivity.AdminHealthTokenRotate, nil))
	})
	if err != nil {
		return err
	}
	logger.Info("health token rotated by halvo health token rotate", "os_user", osUser(std))
	_, err = std.Stdout.Write(append(created.RevealBytes(), '\n'))
	return err
}
