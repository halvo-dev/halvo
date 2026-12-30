package config

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strings"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/shared/envfile"
)

// DefaultEnvFile is the panel's operator file (SPEC-0014 D52, SPEC-0012
// D42; 0640 root:halvo): systemd reads it with EnvironmentFile=, and every
// halvo command that reads configuration reads it too (--env-file names
// another one), so its checks (D43) and refusals hold however halvo runs.
const DefaultEnvFile = "/etc/halvo/halvo.env"

// EnvLogLevel is the log verbosity (--log-level; SPEC-0014 D6).
const EnvLogLevel = "HALVO_LOG_LEVEL"

// FileSuffix turns a secret variable into its file form (D5):
// HALVO_DATABASE_URL_FILE names a file (mode 0600, 0400 or 0440 of the
// service user's group, D69) or credential:<name> in
// $CREDENTIALS_DIRECTORY.
const FileSuffix = "_FILE"

// EnvDatabaseURLFile is the file form of HALVO_DATABASE_URL (D5).
const EnvDatabaseURLFile = EnvDatabaseURL + FileSuffix

// SecretKeys are the panel's secret variables (D5, S-13): the runtime
// database URL and every secret setting's environment lock. An env file
// never holds them; each has its K_FILE form. The owner URL is not among
// them: it is read only as the credential database-owner-url (SPEC-0012
// D43).
func SecretKeys() []string {
	keys := []string{EnvDatabaseURL}
	for _, k := range gensettings.All() {
		if d, ok := gensettings.Describe(k); ok && d.Secret && d.Env != "" {
			keys = append(keys, d.Env)
		}
	}
	return keys
}

// retiredKeys are the variables of settings that no longer exist. A panel that
// has one of them in its env file must still start after an update, so they stay
// allowed there; they have no effect (TASK-0734).
var retiredKeys = []string{"HALVO_DAEMON_CONNECT_TIMEOUT", "HALVO_DAEMON_REQUEST_TIMEOUT"}

// RetiredEnvironment returns the retired variables that env sets, for a warning
// at startup.
func RetiredEnvironment(env Env) []string {
	var set []string
	for _, k := range retiredKeys {
		if env != nil && env(k) != "" {
			set = append(set, k)
		}
	}
	return set
}

// EnvFileKeys are the HALVO_* keys an env file may hold: the environment
// forms of the bootstrap settings in this package, every non-secret
// setting's environment lock, the K_FILE forms of SecretKeys, retiredKeys and
// extra (the variables other packages read: automatic TLS, self-update).
func EnvFileKeys(extra ...string) map[string]bool {
	keys := map[string]bool{}
	for _, k := range []string{EnvMasterKeyFile, EnvPublicURL, EnvInitialPublicURL, EnvListen, EnvTLSCertFile, EnvTLSKeyFile, EnvLogDir, EnvLogLevel,
		EnvInitialUpdateChannel, EnvResticPath, EnvBackupGatewayDirectory, EnvBackupGatewayStateDirectory} {
		keys[k] = true
	}
	for _, k := range gensettings.All() {
		if d, ok := gensettings.Describe(k); ok && !d.Secret && d.Env != "" {
			keys[d.Env] = true
		}
	}
	for _, k := range SecretKeys() {
		keys[k+FileSuffix] = true
	}
	for _, k := range slices.Concat(retiredKeys, extra) {
		keys[k] = true
	}
	return keys
}

// LoadEnvFile reads the env file at path through the shared parser and
// its D43 checks (internal/shared/envfile) and returns its HALVO_* values.
// A missing file is no error only when it is the default (explicit false).
// The start fails, naming the key, for a secret (D5: the K_FILE form or a
// credential instead), the owner URL (credential only), and any other
// HALVO_*/HALVOD_* key not in known (unknown, or the daemon's). Other keys
// (TZ, …) are systemd's to pass on and are not read.
func LoadEnvFile(path string, explicit bool, known map[string]bool) (map[string]string, error) {
	values := map[string]string{}
	if path == "" {
		return values, nil
	}
	// The default is read only if it exists (D52): envfile.ReadFile checks
	// the directories before it opens the file, so a missing default in a
	// directory it would refuse must not fail the start.
	if _, err := os.Lstat(path); !explicit && errors.Is(err, fs.ErrNotExist) {
		return values, nil
	}
	entries, err := envfile.ReadFile(path)
	if err != nil {
		if !explicit && errors.Is(err, fs.ErrNotExist) {
			return values, nil
		}
		return nil, fmt.Errorf("env file %s: %w", path, err)
	}
	secrets := SecretKeys()
	for _, e := range entries {
		switch {
		case known[e.Key]:
			values[e.Key] = e.Value
		case e.Key == EnvDatabaseOwnerURL:
			return nil, fmt.Errorf("env file %s line %d: %s is read only from the systemd credential %s ($CREDENTIALS_DIRECTORY, LoadCredential=), never from an env file", path, e.Line, e.Key, CredentialOwnerURL)
		case slices.Contains(secrets, e.Key):
			return nil, fmt.Errorf("env file %s line %d: %s would hold a secret value; put the secret in a file (mode 0600) and set %s%s to its path or to credential:<name>", path, e.Line, e.Key, e.Key, FileSuffix)
		case strings.HasPrefix(e.Key, "HALVO_"), strings.HasPrefix(e.Key, "HALVOD_"):
			return nil, fmt.Errorf("env file %s line %d: unknown key %s", path, e.Line, e.Key)
		}
	}
	return values, nil
}

