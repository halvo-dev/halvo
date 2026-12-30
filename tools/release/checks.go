package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"iter"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/halvo/halvo/internal/shared/release"
	"go.yaml.in/yaml/v3"
)

// runCheck runs the static checks of both release workflows and the fork
// guard of every workflow (TASK-0325); `task lint` runs it.
func runCheck(args []string, stdout io.Writer) error {
	fs := newFlags("check")
	root := fs.String("root", "../..", "repository root")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var problems []string
	wf := filepath.Join(*root, ".github", "workflows", "release.yml")
	data, err := os.ReadFile(wf) //nolint:gosec // repository file
	if err != nil {
		return err
	}
	problems = append(problems, checkWorkflow(data)...)
	candidate := filepath.Join(*root, ".github", "workflows", candidateWorkflow)
	data, err = os.ReadFile(candidate) //nolint:gosec // repository file
	if err != nil {
		return err
	}
	problems = append(problems, checkCandidateWorkflow(data)...)
	fg, err := checkForkGuards(*root)
	if err != nil {
		return err
	}
	problems = append(problems, fg...)
	op, err := checkOpenPGP(*root)
	if err != nil {
		return err
	}
	problems = append(problems, op...)
	rk, err := checkReleaseKeyLists(*root, release.BuiltinKeys, release.TestKeyBuild())
	if err != nil {
		return err
	}
	problems = append(problems, rk...)
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, p)
	}
	if len(problems) > 0 {
		return fmt.Errorf("check: %d problem(s)", len(problems))
	}
	_, err = fmt.Fprintln(stdout, "release checks ok")
	return err
}

// The guard step every building job runs first (D32: release.yml refuses a
// zz_testkeys.go file and a halvo_testkeys build).
const guardStepName = "Refuse test builds"

type workflowDoc struct {
	On          yaml.Node              `yaml:"on"`
	Permissions map[string]string      `yaml:"permissions"`
	Env         map[string]string      `yaml:"env"`
	Jobs        map[string]workflowJob `yaml:"jobs"`
}

// Empty fields are left out when a test writes a changed workflow.
type workflowJob struct {
	Concurrency *publicationConcurrency `yaml:"concurrency,omitempty"`
	If          string                  `yaml:"if,omitempty"`
	Needs       any                     `yaml:"needs,omitempty"`
	Environment any                     `yaml:"environment,omitempty"`
	Permissions map[string]string       `yaml:"permissions,omitempty"`
	Env         map[string]string       `yaml:"env,omitempty"`
	RunsOn      any                     `yaml:"runs-on,omitempty"`
	Steps       []workflowStep          `yaml:"steps,omitempty"`
}

type publicationConcurrency struct {
	Group            string `yaml:"group,omitempty"`
	CancelInProgress *bool  `yaml:"cancel-in-progress,omitempty"`
}

type workflowStep struct {
	ID   string            `yaml:"id,omitempty"`
	Name string            `yaml:"name,omitempty"`
	If   string            `yaml:"if,omitempty"`
	Uses string            `yaml:"uses,omitempty"`
	Run  string            `yaml:"run,omitempty"`
	With map[string]any    `yaml:"with,omitempty"`
	Env  map[string]string `yaml:"env,omitempty"`
	// ContinueOnError lets a step fail without stopping its job.
	ContinueOnError any `yaml:"continue-on-error,omitempty"`
}

// daemonImageJob pushes the daemon image after the publish job.
const daemonImageJob = "daemon-image"

const (
	candidateWorkflow     = "release-candidate.yml"
	candidatePublic       = "toJSON(github.event.repository.private) == 'false'"
	candidateDir          = "dist/releases/${{ env.VERSION }}"
	candidateVersion      = "0.0.0-candidate.${{ github.run_number }}"
	candidateArtifactName = "release-candidate-${{ env.VERSION }}-${{ env.CANDIDATE_SHA }}"
	// Only the first attempt of a push to main shares a group and can be
	// superseded. Dispatched runs and re-runs are alone in theirs, so the
	// build of a commit that is being released is never cancelled
	// (TASK-0626).
	candidateGroup = "release-candidate-${{ github.event_name == 'push' && github.run_attempt == 1 && github.ref || github.run_id }}"
	// GitHub's own default is six hours.
	candidateMaxMinutes = 60
)

type candidateWorkflowDoc struct {
	Name        string                  `yaml:"name"`
	RunName     string                  `yaml:"run-name"`
	On          map[string]yaml.Node    `yaml:"on"`
	Concurrency *publicationConcurrency `yaml:"concurrency"`
	Permissions map[string]string       `yaml:"permissions"`
	Env         map[string]string       `yaml:"env"`
	Jobs        map[string]candidateJob `yaml:"jobs"`
}

type candidateJob struct {
	Name        string             `yaml:"name"`
	If          string             `yaml:"if"`
	Needs       yaml.Node          `yaml:"needs"`
	Strategy    *candidateStrategy `yaml:"strategy"`
	RunsOn      string             `yaml:"runs-on"`
	Timeout     int                `yaml:"timeout-minutes"`
	Permissions map[string]string  `yaml:"permissions"`
	Steps       []workflowStep     `yaml:"steps"`
}

type candidateStrategy struct {
	Matrix struct {
		Include []candidateImageTarget `yaml:"include"`
	} `yaml:"matrix"`
}

type candidateImageTarget struct {
	Arch   string `yaml:"arch"`
	Runner string `yaml:"runner"`
}

// The matrix architecture reaches a Task shell template. Pin both fields
// so the image step runs with reviewed inputs.
func checkCandidateRunner(name string, job candidateJob, add func(string, ...any)) {
	if name == "image" {
		if job.RunsOn != "${{ matrix.runner }}" {
			add("job image: runs-on must be ${{ matrix.runner }}")
		}
		want := []candidateImageTarget{{"amd64", "ubuntu-24.04"}, {"arm64", "ubuntu-24.04-arm"}}
		if job.Strategy == nil || !slices.Equal(job.Strategy.Matrix.Include, want) {
			add("job image: image matrix must include exactly amd64 on ubuntu-24.04 and arm64 on ubuntu-24.04-arm")
		}
		return
	}
	if job.RunsOn != "ubuntu-24.04" {
		add("job %s: runs-on must be ubuntu-24.04", name)
	}
	if job.Strategy != nil {
		add("job %s: strategy is only allowed in the image job", name)
	}
}

