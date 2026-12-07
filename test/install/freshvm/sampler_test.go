package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSamplerReplacesLeftoverAndRefusesStopFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		loaded string
		stop   string
		fail   bool
	}{
		{"absent", "", "0", false},
		{"leftover", "loaded", "0", false},
		{"stop failure", "loaded", "7", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "commands")
			const fakeCommands = `systemctl() {
printf '%s\n' "$*" >> "$SAMPLER_TEST_LOG"
case "$1" in
  list-units) printf '%s' "$SAMPLER_TEST_LOADED" ;;
  stop) return "$SAMPLER_TEST_STOP" ;;
  reset-failed) return 1 ;; # the stopped transient unit may already be gone
  *) return 99 ;;
esac
}
systemd-run() {
  printf 'start\n' >> "$SAMPLER_TEST_LOG"
}
`
			cmd := exec.CommandContext(t.Context(), "bash", "-c", fakeCommands+samplerScript)
			cmd.Env = []string{"SAMPLER_TEST_LOG=" + log,
				"SAMPLER_TEST_LOADED=" + tc.loaded, "SAMPLER_TEST_STOP=" + tc.stop}
			out, err := cmd.CombinedOutput()
			if (err != nil) != tc.fail {
				t.Fatalf("sampler start: %v: %s", err, out)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			data, err := root.ReadFile("commands")
			if err != nil {
				t.Fatal(err)
			}
			commands := string(data)
			if strings.Contains(commands, "start\n") == tc.fail {
				t.Fatalf("unexpected start after cleanup: %s", commands)
			}
			if tc.loaded != "" && !strings.Contains(commands, "stop halvo-fresh-vm-vmstat.service\n") {
				t.Fatalf("leftover was not stopped: %s", commands)
			}
			if !tc.fail && !strings.Contains(commands, "reset-failed halvo-fresh-vm-vmstat.service\nstart\n") {
				t.Fatalf("failed state was not cleared before start: %s", commands)
			}
		})
	}
}

func TestSamplerCleanupRunsOnSuccessFailureAndCancellation(t *testing.T) {
	stepErr := errors.New("scenario failure")
	for _, scenario := range []string{"success", "failure", "cancellation", "cleanup failure"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			wrapper, script := fakeSSH(t, "")
			if scenario == "cleanup failure" {
				fixture, err := os.OpenRoot(filepath.Dir(wrapper))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = fixture.Close() }()
				file, err := fixture.OpenFile(filepath.Base(wrapper), os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := file.WriteString("exit 7\n"); err != nil {
					_ = file.Close()
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			}
			f := &flow{vm: &vm{ssh: wrapper, log: &bytes.Buffer{}}, report: &report{}}
			err := f.runSteps(ctx, []flowStep{{name: "test scenario", fn: func(context.Context) error {
				switch scenario {
				case "failure":
					return stepErr
				case "cancellation":
					cancel()
					return ctx.Err()
				}
				return nil
			}}})
			if scenario == "success" && err != nil || scenario != "success" && err == nil {
				t.Fatalf("scenario %s: %v", scenario, err)
			}
			if scenario == "failure" && !errors.Is(err, stepErr) {
				t.Fatalf("original failure lost: %v", err)
			}
			if scenario == "cancellation" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation lost: %v", err)
			}
			root, err := os.OpenRoot(filepath.Dir(script))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			sent, err := root.ReadFile(filepath.Base(script))
			if err != nil || string(sent) != samplerCleanupScript {
				t.Fatalf("cleanup did not run with a live context: %q, %v", sent, err)
			}
		})
	}
}
