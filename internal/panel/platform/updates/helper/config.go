// Package helper is the root update helper `halvo update apply` and
// `halvo update rollback` (SPEC-0012 D10–D12, D29, D39, D42, D43, D48,
// D49; TASK-0114). It runs as root from halvo-update.service, trusts only
// the version and channel of the panel's request.json, works only in the
// root-only /var/lib/halvo-update, re-fetches and re-verifies the release
// itself and installs only its own verified copy.
package helper

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/shared/envfile"
	"github.com/halvo/halvo/internal/shared/secret"
)

// ErrEnvFile matches every refusal of update.env's content.
var ErrEnvFile = errors.New("helper: invalid update.env")

// Keys of /etc/halvo/update.env (D42, D49(2)); every other key is refused.
const (
	KeyBaseURL        = "HALVO_UPDATE_BASE_URL"
	KeyDatabase       = "HALVO_UPDATE_DATABASE"
	KeyService        = "HALVO_UPDATE_SERVICE"
	KeyHealthURL      = "HALVO_UPDATE_HEALTH_URL"
	KeyHealthToken    = "HALVO_UPDATE_HEALTH_TOKEN"    //nolint:gosec // a variable name, not a credential
	KeyCredentialsDir = "HALVO_UPDATE_CREDENTIALS_DIR" //nolint:gosec // a variable name, not a credential
	KeyUser           = "HALVO_UPDATE_USER"
	KeyPostgresUser   = "HALVO_UPDATE_POSTGRES_USER"
	KeyRuntimeDir     = "HALVO_UPDATE_RUNTIME_DIR"
	// KeyHealthTimeout is the health wait in seconds (1–600, default 120,
	// D11).
	KeyHealthTimeout = "HALVO_UPDATE_HEALTH_TIMEOUT"
	// KeyHealthCerts lists the panel's certificate files or directories
	// the https health probe pins (comma-separated absolute paths; default
	// DefaultHealthCerts; TASK-0337 AC-02). A panel with
	// HALVO_TLS_CERT_FILE, HALVO_TLS_DIR or HALVO_ACME_DIR names them here.
	KeyHealthCerts = "HALVO_UPDATE_HEALTH_CERTS"
	// KeyTestOrigins is honored only by halvo_e2e builds (the local
	// release server of the systemd and fresh-VM tests, D38(13)).
	KeyTestOrigins = "HALVO_UPDATE_TEST_ORIGINS"
)

// Credential names below the credentials directory (D42, D43; the same
// names the panel unit's LoadCredential= uses).
const (
	CredMasterKey   = "master.key"
	CredDatabaseURL = "database-url"
	CredOwnerURL    = "database-owner-url"
)

// Config is the helper's root-owned configuration.
type Config struct {
	BaseURL        string
	Database       string
	Service        string
	HealthURL      string
	HealthToken    secret.Secret
	CredentialsDir string
	User           string
	PostgresUser   string
	RuntimeDir     string
	HealthTimeout  time.Duration
	// HealthCerts are the certificate files and directories the https
	// health probe pins (KeyHealthCerts).
	HealthCerts []string
	TestOrigins []string
}

// LoadConfig reads update.env (D42): a regular file owned by rootUID,
// not readable or writable by group or others, opened without following a
// symlink; then read and parsed by envfile.ReadFile, which adds the D43
// checks of its directories and the POSIX ACL check (SPEC-0014 D43;
// TASK-0135 review L5). The helper never reads halvo.env.
func LoadConfig(path string, rootUID int) (Config, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return Config{}, fmt.Errorf("helper: %s: %w", path, err)
	}
	var st unix.Stat_t
	err = unix.Fstat(fd, &st)
	_ = unix.Close(fd)
	if err != nil {
		return Config{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || int(st.Uid) != rootUID || st.Mode&0o077 != 0 {
		return Config{}, fmt.Errorf("helper: %s must be a regular file of uid %d with mode 0600", path, rootUID)
	}
	entries, err := envfile.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("%w: %w", ErrEnvFile, err)
	}
	kv := make(map[string]string, len(entries))
	for _, e := range entries {
		kv[e.Key] = e.Value
	}
	return configFrom(kv)
}

