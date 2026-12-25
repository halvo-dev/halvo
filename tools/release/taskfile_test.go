package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Task: TASK-0345 AC-02
func TestIncludedReleaseTaskVersion(t *testing.T) {
	// Serial: task must not see RELEASE_VERSION in the environment.
	t.Setenv("RELEASE_VERSION", "") // Register restoration before testing absence.
	if err := os.Unsetenv("RELEASE_VERSION"); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "task", "--dry",
		"release:verify:published", "release:rebuild", "release:sign",
		"VERSION=0.0.0-wrong", "RELEASE_VERSION=9.8.7", "REPO=owner/halvo",
		"PUBKEYS=public-key.pub", "SECKEY=test-key.key", "REPORT=report.json", "BIN=release-tool")
	cmd.Dir = repoRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("task dry-run: %v\n%s", err, out)
	}
	for _, task := range []string{"release:verify:published", "release:rebuild", "release:sign"} {
		t.Run(task, func(t *testing.T) {
			for _, line := range strings.Split(string(out), "\n") {
				if strings.Contains(line, "task: ["+task+"]") && strings.Contains(line, `-version "9.8.7"`) && !strings.Contains(line, `-version "0.0.0-wrong"`) {
					return
				}
			}
			t.Fatalf("CLI release version did not reach %s: %s", task, out)
		})
	}
	cmd = exec.CommandContext(t.Context(), "task", "--dry", "release:verify:published", "VERSION=9.8.7")
	cmd.Dir = repoRoot
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "RELEASE_VERSION") {
		t.Fatalf("missing RELEASE_VERSION must fail: %v\n%s", err, out)
	}
}
