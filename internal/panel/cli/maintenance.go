package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"

	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// The SPEC-0014 D24 CLI maintenance (P-BASE-10; TASK-0135): `halvo node
// update` changes a node through the infra domain function (D27) and
// `halvo maintenance cleanup` runs the panel's prune jobs on demand. Both
// act as the system actor (D64); the OS user is logged. --maintenance on|off
// switches the node's maintenance mode (SPEC-0014 D70, TASK-0183) through
// infra.SetNodeMaintenance, the same nodemaint.Set as updateNodeSettings.

const maintenanceUsage = `  halvo node update [--name NAME] [--public-url URL] [--maintenance on|off] [--dev] NODE_ID
  halvo maintenance cleanup [--dev]   (runs the panel's prune jobs now)
`

func runNodeUpdate(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	var name, publicURL string
	var nameSet, urlSet bool
	var maintenance *bool
	cfg, rest, err := parseAdmin("node update", args, std, func(fs *flag.FlagSet) {
		fs.Func("name", "the new node name", func(v string) error { name, nameSet = v, true; return nil })
		fs.Func("public-url", "the node's new public URL (https://…)", func(v string) error { publicURL, urlSet = v, true; return nil })
		fs.Func("maintenance", "on or off: the node's maintenance mode (SPEC-0014 D70)", func(v string) error {
			switch v {
			case "on", "off":
				on := v == "on"
				maintenance = &on
				return nil
			}
			return errors.New("must be on or off")
		})
	})
	if err != nil {
		return err
	}
	nodeID, err := oneArg(rest, "node ID")
	if err != nil {
		return err
	}
	var in infra.NodeIdentity
	if nameSet {
		in.Name = &name
	}
	if urlSet {
		in.PublicURL = &publicURL
	}
	if in.Name == nil && in.PublicURL == nil && maintenance == nil {
		return errors.New("pass --name, --public-url and/or --maintenance")
	}
	return withPanel(ctx, cfg, std, logger, func(a *app.App) error {
		node := infra.Node{ID: nodeID}
		var changed []string
		if in.Name != nil || in.PublicURL != nil {
			var err error
			if node, changed, err = a.Infra.UpdateNodeIdentity(ctx, nodeID, in); err != nil {
				return cliError(err)
			}
		}
		// SPEC-0014 D70: its own transaction and admin:node.update with
		// changed [maintenance_mode].
		if maintenance != nil {
			switched, err := a.Infra.SetNodeMaintenance(ctx, nodeID, *maintenance)
			if err != nil {
				return cliError(err)
			}
			if switched {
				changed = append(changed, "maintenance_mode")
			}
		}
		if len(changed) == 0 {
			_, _ = fmt.Fprintln(std.Stdout, "unchanged")
			return nil
		}
		logger.Info("node changed by halvo node update", "node_id", node.ID, "changed", changed, "os_user", osUser(std))
		_, _ = fmt.Fprintf(std.Stdout, "node %s updated: %s\n", node.ID, strings.Join(changed, ", "))
		if in.PublicURL != nil && node.PublicURL != "" {
			_, _ = fmt.Fprintf(std.Stdout, "public_url: %s (the node's TLS certificate must be valid for it)\n", node.PublicURL)
		}
		return nil
	})
}

func runMaintenanceCleanup(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	cfg, rest, err := parseAdmin("maintenance cleanup", args, std, nil)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("unexpected arguments %q", rest)
	}
	return withPanel(ctx, cfg, std, logger, func(a *app.App) error {
		res, runErr := cleanupAndRecord(ctx, a, std.Clock)
		logger.Info("cleanup run by halvo maintenance cleanup", "jobs", res.Jobs, "deleted_rows", res.DeletedRows,
			"dropped_partitions", res.DroppedPartitions, "os_user", osUser(std))
		_, _ = fmt.Fprintf(std.Stdout, "jobs: %s\ndeleted_rows: %d\ndropped_activity_partitions: %d\n",
			strings.Join(res.Jobs, ", "), res.DeletedRows, res.DroppedPartitions)
		return runErr
	})
}

// cleanupAndRecord runs every prune job once and always records
// admin:maintenance.cleanup, also when every job failed (an empty jobs
// list; D24, TASK-0135 review L3). The job errors and a recording error
// are joined.
func cleanupAndRecord(ctx context.Context, a *app.App, clk clock.Clock) (app.CleanupResult, error) {
	pool := a.ActivityMaintenance.Pool
	res, runErr := a.Cleanup(ctx, pool, clk)
	if err := recordCleanup(ctx, a, pool, res); err != nil {
		return res, errors.Join(runErr, err)
	}
	return res, runErr
}

// recordCleanup records admin:maintenance.cleanup (D64: jobs, deleted_rows;
// actor system) in its own transaction.
func recordCleanup(ctx context.Context, a *app.App, pool *pgxpool.Pool, res app.CleanupResult) error {
	p, err := activity.Properties(genactivity.AdminMaintenanceCleanupProperties{Jobs: append([]string{}, res.Jobs...), DeletedRows: res.DeletedRows})
	if err != nil {
		return err
	}
	return db.InTx(ctx, pool, func(tx pgx.Tx) error {
		return a.Recorder.Record(ctx, tx, activity.With(activity.Origin(ctx, authz.Subject{}), genactivity.AdminMaintenanceCleanup, p))
	})
}
