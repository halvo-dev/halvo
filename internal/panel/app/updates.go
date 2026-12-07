package app

import (
	"context"
	"net/http"
	"time"

	"github.com/riverqueue/river"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	platformhttp "github.com/halvo/halvo/internal/panel/platform/http"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/version"
)

// UpdateOptions configure the SPEC-0012 self-update (TASK-0114).
type UpdateOptions struct {
	// Fetch configures the channel index client (tests inject a resolver,
	// dialer and CA).
	Fetch safehttp.PublicConfig
	// Paths overrides the fixed directories (tests).
	Paths updates.Paths
	// Verifier replaces the built-in release keys (tests).
	Verifier func() (*release.Verifier, error)
	// Platform, Statfs and PgDumpMajor replace the host facts of the
	// preflight (tests).
	Platform    *updates.Platform
	Statfs      func(path string) (uint64, error)
	PgDumpMajor func(ctx context.Context) (int, error)
	// Installed replaces the running version (tests); empty is
	// internal/shared/version.Version.
	Installed string
	// CheckOnStart runs the index check when the jobs start (serve).
	CheckOnStart bool
	// Env is the process environment of HALVO_SELF_UPDATE and
	// HALVO_DEPLOYMENT; nil uses Options.Env.
	Env func(string) string
}

// TestOriginsEnv lists the local release and egg index origins that only
// halvo_e2e builds reach (SPEC-0012 D25, D38(13)); release builds refuse it.
const TestOriginsEnv = "HALVO_UPDATE_TEST_ORIGINS"

// fetchDoer sends the release and egg index requests.
type fetchDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// wireUpdates builds the update service and hooks it into NodeLink
// (TASK-0114).
func (a *App) wireUpdates(o Options) error {
	public, err := safehttp.NewRelease(o.Updates.Fetch)
	if err != nil {
		return err
	}
	env := o.Updates.Env
	if env == nil && o.Env != nil {
		env = func(k string) string { return o.Env(k) }
	}
	fetch, err := releaseFetch(public.Unary(), safehttp.PolicyClientOptions{RootCAs: o.Updates.Fetch.RootCAs,
		MaxRedirects: o.Updates.Fetch.MaxRedirects}, env)
	if err != nil {
		return err
	}
	installed := o.Updates.Installed
	if installed == "" {
		installed = version.Version
	}
	a.Updates, err = updates.New(updates.Deps{
		Pool: o.Pool, Clock: o.Clock, Logger: o.Logger, Authz: a.Authz, Recorder: a.Recorder, Settings: a.Settings,
		Fetch: fetch, Verifier: o.Updates.Verifier, Paths: o.Updates.Paths, Env: env,
		Installed: installed, Contract: infra.ContractVersion,
		Platform: o.Updates.Platform, Statfs: o.Updates.Statfs, PgDumpMajor: o.Updates.PgDumpMajor,
		Send: o.Registry.SendEpoch,
	})
	if err != nil {
		return err
	}
	a.NodeLink.Updates = a.Updates
	// D12: the status survives a database restore.
	startup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a.Updates.ImportState(startup)
	return nil
}

// registerUpdateJobs adds the index check and node dispatch jobs.
func (a *App) registerUpdateJobs(o Options, workers *river.Workers, periodic *[]*river.PeriodicJob) {
	updates.Register(workers, a.Updates)
	*periodic = append(*periodic, updates.Periodic(o.Updates.CheckOnStart)...)
}

// platformHandlers are the SPEC-0012 platform handlers with the TASK-0114
// update operations.
func (a *App) platformHandlers(o Options) (*platformhttp.Handlers, error) {
	limit, err := ratelimit.New(o.Pool, o.Clock, "updates.check", 1, time.Minute)
	if err != nil {
		return nil, err
	}
	u := platformhttp.Updates{
		Service:    a.Updates,
		CheckLimit: func(ctx context.Context) (bool, time.Duration, error) { return limit.Allow(ctx, "instance") },
	}
	// Without workers (test panels) nothing could run the job.
	if o.Workers > 0 {
		u.Enqueue = func(ctx context.Context) error {
			_, err := a.River.Insert(ctx, updates.CheckArgs{}, nil)
			return err
		}
	}
	return platformhttp.New(o.Logger).WithUpdates(u), nil
}

// maintenanceGate is the SPEC-0012 D13 gate of httpapi.
type maintenanceGate struct{ a *App }

func (g maintenanceGate) Active() bool { return g.a.Updates.Maintenance() }

// Bypass: a session (never an API key) whose user holds
// admin.updates.manage, root included (D49(1)).
func (g maintenanceGate) Bypass(r *http.Request) bool {
	ctx := r.Context()
	if _, key := auth.APIKeyFrom(ctx); key {
		return false
	}
	if _, ok := auth.SessionFrom(ctx); !ok {
		return false
	}
	return nodescope.Independent(ctx, g.a.Authz, authz.SubjectFrom(ctx), permissions.AdminUpdatesManage) == nil
}
