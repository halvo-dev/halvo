package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/backup"
)

// mainEnv re-enters main in the test binary (the flag parser reads no host
// environment in a test binary, see config.hostEnv).
const mainEnv = "GO_TEST_DAEMON_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(mainEnv) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TASK-0157 F1: halvod -h and halvod <command> -h print the flag list with
// defaults on standard error and exit 2, like halvo.
func TestHelpPrintsFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"run", "-h"}, []string{"usage: halvod run [flags]", "-listen", `(default ":8443")`}},
		{[]string{"enroll", "--help"}, []string{"-panel", "-token-file"}},
		{[]string{"doctor", "-h"}, []string{"-json", "-probe"}},
		{[]string{"setup-docker", "-h"}, []string{"-userns-remap"}},
		{[]string{"-h"}, []string{"usage: halvod enroll|run", "halvod <command> -h"}},
		{[]string{"--help"}, []string{"usage: halvod enroll|run"}},
	} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], tc.args...) //nolint:gosec // the test binary itself
		cmd.Env = append(os.Environ(), mainEnv+"=1")
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 {
			t.Fatalf("%v: want exit 2, got %v (stderr %q)", tc.args, err, stderr.String())
		}
		for _, w := range tc.want {
			if !strings.Contains(stderr.String(), w) {
				t.Errorf("%v: stderr lacks %q:\n%s", tc.args, w, stderr.String())
			}
		}
		if stdout.Len() != 0 {
			t.Errorf("%v: unexpected stdout %q", tc.args, stdout.String())
		}
	}
}

// SPEC-0003 D60: the archive helper and its sandbox run only when the daemon
// starts them. By hand they read nothing, say nothing and exit with the code
// that means so.
// Task: TASK-0577
func TestAttackArchiveHelperByHand(t *testing.T) {
	archive, err := os.Open("../../internal/daemon/archive/testdata/7z/copy.7z")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = archive.Close() }()
	for _, args := range [][]string{
		{backup.ArchiveHelperCommand}, {backup.ArchiveSandboxCommand}, {backup.ArchiveSandboxCommand, "5", "nonce", "--", backup.ArchiveHelperCommand},
	} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], args...) //nolint:gosec // the test binary itself
		cmd.Env = append(os.Environ(), mainEnv+"=1")
		cmd.ExtraFiles = []*os.File{archive}
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != int(backup.ArchiveRefused) || len(out) != 0 {
			t.Errorf("%v: %v, output %q", args, err, out)
		}
	}
}
