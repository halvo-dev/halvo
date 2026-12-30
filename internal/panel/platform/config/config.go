// Package config holds the names and defaults of the panel's bootstrap
// settings (SPEC-0001 § CLI; 06 §1). Flags override the environment; the
// environment comes from the process and the env file /etc/halvo/halvo.env
// (SPEC-0014 D52, LoadEnvFile), secrets from K_FILE files or systemd
// credentials (D5, ResolveSecretFiles, ReadCredential).
package config

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/secret"
)

// Environment variables.
const (
	EnvDatabaseURL   = "HALVO_DATABASE_URL"
	EnvMasterKeyFile = "HALVO_MASTER_KEY_FILE"
	EnvPublicURL     = "HALVO_PUBLIC_URL"
	// EnvInitialPublicURL is the installer's one-time DB seed, not a lock.
	EnvInitialPublicURL = "HALVO_INITIAL_PUBLIC_URL"
	// EnvInitialUpdateChannel seeds the update channel during initial setup without locking it.
	EnvInitialUpdateChannel = "HALVO_INITIAL_UPDATE_CHANNEL"
	EnvListen               = "HALVO_LISTEN"
	EnvTLSCertFile          = "HALVO_TLS_CERT_FILE"
	EnvTLSKeyFile           = "HALVO_TLS_KEY_FILE"
	// EnvTLSAuto turns on serve's automatic TLS (SPEC-0012 D21).
	EnvTLSAuto = "HALVO_TLS_AUTO"
)

// TLSAuto reports HALVO_TLS_AUTO (SPEC-0012 D21); a value that is not a
// boolean is off.
func TLSAuto(env Env) bool {
	if env == nil {
		return false
	}
	on, _ := strconv.ParseBool(env(EnvTLSAuto))
	return on
}

// EnvDatabaseOwnerURL is the optional owner connection (setting
// database.owner_url, SPEC-0008 D62): migrations and role setup run on it,
// so the runtime login of HALVO_DATABASE_URL never owns the schema or holds
// ADMIN on halvo_activity_owner. A secret; never logged.
const EnvDatabaseOwnerURL = "HALVO_DATABASE_OWNER_URL"

// Defaults.
const (
	DefaultMasterKeyFile = "/var/lib/halvo/panel/master.key"
	DefaultListen        = ":8443"
	// DefaultLogDir is the panel log directory (SPEC-0010 D12, D50).
	DefaultLogDir = "/var/log/halvo"
)

// EnvLogDir is the panel log directory (SPEC-0010 D50).
const EnvLogDir = "HALVO_LOG_DIR"

// The backup runtime paths of serve (SPEC-0006).
const (
	EnvResticPath                  = "HALVO_RESTIC_PATH"
	EnvBackupGatewayDirectory      = "HALVO_BACKUP_GATEWAY_DIRECTORY"
	EnvBackupGatewayStateDirectory = "HALVO_BACKUP_GATEWAY_STATE_DIRECTORY"
)

// Env reads an environment variable.
type Env func(string) string

// Common are the settings every subcommand has.
type Common struct {
	DatabaseURL secret.Secret
	Dev         bool
}

// Migrate are the settings of `halvo migrate`.
type Migrate struct {
	Common
	MasterKeyFile string
	// OwnerURL is the optional owner connection (D62); zero means a
	// single-login install. Only migrate reads it (TASK-0068 R5): serve
	// and the other subcommands never hold the owner credential, even
	// when the variable is set in their environment.
	OwnerURL secret.Secret
	// BackupDir, if set, receives a pg_dump -Fc of the database before
	// migrating (--backup-dir, SPEC-0012 D14, D45(3)).
	BackupDir string
}

