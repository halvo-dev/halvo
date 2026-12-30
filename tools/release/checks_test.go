package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
	"go.yaml.in/yaml/v3"
)

func readWorkflow(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func readCandidateWorkflow(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", candidateWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Task: TASK-0460 AC-01
// Task: TASK-0460 AC-02
// Task: TASK-0460 AC-03
// Task: TASK-0460 AC-04
// Task: TASK-0460 AC-06
func TestRepositoryCandidateWorkflow(t *testing.T) {
	data := []byte(readCandidateWorkflow(t))
	if p := checkCandidateWorkflow(data); len(p) > 0 {
		t.Fatalf("release candidate: %v", p)
	}
	var wf candidateWorkflowDoc
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	if len(wf.Jobs) != 3 {
		t.Fatalf("candidate jobs: got %d, want build, image and assemble", len(wf.Jobs))
	}
	if !strings.Contains(wf.RunName, "${{ github.sha }}") {
		t.Error("run title must identify the candidate commit")
	}
	releaseWorkflow := readWorkflow(t)
	for _, tt := range []struct {
		job       string
		runs      []string
		upload    string
		needs     []string
		imageSBOM int
	}{
		{"build", []string{candidateGuard, candidateBuild}, "dist-build", nil, 0},
		{"image", []string{candidateGuard, candidateDockerStore, candidateImage}, "dist-image-${{ matrix.arch }}", []string{"build"}, 0},
		{"assemble", []string{candidateGuard, candidateSource, candidateAssemble}, candidateArtifactName, []string{"build", "image"}, 4},
	} {
		t.Run(tt.job, func(t *testing.T) {
			job := wf.Jobs[tt.job]
			var needs []string
			switch job.Needs.Kind {
			case yaml.ScalarNode:
				needs = []string{job.Needs.Value}
			case yaml.SequenceNode:
				if err := job.Needs.Decode(&needs); err != nil {
					t.Fatal(err)
				}
			}
			if !slices.Equal(needs, tt.needs) {
				t.Fatalf("needs %v, want %v", needs, tt.needs)
			}
			var runs []string
			imageSBOMs := 0
			for _, step := range job.Steps {
				if step.Run != "" {
					runs = append(runs, strings.TrimSpace(step.Run))
				}
				if step.Uses != "" && !strings.Contains(releaseWorkflow, "uses: "+step.Uses) {
					t.Errorf("action %q is not pinned to the same revision as release.yml", step.Uses)
				}
				if strings.HasPrefix(step.Uses, "anchore/sbom-action@") {
					imageSBOMs++
				}
			}
			if !slices.Equal(runs, tt.runs) || imageSBOMs != tt.imageSBOM {
				t.Fatalf("expected release steps missing or reordered; got scripts %q and %d image SBOMs", runs, imageSBOMs)
			}
			last := job.Steps[len(job.Steps)-1]
			if !strings.HasPrefix(last.Uses, "actions/upload-artifact@") || last.With["name"] != tt.upload {
				t.Fatalf("last step must upload %q", tt.upload)
			}
		})
	}
}

// Task: TASK-0460 AC-06
func TestCandidateWorkflowRefuses(t *testing.T) {
	wf := readCandidateWorkflow(t)
	build := "        run: " + candidateBuild
	trigger := "  workflow_dispatch:"
	source := "      - name: Record candidate source\n        run: |\n          " + strings.ReplaceAll(candidateSource, "\n", "\n          ") + "\n"
	concurrency := "concurrency:\n  group: " + candidateGroup + "\n  cancel-in-progress: true\n"
	const deniedRun = "shell script is not approved"
	for _, tt := range []struct {
		name, old, new, want string
	}{
		{"extra trigger", trigger, trigger + "\n  pull_request:", "only push to main"},
		{"missing manual trigger", trigger, "", "only push to main"},
		{"wildcard branch", "branches: [main]", "branches: ['*']", "only push to main"},
		{"extra tag filter", "branches: [main]", "branches: [main]\n    tags: [v*]", "only push to main"},
		{"write permission", "  contents: read", "  contents: write", "top-level permissions"},
		{"oidc", "      contents: read", "      contents: read\n      id-token: write", "job build: permissions"},
		{"other read permission", "      contents: read", "      contents: read\n      packages: read", "job build: permissions"},
		{"missing job permissions", "    permissions:\n      contents: read\n", "", "job build: permissions"},
		{"secret", build, build + "\n        env:\n          KEY: ${{ secrets.RELEASE_KEY }}", "secret other than"},
		{"secret object", build, build + "\n        env:\n          KEY: ${{ toJSON(SeCrEtS) }}", "secret other than"},
		{"bracketed secret", build, build + "\n        env:\n          KEY: ${{ secrets['RELEASE_KEY'] }}", "secret other than"},
		{"escaped secret", "name: build artifacts", `name: "build ${{ \x73ecrets.RELEASE_KEY }}"`, "secret other than"},
		{"quoted matrix arch", "- arch: arm64", `- arch: 'arm64" -version "x"'`, "image matrix must include exactly"},
		{"extra matrix entry", "runner: ubuntu-24.04-arm", "runner: ubuntu-24.04-arm\n          - arch: amd64\n            runner: ubuntu-24.04", "image matrix must include exactly"},
		{"changed matrix runner", "runner: ubuntu-24.04-arm", "runner: ubuntu-22.04", "image matrix must include exactly"},
		{"extra matrix dimension", "      matrix:", "      matrix:\n        extra: [value]", "field extra not found"},
		{"changed image runs-on", "runs-on: ${{ matrix.runner }}", "runs-on: ubuntu-24.04", "runs-on must be"},
		{"changed build runs-on", "runs-on: ubuntu-24.04", "runs-on: ubuntu-22.04", "runs-on must be"},
		{"strategy on build", "    name: build artifacts\n", "    name: build artifacts\n    strategy: {}\n", "strategy is only allowed in the image job"},
		{"conditional step", build, build + "\n        if: github.actor == 'x'", "have no condition"},
		{"SBOM of another file", "/halvod_${{ env.VERSION }}_linux_amd64.tar", "/x_${{ env.VERSION }}_linux_amd64.tar", "action inputs are not approved"},
		{"artifact without sha", candidateArtifactName, "release-candidate-${{ env.VERSION }}", "action inputs are not approved"},
		{"source not recorded", source, "", "record the candidate source before uploading"},
		{"movable ref", "actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5", "actions/setup-go@v7", "not pinned to a commit SHA"},
		{"unreviewed SHA", "actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5", "actions/setup-go@" + strings.Repeat("a", 40), "action is not approved"},
		{"pinned cosign action", "actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5", "sigstore/cosign-installer@756fe2d284c7292c4e9b62c8a28f1e5629c59532", "action is not approved"},
		{"checkout credentials", "persist-credentials: false", "persist-credentials: true", "action inputs are not approved"},
		{"Go cache", "          cache: false", "          cache: true", "action inputs are not approved"},
		{"Node cache", "          package-manager-cache: false", "          cache: pnpm", "action inputs are not approved"},
		{"pnpm cache", " # v6.1.1", " # v6.1.1\n        with:\n          cache: true", "action inputs are not approved"},
		{"SBOM release upload", "upload-release-assets: false", "upload-release-assets: true", "action inputs are not approved"},
		{"reusable job", "    name: build artifacts\n", "    uses: owner/repo/.github/workflows/release.yml@main\n", "field uses not found"},
		{"environment", "    name: build artifacts\n", "    environment: release\n", "field environment not found"},
		{"custom shell", build, build + "\n        shell: custom {0}", "field shell not found"},
		{"gh release", build, build + "\n      - run: gh release create v0.0.0-candidate.1 --draft", deniedRun},
		{"channel release", build, build + "\n      - run: command 'gh' release upload channels beta.json", deniedRun},
		{"cosign", build, build + "\n      - run: cosign sign-blob dist/manifest.json", deniedRun},
		{"docker push", build, build + "\n      - run: docker push ghcr.io/example/halvo:latest", deniedRun},
		{"publish-channel", build, build + "\n      - run: go -C tools/release run . publish-channel", deniedRun},
		{"tag", build, build + "\n      - run: git tag v0.0.0-candidate.1", deniedRun},
		{"minisign", build, build + "\n      - run: minisign -S -m dist/manifest.json", deniedRun},
		{"release sign task", build, build + "\n      - run: task release:sign", deniedRun},
		{"release verify task", build, build + "\n      - run: task release:verify", deniedRun},
		{"hidden command", build, build + " && ./publish.sh", deniedRun},
		{"missing module verification", "          go mod verify", "          true", "release command runs before the test-build guard"},
		{"build before guard", "      - name: Refuse test builds", "      - run: " + candidateBuild + "\n      - name: Refuse test builds", "release command runs before the test-build guard"},
		// TASK-0626: one reviewed concurrency value and a limit per job.
		{"no concurrency", concurrency, "", "concurrency must cancel only"},
		{"other concurrency group", candidateGroup, "release-candidate-${{ github.ref }}", "concurrency must cancel only"},
		{"cancelled re-run", " && github.run_attempt == 1", "", "concurrency must cancel only"},
		{"cancelled dispatch", "github.event_name == 'push' && ", "", "concurrency must cancel only"},
		{"no cancellation", "cancel-in-progress: true", "cancel-in-progress: false", "concurrency must cancel only"},
		{"implicit cancellation", "  cancel-in-progress: true\n", "", "concurrency must cancel only"},
		{"computed cancellation", "cancel-in-progress: true", "cancel-in-progress: ${{ github.run_attempt > 1 }}", "cannot unmarshal"},
		{"second concurrency value", concurrency, concurrency + concurrency, "already defined"},
		{"extra concurrency field", concurrency, concurrency + "  queue: max\n", "field queue not found"},
		{"job concurrency", "    name: build artifacts\n", "    name: build artifacts\n    concurrency: release\n", "field concurrency not found"},
		{"job without a timeout", "    timeout-minutes: 45\n", "", "job build: timeout-minutes must be"},
		{"job with a long timeout", "    timeout-minutes: 30\n", "    timeout-minutes: 360\n", "job assemble: timeout-minutes must be"},
		{"unguarded private job", "    if: " + candidatePublic, "    if: always()", "must skip private repositories"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(wf, tt.old) {
				t.Fatalf("candidate workflow lacks mutation target %q", tt.old)
			}
			problems := checkCandidateWorkflow([]byte(strings.Replace(wf, tt.old, tt.new, 1)))
			if !strings.Contains(strings.Join(problems, "\n"), tt.want) {
				t.Fatalf("problems %q, want %q", problems, tt.want)
			}
		})
	}
}

// Task: TASK-0460 AC-04
func TestCandidateSourceSummary(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "github-env")
	summaryFile := filepath.Join(dir, "job-summary")
	t.Setenv("GITHUB_SHA", "0123456789abcdef0123456789abcdef01234567")
	t.Setenv("GITHUB_REF", "refs/heads/feature%candidate")
	t.Setenv("GITHUB_ENV", envFile)
	t.Setenv("GITHUB_STEP_SUMMARY", summaryFile)
	cmd := exec.CommandContext(t.Context(), "bash", "-c", candidateSource)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("record candidate source: %v\n%s", err, out)
	}
	for file, want := range map[string]string{
		envFile:     "CANDIDATE_SHA=0123456789ab\n",
		summaryFile: "    commit 0123456789ab\n    ref refs/heads/feature%candidate\n",
	} {
		data, err := readLimitedFile(file, 1024)
		if err != nil || string(data) != want {
			t.Errorf("%s contains %q, want %q (read error: %v)", filepath.Base(file), data, want, err)
		}
	}
}

