package store

import (
	"bytes"
	"os"
	"os/exec"
	"testing"
	"time"
)

const ownProcessEnv = "HALVO_STORE_TEST_OWN_PROCESS"

// ranInOwnProcess runs the calling top-level test in a process of its own
// and reports true once it passed there; in that process it reports false and
// the test does its work. SQLite in Go guards its page cache and its allocator
// with locks of the whole process, so two tests that each fill a buffer to
// ActivityLimit in one process take twice as long as one of them alone.
func ranInOwnProcess(t *testing.T) bool {
	t.Helper()
	if os.Getenv(ownProcessEnv) == t.Name() {
		return false
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-test.run=^" + t.Name() + "$", "-test.count=1", "-test.v"}
	if deadline, ok := t.Deadline(); ok {
		// The child times out first and prints its own goroutines.
		args = append(args, "-test.timeout="+(time.Until(deadline)*9/10).String())
	}
	cmd := exec.CommandContext(t.Context(), exe, args...) //nolint:gosec // this test binary, fixed arguments
	cmd.Env = append(os.Environ(), ownProcessEnv+"="+t.Name())
	out, err := cmd.CombinedOutput()
	// A child that ran nothing also exits with 0.
	if err != nil || !bytes.Contains(out, []byte("--- PASS: "+t.Name()+" ")) {
		t.Fatalf("own process: %v\n%s", err, out)
	}
	t.Logf("%s", out)
	return true
}
