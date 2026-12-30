package config

import "testing"

// The state directory outlives the process: next to the master key, or the
// default directory when the key is a credential (the package and Compose).
//
// Task: TASK-0543 AC-01
func TestStateDir(t *testing.T) {
	for _, c := range []struct{ key, credentials, want string }{
		{DefaultMasterKeyFile, "", "/var/lib/halvo/panel"},
		{"/run/credentials/halvo.service/master.key", "/run/credentials/halvo.service", "/var/lib/halvo/panel"},
		{"/run/secrets/master.key", "/run/secrets/", "/var/lib/halvo/panel"},
		{"/srv/halvo/master.key", "/run/credentials/halvo.service", "/srv/halvo"},
		{"dev/master.key", "", "dev"},
	} {
		env := func(k string) string { return map[string]string{EnvCredentialsDirectory: c.credentials}[k] }
		if got := StateDir(c.key, env); got != c.want {
			t.Errorf("%s with the credentials in %q: %s, want %s", c.key, c.credentials, got, c.want)
		}
	}
}