// Task: TASK-0460 AC-03
func TestCandidateTaskUpgradeFloor(t *testing.T) {
	t.Setenv("MIN_UPGRADE_FROM", "") // Restore the caller's environment after testing absence.
	if err := os.Unsetenv("MIN_UPGRADE_FROM"); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, version, previous string
		floorFlag               string
		cmd                     *exec.Cmd
	}{
		{
			name: "tagged", version: "1.0.0", previous: "previous.json",
			cmd: exec.CommandContext(t.Context(), "task", "--dry", "release:build", "release:assemble",
				"VERSION=1.0.0", "IMAGES=false", "PREVIOUS=previous.json"),
		},
		{
			name: "empty floor", version: "1.0.0", previous: "previous.json",
			cmd: exec.CommandContext(t.Context(), "task", "--dry", "release:build", "release:assemble",
				"VERSION=1.0.0", "IMAGES=false", "PREVIOUS=previous.json", "MIN_UPGRADE_FROM="),
		},
		{
			name: "candidate", version: "0.0.0-candidate.1", floorFlag: ` -min-upgrade-from "0.0.0-candidate.1"`,
			cmd: exec.CommandContext(t.Context(), "task", "--dry", "release:build", "release:assemble",
				"VERSION=0.0.0-candidate.1", "IMAGES=false", "MIN_UPGRADE_FROM=0.0.0-candidate.1"),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.cmd.Dir = repoRoot
			// CI forces color; Task then wraps each line in ANSI codes.
			tt.cmd.Env = append(os.Environ(), "NO_COLOR=1")
			out, err := tt.cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("task --dry: %v\n%s", err, out)
			}
			assemble := `task: [release:assemble] cd tools/release && go run . assemble -src ../.. -dir ../../dist -version "` + tt.version + `"`
			if tt.previous != "" {
				assemble += ` -previous "` + tt.previous + `"`
			}
			build := `task: [release:build] cd tools/release && go run . build -src ../.. -out ../../dist -version "` +
				tt.version + `" -arches "amd64,arm64" -images=false -backup-binaries ../../.cache/binaries/release -source-packages ../../.cache/source-packages`
			lines := strings.Split(string(out), "\n")
			for _, want := range []string{build + tt.floorFlag, assemble + tt.floorFlag} {
				if !slices.Contains(lines, want) {
					t.Errorf("missing %q in task --dry output:\n%s", want, out)
				}
			}
		})
	}
}

