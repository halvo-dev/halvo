package config

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/image"
)

// confDir is a directory that passes the D43 checks (0700, own user).
func confDir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "etc-halvo")
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

func writeFile(t *testing.T, path, data string, mode os.FileMode) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func envOf(vars map[string]string) Env {
	return Env{Lookup: func(k string) (string, bool) { v, ok := vars[k]; return v, ok }}
}

var devRun = []string{"run", "--dev", "--listen", "127.0.0.1:8443"}

func args(envFile string, extra ...string) []string {
	return append(append(append([]string{}, devRun...), "--env-file", envFile), extra...)
}

// AC-04 (D52): flag > environment > env file > default, per key.
// AC: SPEC-0014 AC-04
func TestEnvPrecedence(t *testing.T) {
	file := writeFile(t, filepath.Join(confDir(t), "halvod.env"),
		"# operator settings\nHALVOD_DISK_RESERVE=3GiB\nHALVOD_LOG_MAX_FILE=7\nHALVOD_LOG_MAX_SIZE=2m\nHALVOD_SERVERS_DIR=/srv/halvo/servers\nTZ=Europe/Berlin\n", 0o640)
	env := envOf(map[string]string{"HALVOD_LOG_MAX_FILE": "5", "HALVOD_LOG_MAX_SIZE": "4m"})
	c, err := ParseEnv(args(file, "--log-max-size", "1m"), env)
	if err != nil {
		t.Fatal(err)
	}
	if c.LogMaxSize != "1m" || c.LogMaxFile != 5 || c.DiskReserve != 3<<30 || c.ServersDir != "/srv/halvo/servers" || c.InstallLogDir != "/var/lib/halvod/install-logs" {
		t.Fatalf("flag %q, env %d, file %d/%q, default %q", c.LogMaxSize, c.LogMaxFile, c.DiskReserve, c.ServersDir, c.InstallLogDir)
	}
	// The same keys from the process environment alone (systemd
	// EnvironmentFile=, no file read).
	c, err = ParseEnv(args(""), envOf(map[string]string{"HALVOD_DISK_RESERVE": "2GiB", "HALVOD_CPU_BURST": "false", "HALVOD_DISK_CHECK_INTERVAL": "30s"}))
	if err != nil || c.DiskReserve != 2<<30 || c.CPUBurst || c.DiskCheckInterval.String() != "30s" {
		t.Fatalf("%+v %v", c, err)
	}
	// Values from the environment are validated like flags, and the error
	// names the key, not the value.
	if _, err = ParseEnv(args(""), envOf(map[string]string{"HALVOD_DISK_RESERVE": "0"})); err == nil {
		t.Fatal("invalid environment value accepted")
	}
	if _, err = ParseEnv(args(""), envOf(map[string]string{"HALVOD_LOG_MAX_FILE": "many-x9"})); err == nil || !strings.Contains(err.Error(), "HALVOD_LOG_MAX_FILE") || strings.Contains(err.Error(), "many-x9") {
		t.Fatalf("%v", err)
	}
}

// Every flag of run, doctor, uninstall and enroll has an environment form
// except the per-invocation ones and the plain secret --token (D5, D52).
func TestEveryFlagHasEnvForm(t *testing.T) {
	keys := knownKeys()
	for _, k := range []string{"HALVOD_LISTEN", "HALVOD_SFTP_LISTEN", "HALVOD_TLS_CERT", "HALVOD_TLS_KEY", "HALVOD_TLS_ACME_DOMAIN", "HALVOD_STATE_DIR", "HALVOD_DEV", "HALVOD_PANEL", "HALVOD_TOKEN_FILE", "HALVOD_ALLOWED_IMAGE", "HALVOD_ALLOWED_IMAGE_PREFIX", "HALVOD_MOUNT_ROOT", "HALVOD_RELEASE_URL", "HALVOD_REGISTRY_AUTH_FILE", "HALVOD_MACVLAN_PARENT"} {
		if !keys[k] {
			t.Errorf("%s missing", k)
		}
	}
	for _, k := range []string{"HALVOD_TOKEN", "HALVOD_PURGE", "HALVOD_FORCE", "HALVOD_JSON", "HALVOD_PROBE", "HALVOD_QUICK", "HALVOD_ENV_FILE", "HALVOD_FINGERPRINT"} {
		if keys[k] {
			t.Errorf("%s must have no environment form", k)
		}
	}
	// A per-invocation key in the process environment does nothing.
	c, err := ParseEnv([]string{"uninstall", "--env-file", ""}, envOf(map[string]string{"HALVOD_PURGE": "true"}))
	if err != nil || c.Purge {
		t.Fatalf("HALVOD_PURGE applied: %v %v", c.Purge, err)
	}
}

