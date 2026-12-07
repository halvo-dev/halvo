package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/admin/health"
	"github.com/halvo/halvo/internal/panel/doctor"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/panel/setup"
	"github.com/halvo/halvo/internal/panel/tlsacme"
	"github.com/halvo/halvo/internal/shared/envfile"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/units"
)

// TASK-0116 (SPEC-0012 D19, D21, D23, D33): `halvo setup code`, `halvo
// master-key export`, `halvo doctor` and `halvo uninstall`.

const setupUsage = `  halvo setup code [--regenerate] [--dev]   (prints the setup URL, the one-time code and the certificate fingerprint to the terminal only)
  halvo master-key export --out FILE [--master-key-file PATH] [--dev]   (writes the master key 0600; never logged)
  halvo doctor [--json] [--dev]   (exit 0 ok, 1 warning, 2 failed)
  halvo uninstall [--purge]   (keeps /var/lib/halvo, the database and backups unless --purge)
`

// Environment of the automatic TLS (D21).
const (
	envTLSAuto       = config.EnvTLSAuto
	envTLSDir        = "HALVO_TLS_DIR"
	envACMEDir       = "HALVO_ACME_DIR"
	envACMEDirectory = "HALVO_ACME_DIRECTORY"
	envACMEEmail     = "HALVO_ACME_EMAIL"
	envHTTPListen    = "HALVO_HTTP_LISTEN"
	envDataDir       = "HALVO_DATA_DIR"
	defaultDataDir   = "/var/lib/halvo"
)

func envOr(env config.Env, name, def string) string {
	if env != nil {
		if v := env(name); v != "" {
			return v
		}
	}
	return def
}

// runSetupCode issues the setup code (D19, D45(7)): the URL never carries
// the code; the code and the fingerprint go to standard output only, never
// to the log.
func runSetupCode(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	var regenerate bool
	cfg, rest, err := parseAdmin("setup code", args, std, func(fs *flag.FlagSet) {
		fs.BoolVar(&regenerate, "regenerate", false, "revoke the current code and its sessions and issue a new one")
	})
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("unexpected arguments %q", rest)
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if cfg.PublicURL, err = resolvePublicURL(ctx, pool, std, cfg.PublicURL, cfg.Dev); err != nil {
		return err
	}
	svc, err := setup.New(setup.Deps{Pool: pool, Clock: std.Clock, Logger: logger})
	if err != nil {
		return err
	}
	code, expires, err := svc.IssueCode(ctx, regenerate)
	if err != nil {
		return err
	}
	logger.Info("setup code issued", "expires_at", expires.UTC().Format(time.RFC3339), "regenerated", regenerate)
	_, _ = fmt.Fprintf(std.Stdout, "Open the setup wizard: %s\n", setupURL(cfg.PublicURL))
	_, _ = io.WriteString(std.Stdout, "Setup code: "+code.Reveal()+" (valid until "+expires.UTC().Format(time.RFC3339)+")\n")
	// TASK-0323: the certificate the setup URL's host is served (an
	// additional self-signed pair for a later public host).
	// Without a public URL the host is "", which gets the main certificate.
	host := ""
	if cfg.PublicURL != nil {
		host = cfg.PublicURL.Hostname()
	}
	if fp, ok, err := tlsacme.SelfSignedFingerprintForHost(envOr(std.Env, envTLSDir, tlsacme.DefaultSelfSignedDir), host); err == nil && ok {
		_, _ = fmt.Fprintf(std.Stdout, "Certificate fingerprint (SHA-256): %s\n", fp)
		_, _ = io.WriteString(std.Stdout, "Your browser warns about the self-signed certificate; continue only if the fingerprint matches.\n")
	}
	_, _ = io.WriteString(std.Stdout, "The code is shown only here. `halvo setup code --regenerate` issues a new one.\n")
	return nil
}