// Task: TASK-0460 AC-03
// Task: TASK-0460 AC-04
func TestCandidateBuildAndAssembleUpgradeFloor(t *testing.T) {
	const version = "0.0.0-candidate.1"
	src := newFixture(t, fixtureOptions{})
	out := t.TempDir()
	sources, _ := fakeSourcePackages(t)
	build := []string{"-src", src, "-out", out, "-version", version, "-arches", "amd64", "-source-packages", sources,
		"-distros", "noble", "-images=false", "-webui=false", "-no-backup-binaries", "-min-upgrade-from", version}
	if err := runBuild(t.Context(), build, io.Discard); err != nil {
		t.Fatal(err)
	}
	checkManifest := func() {
		t.Helper()
		if m := readManifest(t, out, version); m.MinUpgradeFrom != version || m.Channel != release.ChannelBeta {
			t.Fatalf("candidate upgrade floor %q, channel %q", m.MinUpgradeFrom, m.Channel)
		}
	}
	checkManifest()
	assemble := []string{"-src", src, "-dir", out, "-version", version}
	err := runAssemble(t.Context(), assemble, io.Discard)
	mustContain(t, err, "min_upgrade_from is newer than version")
	if err := runAssemble(t.Context(), append(assemble, "-min-upgrade-from", version), io.Discard); err != nil {
		t.Fatal(err)
	}
	checkManifest()
}