// Repeatable flags take a comma-separated list; the flag replaces it.
func TestEnvLists(t *testing.T) {
	file := writeFile(t, filepath.Join(confDir(t), "halvod.env"), "HALVOD_ALLOWED_IMAGE=halvo/test-server:m1,halvo/test-installer:m2\nHALVOD_ALLOWED_IMAGE_PREFIX=registry.example.com/eggs/\n", 0o600)
	c, err := ParseEnv(args(file), Env{})
	if err != nil || fmt.Sprint(c.Images) != "[halvo/test-server:m1 halvo/test-installer:m2]" || fmt.Sprint(c.ImagePrefixes) != "[registry.example.com/eggs/]" {
		t.Fatalf("%v %v %v", c.Images, c.ImagePrefixes, err)
	}
	c, err = ParseEnv(args(file, "--allowed-image", "a:1"), Env{})
	if err != nil || fmt.Sprint(c.Images) != "[a:1]" {
		t.Fatalf("%v %v", c.Images, err)
	}
	if _, err = ParseEnv(args(""), envOf(map[string]string{"HALVOD_ALLOWED_IMAGE": "a:1,,b:2"})); err == nil {
		t.Fatal("empty list element accepted")
	}
}

// SFTP in --dev: an address from the environment counts as explicit.
func TestEnvSftpListenIsExplicit(t *testing.T) {
	c, err := ParseEnv(args(""), envOf(map[string]string{"HALVOD_SFTP_LISTEN": "127.0.0.1:2222"}))
	if err != nil || c.SftpListen != "127.0.0.1:2222" {
		t.Fatalf("%q %v", c.SftpListen, err)
	}
	c, err = ParseEnv(args(""), envOf(map[string]string{"HALVOD_SFTP_LISTEN": ""}))
	if err != nil || c.SftpListen != "" {
		t.Fatalf("empty disables SFTP: %q %v", c.SftpListen, err)
	}
}