func configFrom(kv map[string]string) (Config, error) {
	known := map[string]bool{KeyBaseURL: true, KeyDatabase: true, KeyService: true, KeyHealthURL: true, KeyHealthToken: true,
		KeyCredentialsDir: true, KeyUser: true, KeyPostgresUser: true, KeyRuntimeDir: true, KeyTestOrigins: true, KeyHealthTimeout: true, KeyHealthCerts: true}
	for k := range kv {
		if !known[k] {
			return Config{}, fmt.Errorf("%w: unknown key %s", ErrEnvFile, k)
		}
	}
	or := func(k, def string) string {
		if v := kv[k]; v != "" {
			return v
		}
		return def
	}
	c := Config{
		BaseURL: kv[KeyBaseURL], Database: or(KeyDatabase, "halvo"), Service: or(KeyService, "halvo.service"),
		HealthURL: or(KeyHealthURL, "https://127.0.0.1:8443"), HealthToken: secret.New(kv[KeyHealthToken]),
		CredentialsDir: or(KeyCredentialsDir, "/etc/halvo/credentials"), User: or(KeyUser, "halvo"),
		PostgresUser: or(KeyPostgresUser, "postgres"), RuntimeDir: or(KeyRuntimeDir, "/run"),
	}
	c.HealthTimeout = HealthTimeout
	if v := kv[KeyHealthTimeout]; v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 600 {
			return Config{}, fmt.Errorf("%w: %s must be 1–600 seconds", ErrEnvFile, KeyHealthTimeout)
		}
		c.HealthTimeout = time.Duration(n) * time.Second
	}
	c.HealthCerts = append([]string(nil), DefaultHealthCerts...)
	if v := kv[KeyHealthCerts]; v != "" {
		c.HealthCerts = strings.Split(v, ",")
		if len(c.HealthCerts) > 8 {
			return Config{}, fmt.Errorf("%w: %s holds more than 8 paths", ErrEnvFile, KeyHealthCerts)
		}
	}
	if v := kv[KeyTestOrigins]; v != "" {
		// Refused here already, not only by defaultFetch: in a release
		// build the key must not relax the https checks below (TASK-0341).
		if !testOriginsBuild {
			return Config{}, fmt.Errorf("%w: %s exists only in test builds", ErrEnvFile, KeyTestOrigins)
		}
		c.TestOrigins = strings.Split(v, ",")
	}
	u, err := url.Parse(c.BaseURL)
	httpOK := u != nil && u.Scheme == "http" && len(c.TestOrigins) > 0
	if err != nil || (u.Scheme != "https" && !httpOK) || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return Config{}, fmt.Errorf("%w: %s must be an https URL", ErrEnvFile, KeyBaseURL)
	}
	h, err := url.Parse(c.HealthURL)
	// Plain http only for the local test servers (like the base URL): an
	// https probe is pinned to the panel's certificate, an http one is not.
	healthHTTPOK := h != nil && h.Scheme == "http" && len(c.TestOrigins) > 0
	if err != nil || (h.Scheme != "https" && !healthHTTPOK) || h.User != nil {
		return Config{}, fmt.Errorf("%w: %s must be an https URL", ErrEnvFile, KeyHealthURL)
	}
	if ip := net.ParseIP(h.Hostname()); ip == nil || !ip.IsLoopback() {
		return Config{}, fmt.Errorf("%w: %s must be a loopback address", ErrEnvFile, KeyHealthURL)
	}
	for _, name := range []string{c.Database, c.Service, c.User, c.PostgresUser} {
		if !plainName(name) {
			return Config{}, fmt.Errorf("%w: invalid name %q", ErrEnvFile, name)
		}
	}
	for _, p := range append([]string{c.CredentialsDir, c.RuntimeDir}, c.HealthCerts...) {
		if !strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
			return Config{}, fmt.Errorf("%w: %q is not an absolute path", ErrEnvFile, p)
		}
	}
	return c, nil
}

// plainName accepts a database, unit or user name (never an option).
func plainName(s string) bool {
	if s == "" || len(s) > 64 || s[0] == '-' {
		return false
	}
	for _, c := range s {
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !alnum && !strings.ContainsRune("_-.@", c) {
			return false
		}
	}
	return true
}

func fileFromFD(fd int, name string) *os.File { return os.NewFile(uintptr(fd), name) }
