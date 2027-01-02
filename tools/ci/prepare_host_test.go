package ci_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// dockerSuite matches a step that runs a Go or E2E suite with Docker
// fixtures: task test[:x], task e2e[:x] or an accheck-wrapped go test.
// The denylist oracle (halvo_gitoracle) needs git and no Docker (TASK-0626).
// The tests behind halvo_e2e use servers of their own process (TASK-0716).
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
				if strings.Contains(step.Run, " -name gitoracle -format gotest -- go test -count=1 -tags halvo_gitoracle ") {
					continue
				}
				if strings.HasPrefix(step.Run, "go run ./tools/ci/testselect go -tags halvo_e2e -run ") {
					continue
				}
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
	if steps != 6 {
		t.Errorf("found %d dockerd configuration steps, want 6 (daemon-root and daemon-image userns and proxy, e2e-tiers, e2e-eggs)", steps)
	}
}

// Task: TASK-0627 AC-10
//
// The required check `task scope` reports on every pull request of this
// repository. Its two steps: the results on the commit belong to the current
// base branch, and the files belong to the task of the title. Aggregate
// integration PRs are exempt from the second one only.
func TestTaskScopeCheck(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "pull-request.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		On   map[string]struct{ Types []string }
		Jobs map[string]struct {
			Name, If        string
			ContinueOnError string `yaml:"continue-on-error"`
			Permissions     yaml.Node
			Steps           []struct {
				Name, If, Run   string
				ContinueOnError string `yaml:"continue-on-error"`
				Env             map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	if len(workflow.On) != 1 || !slices.Equal(workflow.On["pull_request"].Types, []string{"opened", "synchronize", "reopened", "ready_for_review", "converted_to_draft", "edited"}) {
		t.Errorf("triggers %v: every event of ci.yml and `edited`", workflow.On)
	}
	scope := workflow.Jobs["scope"]
	if len(workflow.Jobs) != 1 || scope.Name != "task scope" || scope.If != forkGuard || scope.ContinueOnError != "" {
		t.Fatalf("want the one blocking job `task scope`, got %+v", workflow.Jobs)
	}
	if scope.Permissions.Kind != 0 {
		t.Error("the job must keep the workflow's read-only token")
	}
	base, files := -1, -1
	for i, step := range scope.Steps {
		if step.ContinueOnError != "" {
			t.Errorf("step %q is not blocking", step.Name)
		}
		switch {
		case strings.Contains(step.Run, "./tools/ci/peerrun -workflow ci.yml "):
			base = i
			if step.If != "" || !strings.Contains(step.Run, `-into "$BASE_REF"`) || step.Env["BASE_REF"] != "${{ github.event.pull_request.base.ref }}" {
				t.Errorf("the base branch check is conditional or reads another branch: %+v", step)
			}
		case strings.Contains(step.Run, "./tools/repocheck scope "):
			files = i
			if step.If != "(!startsWith(github.head_ref, 'integration/'))" || !strings.HasPrefix(step.Run, "set -o pipefail\n") {
				t.Errorf("the scope check must exempt only aggregate integration PRs and fail with its diff: %+v", step)
			}
		}
	}
	if base < 0 || files < base {
		t.Errorf("want the base branch check, then the file check; got steps %d and %d", base, files)
	}
	ci, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	// peerrun compares with the start of this title.
	if !strings.Contains(string(ci), "\nrun-name: \"${{ github.event_name == 'pull_request' && format('#{0} into {1}: {2}', github.event.pull_request.number, github.event.pull_request.base.ref, github.event.pull_request.title) || '' }}\"\n") {
		t.Error("ci.yml no longer names the base branch in its run title")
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
	// TASK-0627 AC-10: the shards were measured with -p=2, 3 and 4 on the
	// hosted runner (docs/dev/ci-selection.md); the other two were not.
	for job, want := range map[string]struct{ prefix, flags string }{
		"go-tests-1":   {"go run ./tools/ci/testselect go -- ", "-p=3"},
		"go-tests-2":   {"go run ./tools/ci/testselect go -- ", "-p=3"},
		"go-tests-3":   {"go run ./tools/ci/testselect go -- ", "-p=3"},
		"go-release":   {"go run ./tools/accheck run -name go-release ", "-p=2"},
		"restic-panel": {"go run ./tools/ci/testselect go -tags halvo_restic ", "-p=2"},
	} {
		found := false
		for _, step := range workflow.Jobs[job].Steps {
			if !strings.HasPrefix(step.Run, want.prefix) {
				continue
			}
			found = true
			if step.Env["GOFLAGS"] != want.flags {
				t.Errorf("%s job: %q runs with GOFLAGS %q, want %s", job, step.Run, step.Env["GOFLAGS"], want.flags)
			}
		}
		if !found {
			t.Errorf("%s job: no %q step", job, want.prefix)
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

// Task: TASK-0626 AC-03
//
// Deleting the preinstalled SDKs takes about 90 s, so only a hosted runner
// with little free space does it, and a persistent host never.
func TestDiskCleanupOnlyWhenSpaceIsShort(t *testing.T) {
	for _, tc := range []struct {
		name, environment string
		freeGiB           int
		cleaned           bool
	}{
		{"enough space", "github-hosted", 500, false},
		{"short of space", "github-hosted", 5, true},
		{"persistent host", "self-hosted", 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			calls := filepath.Join(bin, "calls")
			mockCommands(t, bin, map[string]string{
				"docker": "echo 29.10.1",
				"dpkg":   "exit 0",
				"sudo":   `echo "$*" >> "` + calls + `"`,
				"df":     fmt.Sprintf(`echo "Filesystem 1024-blocks Used Available Capacity Mounted"; echo "/dev/root 1 1 %d 1%% /"`, tc.freeGiB*1024*1024),
			})
			t.Setenv("GITHUB_ACTIONS", "true")
			t.Setenv("RUNNER_ENVIRONMENT", tc.environment)
			out, err := exec.CommandContext(t.Context(), "bash", "prepare-host.sh").CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			ran, err := os.ReadFile(calls) //nolint:gosec // this test's private temporary directory
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if cleaned := strings.HasPrefix(string(ran), "rm -rf -- /usr/share/dotnet "); cleaned != tc.cleaned {
				t.Errorf("cleaned %v, want %v; sudo ran %q\n%s", cleaned, tc.cleaned, ran, out)
			}
		})
	}
}

// Task: TASK-0626 AC-02
//
// The download helpers give up after three attempts and never put a time
// limit on the installation itself.
func TestDownloadHelpersRetryThreeTimes(t *testing.T) {
	for _, tc := range []struct {
		script   []string
		download string // the command of one attempt, as the mock logs it
	}{
		{[]string{"apt-install.sh", "jq"}, "--download-only"},
		{[]string{"apt-install.sh", "--update"}, " update"},
		{[]string{"install-chromium.sh"}, "exec playwright install chromium"},
		{[]string{"install-chromium.sh", "webkit", "firefox"}, "exec playwright install webkit"},
		{[]string{"install-chromium.sh", "webkit", "firefox"}, "exec playwright install firefox"},
	} {
		for failures, want := range map[int]struct {
			attempts int
			ok       bool
		}{0: {1, true}, 2: {3, true}, 3: {3, false}} {
			t.Run(fmt.Sprintf("%s/%s/%d failures", strings.Join(tc.script, " "), strings.TrimSpace(tc.download), failures), func(t *testing.T) {
				bin := t.TempDir()
				calls := filepath.Join(bin, "calls")
				mockCommands(t, bin, map[string]string{
					"sudo":  `if [ "$1" = grep ]; then exit 1; fi; [ "$1" = env ] && echo "$*" >> "` + calls + `"; "$@"`,
					"env":   "exit 0",
					"dpkg":  "exit 0",
					"sleep": "exit 0",
					"pnpm":  `echo "All system dependencies are installed."`,
					"timeout": fmt.Sprintf(`echo "timeout $*" >> "%[1]s"
case "$*" in *"%[2]s"*) test "$(grep -c -- "%[2]s" "%[1]s")" -gt %[3]d ;; esac`, calls, tc.download, failures),
				})
				out, err := exec.CommandContext(t.Context(), "bash", tc.script...).CombinedOutput() //nolint:gosec // fixed scripts of this directory
				if (err == nil) != want.ok {
					t.Fatalf("got error %v, want success %v\n%s", err, want.ok, out)
				}
				data, err := os.ReadFile(calls) //nolint:gosec // this test's private temporary directory
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Count(string(data), tc.download); got != want.attempts {
					t.Errorf("%d download attempts, want %d\n%s", got, want.attempts, data)
				}
				// A browser that failed three times ends the script before the next one.
				if next := strings.Contains(string(data), "install firefox"); len(tc.script) == 3 && strings.HasSuffix(tc.download, "webkit") && next != want.ok {
					t.Errorf("went on to the next browser: %v, want %v\n%s", next, want.ok, data)
				}
				if tc.script[len(tc.script)-1] == "jq" {
					if installed := strings.Contains(string(data), "\nenv DEBIAN_FRONTEND=noninteractive apt-get "); installed != want.ok {
						t.Errorf("installed %v, want %v\n%s", installed, want.ok, data)
					}
				}
			})
		}
	}
}

// Task: TASK-0626 AC-02
//
// The browser's Ubuntu packages come from Playwright's dry run and go through
// apt-install.sh, whose time limits run as root. An answer that is not
// understood completely fails instead of installing less.
func TestBrowserPackagesAreInstalledWithRootLimits(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		ok           bool
		packages     string
	}{
		{"missing packages", "Missing system dependencies (2):\n  libasound2t64\n  libstdc++6", true, "libasound2t64 libstdc++6"},
		{"nothing missing", "All system dependencies are installed.", true, ""},
		{"no answer", "", false, ""},
		{"apt error", "'apt-get install -s' exited with code 100", false, ""},
		{"incomplete list", "Missing system dependencies (3):\n  libnss3\n  xvfb", false, ""},
		{"option as a package", "Missing system dependencies (1):\n  --allow-unauthenticated", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			calls := filepath.Join(bin, "calls")
			mockCommands(t, bin, map[string]string{
				"sudo":    `if [ "$1" = grep ]; then exit 1; fi; echo "sudo $*" >> "` + calls + `"`,
				"timeout": `echo "timeout $*" >> "` + calls + `"`,
				"pnpm":    "cat <<'EOF'\n" + tc.answer + "\nEOF\nexit 1",
			})
			out, err := exec.CommandContext(t.Context(), "bash", "install-chromium.sh").CombinedOutput()
			if (err == nil) != tc.ok {
				t.Fatalf("got error %v, want success %v\n%s", err, tc.ok, out)
			}
			data, err := os.ReadFile(calls) //nolint:gosec // this test's private temporary directory
			if err != nil {
				t.Fatal(err)
			}
			got := string(data)
			if installs := strings.Contains(got, "--download-only"); installs != (tc.packages != "") {
				t.Errorf("installed packages: %v, want %q\n%s", installs, tc.packages, got)
			}
			if tc.packages != "" && !regexp.MustCompile(`(?m)^sudo timeout -k 10 \d+ apt-get .* install --download-only .* `+regexp.QuoteMeta(tc.packages)+`$`).MatchString(got) {
				t.Errorf("the packages must be downloaded by `sudo timeout ... apt-get`:\n%s", got)
			}
			if browser := strings.Contains(got, "timeout -k 10 180 pnpm --dir test/e2e exec playwright install chromium\n"); browser != tc.ok {
				t.Errorf("downloaded the browser: %v, want %v\n%s", browser, tc.ok, got)
			}
			if strings.Contains(got, "--with-deps") {
				t.Errorf("--with-deps starts apt-get without root's time limit:\n%s", got)
			}
		})
	}
}

// Task: TASK-0626 AC-02
//
// After a failed first attempt apt-install.sh leaves the first mirror of the
// hosted image out, but never the only one.
func TestSecondMirrorAfterAFailedAttempt(t *testing.T) {
	const first, others = firstMirror, otherMirrors
	for _, tc := range []struct {
		name           string
		failures       int
		mirrors, after string
		readOnly       bool
	}{
		{"no failure", 0, first + others, first + others, false},
		{"one failure", 1, first + others, others, false},
		{"two failures", 2, first + others, others, false},
		{"only mirror", 1, first, first, false},
		{"no list of mirrors", 1, "", "", false},
		// The next attempts still run, with the list as it was.
		{"list cannot be changed", 2, first + others, first + others, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			dir := t.TempDir()
			calls, mirrors := filepath.Join(bin, "calls"), filepath.Join(dir, "mirrors.txt")
			if tc.mirrors != "" {
				if err := os.WriteFile(mirrors, []byte(tc.mirrors), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			mockCommands(t, bin, map[string]string{
				"sudo":    `if [ "$1" = grep ]; then exit 1; fi; "$@"`,
				"sleep":   "exit 0",
				"timeout": fmt.Sprintf(`echo x >> "%[1]s"; test "$(grep -c x "%[1]s")" -gt %[2]d`, calls, tc.failures),
			})
			t.Setenv("APT_MIRRORS", mirrors)
			if tc.readOnly {
				// sed replaces the file, so the directory decides.
				if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // a directory needs its x bit
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // as above
			}
			out, err := exec.CommandContext(t.Context(), "bash", "apt-install.sh", "--update").CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if said := strings.Contains(string(out), "cannot leave out the first mirror"); said != tc.readOnly {
				t.Errorf("reported an unchanged list: %v, want %v\n%s", said, tc.readOnly, out)
			}
			data, err := os.ReadFile(mirrors) //nolint:gosec // this test's private temporary directory
			if err != nil && tc.mirrors != "" {
				t.Fatal(err)
			}
			if string(data) != tc.after {
				t.Errorf("mirrors are now %q, want %q", data, tc.after)
			}
		})
	}
}

// The list of a hosted runner has this form.
const (
	firstMirror  = "http://one.example/ubuntu/\tpriority:1\n"
	otherMirrors = "https://two.example/ubuntu/\tpriority:2\nhttps://three.example/ubuntu/\tpriority:3\n"
)

// mockCommands puts the commands first in PATH. apt-install.sh gets a list of
// mirrors in bin, as on a hosted runner, so no test reaches the machine's own.
func mockCommands(t *testing.T, bin string, commands map[string]string) {
	t.Helper()
	mirrors := filepath.Join(bin, "apt-mirrors.txt")
	if err := os.WriteFile(mirrors, []byte(firstMirror+otherMirrors), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APT_MIRRORS", mirrors)
	for name, body := range commands {
		// #nosec G306 -- executable mock commands in this test's private temporary directory.
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/bash\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}