// AC-04, negative cases 1 and 3: the env file refusals fail the start and
// name the key (D52, D5, S-07).
// AC: SPEC-0014 AC-04
func TestEnvFileRefusals(t *testing.T) {
	d := confDir(t)
	for name, tc := range map[string]struct{ data, want string }{
		"unknown key":        {"HALVOD_LISTEN=:9443\nHALVOD_LISTN=:9443\n", "unknown key HALVOD_LISTN"},
		"panel key":          {"HALVO_DATABASE_URL=postgres://x\n", "unknown key HALVO_DATABASE_URL"},
		"per-invocation key": {"HALVOD_PURGE=true\n", "unknown key HALVOD_PURGE"},
		"secret token":       {"HALVOD_TOKEN=abc\n", "HALVOD_TOKEN would hold a secret value; put the secret in a file (mode 0600) and set HALVOD_TOKEN_FILE"},
		"secret password":    {"HALVOD_REGISTRY_PASSWORD=hunter2\n", "HALVOD_REGISTRY_PASSWORD would hold a secret"},
		"secret auth":        {"HALVOD_REGISTRY_AUTH=eyJ\n", "HALVOD_REGISTRY_AUTH would hold a secret"},
		"duplicate":          {"HALVOD_LISTEN=:1\nHALVOD_LISTEN=:2\n", "(HALVOD_LISTEN): duplicate key"},
		"over-long":          {"HALVOD_RELEASE_URL=https://" + strings.Repeat("a", 5000) + "\n", "(HALVOD_RELEASE_URL): value longer than"},
		"expansion":          {"HALVOD_SERVERS_DIR=${STATE}/servers\n", "(HALVOD_SERVERS_DIR): $ in the value"},
		"malformed":          {"export HALVOD_LISTEN=:1\n", "line 1: not KEY=VALUE"},
		"oversize":           {strings.Repeat("#", 16<<10+1), "larger than"},
	} {
		t.Run(name, func(t *testing.T) {
			file := writeFile(t, filepath.Join(d, "halvod.env"), tc.data, 0o600)
			_, err := ParseEnv(args(file), Env{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "=abc") {
				t.Fatalf("error shows the value: %v", err)
			}
		})
	}
	// An explicit file must exist; the default may be missing.
	if _, err := ParseEnv(args(filepath.Join(d, "missing.env")), Env{}); err == nil {
		t.Fatal("missing --env-file accepted")
	}
}

// AC-04, negative case 2: a world-writable env file or directory fails
// the start (D43).
// AC: SPEC-0014 AC-04
func TestEnvFileModes(t *testing.T) {
	d := confDir(t)
	file := writeFile(t, filepath.Join(d, "halvod.env"), "HALVOD_LOG_MAX_FILE=4\n", 0o666)
	if _, err := ParseEnv(args(file), Env{}); err == nil || !strings.Contains(err.Error(), "writable by group or others") {
		t.Fatalf("world-writable file: %v", err)
	}
	if err := os.Chmod(file, 0o640); err != nil { //nolint:gosec // the documented 0640 mode
		t.Fatal(err)
	}
	if err := os.Chmod(d, 0o777); err != nil { //nolint:gosec // the unsafe mode under test
		t.Fatal(err)
	}
	if _, err := ParseEnv(args(file), Env{}); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("world-writable directory: %v", err)
	}
	if err := os.Chmod(d, 0o700); err != nil { //nolint:gosec // back to the safe mode
		t.Fatal(err)
	}
	if c, err := ParseEnv(args(file), Env{}); err != nil || c.LogMaxFile != 4 {
		t.Fatalf("%d %v", c.LogMaxFile, err)
	}
}

// AC-04 (D5): the enrollment token from a file or a systemd credential;
// --token and a file exclude each other; the flag wins over the
// environment; an unsafe token file fails.
// AC: SPEC-0014 AC-04
func TestEnrollmentTokenFile(t *testing.T) {
	d := confDir(t)
	tokenFile := writeFile(t, filepath.Join(d, "enroll-token"), "tok-123\n", 0o600)
	enroll := []string{"enroll", "--env-file", "", "--panel", "http://127.0.0.1:8080", "--dev"}
	for _, tc := range []struct {
		extra []string
		env   map[string]string
	}{
		{[]string{"--token-file", tokenFile}, nil},
		{[]string{"--token-file", "credential:enroll-token"}, map[string]string{"CREDENTIALS_DIRECTORY": d}},
		{nil, map[string]string{"HALVOD_TOKEN_FILE": tokenFile}},
	} {
		c, err := ParseEnv(append(append([]string{}, enroll...), tc.extra...), envOf(tc.env))
		if err != nil || c.Token.Reveal() != "tok-123" {
			t.Fatalf("%v: %v", tc.extra, err)
		}
	}
	c, err := ParseEnv(append(append([]string{}, enroll...), "--token", "flag-tok"), envOf(map[string]string{"HALVOD_TOKEN_FILE": tokenFile}))
	if err != nil || c.Token.Reveal() != "flag-tok" {
		t.Fatalf("flag over environment: %v", err)
	}
	if _, err = ParseEnv(append(append([]string{}, enroll...), "--token", "x", "--token-file", tokenFile), Env{}); err == nil {
		t.Fatal("--token with --token-file accepted")
	}
	if _, err = ParseEnv(append(append([]string{}, enroll...), "--token-file", "credential:enroll-token"), Env{}); err == nil || !strings.Contains(err.Error(), "CREDENTIALS_DIRECTORY") {
		t.Fatalf("credential without directory: %v", err)
	}
	if err = os.Chmod(tokenFile, 0o644); err != nil { //nolint:gosec // the unsafe mode under test
		t.Fatal(err)
	}
	if _, err = ParseEnv(append(append([]string{}, enroll...), "--token-file", tokenFile), Env{}); err == nil || !strings.Contains(err.Error(), "readable by others") {
		t.Fatalf("world-readable token file: %v", err)
	}
	two := writeFile(t, filepath.Join(d, "two"), "a b\n", 0o600)
	if _, err = ParseEnv(append(append([]string{}, enroll...), "--token-file", two), Env{}); err == nil {
		t.Fatal("token with whitespace accepted")
	}
}