// UserCreate are the settings of `halvo user create`.
type UserCreate struct {
	Common
	Username  string
	Email     string
	RootAdmin bool
	// NoPassword creates a setup-pending account without a password
	// (SPEC-0008 D17, TASK-0072): no password is read, the account_setup
	// mail is queued. It needs the master key (MasterKeyFile), which
	// encrypts the mail's setup link (D35).
	NoPassword    bool
	MasterKeyFile string
}

// Serve are the settings of `halvo serve`.
type Serve struct {
	BackupThrottleLimit  int
	BackupThrottlePeriod time.Duration
	// BackupThrottleLimitSet and BackupThrottlePeriodSet report the flags
	// given explicitly: they lock backups.throttle_limit and
	// backups.throttle_period like their environment variables (SPEC-0010
	// D18, TASK-0092).
	BackupThrottleLimitSet, BackupThrottlePeriodSet bool
	Common
	MasterKeyFile                                                   string
	Listen                                                          string
	TLSCertFile                                                     string
	TLSKeyFile                                                      string
	PublicURL                                                       *url.URL
	ResticPath, BackupGatewayDirectory, BackupGatewayStateDirectory string
	// LogDir is the panel log directory (--log-dir, HALVO_LOG_DIR, default
	// DefaultLogDir; SPEC-0010 D50); LogDirSet reports an explicit value.
	LogDir    string
	LogDirSet bool
	// LogLevel is the base verbosity (--log-level, HALVO_LOG_LEVEL, default
	// info; SPEC-0014 D6); app.debug only raises it to debug.
	LogLevel slog.Level
	// StateDir is StateDir of the master key file.
	StateDir string
}

// EnvCredentialsDirectory is systemd's credentials directory
// (LoadCredential=, SPEC-0012 D42, D43): the unit, and the root update
// helper for `halvo migrate`, hand the secrets over as files there, never
// in argv or the unit's environment.
const EnvCredentialsDirectory = "CREDENTIALS_DIRECTORY"

// DefaultCredentialsDir is the installer's LoadCredential= source
// directory (SPEC-0012 D42, D43; 0700 root, files 0600 root). halvo.service
// loads its credentials from there; an operator's root shell has no
// $CREDENTIALS_DIRECTORY, so the CLI reads the directory itself
// (TASK-0157 F2).
const DefaultCredentialsDir = "/etc/halvo/credentials" //nolint:gosec // a directory path, not a credential

// Credential file names in $CREDENTIALS_DIRECTORY (SPEC-0012 D42, D43).
const (
	CredentialMasterKey   = "master.key"
	CredentialDatabaseURL = "database-url"
	CredentialOwnerURL    = "database-owner-url"
)

// maxCredentialBytes bounds a credential or secret file (S-07).
const maxCredentialBytes = 4096

func common(env Env) (Common, error) {
	u := env(EnvDatabaseURL)
	if u == "" {
		var err error
		if u, err = ReadCredential(env, CredentialDatabaseURL); err != nil {
			return Common{}, err
		}
	}
	if u == "" {
		return Common{}, fmt.Errorf("config: %s is not set (or %s, or the credential %s)", EnvDatabaseURL, EnvDatabaseURLFile, CredentialDatabaseURL)
	}
	return Common{DatabaseURL: secret.New(u)}, nil
}

// ErrOwnerURLNotCredential refuses HALVO_DATABASE_OWNER_URL in the
// environment (SPEC-0012 D43, SPEC-0014 D5).
var ErrOwnerURLNotCredential = errors.New("config: " + EnvDatabaseOwnerURL + " is read only from the systemd credential " + CredentialOwnerURL + " ($CREDENTIALS_DIRECTORY), not from the environment")