// AC-03, negative cases 1 and 2: the real release.yml passes the static
// check, and the whole repository has no OpenPGP imports or tooling.
// AC: SPEC-0012 AC-03
func TestRepositoryPassesReleaseChecks(t *testing.T) {
	if p := checkWorkflow([]byte(readWorkflow(t))); len(p) > 0 {
		t.Fatalf("release.yml: %v", p)
	}
	p, err := checkOpenPGP(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(p) > 0 {
		t.Fatalf("OpenPGP check: %v", p)
	}
}

// Task: TASK-0460 AC-03
func TestReleaseWorkflowRefusesCandidateUpgradeFloor(t *testing.T) {
	wf := readWorkflow(t)
	const build = `        run: task release:build VERSION="$VERSION" IMAGES=false`
	for _, tt := range []struct {
		name, old, new string
	}{
		{"workflow env", "\nenv:\n", "\nenv:\n  MIN_UPGRADE_FROM: 0.1.0\n"},
		{"job env", "    name: build artifacts\n", "    name: build artifacts\n    env:\n      MIN_UPGRADE_FROM: 0.1.0\n"},
		{"step env", build, build + "\n        env:\n          MIN_UPGRADE_FROM: 0.1.0"},
		{"shell argument", build, build + ` MIN_UPGRADE_FROM="$VERSION"`},
		{"escaped env key", "\nenv:\n", "\nenv:\n  " + `"\x4dIN_UPGRADE_FROM": 0.1.0` + "\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(wf, tt.old) {
				t.Fatalf("release workflow lacks mutation target %q", tt.old)
			}
			problems := checkWorkflow([]byte(strings.Replace(wf, tt.old, tt.new, 1)))
			if !strings.Contains(strings.Join(problems, "\n"), "MIN_UPGRADE_FROM is reserved for release candidates") {
				t.Fatalf("expected release check to refuse MIN_UPGRADE_FROM, got %q", problems)
			}
		})
	}
}

