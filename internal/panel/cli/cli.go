// Package cli implements the `halvo` command line (SPEC-0001 § CLI,
// P-BASE-10): migrate, user create, user set-password (SPEC-0005 § CLI),
// user disable-mfa and auth recover (SPEC-0009 D27, D45) and serve.
package cli

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/connlimit"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	gensettings "github.com/halvo/halvo/gen/settings"

	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/version"
)

// IO are the process streams and environment.
type IO struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Env    config.Env
	// Clock defaults to the wall clock (tests inject one).
	Clock clock.Clock
	// Hasher defaults to Argon2id (tests inject a counting one).
	Hasher auth.Hasher
	// Ready, if set, receives the listen address once serve listens.
	Ready func(addr string)
	// DefaultEnvFile is the env file read when --env-file is not given and
	// it exists (SPEC-0014 D52): config.DefaultEnvFile for the halvo
	// binary, "" (none) for tests.
	DefaultEnvFile string
	// DefaultCredentialsDir is the credential directory the commands that
	// read configuration use when $CREDENTIALS_DIRECTORY is not set and it
	// can be opened (TASK-0157 F2): config.DefaultCredentialsDir for the
	// halvo binary, "" (none) for tests.
	DefaultCredentialsDir string
	// logLevel is the level of Main's logger (HALVO_LOG_LEVEL, app.debug).
	logLevel *slog.LevelVar
	// openFiles raises the limit for open files and returns it; it defaults to
	// connlimit.RaiseNoFile (tests inject a limit).
	openFiles func() (uint64, error)
}

const usage = `usage:
  halvo migrate [--master-key-file PATH] [--backup-dir DIR] [--dev]
  halvo user create --username NAME --email EMAIL [--root-admin] [--dev]   (password on stdin)
  halvo user create --username NAME --email EMAIL --no-password [--root-admin] [--master-key-file PATH] [--dev]   (account setup mail)
  halvo user set-password [--dev] EMAIL   (password on stdin; twice on a terminal)
  halvo user disable-mfa [--dev] EMAIL   (removes every second factor, ends all sessions)
  halvo auth recover [--yes] [--dev] USERNAME   (removes the factors, prints a one-time recovery link)
` + adminCommandUsage + maintenanceUsage + setupUsage + `  halvo serve [--listen ADDR] [--tls-cert FILE --tls-key FILE] [--master-key-file PATH] [--log-dir DIR] [--dev]
  halvo health [--dev]   (exit 0 ok, 1 warning, 2 failed or stale)
  halvo health token rotate [--dev]   (prints the /health token once)
  halvo telemetry preview [--dev]   (prints what telemetry would send; sends nothing)
  halvo schedules run-due [--dev]   (queues due runs for the panel worker)
  halvo backups prune --older-than DURATION [--dev]   (reconciles overdue backup attempts, e.g. 6h)
  halvo recovery init|rotate [--accept-risk]
  halvo recover --repository R --recovery-file F [--password-fd N]
  halvo recover --profile F   (prints a panel profile; words on stdin)
  halvo backup-gateway-proxy --config F
  halvo backup-gateway-upstream --config F
  halvo backup-gateway-helper   (root: the gateway unit helper of halvo-gateway.service)
  halvo --version
Every command but version, update, recover and the backup gateways reads
/etc/halvo/halvo.env if it exists; --env-file PATH names another one and
--env-file= reads none (the process environment wins over the file).
"halvo nodes" and "halvo servers" are the same as "halvo node" and "halvo server".
  halvo version [--json]   (version, contract and built-in release key IDs)
  halvo update apply   (root: the self-update helper of halvo-update.service; also recovers an interrupted run)
  halvo update rollback [--restore-database]   (root: roll the last run back)
  halvo update resolve   (root: after repairing a rollback_failed run by hand)
`