func resolvePublicURL(ctx context.Context, pool *pgxpool.Pool, std IO, initial *url.URL, dev bool) (*url.URL, error) {
	svc, err := settings.New(pool, std.Clock, secret.Secret{}, settings.Env(std.Env), nil)
	if err != nil {
		return nil, err
	}
	// Read-only commands use the accepted origin. Only guarded app startup
	// may seed or publish a proposed installer/environment URL.
	return svc.PublicURL(ctx, nil, initial, dev)
}

// setupURL is https://<public host>/setup, or a placeholder for the
// server's address without HALVO_PUBLIC_URL.
func setupURL(public *url.URL) string {
	if public == nil || public.Host == "" {
		return "https://<this server's address>/setup"
	}
	u := url.URL{Scheme: "https", Host: public.Host, Path: "/setup"}
	return u.String()
}

// runMasterKeyExport writes the master key to --out (0600, O_EXCL,
// never through a symlink) and marks the wizard's master_key step
// confirmable (D33). The key never reaches the log or standard output.
func runMasterKeyExport(ctx context.Context, args []string, std IO, logger *slog.Logger) error {
	var out string
	cfg, rest, err := parseAdmin("master-key export", args, std, func(fs *flag.FlagSet) {
		fs.StringVar(&out, "out", "", "file to write the master key to (created 0600, must not exist)")
	})
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("unexpected arguments %q", rest)
	}
	if out == "" {
		return errors.New("master-key export: --out FILE is required")
	}
	// D33: `sudo halvo master-key export`; only root reads the real key,
	// so a non-root caller cannot confirm the step with another file (F5).
	if !cfg.Dev && !isRoot() {
		return errors.New("master-key export: run as root (sudo halvo master-key export --out FILE)")
	}
	master, err := keys.LoadMasterKey(cfg.MasterKeyFile)
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	svc, err := setup.New(setup.Deps{Pool: pool, Clock: std.Clock, Logger: logger})
	if err != nil {
		return err
	}
	if err := writeKeyFile(out, master.RevealBytes()); err != nil {
		return err
	}
	if err := svc.MarkMasterKeyExported(ctx); err != nil {
		// Without the mark the wizard would wait forever and a re-run
		// would stop at the existing file: remove it.
		_ = os.Remove(out)
		return fmt.Errorf("master-key export: the export could not be recorded, the file was removed again: %w", err)
	}
	logger.Info("master key exported", "os_user", osUser(std))
	_, _ = fmt.Fprintf(std.Stdout, "The master key was written to %s (mode 0600).\nStore it offline: anyone who has it can decrypt the panel's stored secrets.\n", out)
	return nil
}

func writeKeyFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the operator's --out path; O_EXCL never follows a symlink or overwrites
	if err != nil {
		return fmt.Errorf("master-key export: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return fmt.Errorf("master-key export: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return fmt.Errorf("master-key export: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("master-key export: %w", err)
	}
	return nil
}

func isRoot() bool { return os.Geteuid() == 0 }

// runDoctor prints the diagnostics report (D23) and returns its exit code.
func runDoctor(ctx context.Context, args []string, std IO, logger *slog.Logger) int {
	var asJSON bool
	cfg, rest, err := parseAdmin("doctor", args, std, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print the report as JSON (support)")
	})
	if err != nil || len(rest) > 0 {
		_, _ = io.WriteString(std.Stderr, "usage: halvo doctor [--json] [--dev]\n")
		return 2
	}
	in := doctor.Inputs{Now: std.Clock.Now, Statfs: health.Statfs, DataDir: envOr(std.Env, envDataDir, defaultDataDir),
		Service: systemctlState, SelfSignedDir: envOr(std.Env, envTLSDir, tlsacme.DefaultSelfSignedDir)}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err == nil {
		defer pool.Close()
		in.Pool = pool
		in.Mail = func(ctx context.Context) (mail.Status, bool, error) {
			st, err := settings.New(pool, std.Clock, secret.Secret{}, settings.Env(std.Env), nil)
			if err != nil {
				return mail.Status{}, false, err
			}
			d := &mail.Delivery{Pool: pool, Clock: std.Clock, Logger: logger, Settings: st}
			configured, err := d.Configured(ctx)
			if err != nil {
				return mail.Status{}, false, err
			}
			s, err := d.Status(ctx)
			return s, configured, err
		}
		if svc, err := setup.New(setup.Deps{Pool: pool, Clock: std.Clock, Logger: logger}); err == nil {
			in.Domain, _ = svc.Domain(ctx)
		}
		// SPEC-0013 D25(18): sizes follow the instance's app.units; an
		// unreadable setting keeps the binary default.
		if st, err := settings.New(pool, std.Clock, secret.Secret{}, settings.Env(std.Env), nil); err == nil {
			if v, err := st.String(ctx, nil, gensettings.AppUnits); err == nil {
				in.Units = units.Resolve("", v)
			}
		}
	} else {
		in.DBErr = err
	}
	in.Certificate, in.CertificateKind = servedCertificate(std.Env, in.Domain)
	report := doctor.Run(ctx, in)
	if asJSON {
		if err := report.WriteJSON(std.Stdout); err != nil {
			return 2
		}
	} else {
		report.WriteText(std.Stdout)
	}
	return report.ExitCode()
}