// Keep the candidate's execution surface small. Allow only the specific
// release action revisions and inputs it uses. A new action, a different
// pin, or an input that enables a cache or writes to a release must be
// reviewed here as well as in the workflow.
var candidateActions = map[string][]map[string]any{
	"actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1": {
		{"persist-credentials": false},
	},
	"actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5": {
		{"go-version-file": "go.mod", "cache": false},
	},
	"go-task/setup-task@a00fbb05ce67b35648be3c78cbc9fd85354c757e": {
		{"version": "${{ env.TASK_VERSION }}"},
	},
	"pnpm/action-setup@73e46992e05b19abd31f2f3c20e0e7370d762115": {
		{},
	},
	"actions/setup-node@949feb2413d6458794dcd2491c4babbbce0c15c1": {
		{"node-version-file": ".nvmrc", "package-manager-cache": false},
	},
	"actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333": {
		{"name": "dist-build", "path": candidateDir},
		{"pattern": "dist-*", "merge-multiple": true, "path": candidateDir},
	},
	"actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9": {
		candidateUpload("dist-build", candidateDir+"/"),
		candidateUpload("dist-image-${{ matrix.arch }}", "image-out/"),
		candidateUpload(candidateArtifactName, candidateDir+"/"),
	},
	"anchore/sbom-action@66cbf4bc1f1c0d2edc94016e65bc221b6bb0ad6c": {
		candidateSBOM(panelImage, "amd64"),
		candidateSBOM(panelImage, "arm64"),
		candidateSBOM(daemonImage, "amd64"),
		candidateSBOM(daemonImage, "arm64"),
	},
}

func candidateUpload(name, path string) map[string]any {
	return map[string]any{"name": name, "path": path, "if-no-files-found": "error", "retention-days": 7}
}

func candidateSBOM(img imageSpec, arch string) map[string]any {
	const version = "${{ env.VERSION }}"
	return map[string]any{
		"image": "docker-archive:" + candidateDir + "/" + img.archiveName(version, arch), "format": "spdx-json",
		"output-file": candidateDir + "/" + img.sbomName(version, arch), "syft-version": "${{ env.SYFT_VERSION }}",
		"upload-artifact": false, "upload-release-assets": false,
	}
}

// An allowlist of complete scripts refuses additional commands, including
// indirect invocations, redirects and shell expansions. The build commands
// themselves execute the same reviewed source and Taskfile as release.yml.
const candidateGuard = `set -eu
if [ -e internal/shared/release/zz_testkeys.go ] || git ls-files --error-unmatch internal/shared/release/zz_testkeys.go >/dev/null 2>&1; then
  echo "::error::internal/shared/release/zz_testkeys.go exists: refusing a halvo_testkeys build"
  exit 1
fi
if [ -n "${GOFLAGS:-}" ] || [ -n "$(go env GOFLAGS)" ]; then
  echo "::error::GOFLAGS is set: release builds take no build tags"
  exit 1
fi
go mod verify`

const candidateDockerStore = `set -eu
echo '{"features":{"containerd-snapshotter":true}}' | sudo tee /etc/docker/daemon.json >/dev/null
sudo systemctl restart docker`

const candidateBuild = `task release:build VERSION="$VERSION" IMAGES=false MIN_UPGRADE_FROM="$VERSION"`

const candidateImage = `set -eu
task release:image VERSION="$VERSION" ARCH="$ARCH"
docker run --rm --entrypoint /usr/bin/pg_dump "halvo-panel:${VERSION}-${ARCH}" --version
docker run --rm --entrypoint /usr/bin/pg_restore "halvo-panel:${VERSION}-${ARCH}" --version
docker run --rm "halvod:${VERSION}-${ARCH}" version
docker run --rm --entrypoint /usr/lib/halvo/restic "halvod:${VERSION}-${ARCH}" version
for program in /usr/sbin/nft /usr/bin/nsenter /usr/sbin/losetup; do
  docker run --rm --entrypoint "$program" "halvod:${VERSION}-${ARCH}" --version
done
mkdir -p image-out
mv "dist/releases/$VERSION/halvo-panel_${VERSION}_linux_${ARCH}.tar" image-out/
mv "dist/releases/$VERSION/halvod_${VERSION}_linux_${ARCH}.tar" image-out/`

const candidateAssemble = `set -eu
task release:assemble VERSION="$VERSION" MIN_UPGRADE_FROM="$VERSION"
cp dist/channels/beta.json "dist/releases/$VERSION/channel-beta.json"`

const candidateSource = `set -eu
short_sha="${GITHUB_SHA:0:12}"
printf 'CANDIDATE_SHA=%s\n' "$short_sha" >> "$GITHUB_ENV"
printf '    commit %s\n    ref %s\n' "$short_sha" "$GITHUB_REF" >> "$GITHUB_STEP_SUMMARY"`

var candidateExpression = regexp.MustCompile(`\$\{\{[\s\S]*?\}\}`)
var candidateSecretRef = regexp.MustCompile(`(?i)\bsecrets\b(?:\s*(?:\.\s*GITHUB_TOKEN\b|\[\s*'GITHUB_TOKEN'\s*\]))?`)

// workflowScalars includes mapping keys and values after YAML escape decoding.
func workflowScalars(data []byte) ([]string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	var scalars []string
	var visit func(*yaml.Node)
	visit = func(node *yaml.Node) {
		if node.Kind == yaml.ScalarNode {
			scalars = append(scalars, node.Value)
		}
		for _, child := range node.Content {
			visit(child)
		}
	}
	visit(&doc)
	return scalars, nil
}

func candidateHasSecret(value string) bool {
	for _, expr := range candidateExpression.FindAllString(value, -1) {
		for _, ref := range candidateSecretRef.FindAllString(expr, -1) {
			if strings.EqualFold(ref, "secrets") {
				return true
			}
		}
	}
	return false
}

