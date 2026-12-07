package cli

import (
	"log/slog"
	"path/filepath"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/admin/logs"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/shared/logredact"
	"github.com/halvo/halvo/internal/shared/secret"
)

// serveLogging builds the logger of `halvo serve` (SPEC-0010 D12, D18,
// D34, D50): every record is redacted (S-13), then written as JSON to
// standard error and to the daily files of the log directory, at the level
// --log-level selects and app.debug raises to debug. A new directory is created 0700; when the default
// directory cannot be opened serve still starts (the one-command install
// path is unchanged) and warns, the disk check fails for the log directory
// and no day is listed; an explicit --log-dir or HALVO_LOG_DIR that cannot
// be opened stops serve.
func serveLogging(cfg config.Serve, pool *pgxpool.Pool, std IO) (*slog.Logger, app.AdminOptions, func(), error) {
	red := logredact.New()
	if pw := pool.Config().ConnConfig.Password; pw != "" {
		red.Pin(secret.New(pw)) // never evicted (rv0093 F6)
	}
	level := new(slog.LevelVar)
	level.Set(cfg.LogLevel) // SPEC-0014 D6: --log-level, HALVO_LOG_LEVEL
	stderr := logredact.NewJSONHandler(std.Stderr, level, red)
	opts := app.AdminOptions{Redactor: red, LogLevel: level, BaseLevel: cfg.LogLevel, DataDir: filepath.Dir(cfg.MasterKeyFile)}
	files, err := logs.Open(cfg.LogDir, std.Clock)
	if err != nil {
		logger := slog.New(stderr)
		if cfg.LogDirSet {
			return nil, app.AdminOptions{}, nil, err
		}
		logger.Warn("Panel log directory unavailable; panel logs go to standard error only", "log_dir", cfg.LogDir, "error", err.Error())
		return logger, opts, func() {}, nil
	}
	// An existing directory is never changed (rv0093 F3): one that is not
	// private to the panel user stops serve when named explicitly and is
	// used with a warning when it is the default.
	if unsafe := files.Unsafe(); unsafe != nil {
		if cfg.LogDirSet {
			_ = files.Close()
			return nil, app.AdminOptions{}, nil, unsafe
		}
		slog.New(stderr).Warn("Panel log directory is not private to the panel user", "log_dir", cfg.LogDir, "error", unsafe.Error())
	}
	opts.LogFiles = files
	logger := slog.New(slog.NewMultiHandler(stderr, logs.NewFileHandler(files, level, red)))
	return logger, opts, func() { _ = files.Close() }, nil
}