// Negative cases 1 and 2 (D6, D31, D32, D46(4)): each mutation of
// release.yml is refused with the reason.
// AC: SPEC-0012 AC-03
func TestWorkflowCheckRefuses(t *testing.T) {
	wf := readWorkflow(t)
	replace := func(old, new string) string {
		t.Helper()
		if !strings.Contains(wf, old) {
			t.Fatalf("release.yml lacks %q", old)
		}
		return strings.Replace(wf, old, new, 1)
	}
	daemonJob := func(old, new string) string {
		t.Helper()
		before, job, _ := strings.Cut(wf, "\n  daemon-image:\n")
		if !strings.Contains(job, old) {
			t.Fatalf("job daemon-image lacks %q", old)
		}
		return before + "\n  daemon-image:\n" + strings.Replace(job, old, new, 1)
	}
	build := `        run: task release:build VERSION="$VERSION" IMAGES=false`
	verify := "        run: task release:verify VERSION=\"$VERSION\"\n"
	for name, tc := range map[string]struct {
		wf, want string
	}{
		"minisign secret":          {replace(build, build+"\n        env:\n          KEY: ${{ secrets.MINISIGN_KEY }}"), "secret other than GITHUB_TOKEN"},
		"OpenPGP secret":           {replace(build, build+"\n        env:\n          K: ${{ secrets['GPG_PRIVATE_KEY'] }}"), "secret other than GITHUB_TOKEN"},
		"halvo_testkeys build":     {replace(build, build+" GOFLAGS=-tags=halvo_testkeys"), "no build tags or Go flags"},
		"halvo_e2e build":          {replace(build, `        run: go build -tags halvo_e2e ./cmd/... && task release:build VERSION="${GITHUB_REF_NAME#v}" IMAGES=false`), "no build tags"},
		"unpinned action":          {replace("actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0", "actions/setup-go@v7"), "not pinned to a commit SHA"},
		"missing guard":            {strings.Replace(wf, "      - name: Refuse test builds\n", "      - name: Check\n", 1), "before the \"Refuse test builds\" step"},
		"guard without the file":   {replace("if [ -e internal/shared/release/zz_testkeys.go ]", "if false"), "guard step must check"},
		"push in the build job":    {replace(build, build+"\n      - run: docker push ghcr.io/x/halvo:1"), "outside the publish job"},
		"publish before verify":    {replace("        run: task release:verify VERSION=\"$VERSION\"", "        run: gh release edit \"$GITHUB_REF_NAME\" --draft=false"), "before release:verify"},
		"publish unprotected":      {replace("    environment: release\n", ""), "environment release"},
		"pull_request trigger":     {replace("on:\n  push:\n", "on:\n  pull_request:\n  push:\n"), "only on pushed v* tags"},
		"branch trigger":           {replace(`    tags: ["v*"]`, `    tags: ["v*"]`+"\n    branches: [main]"), "only tags trigger"},
		"gpg signing step":         {replace(build, build+"\n      - run: gpg --detach-sign dist/x"), "no workflow signs with minisign or OpenPGP"},
		"minisign in the workflow": {replace(build, build+"\n      - run: minisign -S -m dist/x"), "no workflow signs with minisign"},
		"environment elsewhere":    {replace("    name: build artifacts\n", "    name: build artifacts\n    environment: release\n"), "only publish runs in environment release"},
		// SPEC-0012 D54: the advisory list is moved like the channel index.
		"advisory list not moved":       {replace(`          mv "dist/releases/$v/advisories-runtime.json" "dist/advisories/runtime.json"`+"\n", ""), "move the advisory list into dist/advisories/"},
		"advisory sigs not moved":       {replace(`          mv "dist/releases/$v/advisories-runtime.json.sigs" "dist/advisories/runtime.json.sigs"`+"\n", ""), "move the advisory list into dist/advisories/"},
		"advisory list not copied back": {replace(`          cp "dist/advisories/runtime.json" "dist/releases/$VERSION/advisories-runtime.json"`+"\n", ""), "copy the advisory list back"},
		// ADR-0041 (TASK-0326 AC-03): the channels release changes only in publish, after verify.
		"channels upload in upload job": {replace(`          find release -maxdepth 1 -type f -print0 | xargs -0 gh release upload "$GITHUB_REF_NAME" --repo "$GITHUB_REPOSITORY"`,
			`          gh release upload channels --repo "$GITHUB_REPOSITORY" --clobber release/stable.json`), "outside the publish job"},
		// TASK-0326 review B1, S1, S2 and nit (a).
		"previous index from any tag": {replace(`select(.isPrerelease == $pre and (.tagName | startswith(\"v\")))`, `select(.isPrerelease == $pre)`), "only version tags"},
		// Task: TASK-0340 AC-01
		// Task: TASK-0340 AC-03
		"missing global lock":               {replace("    concurrency:\n      group: release-shared-publication\n      cancel-in-progress: false\n", ""), "global concurrency group"},
		"per tag lock":                      {replace("group: release-shared-publication", "group: release-${{ github.ref }}"), "global concurrency group"},
		"canceled publication":              {replace("      cancel-in-progress: false", "      cancel-in-progress: true"), "global concurrency group"},
		"unconditional channel replacement": {replace("go -C tools/release run . publish-channel", "gh release upload channels --clobber"), "unconditional shared publication"},
		"unconditional latest":              {replace("go -C tools/release run . publish-channel", "gh release edit v1.0.0 --draft=false --latest=true"), "unconditional shared publication"},
		"missing safe publisher":            {replace("go -C tools/release run . publish-channel", "echo skipped"), "must publish the release"},
		// Task: TASK-0684 AC-01
		"daemon image without condition":     {replace("    needs: publish\n    if: vars.HALVO_DAEMON_IMAGE_REPOSITORY != ''\n", "    needs: publish\n"), "only if the repository variable"},
		"daemon image before the release":    {replace("    needs: publish\n", "    needs: upload\n"), "must run after publish"},
		"daemon image with the panel's name": {strings.ReplaceAll(wf, "vars.HALVO_DAEMON_IMAGE_REPOSITORY", "vars.HALVO_IMAGE_REPOSITORY"), "only if the repository variable"},
		"daemon image as another image":      {replace("          IMAGE: halvod\n", "          IMAGE: halvo-panel\n"), "with IMAGE: halvod"},
		"daemon image without verify":        {daemonJob("        run: task release:verify VERSION=\"$VERSION\"\n", "        run: 'true'\n"), "before release:verify"},
		"daemon image, verify may fail":      {daemonJob("        run: task release:verify VERSION=\"$VERSION\"\n", "        run: task release:verify VERSION=\"$VERSION\"\n        continue-on-error: true\n"), "must have the steps of publish"},
		"daemon image by another script":     {daemonJob("cosign sign --yes --recursive", "cosign sign --yes"), "must have the steps of publish"},
		"daemon image without provenance":    {strings.TrimRight(wf[:strings.LastIndex(wf, "      - uses: actions/attest-build-provenance@")], "\n") + "\n", "must have the steps of publish"},
		"daemon image job writes releases":   {daemonJob("      contents: read\n", "      contents: write\n"), "contents: write is not allowed"},
		"daemon image job publishes":         {wf + "      - run: go -C tools/release run . publish-channel\n", "outside the publish job"},
		"daemon image asks for approval":     {replace("    name: push the daemon image\n", "    name: push the daemon image\n    environment: release\n"), "only publish runs in environment release"},
		"panel image under another name":     {replace("          IMAGE: halvo-panel\n", "          IMAGE: halvod\n"), "must push the panel image before"},
		"second image in publish":            {replace("      - name: Publish the verified draft\n", "      - run: docker push ghcr.io/x/halvod:1\n      - name: Publish the verified draft\n"), "more than the panel image"},
		"no push of the panel image":         {replace("            docker push \"$IMAGE_REPOSITORY", "            docker pull \"$IMAGE_REPOSITORY"), "does not push the panel image"},
		// Second look at TASK-0684: what the decoded fields do not show.
		"shell of the verify step":         {daemonJob(verify, verify+"        shell: 'true {0}'\n"), `job daemon-image step 6: "shell" is not allowed`},
		"shell of both verify steps":       {strings.ReplaceAll(wf, verify, verify+"        shell: 'true {0}'\n"), `job publish step 6: "shell" is not allowed`},
		"directory of the verify step":     {daemonJob(verify, verify+"        working-directory: /tmp\n"), `"working-directory" is not allowed`},
		"both verify steps may fail":       {strings.ReplaceAll(wf, verify, verify+"        continue-on-error: true\n"), "job publish never runs release:verify"},
		"both verify steps are skipped":    {strings.ReplaceAll(wf, verify, "        if: false\n"+verify), "job publish never runs release:verify"},
		"both verify steps hide a failure": {strings.ReplaceAll(wf, verify, strings.TrimSuffix(verify, "\n")+" || true\n"), "job publish never runs release:verify"},
		"variable of both verify steps":    {strings.ReplaceAll(wf, verify, verify+"        env:\n          BASH_ENV: x\n"), "job publish never runs release:verify"},
		"default shell of the daemon job":  {replace("    needs: publish\n", "    needs: publish\n    defaults:\n      run:\n        shell: 'true {0}'\n"), `job daemon-image: "defaults" is not allowed`},
		"default shell of publish":         {replace("    environment: release\n", "    environment: release\n    defaults:\n      run:\n        shell: 'true {0}'\n"), `job publish: "defaults" is not allowed`},
		"default shell of the workflow":    {replace("jobs:\n", "defaults:\n  run:\n    shell: 'true {0}'\njobs:\n"), `workflow: "defaults" is not allowed`},
		"container of the daemon job":      {replace("    needs: publish\n", "    needs: publish\n    container: example/image:1\n"), `job daemon-image: "container" is not allowed`},
		"publish after a failed job":       {replace("    environment: release\n", "    environment: release\n    if: always()\n"), `job publish: "if" is not allowed`},
		"variable of the daemon job":       {replace("vars.HALVO_DAEMON_IMAGE_REPOSITORY }}\n", "vars.HALVO_DAEMON_IMAGE_REPOSITORY }}\n      BASH_ENV: x\n"), `job daemon-image env: "BASH_ENV" is not allowed`},
		"variable of publish":              {replace("vars.HALVO_IMAGE_REPOSITORY }}\n", "vars.HALVO_IMAGE_REPOSITORY }}\n      BASH_ENV: x\n"), `job publish env: "BASH_ENV" is not allowed`},
		"variable of the workflow":         {replace("  TASK_VERSION:", "  BASH_ENV: x\n  TASK_VERSION:"), `env: "BASH_ENV" is not allowed`},
		"daemon image from another runner": {daemonJob("    runs-on: ubuntu-24.04\n", "    runs-on: [self-hosted, macOS]\n"), "job daemon-image must run on a GitHub-hosted runner"},
		"merged keys in a step":            {daemonJob(verify, verify+"        <<: {shell: 'true {0}'}\n"), "job daemon-image step 6"},
		"publisher before verify":          {replace("run: task release:verify", "run: go -C tools/release run . publish-channel"), "before release:verify"},
		"channels upload before verify":    {replace("        run: task release:verify VERSION=\"$VERSION\"", "        run: gh release upload channels --clobber dist/channels/stable.json"), "before release:verify"},
	} {
		t.Run(name, func(t *testing.T) {
			p := strings.Join(checkWorkflow([]byte(tc.wf)), "\n")
			if !strings.Contains(p, tc.want) {
				t.Fatalf("problems %q, want %q", p, tc.want)
			}
		})
	}
}