// checkCandidateWorkflow enforces the read-only workflow policy of TASK-0460.
// Unknown YAML fields are refused so alternative execution paths (reusable
// jobs, containers, and shell overrides) cannot bypass the step checks.
func checkCandidateWorkflow(data []byte) []string {
	var wf candidateWorkflowDoc
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&wf); err != nil {
		return []string{candidateWorkflow + ": " + err.Error()}
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return []string{candidateWorkflow + ": expected exactly one YAML document"}
	}
	scalars, err := workflowScalars(data)
	if err != nil {
		return []string{candidateWorkflow + ": " + err.Error()}
	}
	var problems []string
	add := func(f string, a ...any) { problems = append(problems, candidateWorkflow+": "+fmt.Sprintf(f, a...)) }
	var push map[string][]string
	pushNode, manual := wf.On["push"], wf.On["workflow_dispatch"]
	if len(wf.On) != 2 || pushNode.Decode(&push) != nil || len(push) != 1 || !slices.Equal(push["branches"], []string{"main"}) ||
		(manual.Tag != "!!null" && (manual.Kind != yaml.MappingNode || len(manual.Content) != 0)) {
		add("on: expected only push to main and workflow_dispatch")
	}
	if slices.ContainsFunc(scalars, candidateHasSecret) {
		add("references a secret other than the implicit GITHUB_TOKEN")
	}
	if c := wf.Concurrency; c == nil || c.Group != candidateGroup || c.CancelInProgress == nil || !*c.CancelInProgress {
		add("concurrency must cancel only a superseded first attempt of a push: group %q with cancel-in-progress: true", candidateGroup)
	}
	readOnly := map[string]string{"contents": "read"}
	if !maps.Equal(wf.Permissions, readOnly) {
		add("top-level permissions must be exactly contents: read")
	}
	if !maps.Equal(wf.Env, map[string]string{"VERSION": candidateVersion, "TASK_VERSION": "3.54.0", "SYFT_VERSION": "v1.57.0"}) {
		add("env must set only the candidate version and the reviewed Task and Syft versions")
	}
	if len(wf.Jobs) == 0 {
		add("no jobs")
	}
	for _, jobName := range slices.Sorted(maps.Keys(wf.Jobs)) {
		job := wf.Jobs[jobName]
		if !maps.Equal(job.Permissions, readOnly) {
			add("job %s: permissions must be exactly contents: read", jobName)
		}
		if job.If != candidatePublic {
			add("job %s: candidate jobs must skip private repositories", jobName)
		}
		if job.Timeout < 1 || job.Timeout > candidateMaxMinutes {
			add("job %s: timeout-minutes must be between 1 and %d", jobName, candidateMaxMinutes)
		}
		checkCandidateRunner(jobName, job, add)
		guarded := false
		sourceRecorded := false
		for i, step := range job.Steps {
			where := fmt.Sprintf("job %s step %d", jobName, i+1)
			if step.If != "" {
				add("%s: steps of a release candidate have no condition", where)
			}
			if step.Uses != "" {
				if step.With["name"] == candidateArtifactName && !sourceRecorded {
					add("%s: record the candidate source before uploading", where)
				}
				switch {
				case !pinnedUses.MatchString(step.Uses):
					add("%s: action is not pinned to a commit SHA", where)
				case len(candidateActions[step.Uses]) == 0:
					add("%s: action is not approved for a release candidate", where)
				case step.Run != "" || len(step.Env) != 0 || !slices.ContainsFunc(candidateActions[step.Uses], func(inputs map[string]any) bool {
					return maps.Equal(inputs, step.With)
				}):
					add("%s: action inputs are not approved for a release candidate", where)
				}
				continue
			}
			run := strings.TrimSpace(step.Run)
			var env map[string]string
			if run == candidateImage {
				env = map[string]string{"ARCH": "${{ matrix.arch }}"}
			}
			if len(step.With) != 0 || !maps.Equal(step.Env, env) {
				add("%s: shell inputs are not approved for a release candidate", where)
			}
			switch run {
			case candidateGuard:
				guarded = true
			case candidateDockerStore:
				// Local to the hosted image runner.
			case candidateSource:
				if jobName == "assemble" {
					sourceRecorded = true
				} else {
					add("%s: record the candidate source in the assemble job", where)
				}
			case candidateBuild, candidateImage, candidateAssemble:
				if !guarded {
					add("%s: release command runs before the test-build guard", where)
				}
			default:
				add("%s: shell script is not approved for a release candidate", where)
			}
		}
	}
	return problems
}

