package app

import (
	"context"
	"net/netip"
	"runtime"

	"github.com/riverqueue/river"

	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/logupload"
	"github.com/halvo/halvo/internal/panel/telemetry"
	"github.com/halvo/halvo/internal/shared/version"
)

// wireIntegrations builds the uploads to the paste target and the telemetry
// (SPEC-0010 D56 to D60). Nothing here connects anywhere.
func (a *App) wireIntegrations(o Options) error {
	for _, name := range a.Settings.IgnoredEnvironment() {
		o.Logger.Warn("This variable can only force telemetry off; an admin turns telemetry on in the panel", "variable", name)
	}
	for _, name := range config.RetiredEnvironment(config.Env(o.Env)) {
		o.Logger.Warn("This variable has no effect any more and can be removed", "variable", name)
	}
	client, err := logupload.NewClient(o.Integrations, func(ctx context.Context) ([]netip.AddrPort, []netip.Addr, error) {
		p, err := a.Databases.Client.Protection(ctx)
		return p.Deny, p.Addresses, err
	})
	if err != nil {
		return err
	}
	if a.Uploads, err = logupload.New(logupload.Deps{Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Settings: a.Settings, Recorder: a.Recorder,
		Logs: o.Admin.LogFiles, Bundles: a.Infra, Redactor: o.Admin.Redactor, Client: client}); err != nil {
		return err
	}
	a.Telemetry = &telemetry.Service{Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Settings: a.Settings, Recorder: a.Recorder, Client: client,
		Panel: TelemetryPanel(), StateDir: o.StateDir}
	return nil
}

// TelemetryPanel is this panel in the telemetry payload, for serve and the CLI.
func TelemetryPanel() telemetry.Panel {
	return telemetry.Panel{Version: version.Version, OSFamily: telemetry.OSFamily("/etc/os-release"), Arch: runtime.GOARCH}
}

func (a *App) registerIntegrationJobs(workers *river.Workers, periodic *[]*river.PeriodicJob) {
	telemetry.Register(workers, a.Telemetry)
	*periodic = append(*periodic, telemetry.Periodic()...)
}