// ownerURL reads the optional owner connection of migrate (D62) only from
// the credential database-owner-url (SPEC-0012 D43, SPEC-0014 D5): never
// from argv, the environment or an env file. A set variable is refused, so
// a misplaced owner URL never silently becomes a single-login migrate.
func ownerURL(env Env, runtime secret.Secret) (secret.Secret, error) {
	if env(EnvDatabaseOwnerURL) != "" {
		return secret.Secret{}, ErrOwnerURLNotCredential
	}
	o, err := ReadCredential(env, CredentialOwnerURL)
	if err != nil {
		return secret.Secret{}, err
	}
	if o == "" {
		return secret.Secret{}, nil
	}
	if o == runtime.Reveal() {
		return secret.Secret{}, fmt.Errorf("config: the credential %s must name a different login than %s", CredentialOwnerURL, EnvDatabaseURL)
	}
	return secret.New(o), nil
}

// MasterKeyPath resolves the master key file (SPEC-0012 D42): the flag, else
// HALVO_MASTER_KEY_FILE (a leading %d/ is $CREDENTIALS_DIRECTORY, as in the
// unit), else $CREDENTIALS_DIRECTORY/master.key when it exists, else the
// default.
func MasterKeyPath(flagValue string, env Env) string {
	v := orEnv(flagValue, env, EnvMasterKeyFile, "")
	dir := env(EnvCredentialsDirectory)
	if rest, ok := strings.CutPrefix(v, "%d/"); ok && dir != "" {
		return filepath.Join(dir, rest)
	}
	if v != "" {
		return v
	}
	if dir != "" {
		if p := filepath.Join(dir, CredentialMasterKey); fileExists(p) {
			return p
		}
	}
	return DefaultMasterKeyFile
}

