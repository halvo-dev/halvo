package config

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/shared/envfile"
	"github.com/halvo/halvo/internal/shared/secret"
)

// DefaultEnvFile is the daemon's operator file (SPEC-0014 D52): systemd
// reads it with EnvironmentFile=, every halvod command with the main flags
// reads it too, so its checks (D43) and refusals hold however halvod runs.
const DefaultEnvFile = "/etc/halvo/halvod.env"

// SettingsHint says to the operator where a HALVOD_* setting goes.
const SettingsHint = "A node from the packages has its settings in " + DefaultEnvFile + ", one in a container in the environment of the container"

// RegistryAuthCredential is the systemd credential name of the registry
// auth file, used when --registry-auth-file is not given (SPEC-0014 D53).
const RegistryAuthCredential = "registry-auth"

// MaxTokenFileBytes bounds an enrollment token file.
const MaxTokenFileBytes = 4096

// Env is the environment Parse reads besides the command line.
type Env struct {
	// Lookup reads the process environment; nil is an empty environment.
	Lookup func(string) (string, bool)
	// DefaultFile is the env file read when --env-file is not given and it
	// exists: DefaultEnvFile for halvod, "" (none) for an explicit Env.
	DefaultFile string
}

// hostEnv is the environment of Parse: the process environment and
// DefaultEnvFile. A test binary gets an empty one, so no test reads the
// host's operator file, HALVOD_* or $CREDENTIALS_DIRECTORY (review L3);
// tests of the environment use ParseEnv.
func hostEnv() Env {
	if testing.Testing() {
		return Env{}
	}
	return Env{Lookup: os.LookupEnv, DefaultFile: DefaultEnvFile}
}

func (e Env) lookup(key string) (string, bool) {
	if e.Lookup == nil {
		return "", false
	}
	return e.Lookup(key)
}

// credentialsDir is $CREDENTIALS_DIRECTORY (systemd LoadCredential=).
func (e Env) credentialsDir() string {
	v, _ := e.lookup("CREDENTIALS_DIRECTORY")
	return v
}

// EnvKey is the environment form of a flag: HALVOD_ and the flag name in
// upper snake case (--disk-reserve → HALVOD_DISK_RESERVE).
func EnvKey(flagName string) string {
	return "HALVOD_" + strings.ToUpper(strings.ReplaceAll(flagName, "-", "_"))
}

// DeploymentKey says how halvod is installed (SPEC-0017 D14). The Docker image
// sets it to "image"; without it halvod is the service of its host. It describes
// the process and is no setting: it has no flag, and an env file with it is
// refused like one with any unknown key.
const (
	DeploymentKey   = "HALVOD_DEPLOYMENT"
	DeploymentImage = "image"
	// DeploymentTestHost is for Halvo's own tests and its demo, where a
	// container stands for the host of the service. It needs --dev, so such a
	// halvod only listens on loopback.
	DeploymentTestHost = "test-host"
)

var errDeployment = fmt.Errorf("invalid %s: the only value is %q, which halvod's Docker image sets; leave it unset everywhere else", DeploymentKey, DeploymentImage)

// readDeployment sets ImageMode or TestHost from DeploymentKey. A wrong value
// stops halvod: taken for "not the image", it would skip the checks of the image.
func (c *Config) readDeployment(env Env) error {
	v, ok := env.lookup(DeploymentKey)
	c.ImageMode, c.TestHost = v == DeploymentImage, v == DeploymentTestHost
	if ok && !c.ImageMode && !c.TestHost {
		return errDeployment
	}
	return nil
}

// checkTestHost refuses TestHost without --dev. It runs after the flags and the
// environment are read.
func (c *Config) checkTestHost() error {
	if c.TestHost && !c.Dev {
		return errDeployment
	}
	return nil
}

// noEnv are the flags without an environment form: the env file switch,
// the per-invocation actions and output formats (a file must not turn every
// uninstall into a purge) and the plain secret --token, whose file form is
// --token-file (D5).
var noEnv = map[string]bool{"env-file": true, "force": true, "json": true, "probe": true, "quick": true, "purge": true, "token": true, "fingerprint": true}

// overriddenBy: a flag on the command line also hides the environment form
// of its alternative (flag > environment).
var overriddenBy = map[string]string{"token-file": "token"}

// knownKeys are the HALVOD_* keys an env file may hold: the environment
// forms of every flag of enroll, run, doctor and uninstall.
var knownKeys = sync.OnceValue(func() map[string]bool {
	keys := map[string]bool{}
	for _, command := range []string{"enroll", "run", "doctor", "uninstall"} {
		f, _ := newFlagSet(&Config{}, command)
		f.VisitAll(func(fl *flag.Flag) {
			if !noEnv[fl.Name] {
				keys[EnvKey(fl.Name)] = true
			}
		})
	}
	return keys
})