// servedCertificate reads the certificate the panel serves: the configured
// files, the ACME certificate of the domain, or the self-signed one.
func servedCertificate(env config.Env, domain string) ([]byte, string) {
	if p := envOr(env, config.EnvTLSCertFile, ""); p != "" {
		if data, err := os.ReadFile(p); err == nil { //nolint:gosec // the operator's HALVO_TLS_CERT_FILE
			return data, "file"
		}
	}
	if domain != "" {
		if data, err := os.ReadFile(filepath.Join(envOr(env, envACMEDir, tlsacme.DefaultCacheDir), domain+".crt")); err == nil { //nolint:gosec // the ACME cache directory; domain matched the setup pattern
			return data, "acme"
		}
	}
	if data, err := os.ReadFile(filepath.Join(envOr(env, envTLSDir, tlsacme.DefaultSelfSignedDir), "self-signed.crt")); err == nil {
		return data, "self-signed"
	}
	return nil, ""
}

func systemctlState(ctx context.Context) (string, error) {
	path, err := exec.LookPath("systemctl")
	if err != nil {
		return "", err
	}
	out, _ := exec.CommandContext(ctx, path, "is-active", "--", "halvo.service").Output() //nolint:gosec // systemctl from PATH, fixed arguments
	state := strings.TrimSpace(string(out))
	if state == "" {
		return "", errors.New("no state")
	}
	return state, nil
}

// Runner runs one external command of `halvo uninstall` (tests record
// them).
type Runner func(ctx context.Context, name string, args ...string) error

func execRunner(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // fixed programs of runUninstall; values only after -- (S-12)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
}

// uninstallDeps are the seams of runUninstall.
type uninstallDeps struct {
	run    Runner
	isRoot func() bool
	remove func(path string) error
	// readSecret reads one secret file (envfile.ReadSecret, D5/D69).
	readSecret func(path string) (secret.Secret, error)
	// exists reports a path (no symlink followed), readDir the names in a
	// directory and rmdir removes an empty directory (TASK-0263).
	exists  func(path string) bool
	readDir func(path string) ([]string, error)
	rmdir   func(path string) error
	// dpkgLock reports a process that holds the dpkg lock, sleep pauses
	// between two checks, lockWait bounds the wait (TASK-0263).
	dpkgLock func() (int, bool)
	sleep    func(context.Context, time.Duration)
	lockWait time.Duration
	// packageState reports dpkg's state of the halvo package (TASK-0283).
	packageState func(context.Context) pkgState
}