// An image goes only to the repository of its own name: with the variable of
// another image, its push would replace the published tags of that one.
//
// Task: TASK-0684 AC-01
func TestImagePushRepository(t *testing.T) {
	var wf workflowDoc
	if err := yaml.Unmarshal([]byte(readWorkflow(t)), &wf); err != nil {
		t.Fatal(err)
	}
	scripts := map[string]string{}
	for _, j := range wf.Jobs {
		for _, s := range j.Steps {
			if strings.Contains(s.Run, "docker push") {
				scripts[s.Env["IMAGE"]] = s.Run
			}
		}
	}
	const stubs = `docker() {
  case "$1" in
    login) cat >/dev/null ;;
    push) echo "push $2" ;;
    buildx) [ "$3" = create ] || echo '"sha256:1"' ;;
  esac
}
go() { echo sha256:1; }
cosign() { :; }
`
	for _, tc := range []struct {
		image, repository string
		ok                bool
	}{
		{"halvo-panel", "ghcr.io/halvo-dev/halvo-panel", true},
		{"halvod", "ghcr.io/halvo-dev/halvod", true},
		{"halvod", "ghcr.io/halvo-dev/halvo-panel", false},
		{"halvo-panel", "ghcr.io/halvo-dev/halvod", false},
		{"halvod", "ghcr.io/halvo-dev/mirror/halvod", false},
		{"halvod", "ghcr.io//halvod", false},
		{"halvod", "ghcr.io/halvod", false},
		{"halvod", "docker.io/halvo-dev/halvod", false},
		{"halvo-panel", "", false},
	} {
		cmd := exec.CommandContext(t.Context(), "bash", "-s")
		cmd.Dir = repoRoot
		cmd.Stdin = strings.NewReader(stubs + scripts[tc.image])
		cmd.Env = append(os.Environ(), "IMAGE="+tc.image, "IMAGE_REPOSITORY="+tc.repository, "VERSION=1.0.0", "GH_TOKEN=x", "GITHUB_ACTOR=x", "GITHUB_OUTPUT="+os.DevNull)
		out, err := cmd.CombinedOutput()
		pushed := strings.Contains(string(out), "push "+tc.repository+":1.0.0-arm64\n")
		refused := strings.Contains(string(out), "must be ghcr.io/<owner>/"+tc.image+" ") && !strings.Contains(string(out), "push ")
		if tc.ok && (err != nil || !pushed) || !tc.ok && (err == nil || !refused) {
			t.Errorf("%s to %q: %v\n%s", tc.image, tc.repository, err, out)
		}
	}
}

