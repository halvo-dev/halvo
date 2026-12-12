package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Parity D2-10 (FT-R1b, SPEC-0014 D52): the real halvod entry path (main:
// config.Parse, logger setup, platform.Run) leaves the operator env file
// byte-for-byte unchanged, with its mode and mtime, also when the start
// fails. The run stops before Docker and root are needed: on a missing
// state directory and on one that holds no enrollment.
func TestHalvodRunLeavesOperatorEnvFileUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state func(t *testing.T) string
	}{
		{"missing state dir", func(t *testing.T) string { return filepath.Join(t.TempDir(), "missing") }},
		{"state dir without enrollment", func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "state")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := tc.state(t)
			envFile := filepath.Join(t.TempDir(), "halvod.env")
			operator := "# Halvo daemon settings, maintained by the operator.\n\n" +
				"HALVOD_DEV=true\n" +
				"# loopback only in dev mode\n" +
				"HALVOD_LISTEN=127.0.0.1:8443\n" +
				"HALVOD_LOG_MAX_FILE=7\n" +
				"# trailing comment without newline"
			if err := os.WriteFile(envFile, []byte(operator), 0o600); err != nil {
				t.Fatal(err)
			}
			// An old mtime, so a rewrite shows even on a coarse clock.
			old := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
			if err := os.Chtimes(envFile, old, old); err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(envFile)
			if err != nil {
				t.Fatal(err)
			}

			cmd := exec.CommandContext(t.Context(), os.Args[0], "run", "--env-file", envFile, "--state-dir", state) //nolint:gosec // the test binary itself
			cmd.Env = append(os.Environ(), mainEnv+"=1")
			var stderr strings.Builder
			cmd.Stderr = &stderr
			err = cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("want exit 1 from a failed start, got %v (stderr %q)", err, stderr.String())
			}
			// main logs "halvod stopped" only when platform.Run returns, so
			// the file was parsed and the run path was taken.
			if !strings.Contains(stderr.String(), `"msg":"halvod stopped"`) {
				t.Fatalf("start did not reach platform.Run: %q", stderr.String())
			}

			data, err := os.ReadFile(envFile) //nolint:gosec // test path
			if err != nil {
				t.Fatal(err)
			}
			after, err := os.Lstat(envFile)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(data, []byte(operator)) {
				t.Fatalf("operator env file rewritten:\n got %q\nwant %q", data, operator)
			}
			if !after.ModTime().Equal(before.ModTime()) || after.Mode() != before.Mode() || after.Size() != before.Size() {
				t.Fatalf("operator env file touched: mtime %v -> %v, mode %v -> %v", before.ModTime(), after.ModTime(), before.Mode(), after.Mode())
			}
		})
	}
}
