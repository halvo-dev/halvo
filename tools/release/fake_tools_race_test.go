//go:build race

package main

import (
	"bytes"
	"errors"
	"os/exec"
	"testing"
)

// Task: TASK-0481 AC-02
// Removing fake CLI exit sleeps must not hide races or turn failures into
// success. The probe joins all its work before exiting, then the race
// runtime must still report the conflicting writes and fail the child.
func TestFakeToolsRetainRaceDetection(t *testing.T) {
	t.Parallel()
	tool := fakeTool(t, "race-probe", "GORACE=atexit_sleep_ms=0 exitcode=66 log_path=stderr halt_on_error=0")
	script, err := readLimitedFile(tool, maxScriptBytes)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "/bin/sh")
	cmd.Stdin = bytes.NewReader(script)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 66 || !bytes.Contains(out, []byte("WARNING: DATA RACE")) {
		t.Fatalf("fake CLI hid the probe's race: exit=%v, output=%s", err, out)
	}
}
