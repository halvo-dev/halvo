package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// dockerSuite matches a step that runs a Go or E2E suite with Docker
// fixtures: task test[:x], task e2e[:x] or an accheck-wrapped go test.
// test:install and test:fresh-vm bring their own containers or VM.
var dockerSuite = regexp.MustCompile(`(?m)(^|\s)(task (test|e2e|attack)(:[\w-]+)?|go run \./tools/(accheck run|ci/testselect go))\b`)

// TASK-0350 (SPEC-0015 D35): which jobs need the host preparation follows
// from what they run, not from a list of job names, so adding, renaming or
// dropping a job (e.g. a draft-reduced matrix) does not re-pin this test.
func TestDockerJobsPrepareHostBeforeFixtures(t *testing.T) {
	root, err := os.OpenRoot(filepath.Join("..", "..", ".github", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, filename := range []string{"ci.yml", "e2e-eggs.yml"} {
		var workflow struct {
			Env  map[string]string
			Jobs map[string]struct {
				If    string
				Steps []struct{ Run string }
			}
		}
		data, err := root.ReadFile(filename)
		if err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(data, &workflow); err != nil {
			t.Fatal(err)
		}
		if workflow.Env["GOFLAGS"] != "-p=4" {
			t.Errorf("%s: unbounded package build concurrency", filename)
		}
		suites := 0
		for name, job := range workflow.Jobs {
			needs := false
			for _, step := range job.Steps {
				for _, m := range dockerSuite.FindAllStringSubmatch(step.Run, -1) {
					if m[2] != "task test:install" && m[2] != "task test:fresh-vm" {
						needs = true
					}
				}
			}
			if !needs {
				continue
			}
			suites++
			t.Run(filename+"/"+name, func(t *testing.T) {
				for _, step := range job.Steps {
					if step.Run == "" {
						continue
					}
					if step.Run != "bash tools/ci/prepare-host.sh" {
						t.Fatalf("first command must prepare the Docker host, got %q", step.Run)
					}
					return
				}
				t.Fatal("missing host preparation")
			})
		}
		if suites == 0 {
			t.Errorf("%s: no job runs a Docker suite; the matcher is stale", filename)
		}
		if filename == "ci.yml" && !strings.Contains(workflow.Jobs["scope"].If, "!startsWith(github.head_ref, 'integration/')") {
			t.Errorf("scope must exempt aggregate integration PRs: %q", workflow.Jobs["scope"].If)
		}
	}
}

func TestCurrentDockerLeavesPersistentHostUntouched(t *testing.T) {
	bin := t.TempDir()
	for name, body := range map[string]string{
		"docker": "#!/bin/sh\necho 29.10.1\n",
		"dpkg":   "#!/bin/sh\ntest \"$1 $2 $3 $4\" = '--compare-versions 29.10.1 ge 29.4.3'\n",
		"sudo":   "#!/bin/sh\necho 'unexpected host mutation' >&2\nexit 91\n",
	} {
		// #nosec G306 -- executable mock commands in this test's private temporary directory.
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("RUNNER_ENVIRONMENT", "self-hosted")
	cmd := exec.CommandContext(t.Context(), "bash", "prepare-host.sh")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "satisfies halvod's minimum 29.4.3") {
		t.Fatalf("compatible persistent runner: %v\n%s", err, out)
	}
}

// TASK-0225: a hosted daemon-root job installs Docker, then restarts dockerd
// for prepare-host, userns-remap and the userland proxy within seconds.
// docker.service allows 3 starts per 60 s, so the fourth failed with "Job for
// docker.service failed" (reproduced on the VPS). Each of those restarts
// first resets the start limit.
func TestDockerRestartsResetTheStartLimit(t *testing.T) {
	const reset = "sudo systemctl reset-failed docker.service"
	root, err := os.OpenRoot(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	precededByReset := func(name, text string, restart func(string) bool) int {
		lines := strings.Split(text, "\n")
		found := 0
		for i, line := range lines {
			if !restart(strings.TrimSpace(line)) {
				continue
			}
			found++
			if i == 0 || strings.TrimSpace(lines[i-1]) != reset {
				t.Errorf("%s: %q without resetting docker.service's start limit first", name, strings.TrimSpace(line))
			}
		}
		return found
	}
	data, err := root.ReadFile("tools/ci/prepare-host.sh")
	if err != nil {
		t.Fatal(err)
	}
	if precededByReset("tools/ci/prepare-host.sh", string(data), func(l string) bool { return l == "sudo systemctl restart docker" }) == 0 {
		t.Error("prepare-host.sh: no dockerd restart found")
	}
	steps := 0
	for _, name := range []string{".github/workflows/ci.yml", ".github/workflows/e2e-eggs.yml"} {
		var workflow struct {
			Jobs map[string]struct{ Steps []struct{ Run string } }
		}
		data, err := root.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(data, &workflow); err != nil {
			t.Fatal(err)
		}
		for job, j := range workflow.Jobs {
			for _, step := range j.Steps {
				steps += precededByReset(name+"/"+job, step.Run, func(l string) bool {
					return strings.HasPrefix(l, ".github/workflows/scripts/docker-userns.sh ") ||
						strings.HasPrefix(l, ".github/workflows/scripts/docker-userland-proxy.sh ")
				})
			}
		}
	}
	if steps != 4 {
		t.Errorf("found %d dockerd configuration steps, want 4 (daemon-root userns and proxy, e2e-tiers, e2e-eggs)", steps)
	}
}

// TASK-0225: the Go shards run at most two packages at once, so
// their race-instrumented binaries and PostgreSQL containers fit the 8 GiB
// self-hosted machine (maintainer runner notes: reduce parallelism, not limits).
// TASK-0226: the restic-panel job ran internal/panel/... with the workflow's
// -p=4 and the OOM killer ended the httpapi binary the same way.
func TestGoJobBoundsTestPackageConcurrency(t *testing.T) {
	root, err := os.OpenRoot(filepath.Join("..", "..", ".github", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile("ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Run string
				Env map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	for job, prefix := range map[string]string{
		"go-tests-1":   "go run ./tools/ci/testselect go -- ",
		"go-tests-2":   "go run ./tools/ci/testselect go -- ",
		"go-tests-3":   "go run ./tools/ci/testselect go -- ",
		"restic-panel": "go run ./tools/ci/testselect go -tags halvo_restic ",
	} {
		found := false
		for _, step := range workflow.Jobs[job].Steps {
			if step.Run != prefix && !strings.HasPrefix(step.Run, prefix) {
				continue
			}
			found = true
			if step.Env["GOFLAGS"] != "-p=2" {
				t.Errorf("%s job: %q runs with GOFLAGS %q, want -p=2", job, step.Run, step.Env["GOFLAGS"])
			}
		}
		if !found {
			t.Errorf("%s job: no %q step", job, prefix)
		}
	}
}

// TASK-0226: the denylist oracle runs against the git that
// tools/ci/oracle-git.sh builds (Ubuntu's 2.43.0 has the literal-prefix
// globstar defect fixed in git 2.52.0), never the runner's distro git.
func TestDenylistOracleUsesThePinnedGit(t *testing.T) {
	root, err := os.OpenRoot(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(".github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct{ Steps []struct{ Run string } }
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	found := 0
	for job, j := range workflow.Jobs {
		for _, step := range j.Steps {
			if !strings.Contains(step.Run, "halvo_gitoracle") {
				continue
			}
			found++
			lines := strings.Split(strings.TrimSpace(step.Run), "\n")
			if len(lines) != 2 || lines[0] != `oracle_git=$(bash tools/ci/oracle-git.sh "${RUNNER_TEMP}/oracle-git")` ||
				!strings.HasPrefix(lines[1], `PATH="${oracle_git}:${PATH}" `) {
				t.Errorf("%s: the oracle step must put the pinned git first on PATH:\n%s", job, step.Run)
			}
		}
	}
	if found != 1 {
		t.Errorf("found %d git oracle steps, want 1", found)
	}
	script, err := root.ReadFile("tools/ci/oracle-git.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"version=2.56.1\n", "sha256=f0b0bf89264b9bd2e1c640363e7529643989da76281600473c50745cd34a607f\n", "sha256sum -c -"} {
		if !strings.Contains(string(script), want) {
			t.Errorf("oracle-git.sh: missing %q", want)
		}
	}
}