// AC-04 (D53): the registry auth file from the flag, the environment or the
// registry-auth credential; unsafe or invalid files fail the start.
// AC: SPEC-0014 AC-04
func TestRegistryAuthFile(t *testing.T) {
	d := confDir(t)
	auth := fmt.Sprintf(`{"auths":{"ghcr.io/acme":{"auth":%q}}}`, base64.StdEncoding.EncodeToString([]byte("acme:hunter2")))
	p := writeFile(t, filepath.Join(d, RegistryAuthCredential), auth, 0o600)
	ref, _ := image.Parse("ghcr.io/acme/x:1")
	check := func(c Config, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if login, ok := c.RegistryAuth.Lookup(ref); !ok || login.Username != "acme" {
			t.Fatalf("no login: %v", c.RegistryAuth)
		}
	}
	check(ParseEnv(args("", "--registry-auth-file", p), Env{}))
	check(ParseEnv(args(""), envOf(map[string]string{"HALVOD_REGISTRY_AUTH_FILE": p})))
	check(ParseEnv(args(""), envOf(map[string]string{"CREDENTIALS_DIRECTORY": d})))
	check(ParseEnv([]string{"doctor", "--env-file", "", "--registry-auth-file", "credential:registry-auth"}, envOf(map[string]string{"CREDENTIALS_DIRECTORY": d})))
	if c, err := ParseEnv(args(""), Env{}); err != nil || c.RegistryAuth != nil {
		t.Fatalf("no file: %v %v", c.RegistryAuth, err)
	}
	if c, err := ParseEnv(args(""), envOf(map[string]string{"CREDENTIALS_DIRECTORY": confDir(t)})); err != nil || c.RegistryAuth != nil {
		t.Fatalf("no credential: %v %v", c.RegistryAuth, err)
	}
	if err := os.Chmod(p, 0o644); err != nil { //nolint:gosec // the unsafe mode under test
		t.Fatal(err)
	}
	if _, err := ParseEnv(args("", "--registry-auth-file", p), Env{}); err == nil || !strings.Contains(err.Error(), "readable by others") {
		t.Fatalf("world-readable: %v", err)
	}
	bad := writeFile(t, filepath.Join(d, "bad"), `{"auths":{"ghcr.io":{"password":"hunter2"}}}`, 0o600)
	_, err := ParseEnv(args("", "--registry-auth-file", bad), Env{})
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("invalid file: %v", err)
	}
	if _, err = ParseEnv(args("", "--registry-auth-file", "relative/auth.json"), Env{}); err == nil {
		t.Fatal("relative path accepted")
	}
}

// The default env file is read when --env-file is not given and it exists;
// a missing default is fine; --env-file replaces it.
func TestDefaultEnvFile(t *testing.T) {
	d := confDir(t)
	def := writeFile(t, filepath.Join(d, "halvod.env"), "HALVOD_LOG_MAX_FILE=6\n", 0o640)
	other := writeFile(t, filepath.Join(d, "other.env"), "HALVOD_LOG_MAX_FILE=8\n", 0o640)
	for _, tc := range []struct {
		args []string
		def  string
		want int
	}{
		{devRun, def, 6},
		{devRun, filepath.Join(d, "missing.env"), 3},
		{append(append([]string{}, devRun...), "--env-file", other), def, 8},
		{append(append([]string{}, devRun...), "--env-file", ""), def, 3},
	} {
		c, err := ParseEnv(tc.args, Env{DefaultFile: tc.def})
		if err != nil || c.LogMaxFile != tc.want {
			t.Fatalf("%v default %s: %d %v", tc.args, tc.def, c.LogMaxFile, err)
		}
	}
}