// AC-6 (D46(1)): direct OpenPGP imports in Halvo code and gpg or APT
// repository tooling in shipped files are refused; adding a third-party
// APT source with signed-by (PGDG, Docker) stays allowed, and nfpm's module
// graph is not inspected.
// AC: SPEC-0012 AC-03
func TestOpenPGPCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		file, content string
		bad           bool
	}{
		"x/crypto openpgp import":   {"internal/x/x.go", "package x\n\nimport _ \"golang.org/x/crypto/openpgp\"\n", true},
		"ProtonMail openpgp import": {"tools/release/x.go", "package main\n\nimport _ \"github.com/ProtonMail/go-crypto/openpgp/armor\"\n", true},
		"gopenpgp import":           {"cmd/x/x.go", "package main\n\nimport _ \"github.com/ProtonMail/gopenpgp/v2/crypto\"\n", true},
		"gpg call in packaging":     {"packaging/deb/halvo/postinst", "#!/bin/sh\ngpg --dearmor < key > /usr/share/keyrings/halvo.gpg\n", true},
		"APT Release signing":       {"deploy/install/install.sh", "#!/bin/bash\napt-ftparchive release . > Release\n", true},
		"InRelease file":            {"packaging/repo.sh", "cp InRelease out/\n", true},
		"nfpm deb signing":          {"tools/release/sign2.go", "package main\n\nvar _ = nfpm.Deb{Signature: nfpm.DebSignature{}}\n", true},
		"third-party APT source":    {"deploy/install/install.sh", "#!/bin/bash\necho \"deb [signed-by=/usr/share/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt noble-pgdg main\"\n", false},
		"other Go code":             {"internal/y/y.go", "package y\n\nimport _ \"crypto/ed25519\"\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, filepath.Join(root, ".github/workflows/release.yml"), "name: release\n")
			writeFile(t, filepath.Join(root, tc.file), tc.content)
			p, err := checkOpenPGP(root)
			if err != nil {
				t.Fatal(err)
			}
			if bad := len(p) > 0; bad != tc.bad {
				t.Fatalf("problems %v, want bad=%t", p, tc.bad)
			}
		})
	}
}

// D46(5), AC-8: zz_testkeys.go is git-ignored and never tracked.
func TestZZTestKeysIgnored(t *testing.T) {
	target := "internal/shared/release/" + testKeysFile
	if out, err := exec.CommandContext(t.Context(), "git", "-C", repoRoot, "check-ignore", "--no-index", "-q", target).CombinedOutput(); err != nil {
		t.Fatalf("%s is not git-ignored: %v %s", target, err, out)
	}
	if out := run(t, repoRoot, "git", "ls-files", "--", target); strings.TrimSpace(out) != "" {
		t.Fatalf("%s is tracked", target)
	}
}

