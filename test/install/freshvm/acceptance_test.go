//go:build halvo_freshvm

package main

import (
	"os"
	"os/exec"
	"testing"
)

// This tag is enabled only by the D24 runner, after its candidate build.
// Ordinary CI must not emit a skipped result in place of this heavy run.
// AC: SPEC-0012 AC-09
func TestFreshVMAcceptance(t *testing.T) {
	work := os.Getenv("HALVO_FRESH_VM_WORK")
	if work == "" {
		t.Fatal("HALVO_FRESH_VM_WORK must name the artifacts built by the D24 runner")
	}
	cmd := exec.CommandContext(t.Context(), "bash", "../fresh-vm.sh", "run", work)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("fresh-VM acceptance: %v", err)
	}
}