// StateDir is the directory for the few things the panel keeps outside of its
// database: the directory of its master key file, or the default one when the
// key is a credential, whose directory is read only and gone after a stop.
func StateDir(masterKeyFile string, env Env) string {
	dir := filepath.Dir(masterKeyFile)
	if credentials := env(EnvCredentialsDirectory); credentials != "" && filepath.Clean(credentials) == dir {
		return filepath.Dir(DefaultMasterKeyFile)
	}
	return dir
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func orEnv(v string, env Env, name, def string) string {
	if v != "" {
		return v
	}
	if e := env(name); e != "" {
		return e
	}
	return def
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	return fs
}

// ParseMigrate parses `halvo migrate [--master-key-file PATH]
// [--backup-dir DIR] [--dev]`.
func ParseMigrate(args []string, env Env, fs *flag.FlagSet) (Migrate, error) {
	if fs == nil {
		fs = newFlagSet("migrate")
	}
	keyFile := fs.String("master-key-file", "", "master key file (env "+EnvMasterKeyFile+")")
	backupDir := fs.String("backup-dir", "", "write a pg_dump -Fc of the database into DIR before migrating")
	dev := fs.Bool("dev", false, "dev mode: plain HTTP on loopback only")
	if err := fs.Parse(args); err != nil {
		return Migrate{}, err
	}
	if fs.NArg() > 0 {
		return Migrate{}, fmt.Errorf("config: unexpected arguments %q", fs.Args())
	}
	c, err := common(env)
	if err != nil {
		return Migrate{}, err
	}
	c.Dev = *dev
	owner, err := ownerURL(env, c.DatabaseURL)
	if err != nil {
		return Migrate{}, err
	}
	if *backupDir != "" && !filepath.IsAbs(*backupDir) {
		return Migrate{}, errors.New("config: --backup-dir must be an absolute path")
	}
	return Migrate{Common: c, MasterKeyFile: MasterKeyPath(*keyFile, env), OwnerURL: owner, BackupDir: *backupDir}, nil
}

// ParseUserCreate parses `halvo user create --username NAME --email EMAIL
// [--root-admin] [--no-password [--master-key-file PATH]] [--dev]`. The
// password is never a flag or variable.
func ParseUserCreate(args []string, env Env, fs *flag.FlagSet) (UserCreate, error) {
	if fs == nil {
		fs = newFlagSet("user create")
	}
	username := fs.String("username", "", "user name")
	email := fs.String("email", "", "email address")
	root := fs.Bool("root-admin", false, "create a root admin")
	noPassword := fs.Bool("no-password", false, "create a setup-pending account and queue its account setup mail instead of reading a password")
	keyFile := fs.String("master-key-file", "", "master key file for --no-password (env "+EnvMasterKeyFile+")")
	dev := fs.Bool("dev", false, "dev mode")
	if err := fs.Parse(args); err != nil {
		return UserCreate{}, err
	}
	if fs.NArg() > 0 {
		return UserCreate{}, fmt.Errorf("config: unexpected arguments %q (the password is read from stdin)", fs.Args())
	}
	if *username == "" || *email == "" {
		return UserCreate{}, errors.New("config: --username and --email are required")
	}
	c, err := common(env)
	if err != nil {
		return UserCreate{}, err
	}
	c.Dev = *dev
	if *keyFile != "" && !*noPassword {
		return UserCreate{}, errors.New("config: --master-key-file is only used with --no-password")
	}
	out := UserCreate{Common: c, Username: *username, Email: *email, RootAdmin: *root, NoPassword: *noPassword}
	if out.NoPassword {
		out.MasterKeyFile = MasterKeyPath(*keyFile, env)
	}
	return out, nil
}

// SetPassword are the settings of `halvo user set-password` (SPEC-0005
// § CLI).
type SetPassword struct {
	Common
	Email string
}

// ParseSetPassword parses `halvo user set-password [--dev] <email>`. The
// password is never an argument, flag or variable (S-12, S-13): any further
// argument is refused.
func ParseSetPassword(args []string, env Env, fs *flag.FlagSet) (SetPassword, error) {
	if fs == nil {
		fs = newFlagSet("user set-password")
	}
	dev := fs.Bool("dev", false, "dev mode")
	if err := fs.Parse(args); err != nil {
		return SetPassword{}, err
	}
	switch fs.NArg() {
	case 0:
		return SetPassword{}, errors.New("config: the email address is required")
	case 1:
	default:
		return SetPassword{}, errors.New("config: unexpected arguments after the email address (the password is read from stdin)")
	}
	c, err := common(env)
	if err != nil {
		return SetPassword{}, err
	}
	c.Dev = *dev
	return SetPassword{Common: c, Email: fs.Arg(0)}, nil
}

// DisableMfa are the settings of `halvo user disable-mfa` (SPEC-0009
// D27, P-BASE-10).
type DisableMfa struct {
	Common
	Email string
}

// ParseDisableMfa parses `halvo user disable-mfa [--dev] <email>`.
func ParseDisableMfa(args []string, env Env, fs *flag.FlagSet) (DisableMfa, error) {
	if fs == nil {
		fs = newFlagSet("user disable-mfa")
	}
	dev := fs.Bool("dev", false, "dev mode")
	if err := fs.Parse(args); err != nil {
		return DisableMfa{}, err
	}
	if fs.NArg() != 1 {
		return DisableMfa{}, errors.New("config: exactly one email address is required")
	}
	c, err := common(env)
	if err != nil {
		return DisableMfa{}, err
	}
	c.Dev = *dev
	return DisableMfa{Common: c, Email: fs.Arg(0)}, nil
}

// AuthRecover are the settings of `halvo auth recover` (SPEC-0009 D45,
// D80).
type AuthRecover struct {
	Common
	Username string
	// Yes confirms the recovery without a terminal prompt.
	Yes bool
	// PublicURL is the base of the printed recovery link.
	PublicURL *url.URL
}

// ParseAuthRecover parses `halvo auth recover [--yes] [--dev] <username>`;
// the recovery link is built on HALVO_PUBLIC_URL.
func ParseAuthRecover(args []string, env Env, fs *flag.FlagSet) (AuthRecover, error) {
	if fs == nil {
		fs = newFlagSet("auth recover")
	}
	yes := fs.Bool("yes", false, "confirm without a terminal prompt")
	dev := fs.Bool("dev", false, "dev mode")
	if err := fs.Parse(args); err != nil {
		return AuthRecover{}, err
	}
	if fs.NArg() != 1 {
		return AuthRecover{}, errors.New("config: exactly one username is required")
	}
	c, err := common(env)
	if err != nil {
		return AuthRecover{}, err
	}
	c.Dev = *dev
	var u *url.URL
	if raw := InitialPublicURL(env); raw != "" {
		u, err = PublicURL(raw, c.Dev)
		if err != nil {
			return AuthRecover{}, err
		}
	}
	return AuthRecover{Common: c, Username: fs.Arg(0), Yes: *yes, PublicURL: u}, nil
}

// ParseServe parses `halvo serve [--listen ADDR] [--tls-cert FILE --tls-key
// FILE] [--master-key-file PATH] [--dev]`. Without certificate files only
// --dev on a loopback listen address is allowed (D9), or, outside --dev,
// automatic TLS through HALVO_TLS_AUTO=true, which supplies the
// self-signed or ACME certificate (SPEC-0012 D21).
func ParseServe(args []string, env Env, fs *flag.FlagSet) (Serve, error) {
	if fs == nil {
		fs = newFlagSet("serve")
	}
	resticPath := fs.String("restic-path", "", "verified restic executable (env HALVO_RESTIC_PATH)")
	throttleLimit := fs.Int("backup-throttle-limit", 2, "maximum backups per server within the throttle period")
	throttlePeriod := fs.Duration("backup-throttle-period", 10*time.Minute, "backup throttle window; zero disables throttling")
	gatewayDir := fs.String("backup-gateway-directory", "", "private gateway configuration directory (env HALVO_BACKUP_GATEWAY_DIRECTORY)")
	gatewayStateDir := fs.String("backup-gateway-state-directory", "", "durable gateway counter directory (env HALVO_BACKUP_GATEWAY_STATE_DIRECTORY)")
	listen := fs.String("listen", "", "listen address (env "+EnvListen+", default "+DefaultListen+")")
	cert := fs.String("tls-cert", "", "TLS certificate file (env "+EnvTLSCertFile+")")
	key := fs.String("tls-key", "", "TLS key file (env "+EnvTLSKeyFile+")")
	keyFile := fs.String("master-key-file", "", "master key file (env "+EnvMasterKeyFile+")")
	dev := fs.Bool("dev", false, "dev mode: plain HTTP on loopback only")
	logDir := fs.String("log-dir", "", "panel log directory (env "+EnvLogDir+", default "+DefaultLogDir+")")
	logLevel := fs.String("log-level", "", "debug, info, warn or error (env "+EnvLogLevel+", default info)")
	if err := fs.Parse(args); err != nil {
		return Serve{}, err
	}
	level, err := ParseLogLevel(orEnv(*logLevel, env, EnvLogLevel, ""))
	if err != nil {
		return Serve{}, err
	}
	if fs.NArg() > 0 {
		return Serve{}, fmt.Errorf("config: unexpected arguments %q", fs.Args())
	}
	if *throttleLimit < 1 || *throttlePeriod < 0 || *throttlePeriod%time.Second != 0 {
		return Serve{}, errors.New("config: invalid backup throttle")
	}
	var limitSet, periodSet bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "backup-throttle-limit":
			limitSet = true
		case "backup-throttle-period":
			periodSet = true
		}
	})
	c, err := common(env)
	if err != nil {
		return Serve{}, err
	}
	c.Dev = *dev
	s := Serve{
		BackupThrottleLimit: *throttleLimit, BackupThrottlePeriod: *throttlePeriod,
		BackupThrottleLimitSet: limitSet, BackupThrottlePeriodSet: periodSet,
		Common:                      c,
		ResticPath:                  orEnv(*resticPath, env, EnvResticPath, "/usr/lib/halvo/bin/restic"),
		BackupGatewayDirectory:      orEnv(*gatewayDir, env, EnvBackupGatewayDirectory, "/var/lib/halvo/backup-gateways"),
		BackupGatewayStateDirectory: orEnv(*gatewayStateDir, env, EnvBackupGatewayStateDirectory, "/var/lib/halvo/backup-gateway-state"),
		MasterKeyFile:               MasterKeyPath(*keyFile, env),
		Listen:                      orEnv(*listen, env, EnvListen, DefaultListen),
		TLSCertFile:                 orEnv(*cert, env, EnvTLSCertFile, ""),
		TLSKeyFile:                  orEnv(*key, env, EnvTLSKeyFile, ""),
		LogDir:                      orEnv(*logDir, env, EnvLogDir, DefaultLogDir),
		LogDirSet:                   *logDir != "" || env(EnvLogDir) != "",
		LogLevel:                    level,
	}
	s.StateDir = StateDir(s.MasterKeyFile, env)
	if (s.TLSCertFile == "") != (s.TLSKeyFile == "") {
		return Serve{}, errors.New("config: --tls-cert and --tls-key go together")
	}
	if s.TLSCertFile == "" && (s.Dev || !TLSAuto(env)) {
		if !s.Dev {
			return Serve{}, errors.New("config: without --tls-cert/--tls-key only --dev on a loopback address is allowed")
		}
		if !LoopbackListen(s.Listen) {
			return Serve{}, fmt.Errorf("config: plain HTTP needs a loopback listen address, not %q", s.Listen)
		}
	}
	raw := InitialPublicURL(env)
	if raw == "" {
		// The effective URL can already be in platform.settings.
		return s, nil
	}
	u, err := PublicURL(raw, s.Dev)
	if err != nil {
		return Serve{}, err
	}
	s.PublicURL = u
	return s, nil
}

