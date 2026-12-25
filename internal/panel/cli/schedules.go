package cli

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/schedules"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/secret"
)

func runDueSchedules(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	fs := flagSet("schedules run-due", std)
	_ = fs.Bool("dev", false, "development database configuration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("schedules run-due: unexpected arguments")
	}
	return runMaintenancePass(ctx, std, logger, func(pool *pgxpool.Pool, inserter recoveryInserter, act app.CLIActivity, _ secret.Secret) error {
		svc := schedules.Service{Pool: pool, Clock: std.Clock, Inserter: inserter, Logger: logger, Recorder: act.Recorder}
		return svc.Dispatch(ctx)
	})
}

func runMaintenancePass(ctx context.Context, std IO, logger *slog.Logger, work func(*pgxpool.Pool, recoveryInserter, app.CLIActivity, secret.Secret) error) error {
	cfg, err := config.ParseMigrate(nil, std.Env, nil)
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	master, err := keys.LoadMasterKey(cfg.MasterKeyFile)
	if err != nil {
		return err
	}
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Logger: logger})
	if err != nil {
		return err
	}
	act, err := app.NewCLIActivity(ctx, pool, std.Clock, master, settings.Env(std.Env), logger)
	if err != nil {
		return err
	}
	return work(pool, recoveryInserter{client}, act, master)
}