var (
	pinnedUses = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_./-]+@[0-9a-f]{40}$`)
	secretRef  = regexp.MustCompile(`\bsecrets\b(\s*\.\s*[A-Za-z_][A-Za-z0-9_]*)?`)
	// Commands that run repository or third-party build code.
	repoCode = regexp.MustCompile(`(^|[\s;&|(])(task|go|pnpm|npm|npx|make|node)\s`)
	// Which job may hold which write permission (review F4, F18): the
	// OIDC token only where cosign and attestations run, packages only
	// where the images are pushed, contents: write only to create, fill and
	// publish the draft.
	allowedWrite = map[string][]string{
		"sign":    {"id-token", "attestations"},
		"upload":  {"contents"},
		"publish": {"contents", "packages", "id-token", "attestations"},
		// It pushes the image of the published release (TASK-0684).
		daemonImageJob: {"packages", "id-token", "attestations"},
	}
	// Words that must not appear in any command or value outside the
	// guard step: test build tags, Go flag injection, signing tools.
	testBuildWords = regexp.MustCompile(`\bhalvo_[a-z][a-z0-9_]*|(^|\s)--?tags\b|GOFLAGS|(^|\s)--?overlay\b`)
	signingWords   = regexp.MustCompile(`(?i)\b(minisign|gpg2?|gpgv|pgp|openpgp)\b`)
	buildCommands  = []string{"release:build", "release:image", "release:assemble"}
	publishWords   = []string{"docker push", "imagetools create", "cosign sign "}
	// Match the subcommand token independently of the executable or go run
	// package spelling. Both publication gates use the same classification.
	channelPublisher       = regexp.MustCompile(`(^|[^A-Za-z0-9_-])publish-channel($|[^A-Za-z0-9_-])`)
	ghPublicationCommand   = regexp.MustCompile(`(^|[\s;&|()])([^\s;&|()]+/)?gh\s+(?:--[\w-]+(?:=[^\s]+|\s+[^\s]+)\s+)*(release\s+(?:(?:--repo|-R)(?:=[^\s]+|\s+[^\s]+)\s+)*(?:delete-asset|edit|upload|create|delete)\b|api\b)([^\n;&|]*)`)
	httpPublicationCommand = regexp.MustCompile(`(^|[\s;&|()])([^\s;&|()]+/)?(curl|wget)\s+`)
	channelTag             = regexp.MustCompile(`(^|\s)channels($|\s)`)
	latestFlag             = regexp.MustCompile(`(^|\s)--latest($|[=\s])`)
	undraftFlag            = regexp.MustCompile(`(^|\s)--draft(?:=|\s+)false($|\s)`)
	draftFlag              = regexp.MustCompile(`(^|\s)--draft(?:=true)?($|\s)`)
	releaseAPI             = regexp.MustCompile(`(^|/)releases($|[/\s?])|(^|/)assets($|[/\s?])`)
	apiMethod              = regexp.MustCompile(`(^|\s)(?:--method(?:=|\s+)|-X\s*)([^\s]+)`)
	apiBody                = regexp.MustCompile(`(^|\s)(?:--(?:input|field|raw-field)($|[=\s])|-[fF])`)
)

// sharedPublication recognizes direct GitHub writes conservatively: release
// IDs do not prove an API write targets a version rather than channels, so
// every release/asset API write must go through publish-channel. This is a
// lexical workflow guard, not a shell interpreter; computed commands still
// require review. Quoting, whitespace and line continuations must not hide
// the ordinary command forms from either gate.
func sharedPublication(run string) (publisher, direct bool) {
	// An escaped newline joins tokens; an escaped backslash before a
	// newline keeps that newline as a command boundary.
	var joined strings.Builder
	for i := 0; i < len(run); i++ {
		if run[i] == '\\' && i+1 < len(run) {
			i++
			if run[i] == '\n' {
				continue
			}
			joined.WriteByte('\\')
		}
		joined.WriteByte(run[i])
	}
	run = joined.String()
	publisher = channelPublisher.MatchString(run)
	for _, command := range ghPublicationCommand.FindAllStringSubmatch(run, -1) {
		verb, args := command[3], command[4]
		// Keep quoted argument values together, then discard values of
		// data options: a release note containing --draft or an API field
		// containing --method GET must not masquerade as a safety flag.
		args = publicationOptions(args, verb == "api")
		if verb == "api" {
			if !releaseAPI.MatchString(args) {
				continue
			}
			// Fields and --input default to POST, but an explicit GET or
			// HEAD keeps a query read-only. Unknown methods fail closed.
			methods := apiMethod.FindAllStringSubmatch(args, -1)
			write := apiBody.MatchString(args)
			if len(methods) > 0 {
				write = false
				for _, method := range methods {
					if method[2] != "GET" && method[2] != "HEAD" {
						write = true
					}
				}
			}
			direct = direct || write
			continue
		}
		// A plain create may promote Latest implicitly. Draft creation
		// and uploads to version drafts remain the upload job's job.
		createsDraft := strings.HasSuffix(verb, "create") && draftFlag.MatchString(args) && !undraftFlag.MatchString(args)
		direct = direct || strings.HasSuffix(verb, "delete") || strings.HasSuffix(verb, "delete-asset") ||
			channelTag.MatchString(args) || (!createsDraft && latestFlag.MatchString(args)) ||
			undraftFlag.MatchString(args) || (strings.HasSuffix(verb, "create") && !createsDraft)
	}
	for _, command := range httpPublicationCommand.FindAllStringSubmatchIndex(run, -1) {
		// Match each executable separately so an earlier read cannot
		// consume a later curl/wget write on the same line.
		args, _, _ := strings.Cut(run[command[1]:], "\n")
		executable := run[command[6]:command[7]]
		direct = direct || httpReleaseWrite(executable, publicationWords(args))
	}
	return publisher, direct
}

// publicationWords handles ordinary shell quoting and escaping without
// evaluating expansions or executing any part of a workflow.
func publicationWords(args string) []string {
	var words []string
	var word strings.Builder
	var quote rune
	escaped, started := false, false
	flush := func() {
		if started {
			words = append(words, word.String())
			word.Reset()
			started = false
		}
	}
scan:
	for _, r := range args {
		switch {
		case escaped:
			word.WriteRune(r)
			escaped = false
		case r == '\\' && quote != '\'':
			escaped = true
			started = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			started = true
		case r == '#' && !started:
			break scan
		case r == ' ' || r == '\t' || r == '\r' || r == '\n' || strings.ContainsRune(";&|()", r):
			flush()
		default:
			word.WriteRune(r)
			started = true
		}
	}
	flush()
	return words
}

// publicationOptions retains targets and flags while removing option data.
func publicationOptions(args string, api bool) string {
	words := publicationWords(args)
	dataFlags := []string{"--repo", "-R", "--title", "-t", "--notes", "-n", "--notes-file", "-F", "--target", "--discussion-category", "--notes-start-tag"}
	if api {
		dataFlags = []string{"--hostname", "--header", "-H", "--input", "--field", "--raw-field", "-f", "-F", "--jq", "-q", "--template", "-t"}
	}
	var options []string
	endOptions := false
	for i := 0; i < len(words); i++ {
		w := words[i]
		if w == "--" {
			endOptions = true
			options = append(options, w)
			continue
		}
		if endOptions && strings.HasPrefix(w, "-") {
			w = "<argument>"
		}
		flag, _, inline := strings.Cut(w, "=")
		if !endOptions && slices.Contains(dataFlags, flag) {
			options = append(options, flag)
			if !inline {
				i++
			}
		} else if !endOptions && api && (strings.HasPrefix(w, "-f") || strings.HasPrefix(w, "-F")) {
			options = append(options, w[:2])
		} else {
			// An argument containing whitespace is data, never several
			// flags. Preserve its position without exposing its contents.
			if strings.ContainsAny(w, " \t\r\n") {
				w = "<argument>"
			}
			options = append(options, w)
		}
	}
	return strings.Join(options, " ")
}

// httpReleaseWrite fails closed on body flags, even alongside an explicit
// GET. A release or asset ID cannot establish that the target is a draft.
func httpReleaseWrite(executable string, words []string) bool {
	target := slices.ContainsFunc(words, httpReleaseTarget)
	if !target {
		return false
	}
	write := false
	for i := 0; i < len(words); i++ {
		w := words[i]
		// Scan the whole line conservatively, including flag-like data
		// after --: a later command on the line may still perform a write.
		flag, value, inline := strings.Cut(w, "=")
		methodFlag := flag == "--method" && executable == "wget" || flag == "--request" && executable == "curl"
		if methodFlag {
			if !inline && i+1 < len(words) {
				i++
				value = words[i]
			}
			write = write || value != "GET"
			continue
		}
		if executable == "wget" {
			write = write || strings.HasPrefix(flag, "--post-") || strings.HasPrefix(flag, "--body-")
			continue
		}
		if strings.HasPrefix(w, "--") {
			write = write || strings.HasPrefix(flag, "--data") || slices.Contains([]string{"--upload-file", "--form", "--form-string", "--json"}, flag)
			continue
		}
		// Short options may be bundled (-fsSXPATCH) or take an attached
		// value (-XGET). Stop at X so its value is not read as flags.
		if strings.HasPrefix(w, "-") {
			for k := 1; k < len(w); k++ {
				switch w[k] {
				case 'd', 'T', 'F':
					write = true
				case 'X':
					value = w[k+1:]
					if value == "" && i+1 < len(words) {
						i++
						value = words[i]
					}
					write = write || value != "GET"
					k = len(w)
				}
			}
		}
	}
	return write
}

func httpReleaseTarget(word string) bool {
	word = strings.TrimPrefix(word, "--url=")
	if !strings.Contains(word, "://") {
		word = "//" + strings.TrimPrefix(word, "//")
	}
	u, err := url.Parse(word)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "uploads.github.com":
		return true
	case "api.github.com":
		return releaseAPI.MatchString(u.Path)
	default:
		return false
	}
}

func allowedWriteAction(job, ref string) bool {
	if !pinnedUses.MatchString(ref) {
		return false
	}
	action, _, _ := strings.Cut(ref, "@")
	switch action {
	case "actions/checkout", "actions/setup-go", "actions/setup-node",
		"actions/upload-artifact", "actions/download-artifact", "actions/attest-build-provenance":
		return true
	default:
		// Coordinator-approved 2026-12-03: only the existing installer
		// revision in sign, not other sigstore actions or jobs.
		return job == "sign" && ref == "sigstore/cosign-installer@756fe2d284c7292c4e9b62c8a28f1e5629c59532"
	}
}

// checkWorkflow checks release.yml (AC-03, negative cases 1 and 2): tag-only
// trigger, actions pinned by commit SHA, no secret but GITHUB_TOKEN (so no
// minisign or OpenPGP secret), no test build tags or Go flag injection, the
// guard step before every build, and publishing only in the publish job, in
// environment release, after release:verify. An image is pushed there or, once
// the release is public, in daemonImageJob.
func checkWorkflow(data []byte) []string {
	var problems []string
	add := func(f string, a ...any) { problems = append(problems, "release.yml: "+fmt.Sprintf(f, a...)) }
	var wf workflowDoc
	if err := yaml.Unmarshal(data, &wf); err != nil {
		return []string{"release.yml: " + err.Error()}
	}
	scalars, err := workflowScalars(data)
	if err != nil {
		return []string{"release.yml: " + err.Error()}
	}
	if bytes.Contains(data, []byte("MIN_UPGRADE_FROM")) || slices.ContainsFunc(scalars, func(value string) bool {
		return strings.Contains(value, "MIN_UPGRADE_FROM")
	}) {
		add("MIN_UPGRADE_FROM is reserved for release candidates")
	}
	checkTrigger(wf.On, add)
	for _, m := range secretRef.FindAllStringSubmatch(string(data), -1) {
		if strings.ReplaceAll(strings.TrimSpace(m[1]), " ", "") != ".GITHUB_TOKEN" {
			add("references a secret other than GITHUB_TOKEN (%q): no workflow holds a signing secret (D6)", m[0])
		}
	}
	if len(wf.Permissions) != 1 || wf.Permissions["contents"] != "read" {
		add("top-level permissions must be exactly contents: read")
	}
	values := func(env map[string]string) []string {
		var out []string
		for k, v := range env {
			out = append(out, k+"="+v)
		}
		return out
	}
	scan := func(where string, texts []string, guard bool) {
		for _, t := range texts {
			if !guard {
				if m := testBuildWords.FindString(t); m != "" {
					add("%s uses %q: release builds have no build tags or Go flags (D32)", where, strings.TrimSpace(m))
				}
			}
			if m := signingWords.FindString(t); m != "" {
				add("%s mentions %q: no workflow signs with minisign or OpenPGP (D6, D31)", where, m)
			}
		}
	}
	scan("env", values(wf.Env), false)
	if len(wf.Jobs) == 0 {
		add("no jobs")
	}
	names := make([]string, 0, len(wf.Jobs))
	for n := range wf.Jobs {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, jn := range names {
		j := wf.Jobs[jn]
		scan("job "+jn+" env", values(j.Env), false)
		if j.Environment != nil && jn != "publish" {
			add("job %s uses an environment; only publish runs in environment release", jn)
		}
		if j.Permissions == nil {
			add("job %s has no explicit permissions", jn)
		}
		pushes := jn == "publish" || jn == daemonImageJob
		writes := false
		for perm, level := range j.Permissions {
			writes = writes || level == "write"
			switch {
			case level == "read" || level == "none":
			case level == "write" && slices.Contains(allowedWrite[jn], perm):
			default:
				add("job %s: permission %s: %s is not allowed (F4: write tokens only where no build code runs)", jn, perm, level)
			}
		}
		guarded, verified := false, false
		for i, s := range j.Steps {
			where := fmt.Sprintf("job %s step %d (%s)", jn, i+1, s.Name)
			isGuard := s.Name == guardStepName
			texts := append([]string{s.Run}, values(s.Env)...)
			for k, v := range s.With {
				texts = append(texts, k+"="+fmt.Sprint(v))
			}
			scan(where, texts, isGuard)
			if s.Uses != "" && !strings.HasPrefix(s.Uses, "./") && !pinnedUses.MatchString(s.Uses) {
				add("%s: %q is not pinned to a commit SHA", where, s.Uses)
			}
			if strings.HasPrefix(s.Uses, "docker://") {
				add("%s: docker:// actions are not allowed", where)
			}
			if strings.HasPrefix(s.Uses, "actions/setup-go@") && fmt.Sprint(s.With["cache"]) != "false" {
				add("%s: setup-go must run with cache: false (a restored cache could poison the build, F4)", where)
			}
			if strings.HasPrefix(s.Uses, "actions/setup-node@") && s.With["cache"] != nil {
				add("%s: setup-node must not restore a cache", where)
			}
			if writes && !pushes && s.Uses != "" && !allowedWriteAction(jn, s.Uses) {
				add("%s: action is not allowed in a job with a write token: %q", where, s.Uses)
			}
			if writes && !pushes && (strings.HasPrefix(s.Uses, "actions/checkout@") || repoCode.MatchString(s.Run)) {
				add("%s: a job with a write token runs repository or build code (F4)", where)
			}
			if isGuard {
				for _, w := range []string{"[ -e internal/shared/release/zz_testkeys.go ]", "git ls-files --error-unmatch internal/shared/release/zz_testkeys.go", "halvo_testkeys", "go env GOFLAGS"} {
					if !strings.Contains(s.Run, w) {
						add("%s: the guard step must check %s", where, w)
					}
				}
				guarded = true
			}
			for _, c := range buildCommands {
				if strings.Contains(s.Run, c) && !guarded {
					add("%s runs %s before the %q step", where, c, guardStepName)
				}
			}
			verified = verified || verifiesRelease(s)
			publication := func(w string, allowed bool) {
				if !allowed {
					add("%s: %q outside the publish job (D46(4))", where, w)
				} else if !verified {
					add("%s: %q before release:verify (D6)", where, w)
				}
			}
			for _, w := range publishWords {
				if strings.Contains(s.Run, w) {
					publication(w, pushes)
				}
			}
			if publisher, direct := sharedPublication(s.Run); publisher || direct {
				publication("shared publication", jn == "publish")
			}
		}
		if jn == "publish" {
			if j.Concurrency == nil || j.Concurrency.Group != "release-shared-publication" ||
				j.Concurrency.CancelInProgress == nil || *j.Concurrency.CancelInProgress {
				add("job publish requires global concurrency group release-shared-publication with cancel-in-progress: false")
			}
			checkAdvisoryMoves(j.Steps, add)
			if !isReleaseEnvironment(j.Environment) {
				add("job publish must run in environment release (Jonas is its required reviewer, D6)")
			}
			if !verified {
				add("job publish never runs release:verify")
			}
		}
	}
	if _, ok := wf.Jobs["publish"]; !ok {
		add("no publish job")
	}
	checkDownloadHostSteps(wf, add)
	checkReleaseNotesStep(wf, add)
	checkImagePushes(wf, add)
	checkPublishingKeys(data, wf, add)
	return problems
}

// verifiesRelease reports the step that checks the signatures. Nothing may
// be added to it that skips it or hides its failure.
func verifiesRelease(s workflowStep) bool {
	return s.Run == `task release:verify VERSION="$VERSION"` && s.If == "" && len(s.Env) == 0 && s.ContinueOnError == nil
}

// The keys that the publishing jobs, and the workflow around them, may have.
// The checks above see decoded fields only; any other key can change what a
// step does without them (shell, working-directory, defaults, container).
var (
	workflowKeys   = []string{"concurrency", "env", "jobs", "name", "on", "permissions"}
	workflowEnv    = []string{"COSIGN_VERSION", "SYFT_VERSION", "TASK_VERSION"}
	publishingKeys = map[string][]string{
		"publish":      {"concurrency", "env", "environment", "name", "needs", "permissions", "runs-on", "steps", "timeout-minutes"},
		daemonImageJob: {"env", "if", "name", "needs", "permissions", "runs-on", "steps", "timeout-minutes"},
	}
	publishingStepKeys = []string{"env", "id", "if", "name", "run", "uses", "with"}
	hostedRunner       = regexp.MustCompile(`^ubuntu-[0-9]{2}\.[0-9]{2}$`)
)

// checkPublishingKeys refuses every key and variable of the publishing jobs
// that is not known, and a runner that is not GitHub's.
func checkPublishingKeys(data []byte, wf workflowDoc, add func(string, ...any)) {
	var doc map[string]yaml.Node
	var jobs map[string]map[string]yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		add("%v", err)
		return
	}
	if n := doc["jobs"]; n.Decode(&jobs) != nil {
		add("jobs is no mapping of jobs")
		return
	}
	known := func(where string, got iter.Seq[string], want []string) {
		for _, k := range slices.Sorted(got) {
			if !slices.Contains(want, k) {
				add("%s: %q is not allowed; the checks of the publishing jobs do not know it", where, k)
			}
		}
	}
	known("workflow", maps.Keys(doc), workflowKeys)
	known("env", maps.Keys(wf.Env), workflowEnv)
	for _, jn := range slices.Sorted(maps.Keys(publishingKeys)) {
		known("job "+jn, maps.Keys(jobs[jn]), publishingKeys[jn])
		known("job "+jn+" env", maps.Keys(wf.Jobs[jn].Env), []string{"IMAGE_REPOSITORY"})
		if r, ok := wf.Jobs[jn].RunsOn.(string); !ok || !hostedRunner.MatchString(r) {
			add("job %s must run on a GitHub-hosted runner, not %v", jn, wf.Jobs[jn].RunsOn)
		}
		var steps []map[string]yaml.Node
		if n := jobs[jn]["steps"]; n.Decode(&steps) != nil {
			add("job %s: steps is no list of steps", jn)
		}
		for i, s := range steps {
			known(fmt.Sprintf("job %s step %d", jn, i+1), maps.Keys(s), publishingStepKeys)
		}
	}
}

// checkImagePushes keeps one mechanism for all images: each is pushed by the
// same script, which compares the pushed digest with the signed archive's. The
// panel image is pushed in the publish job before the release is public. The
// daemon image has a job of its own after that, only if its repository
// variable is set, so it cannot hold back a release of the panel (SPEC-0017
// D14) and a failed push can run again. That job repeats the steps of publish up
// to the provenance of the image, with another value of IMAGE.
func checkImagePushes(wf workflowDoc, add func(string, ...any)) {
	publish, daemon := wf.Jobs["publish"], wf.Jobs[daemonImageJob]
	push := slices.IndexFunc(publish.Steps, pushesImage)
	if push < 0 {
		add("job publish does not push the panel image")
		return
	}
	public := slices.IndexFunc(publish.Steps, func(s workflowStep) bool { p, _ := sharedPublication(s.Run); return p })
	if s := publish.Steps[push]; s.Env["IMAGE"] != panelImage.Name || s.If != "" || public >= 0 && public < push {
		add("job publish must push the panel image before the release is published, without a condition")
	}
	if slices.ContainsFunc(publish.Steps[push+1:], pushesImage) {
		add("job publish pushes more than the panel image")
	}
	variable := strings.TrimSuffix(strings.TrimPrefix(daemon.Env["IMAGE_REPOSITORY"], "${{ "), " }}")
	if daemon.Needs != "publish" || !strings.HasPrefix(variable, "vars.") || variable == panelRepositoryVariable || daemon.If != variable+" != ''" {
		add("job %s must run after publish, and only if the repository variable of the image is set", daemonImageJob)
	}
	want := slices.Clone(publish.Steps[:min(push+2, len(publish.Steps))])
	want[push].Name = "Push the daemon image with the digests the signed archives name"
	want[push].Env = maps.Clone(want[push].Env)
	want[push].Env["IMAGE"] = daemonImage.Name
	if !reflect.DeepEqual(daemon.Steps, want) {
		add("job %s must have the steps of publish up to the provenance of the image, with IMAGE: %s", daemonImageJob, daemonImage.Name)
	}
}

// panelRepositoryVariable names the repository of the panel image.
const panelRepositoryVariable = "vars.HALVO_IMAGE_REPOSITORY"

func pushesImage(s workflowStep) bool { return strings.Contains(s.Run, "docker push") }

// The release-notes gate of the build job and the notes argument of
// publish-channel (TASK-0516 AC-04): the build refuses unwritten notes, and
// the published body is that file, never the draft text.
const (
	releaseNotesStepName = "Require the release notes"
	releaseNotesStepRun  = `go -C tools/release run . notes -version "$VERSION" -root ../..`
	releaseNotesPublish  = `-notes "../../docs/release/notes/$VERSION.md"`
)

// checkReleaseNotesStep requires the build job to run the notes gate before
// it builds anything, and publish-channel to publish the same file.
func checkReleaseNotesStep(wf workflowDoc, add func(string, ...any)) {
	found := false
	for i, s := range wf.Jobs["build"].Steps {
		if s.Name == releaseNotesStepName {
			found = true
			if strings.TrimSpace(s.Run) != releaseNotesStepRun {
				add("job build step %d (%s): must run exactly %s", i+1, s.Name, releaseNotesStepRun)
			}
			continue
		}
		for _, c := range buildCommands {
			if strings.Contains(s.Run, c) && !found {
				add("job build step %d (%s) runs %s before the %q step", i+1, s.Name, c, releaseNotesStepName)
			}
		}
	}
	if !found {
		add("job build has no %q step: a release needs docs/release/notes/<version>.md", releaseNotesStepName)
	}
	for i, s := range wf.Jobs["publish"].Steps {
		if channelPublisher.MatchString(s.Run) && !strings.Contains(s.Run, releaseNotesPublish) {
			add("job publish step %d (%s): publish-channel must pass %s so the release body is the version's notes, not the draft text", i+1, s.Name, releaseNotesPublish)
		}
	}
}

// checkDownloadHostSteps keeps the steps behind get.halvo.dev from moving
// anything backwards (ADR-0041, TASK-0326 review B1, S1, S2):
//   - the previous-index query selects only version tags, never the
//     pre-release "channels";
//   - Latest, channel indexes and advisories are changed only by the Go
//     publish-channel command, after verification and inside the global lock.
func checkDownloadHostSteps(wf workflowDoc, add func(string, ...any)) {
	previous, publication := false, false
	for _, jn := range slices.Sorted(maps.Keys(wf.Jobs)) {
		for i, s := range wf.Jobs[jn].Steps {
			where := fmt.Sprintf("job %s step %d", jn, i+1)
			if strings.Contains(s.Run, "gh release list") && strings.Contains(s.Run, "channel-") {
				previous = true
				if !strings.Contains(s.Run, `.tagName | startswith(\"v\")`) {
					add("%s: the previous-index query must select only version tags (startswith(\"v\")), not the channels release", where)
				}
			}
			publisher, direct := sharedPublication(s.Run)
			if publisher && jn == "publish" {
				publication = true
			}
			if direct {
				add("%s: unconditional shared publication is forbidden; use publish-channel for Latest and signed pairs", where)
			}
		}
	}
	if !previous {
		add("no step reads the previous channel index")
	}
	if !publication {
		add("job publish must publish the release and update the channels release (ADR-0041)")
	}
}

