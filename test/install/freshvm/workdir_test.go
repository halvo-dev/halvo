package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// freshVM runs fresh-vm.sh MODE DIR; the arguments reach the script
// through the environment, so the command line stays constant.
func freshVM(t *testing.T, mode, dir string, env ...string) ([]byte, error) {
	t.Helper()
	script, err := filepath.Abs("../fresh-vm.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-c", `exec bash "$FRESH_VM" "$FRESH_VM_MODE" "$PWD"`)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), append(env, "FRESH_VM="+script, "FRESH_VM_MODE="+mode)...)
	return cmd.CombinedOutput()
}

// Task: TASK-0316 AC-02
func TestPruneKeepsLogsAndReport(t *testing.T) {
	work := t.TempDir()
	for _, f := range []string{
		"artifacts/report.md", "artifacts/guest-commands.log", "build.env",
		"bin/0.90.0/halvo", "skel/releases/x.deb", "site/rel/releases/0.90.0/halvo.deb",
		"backup-bin/linux_amd64/restic", "vm/disk.qcow2", "vm/id", "key/key.pub", "tls/server.key", "phases/install/stable.json",
	} {
		p := filepath.Join(work, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := freshVM(t, "prune", work)
	if err != nil {
		t.Fatalf("prune: %v\n%s", err, out)
	}
	entries, err := os.ReadDir(work)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if want := []string{"artifacts", "build.env"}; !slices.Equal(left, want) {
		t.Fatalf("after prune %v, want %v", left, want)
	}
	for _, f := range []string{"artifacts/report.md", "artifacts/guest-commands.log"} {
		if _, err := os.Stat(filepath.Join(work, f)); err != nil {
			t.Fatalf("prune removed %s: %v", f, err)
		}
	}
}

// Task: TASK-0316 AC-02
func TestPruneRefusesAForeignDirectory(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "important.txt")
	if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := freshVM(t, "prune", dir)
	if err == nil || !strings.Contains(string(out), "does not look like a fresh-vm work directory") {
		t.Fatalf("prune of a foreign directory: err %v\n%s", err, out)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("prune touched a foreign directory: %v", err)
	}
}

// Task: TASK-0316 AC-02
func TestRunFailsEarlyWithoutDiskSpace(t *testing.T) {
	work := t.TempDir()
	out, err := freshVM(t, "run", work, "HALVO_FRESH_VM_MIN_FREE_MIB=1099511627776")
	if err == nil || !strings.Contains(string(out), "MiB free on the file system of") ||
		!strings.Contains(string(out), "HALVO_FRESH_VM_MIN_FREE_MIB") {
		t.Fatalf("run with too little space: err %v\n%s", err, out)
	}
}
