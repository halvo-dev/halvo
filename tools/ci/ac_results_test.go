package ci_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// TASK-0418 AC-01: root and runner-user steps share only their own job's
// runner-owned directory; matrix legs, retries and workflows cannot collide.
func TestACResultsAreJobLocal(t *testing.T) {
	root, err := os.OpenRoot(filepath.Join("..", "..", ".github", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, filename := range []string{"ci.yml", "e2e-eggs.yml"} {
		data, err := root.ReadFile(filename)
		if err != nil {
			t.Fatal(err)
		}
		var workflow struct {
			Env  map[string]string
			Jobs map[string]struct {
				Steps []struct {
					Run, Uses string
					With      map[string]string
				}
			}
		}
		if err := yaml.Unmarshal(data, &workflow); err != nil {
			t.Fatal(err)
		}
		if workflow.Env["AC_RESULTS_DIR"] != "" {
			t.Errorf("%s: results directory must be job-local", filename)
		}
		producers := 0
		for name, job := range workflow.Jobs {
			for _, step := range job.Steps {
				if !strings.HasPrefix(step.With["name"], "ac-results-") {
					continue
				}
				producers++
				// TASK-0431: a job may own a second directory under its
				// own variable (the systemd step of daemon-root).
				m := resultsPathRe.FindStringSubmatch(step.With["path"])
				if m == nil {
					t.Errorf("%s/%s: artifact does not use test results directory", filename, name)
					continue
				}
				init := "bash tools/ci/ac-results.sh"
				if m[1] != "AC_RESULTS_DIR" {
					init += " " + m[1]
				}
				initialized := false
				for _, s := range job.Steps {
					for _, line := range strings.Split(s.Run, "\n") {
						initialized = initialized || strings.TrimSpace(line) == init
					}
					if strings.HasPrefix(s.Uses, "actions/setup-go@") {
						break
					}
				}
				if !initialized {
					t.Errorf("%s/%s: runner must create results directory %s before Go/root steps", filename, name, m[1])
				}
			}
		}
		if producers == 0 {
			t.Errorf("%s: no AC artifacts found", filename)
		}
	}
}

var resultsPathRe = regexp.MustCompile(`^\$\{\{ env\.(AC_RESULTS_DIR|AC_[A-Z]+_RESULTS_DIR) \}\}$`)

// TASK-0431: a second directory under another variable, never any variable.
func TestACResultsNamedDirectory(t *testing.T) {
	runnerTemp := t.TempDir()
	envFile := filepath.Join(t.TempDir(), "env")
	run := func(arg string) ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), "bash", "ac-results.sh", arg) //nolint:gosec // the fixed script with the test's own variable names
		cmd.Env = append(os.Environ(), "RUNNER_TEMP="+runnerTemp, "GITHUB_ENV="+envFile)
		return cmd.CombinedOutput()
	}
	if out, err := run("AC_SYSTEMD_RESULTS_DIR"); err != nil {
		t.Fatalf("named directory: %v\n%s", err, out)
	}
	data, err := os.ReadFile(envFile) //nolint:gosec // the test's own env file
	if err != nil {
		t.Fatal(err)
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "AC_SYSTEMD_RESULTS_DIR=")
	if !ok || filepath.Dir(dir) != runnerTemp {
		t.Fatalf("named directory %q", data)
	}
	runnerRoot, err := os.OpenRoot(runnerTemp)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = runnerRoot.Close() }()
	if info, err := runnerRoot.Stat(filepath.Base(dir)); err != nil || !info.IsDir() {
		t.Fatalf("named directory %q: %v", dir, err)
	}
	for _, bad := range []string{"PATH", "GITHUB_ENV", "AC_RESULTS_DIR=x", "ac_x_results_dir", "AC__RESULTS_DIR"} {
		if out, err := run(bad); err == nil {
			t.Errorf("%q accepted: %s", bad, out)
		}
	}
	if after, err := os.ReadFile(envFile); err != nil || string(after) != string(data) { //nolint:gosec // the test's own env file
		t.Errorf("a refused name wrote %q", after)
	}
}

func TestACResultsInitialization(t *testing.T) {
	runnerTemp := t.TempDir()
	seen := make(chan string, 8)
	for i := range 8 {
		t.Run(fmt.Sprintf("job-%d", i), func(t *testing.T) {
			t.Parallel()
			envDir := t.TempDir()
			envRoot, err := os.OpenRoot(envDir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = envRoot.Close() }()
			runnerRoot, err := os.OpenRoot(runnerTemp)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = runnerRoot.Close() }()
			envFile := filepath.Join(envDir, "env")
			cmd := exec.CommandContext(t.Context(), "bash", "ac-results.sh")
			cmd.Env = append(os.Environ(), "RUNNER_TEMP="+runnerTemp, "GITHUB_ENV="+envFile)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("initialize results: %v\n%s", err, out)
			}
			data, err := envRoot.ReadFile("env")
			if err != nil {
				t.Fatal(err)
			}
			dir := strings.TrimSpace(strings.TrimPrefix(string(data), "AC_RESULTS_DIR="))
			info, err := runnerRoot.Stat(filepath.Base(dir))
			if err != nil {
				t.Fatal(err)
			}
			if filepath.Dir(dir) != runnerTemp || !info.IsDir() || info.Mode().Perm() != 0o700 {
				t.Fatalf("unsafe results directory %q: %v", dir, info.Mode())
			}
			seen <- dir
		})
	}
	t.Cleanup(func() {
		close(seen)
		unique := map[string]bool{}
		for dir := range seen {
			if unique[dir] {
				t.Errorf("jobs share results directory %s", dir)
			}
			unique[dir] = true
		}
		if len(unique) != 8 {
			t.Errorf("got %d distinct job directories, want 8", len(unique))
		}
	})
}