var defaultUninstall = uninstallDeps{run: execRunner, isRoot: isRoot, remove: os.RemoveAll,
	readSecret: func(p string) (secret.Secret, error) { return envfile.ReadSecret(p, "", maxCredentialFile) },
	exists:     func(p string) bool { _, err := os.Lstat(p); return err == nil },
	readDir: func(p string) ([]string, error) {
		entries, err := os.ReadDir(p)
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names, err
	},
	rmdir: os.Remove, dpkgLock: hostDpkgLock, sleep: waitFor, lockWait: dpkgLockWait,
	packageState: hostPackageState}

// maxCredentialFile bounds a credential file of uninstall (S-07).
const maxCredentialFile = 4096

// PurgeConfirmation is the text `halvo uninstall --purge` requires.
const PurgeConfirmation = "delete everything"

// Uninstalled paths (D23, TASK-0263). /etc/halvo is shared with a halvod on
// the same host (/etc/halvo/halvod.env, /etc/halvo/halvod-tls/): the purge
// deletes only the panel's own entries in it and the directory once empty.
var (
	purgeOwnPaths   = []string{"/var/lib/halvo", "/var/lib/halvo-update", "/var/log/halvo", "/var/log/halvo-install.log"}
	panelEtcDir     = "/etc/halvo"
	panelEtcEntries = []string{"halvo.env", "update.env", "backup-gateways"}
	// nodeEtcEntries are node.sh's and the halvod package's entries
	// (named as kept); nodeCredentials the node's files among the
	// credentials (SPEC-0014 D53: registry-auth for halvod.service).
	nodeEtcEntries  = []string{"halvod.env", "halvod-tls", "panel-trust"}
	nodeCredentials = []string{"registry-auth"}
)

// panelRoles are the roles the migrations create besides the two logins
// (00066_activity_settings.sql). They are cluster-wide, so the purge drops
// them by exact name only with a local database, after the database.
var panelRoles = []string{"halvo_activity_owner", "halvo_maintenance"}

// purgePaths are the existing paths a purge deletes, in order: the
// credentials last, so that a re-run after a partial purge still names the
// database (TASK-0263). With a node credential among them, the panel's
// credential files go one by one.
func purgePaths(deps uninstallDeps) []string {
	var out []string
	for _, p := range purgeOwnPaths {
		if deps.exists(p) {
			out = append(out, p)
		}
	}
	for _, name := range panelEtcEntries {
		if p := filepath.Join(panelEtcDir, name); deps.exists(p) {
			out = append(out, p)
		}
	}
	if !deps.exists(panelCredentials) {
		return out
	}
	names, err := deps.readDir(panelCredentials)
	if err != nil || !slices.ContainsFunc(names, func(n string) bool { return slices.Contains(nodeCredentials, n) }) {
		return append(out, panelCredentials)
	}
	for _, n := range names {
		if !slices.Contains(nodeCredentials, n) {
			out = append(out, filepath.Join(panelCredentials, n))
		}
	}
	return out
}

// keptNodeFiles are the node's existing files in /etc/halvo.
func keptNodeFiles(deps uninstallDeps) []string {
	var out []string
	for _, name := range nodeEtcEntries {
		if p := filepath.Join(panelEtcDir, name); deps.exists(p) {
			out = append(out, p)
		}
	}
	for _, name := range nodeCredentials {
		if p := filepath.Join(panelCredentials, name); deps.exists(p) {
			out = append(out, p)
		}
	}
	return out
}

// panelCredentials is the installer's LoadCredential= source directory
// (SPEC-0012 D42, D43; 0600 root): uninstall runs as root outside the
// unit, so it reads the database URLs there itself.
const panelCredentials = config.DefaultCredentialsDir

// credentialFile reads one credential of panelCredentials through the one
// secret-file reader (envfile.ReadSecret: no symlink, owner root, not
// readable by others, safe directories, bounded; TASK-0135 review L2), the
// trailing line break removed; "" when it is missing or refused.
func credentialFile(deps uninstallDeps, name string) string {
	s, err := deps.readSecret(filepath.Join(panelCredentials, name))
	if err != nil {
		return ""
	}
	b := s.RevealBytes()
	defer clear(b)
	return strings.TrimRight(string(b), "\r\n")
}