// The publish job moves the draft copy of the runtime advisory list into
// the download layout before release:verify and copies it back before the
// draft recheck, exactly like the channel index (SPEC-0012 D54).
var (
	advisoryMoves = []string{
		`mv "dist/releases/$v/advisories-runtime.json" "dist/advisories/runtime.json"`,
		`mv "dist/releases/$v/advisories-runtime.json.sigs" "dist/advisories/runtime.json.sigs"`,
	}
	advisoryCopies = []string{
		`cp "dist/advisories/runtime.json" "dist/releases/$VERSION/advisories-runtime.json"`,
		`cp "dist/advisories/runtime.json.sigs" "dist/releases/$VERSION/advisories-runtime.json.sigs"`,
	}
)

func checkAdvisoryMoves(steps []workflowStep, add func(string, ...any)) {
	moved, verified, copied := false, false, false
	for _, s := range steps {
		if !verified && containsAll(s.Run, advisoryMoves) {
			moved = true
		}
		if strings.Contains(s.Run, "release:verify") {
			verified = true
		}
		if strings.Contains(s.Run, "diff verified.txt draft.txt") {
			copied = containsAll(s.Run, advisoryCopies) && strings.Index(s.Run, advisoryCopies[0]) < strings.Index(s.Run, "diff verified.txt draft.txt")
		}
	}
	if !moved {
		add("job publish must move the advisory list into dist/advisories/ before release:verify (D54)")
	}
	if !copied {
		add("job publish must copy the advisory list back before the draft recheck (D54)")
	}
}