// Main runs the command line and returns the exit code.
func Main(ctx context.Context, args []string, std IO) int {
	if std.Clock == nil {
		std.Clock = clock.System{}
	}
	// SPEC-0010 D18 (TASK-0092): app.debug raises the level to debug once
	// serve has read it; it never changes a response.
	level := new(slog.LevelVar)
	logger := slog.New(slog.NewJSONHandler(std.Stderr, &slog.HandlerOptions{Level: level}))
	std.logLevel = level
	if len(args) == 0 {
		_, _ = io.WriteString(std.Stderr, usage)
		return 2
	}
	var err error
	// SPEC-0014 D52, D5, D6 (TASK-0135): the env file, the K_FILE secrets
	// and the log level, before any command reads its configuration. The
	// owner URL in the process environment fails every such command (it is
	// only a credential, SPEC-0012 D43; review L4).
	if readsEnvFile(args) {
		var rest []string
		if rest, std.Env, err = loadEnvironment(args[1:], std); err != nil {
			logger.Error("halvo failed", "command", args[0], "error", err.Error())
			return 1
		}
		args = append(args[:1:1], rest...)
		// serve parses --log-level itself, which beats the variable (N2).
		if args[0] != "serve" {
			base, err := config.ParseLogLevel(std.Env(config.EnvLogLevel))
			if err != nil {
				logger.Error("halvo failed", "command", args[0], "error", err.Error())
				return 1
			}
			level.Set(base)
		}
	}
	// TASK-0068 R5: every command drops the owner URL from its process
	// environment, so no child process (restic, the gateways) inherits it;
	// the commands that read configuration have refused it above.
	_ = os.Unsetenv(config.EnvDatabaseOwnerURL)
	// `halvo nodes ...` and `halvo servers ...` are the singular commands.
	switch args[0] {
	case "nodes", "servers":
		args = append([]string{strings.TrimSuffix(args[0], "s")}, args[1:]...)
	}
	switch {
	case args[0] == "--version" || args[0] == "-version":
		_, _ = fmt.Fprintln(std.Stdout, version.String("halvo"))
		return 0
	// SPEC-0012 D32, D45(3), D10–D12 (TASK-0114).
	case args[0] == "version":
		err = runVersion(args[1:], std)
	case args[0] == "update" && len(args) > 1 && (args[1] == "apply" || args[1] == "rollback" || args[1] == "resolve"):
		err = runUpdate(ctx, args[1], args[2:], std)
	case args[0] == "recovery" && len(args) > 1 && (args[1] == "init" || args[1] == "rotate"):
		err = runRecovery(ctx, args[2:], std, logger, args[1] == "rotate")
	case args[0] == "recover":
		err = runRecover(ctx, args[1:], std)
	// SPEC-0010 D59 (TASK-0543).
	case args[0] == "telemetry" && len(args) > 1 && args[1] == "preview":
		err = runTelemetryPreview(ctx, args[2:], std, logger)
	case args[0] == "schedules" && len(args) > 1 && args[1] == "run-due":
		err = runDueSchedules(ctx, args[2:], std, logger)
	case args[0] == "backups" && len(args) > 1 && args[1] == "prune":
		err = runBackupPrune(ctx, args[2:], std, logger)
	case args[0] == "backup-gateway-upstream":
		err = runGatewayUpstream(ctx, args[1:], std)
	// SPEC-0012 D55 (TASK-0157 F3).
	case args[0] == "backup-gateway-helper":
		err = runGatewayHelper(ctx, args[1:], std, logger, defaultGatewayHelper)
	case args[0] == "backup-gateway-proxy":
		err = runGatewayProxy(ctx, args[1:], std, logger)
	case args[0] == "migrate":
		err = runMigrate(ctx, args[1:], std, logger)
	case args[0] == "user" && len(args) > 1 && args[1] == "create":
		err = runUserCreate(ctx, args[2:], std, logger)
	case args[0] == "user" && len(args) > 1 && args[1] == "set-password":
		err = runSetPassword(ctx, args[2:], std, logger)
	case args[0] == "user" && len(args) > 1 && args[1] == "disable-mfa":
		err = runDisableMfa(ctx, args[2:], std, logger)
	case args[0] == "auth" && len(args) > 1 && args[1] == "recover":
		err = runAuthRecover(ctx, args[2:], std, logger)
	// SPEC-0010 D15 (TASK-0092): the admin commands.
	case args[0] == "user" && len(args) > 1 && args[1] == "list":
		err = runUserList(ctx, args[2:], std, logger)
	case args[0] == "user" && len(args) > 1 && args[1] == "delete":
		err = runUserDelete(ctx, args[2:], std, logger)
	case args[0] == "user" && len(args) > 1 && args[1] == "set-root":
		err = runUserSetRoot(ctx, args[2:], std, logger)
	case args[0] == "node" && len(args) > 1 && args[1] == "list":
		err = runNodeList(ctx, args[2:], std, logger)
	case args[0] == "node" && len(args) > 1 && args[1] == "create":
		err = runNodeCreate(ctx, args[2:], std, logger)
	case args[0] == "node" && len(args) > 1 && args[1] == "token":
		err = runNodeToken(ctx, args[2:], std, logger)
	// SPEC-0014 D24 (TASK-0135): node configure and the on-demand cleanup.
	case args[0] == "node" && len(args) > 1 && args[1] == "update":
		err = runNodeUpdate(ctx, args[2:], std, logger)
	case args[0] == "maintenance" && len(args) > 1 && args[1] == "cleanup":
		err = runMaintenanceCleanup(ctx, args[2:], std, logger)
	case args[0] == "server" && len(args) > 1 && args[1] == "power":
		err = runServerPower(ctx, args[2:], std, logger)
	case args[0] == "info":
		err = runInfo(ctx, args[1:], std, logger)
	case args[0] == "serve":
		err = runServe(ctx, args[1:], std, logger)
	// SPEC-0010 D15, D35, D50 (TASK-0093).
	case args[0] == "health" && len(args) > 2 && args[1] == "token" && args[2] == "rotate":
		err = runHealthTokenRotate(ctx, args[3:], std, logger)
	case args[0] == "health" && (len(args) == 1 || args[1] != "token"):
		return runHealth(ctx, args[1:], std)
	// SPEC-0012 D19, D23, D33 (TASK-0116).
	case args[0] == "setup" && len(args) > 1 && args[1] == "code":
		err = runSetupCode(ctx, args[2:], std, logger)
	case args[0] == "master-key" && len(args) > 1 && args[1] == "export":
		err = runMasterKeyExport(ctx, args[2:], std, logger)
	case args[0] == "doctor":
		return runDoctor(ctx, args[1:], std, logger)
	case args[0] == "uninstall":
		err = runUninstall(ctx, args[1:], std, defaultUninstall)
	default:
		_, _ = io.WriteString(std.Stderr, usage)
		return 2
	}
	if errors.Is(err, flag.ErrHelp) {
		return 2
	}
	if err != nil {
		logger.Error("halvo failed", "command", args[0], "error", err.Error())
		return 1
	}
	return 0
}