// purgeTarget is the local database and the logins a purge drops.
type purgeTarget struct {
	database, host string
	logins         []string
}

// databaseTarget reads the database and logins from the runtime and owner
// URLs (URL or key/value form). It refuses the system databases.
func databaseTarget(urls ...string) (purgeTarget, error) {
	var t purgeTarget
	for i, raw := range urls {
		if raw == "" {
			continue
		}
		cfg, err := pgx.ParseConfig(raw)
		if err != nil {
			return purgeTarget{}, errors.New("uninstall: the database URL cannot be parsed")
		}
		if i == 0 {
			t.database, t.host = cfg.Database, cfg.Host
		}
		if u := cfg.User; u != "" && u != "postgres" && !slices.Contains(t.logins, u) {
			t.logins = append(t.logins, u)
		}
	}
	switch {
	case t.database == "":
		return purgeTarget{}, errors.New("uninstall: no database is configured")
	case t.database == "postgres" || strings.HasPrefix(t.database, "template"):
		return purgeTarget{}, fmt.Errorf("uninstall: refusing to drop the system database %q", t.database)
	}
	return t, nil
}

func runUninstall(ctx context.Context, args []string, std IO, deps uninstallDeps) error {
	fs := flagSet("uninstall", std)
	purge := fs.Bool("purge", false, "also delete /var/lib/halvo, /etc/halvo and the local database (typed confirmation)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("uninstall: unexpected arguments")
	}
	if !deps.isRoot() {
		return errors.New("uninstall: run as root (sudo halvo uninstall)")
	}
	var target purgeTarget
	var paths []string
	if *purge {
		// The database is named before anything is removed (F6): from the
		// environment (HALVO_DATABASE_URL or its _FILE form, resolved by
		// Main), else from the installer's credentials (SPEC-0014 D5, D52:
		// no database URL is in /etc/halvo/halvo.env); unknown refuses.
		runtimeURL := envOr(std.Env, config.EnvDatabaseURL, "")
		if runtimeURL == "" {
			runtimeURL = credentialFile(deps, config.CredentialDatabaseURL)
		}
		ownerURL := credentialFile(deps, config.CredentialOwnerURL)
		paths = purgePaths(deps)
		var err error
		if target, err = databaseTarget(runtimeURL, ownerURL); err != nil {
			if len(paths) > 0 {
				return fmt.Errorf("%w; set %s to purge (nothing was removed)", err, config.EnvDatabaseURL)
			}
			// TASK-0263: a re-run after a complete purge (the credentials
			// go last, so none of the panel's paths is left either).
			return purgeNothingLeft(ctx, std, deps)
		}
		_, _ = io.WriteString(std.Stdout, "This deletes:\n")
		for _, p := range paths {
			_, _ = fmt.Fprintf(std.Stdout, "  %s\n", p)
		}
		_, _ = fmt.Fprintf(std.Stdout, "  the database %q and the roles %s", target.database, strings.Join(append(slices.Clone(target.logins), panelRoles...), ", "))
		if !localHost(target.host) {
			_, _ = fmt.Fprintf(std.Stdout, " (on %s: they are kept, only a local database is dropped)", target.host)
		}
		_, _ = io.WriteString(std.Stdout, "\nBackups in remote targets stay.\n")
		if kept := keptNodeFiles(deps); len(kept) > 0 {
			_, _ = fmt.Fprintf(std.Stdout, "Kept for the Halvo node on this host: %s.\n", strings.Join(kept, ", "))
		}
		_, _ = fmt.Fprintf(std.Stdout, "Type %q to continue: ", PurgeConfirmation)
		line, _ := bufio.NewReader(io.LimitReader(std.Stdin, 256)).ReadString('\n')
		if strings.TrimSpace(line) != PurgeConfirmation {
			return errors.New("uninstall: not confirmed; nothing was removed")
		}
	}
	mode := "--remove"
	if *purge {
		mode = "--purge"
	}
	if err := removePackage(ctx, std, deps, mode); err != nil {
		return err
	}
	if !*purge {
		_, _ = io.WriteString(std.Stdout, "Halvo is removed. Kept: /var/lib/halvo (master key, certificates), /etc/halvo, the database and every backup.\nRun `halvo uninstall --purge` from a reinstalled package to delete them.\n")
		return nil
	}
	dropped := false
	if localHost(target.host) {
		// The database first: the roles own its objects. Then the roles of
		// the migrations, which the owner login administers, then the
		// logins (TASK-0263 finding 4).
		steps := [][]string{{"runuser", "-u", "postgres", "--", "dropdb", "--if-exists", "--", target.database}}
		for _, role := range append(slices.Clone(panelRoles), target.logins...) {
			steps = append(steps, []string{"runuser", "-u", "postgres", "--", "dropuser", "--if-exists", "--", role})
		}
		for _, step := range steps {
			if err := deps.run(ctx, step[0], step[1:]...); err != nil {
				return fmt.Errorf("uninstall: %s: %w", strings.Join(step[4:], " "), err)
			}
		}
		dropped = true
	}
	for _, p := range paths {
		if err := deps.remove(p); err != nil {
			return fmt.Errorf("uninstall: remove %s: %w", p, err)
		}
	}
	// The directory shared with a node goes only once it is empty.
	_ = deps.rmdir(panelEtcDir)
	if dropped {
		_, _ = fmt.Fprintf(std.Stdout, "Halvo, its local data and the database %q are deleted. Backups in remote targets stay.\n", target.database)
	} else {
		_, _ = fmt.Fprintf(std.Stdout, "Halvo and its local data are deleted. The database %q on %s was not touched. Backups in remote targets stay.\n", target.database, target.host)
	}
	if kept := keptNodeFiles(deps); len(kept) > 0 {
		_, _ = fmt.Fprintf(std.Stdout, "The Halvo node's files stay: %s. Run halvod uninstall --purge to delete them.\n", strings.Join(kept, ", "))
	}
	return nil
}