// Overlay returns e with values beneath it (SPEC-0014 D52: flag >
// environment > default; the process environment, which under systemd
// holds the same file, beats the file of a shell user's --env-file).
func (e Env) Overlay(values map[string]string) Env {
	return func(name string) string {
		if v := e(name); v != "" {
			return v
		}
		return values[name]
	}
}

// ResolveSecretFiles returns env with every secret K whose K_FILE is set
// read from that file (D5): a path, checked by envfile.ReadSecret (D69), or
// credential:<name> in $CREDENTIALS_DIRECTORY (ReadCredential). K and
// K_FILE together are refused; the trailing line break is removed.
func ResolveSecretFiles(env Env) (Env, error) {
	values := map[string]string{}
	for _, k := range SecretKeys() {
		ref := env(k + FileSuffix)
		if ref == "" {
			continue
		}
		if env(k) != "" {
			return nil, fmt.Errorf("config: %s and %s%s exclude each other", k, k, FileSuffix)
		}
		v, err := readSecretRef(env, ref)
		if err != nil {
			return nil, fmt.Errorf("config: %s%s: %w", k, FileSuffix, err)
		}
		if v == "" {
			return nil, fmt.Errorf("config: %s%s names an empty file", k, FileSuffix)
		}
		values[k] = v
	}
	if len(values) == 0 {
		return env, nil
	}
	return func(name string) string {
		if v, ok := values[name]; ok {
			return v
		}
		return env(name)
	}, nil
}

func readSecretRef(env Env, ref string) (string, error) {
	if name, ok := strings.CutPrefix(ref, envfile.CredentialPrefix); ok {
		if env(EnvCredentialsDirectory) == "" {
			return "", fmt.Errorf("%s%s needs $%s (systemd LoadCredential=)", envfile.CredentialPrefix, name, EnvCredentialsDirectory)
		}
		v, err := ReadCredential(env, name)
		if err == nil && v == "" {
			return "", fmt.Errorf("credential %s does not exist", name)
		}
		return v, err
	}
	s, err := envfile.ReadSecret(ref, "", maxCredentialBytes)
	if err != nil {
		return "", err
	}
	b := s.RevealBytes()
	defer clear(b)
	return strings.TrimRight(string(b), "\r\n"), nil
}

// ReadCredential reads $CREDENTIALS_DIRECTORY/name (systemd LoadCredential=,
// SPEC-0012 D42, D43) through envfile.ReadSecret's credential: path, the
// rule the daemon shares (D5, D69; for a non-root unit systemd creates the
// directory root 0550 and the files root 0440 with an ACL for the service
// user): a direct child opened without following a symlink, a regular
// file of at most 4 KiB. The trailing line break is removed. It returns ""
// when the directory is not set or the credential does not exist.
func ReadCredential(env Env, name string) (string, error) {
	dir := env(EnvCredentialsDirectory)
	if dir == "" {
		return "", nil
	}
	s, err := envfile.ReadSecret(envfile.CredentialPrefix+name, dir, maxCredentialBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("config: credential %s: %w", name, err)
	}
	b := s.RevealBytes()
	defer clear(b)
	return strings.TrimRight(string(b), "\r\n"), nil
}

// ParseLogLevel maps debug, info, warn or error (any case) to its slog
// level ("" is info; SPEC-0014 D6).
func ParseLogLevel(s string) (slog.Level, error) {
	switch strings.ToLower(s) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("config: %s must be debug, info, warn or error", EnvLogLevel)
}
