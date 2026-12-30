package cli

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/panel/telemetry"
	"github.com/halvo/halvo/internal/shared/secret"
)

// runTelemetryPreview prints the payload telemetry would send next and its
// SHA-256, the same as the panel shows (SPEC-0010 D59). It has no client and
// connects to the database only.
func runTelemetryPreview(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	cfg, err := config.ParseHealth(args, std.Env, flagSet("telemetry preview", std))
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	st, err := settings.New(pool, std.Clock, secret.Secret{}, settings.Env(std.Env), nil)
	if err != nil {
		return err
	}
	preview, err := (&telemetry.Service{Pool: pool, Clock: std.Clock, Logger: logger, Settings: st, Panel: app.TelemetryPanel()}).Preview(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(std.Stdout, "%s\nsha256: %s\n", preview.JSON, preview.Sha256)
	return err
}