// productionKeyID is Jonas's production key (slot 1).
const productionKeyID = "CDE318EA2269FB9C"

// The real installers list exactly the production slots compiled into this
// tool: one source of truth for the trust roots (D4).
// Task: TASK-0334 AC-02
func TestRepositoryReleaseKeyListsMatchSlots(t *testing.T) {
	if ids := release.BuiltinKeyIDs(); ids != [2]string{productionKeyID, ""} {
		t.Fatalf("BuiltinKeyIDs = %v, want [%s, empty]", ids, productionKeyID)
	}
	p, err := checkReleaseKeyLists(repoRoot, release.BuiltinKeys, release.TestKeyBuild())
	if err != nil {
		t.Fatal(err)
	}
	if len(p) > 0 {
		t.Fatalf("release key lists: %v", p)
	}
}

// Every divergence between an installer list and the Go slots is refused.
// Task: TASK-0334 AC-02
func TestReleaseKeyListCheckRefuses(t *testing.T) {
	k1, k2 := releasetest.NewKey(t), releasetest.NewKey(t)
	// Same key ID as k1, different key bytes.
	twin := releasetest.NewKeyFromSeed([32]byte{1}, k1.PublicKey().KeyID())
	slots := [2]release.PublicKey{k1.PublicKey(), {}}
	line := func(keys ...release.PublicKey) string {
		var q []string
		for _, k := range keys {
			q = append(q, `"`+k.String()+`"`)
		}
		return "#!/bin/bash\nHALVO_RELEASE_KEYS=(" + strings.Join(q, " ") + ")\n"
	}
	for name, tc := range map[string]struct {
		slots         [2]release.PublicKey
		install, node string
		testKeys      bool
		want          string
	}{
		"identical":             {slots, line(k1.PublicKey()), line(k1.PublicKey()), false, ""},
		"both slots":            {[2]release.PublicKey{k1.PublicKey(), k2.PublicKey()}, line(k1.PublicKey(), k2.PublicKey()), line(k1.PublicKey(), k2.PublicKey()), false, ""},
		"empty everywhere":      {[2]release.PublicKey{}, line(), line(), false, ""},
		"node.sh empty":         {slots, line(k1.PublicKey()), line(), false, "node.sh: HALVO_RELEASE_KEYS lists []"},
		"extra key":             {slots, line(k1.PublicKey(), k2.PublicKey()), line(k1.PublicKey()), false, "install.sh: HALVO_RELEASE_KEYS lists"},
		"other key":             {slots, line(k2.PublicKey()), line(k1.PublicKey()), false, "differs from keys.go"},
		"same ID, other bytes":  {slots, line(twin.PublicKey()), line(k1.PublicKey()), false, "differs from keys.go"},
		"slots empty, list set": {[2]release.PublicKey{}, line(k1.PublicKey()), line(), false, "install.sh"},
		"unquoted":              {slots, "HALVO_RELEASE_KEYS=(" + k1.PublicKey().String() + ")\n", line(k1.PublicKey()), false, "not a quoted minisign public key"},
		"invalid key":           {slots, `HALVO_RELEASE_KEYS=("RWQAAAA=")` + "\n", line(k1.PublicKey()), false, "install.sh: HALVO_RELEASE_KEYS entry"},
		"two lines":             {slots, line(k1.PublicKey()) + line(k1.PublicKey()), line(k1.PublicKey()), false, "found 2"},
		"no line":               {slots, "#!/bin/bash\n", line(k1.PublicKey()), false, "found 0"},
		"tool built with tag":   {slots, line(k1.PublicKey()), line(k1.PublicKey()), true, "halvo_testkeys"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "deploy/install/install.sh"), tc.install)
			writeFile(t, filepath.Join(root, "deploy/install/node.sh"), tc.node)
			p, err := checkReleaseKeyLists(root, tc.slots, tc.testKeys)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(p, "\n")
			if tc.want == "" && len(p) > 0 || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Fatalf("problems %q, want %q", got, tc.want)
			}
		})
	}
}

// release verify takes the source's keys: this source has slot 1 filled, so
// a layout signed by any other key is refused, and so is one without a
// signature by CDE318EA2269FB9C (D4, D6).
// Task: TASK-0334 AC-03
func TestVerifyRequiresProductionKeySignature(t *testing.T) {
	keys, err := sourceKeys()
	if err != nil {
		t.Fatalf("sourceKeys: %v", err)
	}
	if len(keys) != 1 || keys[0].KeyID().String() != productionKeyID {
		t.Fatalf("sourceKeys = %v, want only %s", keyIDStrings(keys), productionKeyID)
	}
	c := newVerifyCase(t, "2.0.0")
	c.opts.Keys = keys
	err = verifyRelease(t.Context(), c.opts)
	if !errors.Is(err, release.ErrUnknownKeyID) && !errors.Is(err, release.ErrSignatureInvalid) {
		t.Fatalf("layout signed by a non-production key: err = %v", err)
	}
}