// secretLike names keys that would carry a secret value in the env file;
// they are refused with a pointer to the _FILE form (D5, D52; S-13).
func secretLike(key string) bool {
	for _, suffix := range []string{"_TOKEN", "_PASSWORD", "_SECRET", "_AUTH", "_CREDENTIAL", "_CREDENTIALS"} {
		if strings.HasSuffix(key, suffix) {
			return true
		}
	}
	return false
}

// readEnvFile reads the env file of --env-file: missing is fine only for
// the default path; every key is checked (D52).
func readEnvFile(path string, explicit bool) (map[string]string, error) {
	values := map[string]string{}
	if path == "" {
		return values, nil
	}
	entries, err := envfile.ReadFile(path)
	if err != nil {
		if !explicit && errors.Is(err, fs.ErrNotExist) {
			return values, nil
		}
		return nil, fmt.Errorf("env file %s: %w", path, err)
	}
	known := knownKeys()
	for _, e := range entries {
		switch {
		case known[e.Key]:
			values[e.Key] = e.Value
		case strings.HasPrefix(e.Key, "HALVOD_") && secretLike(e.Key):
			return nil, fmt.Errorf("env file %s line %d: %s would hold a secret value; put the secret in a file (mode 0600) and set %s_FILE or use credential:<name>", path, e.Line, e.Key, e.Key)
		case strings.HasPrefix(e.Key, "HALVOD_"), strings.HasPrefix(e.Key, "HALVO_"):
			return nil, fmt.Errorf("env file %s line %d: unknown key %s", path, e.Line, e.Key)
		default:
			// Other variables (TZ, …) are systemd's to pass on; halvod
			// does not read them from the file.
		}
	}
	return values, nil
}

// applyEnv sets every flag not given on the command line from its
// environment form: the process environment first, then the env file
// (SPEC-0014 D52: flag > environment > default; under systemd both hold the
// same file). A repeatable flag takes a comma-separated list.
func applyEnv(f *flag.FlagSet, r *rawFlags, env Env) error {
	cli := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { cli[fl.Name] = true })
	path := r.envFile
	if !cli["env-file"] {
		path = env.DefaultFile
	}
	file, err := readEnvFile(path, cli["env-file"])
	if err != nil {
		return err
	}
	f.VisitAll(func(fl *flag.Flag) {
		if err != nil || cli[fl.Name] || noEnv[fl.Name] || cli[overriddenBy[fl.Name]] {
			return
		}
		key := EnvKey(fl.Name)
		v, ok := env.lookup(key)
		if !ok {
			v, ok = file[key]
		}
		if !ok {
			return
		}
		parts := []string{v}
		if _, repeatable := fl.Value.(*values); repeatable {
			parts = nil
			if v != "" {
				parts = strings.Split(v, ",")
			}
		}
		for _, part := range parts {
			if f.Set(fl.Name, part) != nil {
				err = fmt.Errorf("invalid %s", key)
				return
			}
		}
	})
	return err
}

// enrollmentToken is --token or the content of --token-file (a path or
// credential:<name>, D5).
func enrollmentToken(r *rawFlags, env Env) (secret.Secret, error) {
	switch {
	case r.token != "" && r.tokenFile != "":
		return secret.Secret{}, errors.New("--token and --token-file exclude each other")
	case r.token != "":
		return secret.New(r.token), nil
	case r.tokenFile == "":
		return secret.Secret{}, errors.New("enrollment token required (--token or --token-file)")
	}
	s, err := envfile.ReadSecret(r.tokenFile, env.credentialsDir(), MaxTokenFileBytes)
	if err != nil {
		return secret.Secret{}, fmt.Errorf("--token-file: %w", err)
	}
	b := s.RevealBytes()
	defer clear(b)
	b = bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\n")), []byte("\r"))
	if len(b) == 0 || bytes.ContainsFunc(b, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return secret.Secret{}, errors.New("--token-file must hold one token on one line")
	}
	return secret.FromBytes(b), nil
}

// loadRegistryAuth loads --registry-auth-file, or the systemd credential
// registry-auth when the flag is empty and the credential exists (D53).
func loadRegistryAuth(c *Config, r *rawFlags, env Env) error {
	ref, dir := r.registryAuth, env.credentialsDir()
	if ref == "" && dir != "" {
		if _, err := os.Lstat(filepath.Join(dir, RegistryAuthCredential)); err == nil {
			ref = envfile.CredentialPrefix + RegistryAuthCredential
		}
	}
	if ref == "" {
		return nil
	}
	auth, err := image.LoadAuth(ref, dir)
	if err != nil {
		return fmt.Errorf("--registry-auth-file: %w", err)
	}
	c.RegistryAuth = auth
	return nil
}
