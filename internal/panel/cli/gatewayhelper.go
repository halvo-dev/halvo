package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/panel/backups/gatewayctl"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/secret"
)

// gatewayHelperDeps are the seams of `halvo backup-gateway-helper`.
type gatewayHelperDeps struct {
	isRoot    func() bool
	halvoUID  func() (uid, gid int, err error)
	systemctl func(ctx context.Context, args ...string) error
	// helper carries the directories (zero: the fixed layout).
	helper gatewayctl.Helper
}

var defaultGatewayHelper = gatewayHelperDeps{isRoot: isRoot, halvoUID: lookupHalvoUID, systemctl: execSystemctl}

func lookupHalvoUID() (uid, gid int, err error) {
	u, err := user.Lookup("halvo")
	if err != nil {
		return 0, 0, fmt.Errorf("gateway helper: the panel user: %w", err)
	}
	if uid, err = strconv.Atoi(u.Uid); err != nil {
		return 0, 0, err
	}
	gid, err = strconv.Atoi(u.Gid)
	return uid, gid, err
}

// execSystemctl runs systemctl with fixed verbs and validated unit names
// (gatewayctl builds them; a unit name always follows "--").
func execSystemctl(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemctl")
	cmd.Args = append(cmd.Args, args...)
	// The output names only units and systemd's own messages; it is cut.
	if out, err := cmd.CombinedOutput(); err != nil {
		if len(out) > 512 {
			out = out[:512]
		}
		return fmt.Errorf("systemctl %s: %w: %s", args[0], err, strings.ToValidUTF8(string(out), ""))
	}
	return nil
}

// runGatewayHelper is `halvo backup-gateway-helper` (SPEC-0012 D55), the
// root helper of halvo-gateway.service: it handles the queued gateway unit
// requests. It reads only the runtime database URL credential
// ($CREDENTIALS_DIRECTORY/database-url, LoadCredential=), never halvo.env.
func runGatewayHelper(ctx context.Context, args []string, std IO, logger *slog.Logger, deps gatewayHelperDeps) error {
	fs := flagSet("backup-gateway-helper", std)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if !deps.isRoot() {
		return errors.New("backup-gateway-helper: run as root (halvo-gateway.service)")
	}
	uid, gid, err := deps.halvoUID()
	if err != nil {
		return err
	}
	url, err := config.ReadCredential(std.Env, config.CredentialDatabaseURL)
	if err != nil {
		return err
	}
	if url == "" {
		return errors.New("backup-gateway-helper: the credential " + config.CredentialDatabaseURL + " is missing ($CREDENTIALS_DIRECTORY)")
	}
	pool, err := db.Open(ctx, secret.New(url))
	if err != nil {
		return err
	}
	defer pool.Close()
	h := deps.helper
	h.HalvoUID, h.HalvoGID, h.Lookup, h.Systemctl, h.Logger = uid, gid, gatewayctl.PoolLookup(pool), deps.systemctl, logger
	return h.Run(ctx)
}