// InitialPublicURL gives an explicit environment lock precedence over the
// installer's initial URL. The database takes precedence over the latter.
func InitialPublicURL(env Env) string {
	if raw := env(EnvPublicURL); raw != "" {
		return raw
	}
	return env(EnvInitialPublicURL)
}

// LoopbackListen reports whether addr is a loopback host:port.
func LoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.Unmap().IsLoopback()
}

// PublicURL validates the panel public URL: https, or http only in dev
// mode on a loopback host; scheme and authority only.
func PublicURL(raw string, dev bool) (*url.URL, error) {
	u, err := CanonicalOrigin(raw)
	if err != nil {
		return nil, fmt.Errorf("config: %s must be scheme://host[:port]", EnvPublicURL)
	}
	u.Path = ""
	switch u.Scheme {
	case "https":
	case "http":
		h := u.Hostname()
		a, aerr := netip.ParseAddr(h)
		loopback := strings.EqualFold(h, "localhost") || (aerr == nil && a.Unmap().IsLoopback())
		if !dev || !loopback {
			return nil, fmt.Errorf("config: an http %s is allowed only with --dev on loopback", EnvPublicURL)
		}
	default:
		return nil, fmt.Errorf("config: %s must use https", EnvPublicURL)
	}
	return u, nil
}

// Health are the settings of `halvo health` and `halvo health token
// rotate` (SPEC-0010 D15, D35, D50; TASK-0093).
type Health struct {
	Common
}

// ParseHealth parses `halvo health [--dev]` and `halvo health token rotate
// [--dev]` (no arguments).
func ParseHealth(args []string, env Env, fs *flag.FlagSet) (Health, error) {
	if fs == nil {
		fs = newFlagSet("health")
	}
	dev := fs.Bool("dev", false, "dev mode")
	if err := fs.Parse(args); err != nil {
		return Health{}, err
	}
	if fs.NArg() != 0 {
		return Health{}, fmt.Errorf("config: unexpected arguments %q", fs.Args())
	}
	c, err := common(env)
	if err != nil {
		return Health{}, err
	}
	c.Dev = *dev
	return Health{Common: c}, nil
}