// purgeNothingLeft finishes a purge that finds none of the panel's paths
// and no database URL: it only makes sure the unit and the package are gone
// (both idempotent) and says so.
func purgeNothingLeft(ctx context.Context, std IO, deps uninstallDeps) error {
	if err := removePackage(ctx, std, deps, "--purge"); err != nil {
		return err
	}
	_ = deps.rmdir(panelEtcDir)
	_, _ = fmt.Fprintf(std.Stdout, "Nothing left to purge: none of the panel's paths exists and no database is configured (set %s if a database is left to drop).\n", config.EnvDatabaseURL)
	return nil
}

// removePackage stops and disables halvo.service and removes or purges the
// package, skipping what dpkg says is already gone (TASK-0283): a re-run
// prints no systemd or dpkg complaint about a missing unit or package.
// When dpkg's state is unknown both steps run, as before.
func removePackage(ctx context.Context, std IO, deps uninstallDeps, mode string) error {
	state := pkgUnknown
	if deps.packageState != nil {
		state = deps.packageState(ctx)
	}
	if state == pkgAbsent || (state == pkgConfigFiles && mode == "--remove") {
		return nil
	}
	if state != pkgConfigFiles {
		// Stopping a unit that does not exist is not an error.
		_ = deps.run(ctx, "systemctl", "disable", "--now", "--", "halvo.service")
	}
	if err := runDpkg(ctx, deps, std.Stdout, mode, "--", "halvo"); err != nil {
		return fmt.Errorf("uninstall: dpkg %s halvo: %w", mode, err)
	}
	return nil
}

func localHost(h string) bool {
	if h == "" || h == "localhost" || strings.HasPrefix(h, "/") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
