package cli

import (
	"errors"
	"os"
	"strings"

	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/updates"
)

// The SPEC-0014 D52 env file of the CLI (TASK-0135): every command that
// reads configuration loads /etc/halvo/halvo.env (IO.DefaultEnvFile) if it
// exists, or the file of --env-file, through the shared bounded parser
// (internal/shared/envfile). Under systemd the same file also arrives
// through EnvironmentFile=; reading it here as well is what refuses
// duplicates, unknown keys, secrets and unsafe modes at the start.

// envFileFlag is the per-invocation switch; it has no environment form.
const envFileFlag = "env-file"

// readsEnvFile reports whether a command loads the env file. The
// self-update helper reads only /etc/halvo/update.env (SPEC-0012 D42),
// version prints build facts, recover runs on a bare host from its own
// flags, the backup gateways are serve's children with their own --config,
// and the root gateway helper reads only its database URL credential
// (SPEC-0012 D55).
func readsEnvFile(args []string) bool {
	switch args[0] {
	case "--version", "-version", "version", "update", "recover", "backup-gateway-proxy", "backup-gateway-upstream", "backup-gateway-helper":
		return false
	}
	return true
}

// splitEnvFile removes --env-file PATH (or --env-file=PATH, one or two
// dashes) from args, before a "--" terminator, and returns the rest, the
// path and whether the flag was given. An empty path reads no file.
func splitEnvFile(args []string) (rest []string, path string, set bool, err error) {
	rest = make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		if !strings.HasPrefix(a, "-") || name != envFileFlag {
			rest = append(rest, a)
			continue
		}
		if set {
			return nil, "", false, errors.New("--env-file is given twice")
		}
		set = true
		if !hasValue {
			if i+1 >= len(args) {
				return nil, "", false, errors.New("--env-file needs a path")
			}
			i++
			value = args[i]
		}
		path = value
	}
	return rest, path, set, nil
}

// cliEnvKeys are the HALVO_* keys of the env file: config's and the
// variables read in this package and by the self-update service.
func cliEnvKeys() map[string]bool {
	return config.EnvFileKeys(envTLSAuto, envTLSDir, envACMEDir, envACMEDirectory, envACMEEmail, envHTTPListen, envDataDir,
		updates.EnvSelfUpdate, updates.EnvDeployment)
}

// loadEnvironment returns args without --env-file and the command's
// environment: the process environment over the env file (flag >
// environment > default, D52), with the K_FILE secrets resolved (D5).
func loadEnvironment(args []string, std IO) ([]string, config.Env, error) {
	rest, path, set, err := splitEnvFile(args)
	if err != nil {
		return nil, nil, err
	}
	if !set {
		path = std.DefaultEnvFile
	}
	values, err := config.LoadEnvFile(path, set, cliEnvKeys())
	if err != nil {
		return nil, nil, err
	}
	env := std.Env
	if env == nil {
		env = func(string) string { return "" }
	}
	if env(config.EnvDatabaseOwnerURL) != "" {
		return nil, nil, config.ErrOwnerURLNotCredential
	}
	// A secret and its K_FILE form are one setting: either form in the
	// process environment hides the file's K_FILE.
	for _, k := range config.SecretKeys() {
		if env(k) != "" || env(k+config.FileSuffix) != "" {
			delete(values, k+config.FileSuffix)
		}
	}
	// Before the K_FILE secrets, so a credential:<name> reference resolves
	// in the same directory.
	env, err = config.ResolveSecretFiles(withDefaultCredentials(env.Overlay(values), std.DefaultCredentialsDir))
	if err != nil {
		return nil, nil, err
	}
	return rest, env, nil
}

// withDefaultCredentials sets $CREDENTIALS_DIRECTORY to dir when it is not
// set and dir can be opened (TASK-0157 F2, SPEC-0012 D42, D43): the commands
// install.sh prints (`sudo halvo recovery init`, `sudo halvo master-key
// export`, `sudo halvo doctor`) run from a root shell, not from the unit,
// and find the database URL and the master key where the unit loads them
// from. Every credential is still read under the credential rule
// (config.ReadCredential); a directory only root may open stays closed to
// other users, whose commands fail as before. An explicit
// $CREDENTIALS_DIRECTORY (systemd, the root update helper) always wins.
func withDefaultCredentials(env config.Env, dir string) config.Env {
	if dir == "" || env(config.EnvCredentialsDirectory) != "" {
		return env
	}
	d, err := os.Open(dir) //nolint:gosec // the packaged directory, not user input
	if err != nil {
		return env
	}
	fi, err := d.Stat()
	_ = d.Close()
	if err != nil || !fi.IsDir() {
		return env
	}
	return env.Overlay(map[string]string{config.EnvCredentialsDirectory: dir})
}