func flagSet(name string, std IO) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(std.Stderr)
	return fs
}

func runMigrate(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	cfg, err := config.ParseMigrate(args, std.Env, flagSet("migrate", std))
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	// SPEC-0012 D45(3) (TASK-0114): a database a newer release migrated is
	// refused before anything else; --backup-dir dumps first (D14).
	if err := migrations.CheckNotNewer(ctx, pool); err != nil {
		return err
	}
	dump := ""
	if cfg.BackupDir != "" {
		if dump, err = backupBeforeMigrate(ctx, pool, cfg, std.Clock.Now(), logger); err != nil {
			return err
		}
	}
	if err := migrateWithRoles(ctx, pool, cfg.OwnerURL, logger); err != nil {
		return err
	}
	if err := keys.Bootstrap(ctx, pool, cfg.MasterKeyFile, std.Clock, logger); err != nil {
		return err
	}
	if dump != "" {
		// Old dumps that stay are no reason to keep the panel down.
		removed, err := pruneDumps(cfg.BackupDir, dump, migrations.Latest())
		if err != nil {
			logger.Warn("old database backups not removed", "directory", cfg.BackupDir, "error", err)
		}
		if removed > 0 {
			logger.Info("old database backups removed", "directory", cfg.BackupDir, "count", removed)
		}
	}
	logger.Info("migrate done")
	return nil
}

