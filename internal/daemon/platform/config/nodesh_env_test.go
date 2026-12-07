package config

import (
	"os"
	"path/filepath"
	"testing"
)

// SPEC-0012 D52 (TASK-0119 fresh-VM finding): halvod run accepts every
// halvod.env node.sh writes on a fresh node. The fixtures are the bytes
// node.bats checks node.sh writes (deploy/install/test/fixtures/halvod-env).
func TestNodeShEnvParses(t *testing.T) {
	src := filepath.Join("..", "..", "..", "..", "deploy", "install", "test", "fixtures", "halvod-env")
	for name, check := range map[string]func(Config) bool{
		"self-signed.env": func(c Config) bool {
			return c.TLSCert == "/etc/halvo/halvod-tls/halvod.crt" && c.TLSKey == "/etc/halvo/halvod-tls/halvod.key" && c.TLSACMEDomain == "" && c.Listen == ":8443"
		},
		"files.env": func(c Config) bool {
			return c.TLSCert == "/srv/tls/node.crt" && c.TLSKey == "/srv/tls/node.key" && c.TLSACMEDomain == ""
		},
		"acme.env": func(c Config) bool {
			return c.TLSACMEDomain == "node1.example.com" && c.Listen == ":443" && c.TLSCert == "" && c.TLSACMEDir == DefaultACMEDir
		},
	} {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(src, name)) //nolint:gosec // a fixture of this repository
			if err != nil {
				t.Fatal(err)
			}
			// node.sh writes the file 0600 root (D42, D72).
			file := filepath.Join(confDir(t), "halvod.env")
			if err := os.WriteFile(file, data, 0o600); err != nil { //nolint:gosec // a repository fixture copied into the test's temporary directory
				t.Fatal(err)
			}
			c, err := ParseEnv([]string{"run", "--env-file", file}, Env{})
			if err != nil {
				t.Fatalf("halvod run refuses the env node.sh writes: %v", err)
			}
			if !check(c) || c.ReleaseURL != "https://releases.test" {
				t.Fatalf("%+v", c)
			}
		})
	}
}
