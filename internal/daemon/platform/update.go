package platform

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/selfupdate"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/version"
)

// newUpdates builds the SPEC-0012 daemon self-update. A node whose update
// directory cannot be opened keeps running without self-update (UpdateDaemon
// is then refused with not_implemented); a bad --release-url or a missing
// release key refuses each run with its code instead of stopping the node.
func newUpdates(c config.Config, db *store.Store, logger *slog.Logger) *selfupdate.Service {
	dir, err := selfupdate.OpenDir(c.UpdateDir)
	if err != nil {
		logger.Warn("daemon self-update disabled: the update directory is not usable", "update_dir", c.UpdateDir, "error", err.Error())
		return nil
	}
	fetcher, ferr := releaseFetcher(c.ReleaseURL)
	if ferr != nil {
		logger.Warn("daemon self-update refuses runs: invalid release source", "error", ferr.Error())
	}
	var args []string
	if len(os.Args) > 2 && os.Args[1] == "run" {
		args = append(args, os.Args[2:]...)
	}
	delay, interval := prestageSchedule()
	switch {
	case c.ImageMode:
		logger.Info("daemon self-update disabled (Docker image): update the image of the container instead")
	case c.SelfUpdateDisabled:
		logger.Info("daemon self-update disabled (--self-update disabled): no pre-staging, update requests are refused")
	}
	s, err := selfupdate.New(selfupdate.Options{
		PrestageDelay: delay, PrestageInterval: interval, Disabled: c.SelfUpdateDisabled,
		Dir: dir, Journal: db, Fetcher: fetcher, FetcherErr: ferr, System: selfupdate.ExecSystem{}, Platform: selfupdate.HostPlatform(),
		Installed: version.Version, DaemonArgs: args, CheckTimeout: checkTimeout(),
		Wake: func() {
			select {
			case db.Wake <- struct{}{}:
			default:
			}
		},
		Logger: logger,
	})
	if err != nil {
		dir.Close()
		logger.Warn("daemon self-update disabled", "error", err.Error())
		return nil
	}
	return s
}

// UpdateApply is `halvod update apply`: the transient updater unit (D16,
// D34). It runs as a copy of the previously installed halvod. The Docker image
// refuses it (SPEC-0017 D14).
func UpdateApply(ctx context.Context, c config.Config) error {
	if c.ImageMode {
		return fmt.Errorf("%w. A new version is a new image: pull it and create the container again", errImageMode)
	}
	dir, err := selfupdate.OpenDir(c.UpdateDir)
	if err != nil {
		return err
	}
	defer dir.Close()
	return selfupdate.Apply(ctx, selfupdate.ApplyOptions{Dir: dir, RunID: c.RunID, Resume: c.Resume, System: selfupdate.ExecSystem{}, Platform: selfupdate.HostPlatform()})
}

// TestOriginsEnv names the test-origin override of halvo_e2e builds.
const TestOriginsEnv = "HALVO_UPDATE_TEST_ORIGINS"