// migrateWithRoles applies the migrations (SPEC-0008 D62): with an owner
// connection on it, then the runtime grants for the login of pool;
// without one on pool itself, warning about the residual append-only
// escalation of a single-login install.
func migrateWithRoles(ctx context.Context, pool *pgxpool.Pool, ownerURL secret.Secret, logger *slog.Logger) error {
	if ownerURL.IsZero() {
		if err := migrations.Apply(ctx, pool, logger); err != nil {
			return err
		}
		warnAppendOnlyResidual(ctx, pool, logger)
		return nil
	}
	owner, err := db.Open(ctx, ownerURL)
	if err != nil {
		return errors.New("migrate: cannot open the owner connection (HALVO_DATABASE_OWNER_URL)")
	}
	defer owner.Close()
	if err := migrations.Apply(ctx, owner, logger); err != nil {
		return err
	}
	var runtime string
	if err := pool.QueryRow(ctx, "SELECT current_user").Scan(&runtime); err != nil {
		return fmt.Errorf("migrate: runtime login: %w", err)
	}
	if err := migrations.GrantRuntime(ctx, owner, runtime); err != nil {
		return err
	}
	warnAppendOnlyResidual(ctx, pool, logger)
	return nil
}

// warnAppendOnlyResidual logs the D62 residual (there is no `halvo doctor`
// yet; the panel logs the same warning at startup).
func warnAppendOnlyResidual(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) {
	residual, err := migrations.AppendOnlyResidual(ctx, pool)
	if err != nil {
		logger.WarnContext(ctx, "Activity append-only check failed", "error", err.Error())
		return
	}
	if residual != "" {
		logger.WarnContext(ctx, migrations.ResidualWarning(residual))
	}
}

// readPassword reads the password from stdin: one line of at most
// auth.PasswordMaxBytes bytes; the line ending is removed.
func readPassword(r io.Reader) (secret.Secret, error) {
	if r == nil {
		return secret.Secret{}, errors.New("no password on stdin")
	}
	br := bufio.NewReaderSize(io.LimitReader(r, auth.PasswordMaxBytes+3), auth.PasswordMaxBytes+3)
	line, err := br.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return secret.Secret{}, errors.New("cannot read the password from stdin")
	}
	line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if line == "" {
		return secret.Secret{}, errors.New("no password on stdin")
	}
	return secret.New(line), nil
}