func containsAll(s string, parts []string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

func checkTrigger(on yaml.Node, add func(string, ...any)) {
	if on.Kind != yaml.MappingNode {
		add("on: must be a mapping with only push of v* tags")
		return
	}
	for i := 0; i+1 < len(on.Content); i += 2 {
		k, v := on.Content[i], on.Content[i+1]
		if k.Value != "push" {
			add("on.%s: the release workflow runs only on pushed v* tags", k.Value)
			continue
		}
		var push map[string][]string
		if err := v.Decode(&push); err != nil {
			add("on.push: %v", err)
			continue
		}
		for key, pats := range push {
			if key != "tags" {
				add("on.push.%s: only tags trigger a release", key)
			}
			for _, p := range pats {
				if !strings.HasPrefix(p, "v") {
					add("on.push.tags: pattern %q is not a v* tag", p)
				}
			}
		}
	}
}

func isReleaseEnvironment(env any) bool {
	switch e := env.(type) {
	case string:
		return e == "release"
	case map[string]any:
		return e["name"] == "release"
	}
	return false
}

// OpenPGP packages Halvo code must never import (D31, D46(1)). nfpm's own,
// unused signing path in the tools/release module graph is allowed; this
// check reads import declarations, not the module graph.
var openPGPImports = []string{
	"golang.org/x/crypto/openpgp",
	"github.com/ProtonMail/go-crypto/openpgp",
	"github.com/ProtonMail/gopenpgp",
}

// Shipped OpenPGP and APT repository tooling (D31): gpg calls, APT
// repository generators and signed repository files, and nfpm's package
// signing. The PGDG and Docker repositories the installer adds are not
// Halvo's and stay allowed as long as no gpg runs.
var openPGPTooling = regexp.MustCompile(`(?i)(^|[^a-z0-9_.-])(gpg2?|gpgv|apt-key|apt-ftparchive|reprepro|dpkg-scanpackages|dpkg-sig|debsign)([^a-z0-9_.-]|$)|\bInRelease\b|Release\.gpg|\bDebSignature\b|\bSignFn\b|Signature:\s*nfpm\.`)

// shippedTooling are the trees whose files reach operators or produce
// releases.
var shippedTooling = []string{"packaging", "deploy/install", "tools/release", ".github/workflows/release.yml"}

// checkOpenPGP refuses direct OpenPGP imports in every Go file of the
// repository and OpenPGP/APT repository tooling in shipped files.
func checkOpenPGP(root string) ([]string, error) {
	var problems []string
	skip := map[string]bool{".git": true, "node_modules": true, "dist": true, ".cache": true, "bin": true}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skip[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return nil //nolint:nilerr // not our business: testdata and generated fixtures may not parse
		}
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			for _, bad := range openPGPImports {
				if path == bad || strings.HasPrefix(path, bad+"/") {
					rel, _ := filepath.Rel(root, p)
					problems = append(problems, fmt.Sprintf("%s imports %s: Halvo has no OpenPGP code (SPEC-0012 D31, D46(1))", rel, path))
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, t := range shippedTooling {
		base := filepath.Join(root, filepath.FromSlash(t))
		err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			name := filepath.Base(p)
			// The checker's own sources name the patterns.
			if t == "tools/release" && (strings.HasPrefix(name, "checks") || strings.HasSuffix(name, "_test.go") || name == "go.sum" || name == "go.mod") {
				return nil
			}
			data, err := os.ReadFile(p) //nolint:gosec // repository file
			if err != nil {
				return err
			}
			if bytes.IndexByte(data, 0) >= 0 {
				return nil // build output, not a shipped script or source
			}
			for i, line := range strings.Split(string(data), "\n") {
				if m := openPGPTooling.FindString(line); m != "" {
					rel, _ := filepath.Rel(root, p)
					problems = append(problems, fmt.Sprintf("%s:%d: %q: no OpenPGP or APT repository tooling ships with Halvo (SPEC-0012 D31)", rel, i+1, strings.TrimSpace(m)))
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return problems, nil
}

// installerScripts carry HALVO_RELEASE_KEYS, the installers' copy of the
// production key slots (SPEC-0012 D3, D4).
var installerScripts = []string{"deploy/install/install.sh", "deploy/install/node.sh"}

// releaseKeyListLine is the one HALVO_RELEASE_KEYS line of an installer.
var releaseKeyListLine = regexp.MustCompile(`(?m)^HALVO_RELEASE_KEYS=\((.*)\)$`)

// releaseKeyListEntry is one quoted minisign public key of that list.
var releaseKeyListEntry = regexp.MustCompile(`^"([A-Za-z0-9+/=]+)"$`)

// checkReleaseKeyLists requires both installers' HALVO_RELEASE_KEYS to list
// exactly the filled production slots of internal/shared/release/keys.go,
// in slot order (D4, TASK-0334): one source of truth for the trust roots.
// slots are the keys compiled into this tool; a halvo_testkeys build of it
// holds test keys and cannot judge the production lists.
func checkReleaseKeyLists(root string, slots [2]release.PublicKey, testKeys bool) ([]string, error) {
	if testKeys {
		return []string{"release key lists: this tool was built with halvo_testkeys and holds no production keys"}, nil
	}
	var want []string
	for _, k := range slots {
		if !k.IsZero() {
			want = append(want, k.KeyID().String())
		}
	}
	var problems []string
	for _, rel := range installerScripts {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel))) //nolint:gosec // repository file
		if err != nil {
			return nil, err
		}
		lines := releaseKeyListLine.FindAllSubmatch(data, -1)
		if len(lines) != 1 {
			problems = append(problems, fmt.Sprintf("%s: want exactly one HALVO_RELEASE_KEYS=(...) line, found %d", rel, len(lines)))
			continue
		}
		var got []string
		bad := false
		for _, f := range strings.Fields(string(lines[0][1])) {
			m := releaseKeyListEntry.FindStringSubmatch(f)
			if m == nil {
				problems = append(problems, fmt.Sprintf("%s: HALVO_RELEASE_KEYS entry %q is not a quoted minisign public key", rel, f))
				bad = true
				continue
			}
			k, err := release.ParsePublicKey(m[1])
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: HALVO_RELEASE_KEYS entry %q: %v", rel, m[1], err))
				bad = true
				continue
			}
			// The full key, not only its ID, must match the slot.
			i := len(got)
			if i < len(slots) && k != nthFilled(slots, i) {
				got = append(got, k.KeyID().String()+" (differs from keys.go)")
				continue
			}
			got = append(got, k.KeyID().String())
		}
		if !bad && !slices.Equal(got, want) {
			problems = append(problems, fmt.Sprintf("%s: HALVO_RELEASE_KEYS lists %v, internal/shared/release/keys.go has %v (D4: the lists must be identical)", rel, got, want))
		}
	}
	return problems, nil
}

// nthFilled returns the n-th non-empty slot, or the zero key.
func nthFilled(slots [2]release.PublicKey, n int) release.PublicKey {
	for _, k := range slots {
		if k.IsZero() {
			continue
		}
		if n == 0 {
			return k
		}
		n--
	}
	return release.PublicKey{}
}
