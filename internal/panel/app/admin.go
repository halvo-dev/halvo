package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/admin/dashboard"
	"github.com/halvo/halvo/internal/panel/admin/health"
	adminhttp "github.com/halvo/halvo/internal/panel/admin/http"
	"github.com/halvo/halvo/internal/panel/admin/logs"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/shared/logredact"
	"github.com/halvo/halvo/internal/shared/version"
)

// AdminOptions are the SPEC-0010 health, log and dashboard options
// (TASK-0093; D10, D12, D34, D50).
type AdminOptions struct {
	// LogFiles is the panel log directory (--log-dir, HALVO_LOG_DIR); nil
	// when it could not be opened: no day is listed and the disk check
	// fails for the log directory.
	LogFiles *logs.Files
	// Redactor learns the secret settings' values (S-13, D34); nil skips.
	Redactor *logredact.Redactor
	// LogLevel follows app.debug (debug while it is on, else BaseLevel);
	// nil leaves the level alone.
	LogLevel *slog.LevelVar
	// BaseLevel is the verbosity of --log-level (SPEC-0014 D6; zero is
	// info). app.debug only ever lowers the threshold to debug.
	BaseLevel slog.Level
	// DataDir is the panel's data directory of the disk check (the master
	// key's directory); empty skips it.
	DataDir string
	// Statfs replaces the file system statistics of the disk check
	// (tests); nil uses health.Statfs.
	Statfs func(path string) (free, total uint64, err error)
	// LiveLimit overrides the per-IP limit of GET /health/live (negative:
	// none; test panels, whose manual clock never ends a minute).
	LiveLimit int
}

// AdminServices are the wired TASK-0093 services.
type AdminServices struct {
	Health    *health.Service
	Dashboard *dashboard.Service
	LogFiles  *logs.Files
}

// mailConfigured is the SPEC-0008 D46 check (an SMTP host and a sender).
func (a *App) mailConfigured(ctx context.Context) (bool, error) {
	return authMailer{settings: a.Settings}.Configured(ctx)
}

func (a *App) adminsWithoutFactor(ctx context.Context) (int, error) {
	list, err := a.Auth.Admin().AdminsWithoutFactor(ctx)
	return len(list), err
}

// SyncLogLevel sets the log level from app.debug (SPEC-0010 D18: it only
// raises verbosity, never changes responses).
func (a *App) SyncLogLevel(ctx context.Context, o Options) {
	if o.Admin.LogLevel == nil {
		return
	}
	on, err := a.Settings.Bool(ctx, nil, gensettings.AppDebug)
	if err != nil {
		return
	}
	o.Admin.LogLevel.Set(LevelFor(on, o.Admin.BaseLevel))
}

// LevelFor is the log level for app.debug and the --log-level base
// (SPEC-0014 D6): app.debug only lowers the threshold to debug.
func LevelFor(debug bool, base slog.Level) slog.Level {
	if debug {
		return min(base, slog.LevelDebug)
	}
	return base
}

// wireAdmin builds the health, dashboard and log services (TASK-0093).
func (a *App) wireAdmin(o Options) {
	if o.Admin.Redactor != nil {
		a.Settings.ObserveSecrets(o.Admin.Redactor.Pin, o.Admin.Redactor.Add)
	}
	statfs := o.Admin.Statfs
	if statfs == nil {
		statfs = health.Statfs
	}
	dirs := []health.Dir{}
	if o.Admin.DataDir != "" {
		dirs = append(dirs, health.Dir{Name: "data", Path: o.Admin.DataDir})
	}
	logDir := ""
	if o.Admin.LogFiles != nil {
		logDir = o.Admin.LogFiles.Dir()
	}
	dirs = append(dirs, health.Dir{Name: "log", Path: logDir})
	deps := health.Deps{
		Pool: o.Pool, Clock: o.Clock, Dirs: dirs, Statfs: statfs,
		PanelVersion: version.Version, ContractVersion: infra.ContractVersion,
		Debug:               func(ctx context.Context) (bool, error) { return a.Settings.Bool(ctx, nil, gensettings.AppDebug) },
		MailConfigured:      a.mailConfigured,
		AdminsWithoutFactor: a.adminsWithoutFactor,
		JobBudgets:          map[string]time.Duration{backups.JobArgs{}.Kind(): backups.JobTimeout},
		StartedAt:           o.Clock.Now(),
	}
	a.Admin.Health = &health.Service{Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Checks: deps.Checks(),
		AfterRefresh: func(ctx context.Context) { a.SyncLogLevel(ctx, o) }}
	a.Admin.Dashboard = &dashboard.Service{Pool: o.Pool, Clock: o.Clock, Authz: a.Authz, Servers: a.Servers, Health: a.Admin.Health,
		PanelVersion: version.Version, MailConfigured: a.mailConfigured, AdminsWithoutFactor: a.adminsWithoutFactor}
	a.Admin.LogFiles = o.Admin.LogFiles
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a.SyncLogLevel(ctx, o)
}

func (a *App) logRetention(ctx context.Context) (int, error) {
	n, err := a.Settings.Int(ctx, nil, gensettings.LogsRetentionDays)
	return int(n), err
}

// registerAdminJobs adds the health refresh and log retention jobs.
func (a *App) registerAdminJobs(workers *river.Workers, periodic *[]*river.PeriodicJob) {
	health.Register(workers, a.Admin.Health)
	*periodic = append(*periodic, health.Periodic()...)
	if a.Admin.LogFiles != nil {
		logs.Register(workers, a.Admin.LogFiles, a.logRetention)
		*periodic = append(*periodic, logs.Periodic()...)
	}
}

// adminHandlers are the SPEC-0010 admin handlers: roles (TASK-0091),
// users and branding (TASK-0092) and health, logs and dashboards
// (TASK-0093).
func (a *App) adminHandlers(o Options) (*adminhttp.Handlers, error) {
	h := adminhttp.New(o.Logger).WithRoles(a.Roles).WithUsers(a.AdminUsers).WithBranding(a.Branding, a.Authz, a.uploads)
	return adminhttp.WithServices(h, adminhttp.Services{
		Pool: o.Pool, Clock: o.Clock, Authz: a.Authz, Recorder: a.Recorder,
		Health: a.Admin.Health, Dashboard: a.Admin.Dashboard, Logs: a.Admin.LogFiles, LogRetention: a.logRetention,
		LiveLimit: o.Admin.LiveLimit,
	})
}