func runUserCreate(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	cfg, err := config.ParseUserCreate(args, std.Env, flagSet("user create", std))
	if err != nil {
		return err
	}
	var password secret.Secret
	if !cfg.NoPassword {
		if password, err = readPassword(std.Stdin); err != nil {
			return err
		}
		if err := auth.ValidatePassword(password); err != nil {
			return err
		}
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	// Only --no-password queues an auth mail, whose setup link the master
	// key encrypts (SPEC-0008 D35); a password account needs no key.
	var master secret.Secret
	if cfg.NoPassword {
		if master, err = keys.LoadMasterKey(cfg.MasterKeyFile); err != nil {
			return err
		}
	}
	svc, err := auth.NewService(pool, std.Clock, std.Hasher, logger)
	if err != nil {
		return err
	}
	// SPEC-0008 D5: admin:user.create (source cli) with the outbox
	// writers of serve (TASK-0072).
	act, err := app.NewCLIActivity(ctx, pool, std.Clock, master, settings.Env(std.Env), logger)
	if err != nil {
		return err
	}
	svc.SetRecorder(act.Recorder)
	var u auth.User
	if cfg.NoPassword {
		// TASK-0072 AC-2: a setup-pending account through
		// auth.Service.CreateUserPasswordless; the account_setup mail is
		// queued in the same transaction and sent once serve runs with SMTP
		// configured.
		svc.SetMailer(act.Mailer)
		err = db.InTx(ctx, pool, func(tx pgx.Tx) error {
			var err error
			u, err = svc.CreateUserPasswordless(ctx, tx, auth.PasswordlessUser{
				Username: cfg.Username, Email: cfg.Email, RootAdmin: cfg.RootAdmin,
				Source: auth.SourceCLI, Actor: genactivity.Actor{Kind: genactivity.SystemActor},
			})
			return err
		})
	} else {
		u, err = svc.CreateUser(ctx, cfg.Username, cfg.Email, password, cfg.RootAdmin)
	}
	if err != nil {
		return err
	}
	setupPending := cfg.NoPassword
	logger.Info("user created", "user_id", u.ID, "username", u.Username, "root_admin", u.RootAdmin, "setup_pending", setupPending)
	if setupPending {
		configured, err := act.Mailer.Configured(ctx)
		if err != nil {
			return err
		}
		if !configured {
			_, _ = io.WriteString(std.Stderr, "No SMTP server is configured yet: the account setup mail is sent once mail is set up; until then, set a password with `halvo user set-password`.\n")
		}
	}
	_, _ = fmt.Fprintln(std.Stdout, u.ID)
	return nil
}

// runSetPassword sets a user's password (SPEC-0005 D17, P-BASE-10): the
// password comes from stdin only (twice and without echo on a terminal,
// once otherwise), never from an argument (S-12, S-13); the change clears
// setup_pending and revokes like a password change.
func runSetPassword(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	cfg, err := config.ParseSetPassword(args, std.Env, flagSet("user set-password", std))
	if err != nil {
		return err
	}
	password, err := readNewPassword(std)
	if err != nil {
		return err
	}
	if err := auth.ValidatePassword(password); err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	svc, err := app.NewAccounts(pool, std.Clock, std.Hasher, logger)
	if err != nil {
		return err
	}
	if err := svc.SetPassword(ctx, cfg.Email, password); err != nil {
		if errors.Is(err, auth.ErrUserNotFound) {
			return errors.New("no user has this email address")
		}
		return err
	}
	_, _ = io.WriteString(std.Stdout, "password set\n")
	return nil
}

// serveEnv is the settings environment of serve (SPEC-0010 D18,
// TASK-0092): the process environment, with the backup throttle flags
// given explicitly as the locks of backups.throttle_limit and
// backups.throttle_period (the flag wins over the variable).
func serveEnv(cfg config.Serve, env config.Env) settings.Env {
	limit, _ := gensettings.Describe(gensettings.BackupsThrottleLimit)
	period, _ := gensettings.Describe(gensettings.BackupsThrottlePeriod)
	envThrottleLimit, envThrottlePeriod := limit.Env, period.Env
	return func(name string) string {
		switch {
		case name == envThrottleLimit && cfg.BackupThrottleLimitSet:
			return strconv.Itoa(cfg.BackupThrottleLimit)
		case name == envThrottlePeriod && cfg.BackupThrottlePeriodSet:
			return strconv.FormatInt(int64(cfg.BackupThrottlePeriod/time.Second), 10)
		}
		return env(name)
	}
}

// recoveryAccounts is the auth service of the CLI's recovery commands: the
// revocation log of NewAccounts and the Recorder of serve's outbox
// writers, so the removal revokes every session and credential of the user
// and its admin event is recorded (SPEC-0009 D27, D45). It uses the runtime
// login (HALVO_DATABASE_URL), never the owner connection.
func recoveryAccounts(ctx context.Context, pool *pgxpool.Pool, std IO, logger *slog.Logger) (*auth.Service, error) {
	svc, err := app.NewAccounts(pool, std.Clock, std.Hasher, logger)
	if err != nil {
		return nil, err
	}
	act, err := app.NewCLIActivity(ctx, pool, std.Clock, secret.Secret{}, settings.Env(std.Env), logger)
	if err != nil {
		return nil, err
	}
	svc.SetRecorder(act.Recorder)
	return svc, nil
}

// runDisableMfa removes every second factor of a user (SPEC-0009 D27,
// P-BASE-10): TOTP, email MFA, passkeys and recovery codes; every session
// and credential of the user is revoked and admin:user.mfa-disabled is
// recorded with actor system.
func runDisableMfa(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	cfg, err := config.ParseDisableMfa(args, std.Env, flagSet("user disable-mfa", std))
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	svc, err := recoveryAccounts(ctx, pool, std, logger)
	if err != nil {
		return err
	}
	if err := svc.DisableMfa(ctx, cfg.Email); err != nil {
		if errors.Is(err, auth.ErrNoSuchAccount) {
			return errors.New("no user has this email address")
		}
		return err
	}
	// SPEC-0009 D97: the OS user that ran it is recorded (the frozen
	// admin:user.mfa-disabled event has no properties).
	logger.Info("second factors removed by halvo user disable-mfa", "os_user", osUser(std))
	_, _ = io.WriteString(std.Stdout, "second factors removed; every session of the user was signed out\n")
	return nil
}

// runAuthRecover is the local account recovery (SPEC-0009 D45, D80,
// AC-19): it refuses without a terminal unless --yes, asks on a terminal,
// then removes the user's factors, ends every session and prints the
// one-time link <public URL>/recover#token=<ticket> once on stdout (the
// ticket only in the fragment; never logged). The OS user that ran it is
// recorded in admin:user.recovered.
func runAuthRecover(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	cfg, err := config.ParseAuthRecover(args, std.Env, flagSet("auth recover", std))
	if err != nil {
		return err
	}
	if !cfg.Yes {
		tty, ok := std.Stdin.(terminal)
		if !ok || !isTerminal(tty) {
			return errors.New("auth recover needs a terminal to confirm; pass --yes to confirm without one")
		}
		_, _ = fmt.Fprintf(std.Stderr, "This removes every second factor of %q, signs out all of its sessions and prints a one-time recovery link. Continue? [y/N] ", cfg.Username)
		line, _ := bufio.NewReader(std.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return errors.New("recovery canceled")
		}
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	svc, err := recoveryAccounts(ctx, pool, std, logger)
	if err != nil {
		return err
	}
	publicURL, err := resolvePublicURL(ctx, pool, std, cfg.PublicURL, cfg.Dev)
	if err != nil {
		return err
	}
	ticket, err := svc.Recover(ctx, cfg.Username, osUser(std))
	if err != nil {
		if errors.Is(err, auth.ErrNoSuchAccount) {
			return errors.New("no user has this username")
		}
		return err
	}
	link := auth.RecoveryLink(publicURL, ticket)
	_, _ = io.WriteString(std.Stderr, "Open this link within 15 minutes to set a new password (it works once):\n")
	_, _ = io.WriteString(std.Stdout, link.Reveal()+"\n")
	return nil
}

// osUser is the OS account running the command (admin:user.recovered).
func osUser(std IO) string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if std.Env != nil {
		if u := std.Env("USER"); u != "" {
			return u
		}
	}
	return "unknown"
}

// readNewPassword reads the new password: on a terminal it prompts twice on
// stderr with echo off and both entries must match; otherwise one line.
func readNewPassword(std IO) (secret.Secret, error) {
	tty, ok := std.Stdin.(terminal)
	if !ok || !isTerminal(tty) {
		return readPassword(std.Stdin)
	}
	restore := noEcho(tty)
	defer restore()
	br := bufio.NewReader(std.Stdin)
	_, _ = io.WriteString(std.Stderr, "New password: ")
	first, err := readPassword(lineReader{br})
	_, _ = io.WriteString(std.Stderr, "\n")
	if err != nil {
		return secret.Secret{}, err
	}
	_, _ = io.WriteString(std.Stderr, "Repeat the password: ")
	second, err := readPassword(lineReader{br})
	_, _ = io.WriteString(std.Stderr, "\n")
	if err != nil {
		return secret.Secret{}, err
	}
	if first.Reveal() != second.Reveal() {
		return secret.Secret{}, errors.New("the passwords do not match")
	}
	return first, nil
}

// lineReader hands readPassword exactly one line of a shared reader.
type lineReader struct{ br *bufio.Reader }

func (l lineReader) Read(p []byte) (int, error) {
	line, err := l.br.ReadSlice('\n')
	n := copy(p, line)
	if err == nil {
		return n, io.EOF
	}
	return n, err
}

func runServe(ctx context.Context, args []string, std IO, _ *slog.Logger) error {
	cfg, err := config.ParseServe(args, std.Env, flagSet("serve", std))
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	// SPEC-0012 D45(3) (TASK-0114): never serve a newer schema.
	if err := migrations.CheckNotNewer(ctx, pool); err != nil {
		return err
	}
	// Fails closed: a missing master key with encrypted data never creates
	// a new key; serve never generates key material.
	signing, err := keys.LoadSigning(ctx, pool, cfg.MasterKeyFile)
	if err != nil {
		return err
	}
	master, err := keys.LoadMasterKey(cfg.MasterKeyFile)
	if err != nil {
		return err
	}
	// SPEC-0010 D12, D34, D50 (TASK-0093): the daily log files and the
	// redaction of every record, on standard error too.
	logger, adminOpts, closeLogs, err := serveLogging(cfg, pool, std)
	if err != nil {
		return err
	}
	defer closeLogs()
	a, err := app.New(app.Options{
		PanelListeners: []string{cfg.Listen},
		Pool:           pool, Clock: std.Clock, Logger: logger, PublicURL: cfg.PublicURL, Dev: cfg.Dev,
		Signing: signing, Master: master, Hasher: std.Hasher, Workers: db.RiverWorkers, Env: serveEnv(cfg, std.Env),
		BackupRuntime: backups.RuntimeOptions{ResticPath: cfg.ResticPath, GatewayDirectory: cfg.BackupGatewayDirectory, GatewayStateDirectory: cfg.BackupGatewayStateDirectory},
		Admin:         adminOpts,
		StateDir:      cfg.StateDir,
		Updates:       app.UpdateOptions{CheckOnStart: true},
	})
	if err != nil {
		return err
	}
	// App startup accepts the proposed origin under the D58 guards before
	// listener TLS/redirect configuration uses it.
	if cfg.PublicURL, err = a.Settings.PublicURL(ctx, nil, cfg.PublicURL, cfg.Dev); err != nil {
		return err
	}
	if err := a.Backups.VerifyRuntime(ctx); err != nil {
		return err
	}
	if debug, err := a.Settings.Bool(ctx, nil, gensettings.AppDebug); err != nil {
		return err
	} else if debug && std.logLevel != nil {
		std.logLevel.Set(slog.LevelDebug)
		logger.Info("app.debug is on: debug logging")
	}
	var tlsConfig *tls.Config
	if cfg.TLSCertFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.TLSCertFile, cfg.TLSKeyFile)
		if err != nil {
			return fmt.Errorf("serve: TLS certificate: %w", err)
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	// SPEC-0012 D21 (TASK-0116): without certificate files, the automatic
	// TLS (self-signed, ACME for the setup domain) when HALVO_TLS_AUTO is on.
	// SPEC-0014 D3 (TASK-0135): RLIMIT_NOFILE soft to hard; the HTTP
	// listeners together are capped at 40 % of it (review M1: the
	// ACME/redirect listener takes its share of the same cap).
	if std.openFiles == nil {
		std.openFiles = connlimit.RaiseNoFile
	}
	nofile, err := std.openFiles()
	if err != nil {
		return fmt.Errorf("serve: RLIMIT_NOFILE: %w", err)
	}
	mainCap, redirectCap := connCap(nofile), 0
	if tlsConfig == nil && autoTLSOn(std) {
		mainCap, redirectCap = splitCap(mainCap)
	}
	trusted := trustedProxies(ctx, a.Settings, std.Clock)
	if tlsConfig == nil {
		auto, stopAuto, err := autoTLS(ctx, a, std, logger, cfg.PublicURL, cfg.Listen, redirectCap, trusted.has)
		if err != nil {
			return fmt.Errorf("serve: automatic TLS: %w", err)
		}
		defer stopAuto()
		tlsConfig = auto
	}
	if err := a.Jobs.Start(ctx); err != nil {
		return fmt.Errorf("serve: start jobs: %w", err)
	}
	defer func() {
		start := time.Now()
		if err := stopJobs(ctx, a.Jobs, 10*time.Second, 15*time.Second); err != nil {
			logger.Error("job shutdown did not complete", "error", err)
		}
		logger.Info("panel jobs stopped", "duration", time.Since(start).Round(time.Millisecond).String())
	}()
	raw, err := listen(ctx, cfg.Listen)
	if err != nil {
		return err
	}
	srv, ln, err := panelServer(raw, mainCap, trusted.has, httpserver.Config{Handler: a.Handler, TLSConfig: tlsConfig, Dev: cfg.Dev, Logger: logger,
		RequestBuffer: httpserver.PanelRequestBuffer, ConnectionBuffer: httpserver.PanelConnectionBuffer})
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }()
	logger.Info("panel connection cap", "rlimit_nofile", nofile, "https_connections", ln.Cap(), "redirect_connections", redirectCap,
		"per_source", ln.PerKey(), "per_trusted_proxy", perProxy(ln.Cap()))
	// Bind first so an ephemeral listener is protected by its actual port.
	protectionConfig := databases.ProtectedConfig{Listeners: []string{ln.Addr().String()}, PublicURL: cfg.PublicURL, DSNEndpoints: []databases.Endpoint{{Host: pool.Config().ConnConfig.Host, Port: pool.Config().ConnConfig.Port}}}
	for _, fallback := range pool.Config().ConnConfig.Fallbacks {
		protectionConfig.DSNEndpoints = append(protectionConfig.DSNEndpoints, databases.Endpoint{Host: fallback.Host, Port: fallback.Port})
	}
	a.Databases.Client.Protection = func(ctx context.Context) (databases.Protection, error) {
		current := protectionConfig
		var err error
		if current.PublicURL, err = a.Settings.PublicURL(ctx, nil, cfg.PublicURL, cfg.Dev); err != nil {
			return databases.Protection{}, err
		}
		return databases.DiscoverProtection(ctx, pool, current)
	}
	if err := a.NodeSettings.RefreshProtection(ctx); err != nil {
		logger.WarnContext(ctx, "Database host protection unavailable; database host dials remain blocked")
	}
	if err := a.NodeSettings.BumpOnStart(ctx); err != nil {
		return fmt.Errorf("serve: initialize node settings revisions: %w", err)
	}
	// Before the first request, so that a restored database never shows
	// telemetry as on. Without this, nothing is sent either.
	if err := a.Telemetry.Settle(ctx); err != nil {
		logger.WarnContext(ctx, "Telemetry could not be checked; the next look is in a minute", "error", err)
	}
	logger.Info("panel listening", "addr", ln.Addr().String(), "public_url", cfg.PublicURL.String(), "dev", cfg.Dev)
	if std.Ready != nil {
		std.Ready(ln.Addr().String())
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		// TASK-0301: the NodeLink streams close first, so the server stops
		// within its in-flight requests instead of the whole grace.
		stopServing(ctx, srv, a.Registry, shutdownGrace, logger)
		return nil
	}
}