// Review L3: Parse in a test binary reads neither the host's
// /etc/halvo/halvod.env nor its HALVOD_* or $CREDENTIALS_DIRECTORY.
func TestParseIsHermeticInTests(t *testing.T) {
	t.Setenv("HALVOD_LOG_MAX_FILE", "9")
	t.Setenv("CREDENTIALS_DIRECTORY", "/nonexistent")
	if env := hostEnv(); env.Lookup != nil || env.DefaultFile != "" {
		t.Fatal("test binaries must get an empty environment")
	}
	c, err := Parse(devRun)
	if err != nil || c.LogMaxFile != 3 {
		t.Fatalf("%d %v", c.LogMaxFile, err)
	}
}

// The switch of the Docker image is part of the process, not a setting: the
// image sets it in the environment, every other value stops halvod instead of
// making it the service of a host, and an env file cannot hold it.
//
// Task: TASK-0584 AC-01, AC-02
// SPEC-0017 D14
func TestDeploymentSwitch(t *testing.T) {
	enrollment := []string{"enroll", "--panel", "https://panel.example.com", "--token", "t"}
	commands := [][]string{devRun, {"doctor"}, {"uninstall"}, {"maintenance", "cleanup", "--dev", "--listen", "127.0.0.1:8443"}, enrollment, {"update", "apply", "--run-id", "run_1"}, {"setup-docker"}, {"doctor", "--dev", "--listen", "127.0.0.1:8443"}}
	for _, command := range commands {
		if c, err := ParseEnv(command, envOf(nil)); err != nil || c.ImageMode {
			t.Errorf("%s without the switch: %v, %v", command[0], c.ImageMode, err)
		}
		if c, err := ParseEnv(command, envOf(map[string]string{DeploymentKey: "image"})); err != nil || !c.ImageMode {
			t.Errorf("%s in the image: %v, %v", command[0], c.ImageMode, err)
		}
		for _, wrong := range []string{"", "native", "Image", "image ", "compose"} {
			if _, err := ParseEnv(command, envOf(map[string]string{DeploymentKey: wrong})); err == nil || !strings.Contains(err.Error(), DeploymentKey) {
				t.Errorf("%s with %q: %v", command[0], wrong, err)
			}
		}
	}
	// The value for tests is as wrong as any other without --dev, which allows
	// loopback listeners only.
	testHost := envOf(map[string]string{DeploymentKey: DeploymentTestHost})
	for _, command := range commands {
		dev := slices.Contains(command, "--dev")
		c, err := ParseEnv(command, testHost)
		if dev && (err != nil || !c.TestHost || c.ImageMode) {
			t.Errorf("%v in a test: %v, %v", command, c.TestHost, err)
		}
		if !dev && (err == nil || err.Error() != errDeployment.Error() || c.TestHost) {
			t.Errorf("%v without --dev: %v, %v", command, c.TestHost, err)
		}
	}
	if _, err := ParseEnv([]string{"run", "--dev", "--listen", "0.0.0.0:8443"}, testHost); err == nil {
		t.Error("a test that listens on every address")
	}
	if strings.Contains(errDeployment.Error(), DeploymentTestHost) {
		t.Errorf("the refusal names the value for tests: %v", errDeployment)
	}
	file := writeFile(t, filepath.Join(confDir(t), "halvod.env"), "HALVOD_DEPLOYMENT=image\n", 0o640)
	if _, err := ParseEnv(args(file), envOf(nil)); err == nil || !strings.Contains(err.Error(), "unknown key HALVOD_DEPLOYMENT") {
		t.Errorf("env file: %v", err)
	}
	c, err := ParseEnv(append([]string{"run", "--self-update", "enabled"}, devRun[1:]...), envOf(map[string]string{DeploymentKey: "image"}))
	if err != nil || !c.SelfUpdateDisabled {
		t.Errorf("self-update in the image: disabled %v, %v", c.SelfUpdateDisabled, err)
	}
}
