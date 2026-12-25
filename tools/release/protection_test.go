package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"go.yaml.in/yaml/v3"
)

// fakeAPI serves fixture files by API path; an unlisted path is a 404.
// The tests never call gh or the network.
func fakeAPI(t *testing.T, files map[string]string) apiGet {
	t.Helper()
	return func(_ context.Context, path string) ([]byte, error) {
		name, ok := files[path]
		if !ok {
			return nil, errAPINotFound
		}
		if msg, ok := strings.CutPrefix(name, "error:"); ok {
			return nil, errors.New(msg)
		}
		return os.ReadFile(filepath.Join("testdata", "protection", name)) //nolint:gosec // fixture names of this test
	}
}

const (
	pathClassic   = "repos/octo/halvo/branches/main/protection"
	pathRules     = "repos/octo/halvo/rules/branches/main?per_page=100&page=1"
	pathRuleset42 = "repos/octo/halvo/rulesets/42"
	pathRuleset7  = "repos/octo/halvo/rulesets/7"
)

// T-L03 (G6-2): the comparison accepts the recorded protection from either
// source (or both combined) and reports every missing or bypassable rule.
func TestProtectionCompare(t *testing.T) {
	t.Parallel()
	everything := []string{
		"pull request before merging not required",
		"pull request reviews: stale approvals are not dismissed on new pushes",
		`status checks: "lint and test" not required`,
		`status checks: "web checks" not required`,
		`status checks: "task scope" not required`,
		`status checks: "in-repo branch" not required`,
		"force pushes are allowed",
		"branch deletion is allowed",
		"signed commits not required",
	}
	unbound := []string{
		`status checks: "lint and test" required, but not bound to GitHub Actions (app_id 15368)`,
		`status checks: "web checks" required, but not bound to GitHub Actions (app_id 15368)`,
		`status checks: "task scope" required, but not bound to GitHub Actions (app_id 15368)`,
		`status checks: "in-repo branch" required, but not bound to GitHub Actions (app_id 15368)`,
	}
	tests := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"classic protection complete", map[string]string{pathClassic: "classic-ok.json"}, nil},
		{"ruleset complete", map[string]string{pathRules: "rules-full.json", pathRuleset42: "ruleset-42-active.json"}, nil},
		{
			"classic reviews and checks plus a history ruleset",
			map[string]string{pathClassic: "classic-reviews-only.json", pathRules: "rules-hygiene.json", pathRuleset7: "ruleset-7-active.json"},
			nil,
		},
		{"no protection at all", map[string]string{}, everything},
		{
			"classic checks from another app",
			map[string]string{pathClassic: "classic-foreign-app.json"},
			unbound,
		},
		{
			"classic checks by name only",
			map[string]string{pathClassic: "classic-contexts-only.json"},
			unbound,
		},
		{
			"classic checks without a pull request rule",
			map[string]string{pathClassic: "classic-no-pull-request.json"},
			[]string{"pull request before merging not required", "pull request reviews: stale approvals are not dismissed on new pushes"},
		},
		{
			"classic protection too weak",
			map[string]string{pathClassic: "classic-weak.json"},
			[]string{
				"pull request reviews: stale approvals are not dismissed on new pushes",
				`status checks: "web checks" not required`,
				`status checks: "task scope" not required`,
				`status checks: "in-repo branch" not required`,
				"force pushes are allowed",
				"signed commits not required",
			},
		},
		{
			"classic protection with admin and pull request bypass",
			map[string]string{pathClassic: "classic-admin-bypass.json"},
			append([]string{"classic branch protection can be bypassed by repository administrators (enforce_admins off), user octo-bot; its rules are not counted"}, everything...),
		},
		{
			"ruleset with a bypass actor",
			map[string]string{pathRules: "rules-full.json", pathRuleset42: "ruleset-42-bypass.json"},
			append([]string{`ruleset "main" (42) can be bypassed by RepositoryRole 5; its rules are not counted`}, everything...),
		},
		{
			"ruleset only evaluated",
			map[string]string{pathRules: "rules-full.json", pathRuleset42: "ruleset-42-evaluate.json"},
			everything,
		},
		{
			"classic reviews only, history rules missing",
			map[string]string{pathClassic: "classic-reviews-only.json"},
			[]string{"force pushes are allowed", "branch deletion is allowed", "signed commits not required"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sources, err := readProtection(t.Context(), fakeAPI(t, tt.files), "octo/halvo", "main")
			if err != nil {
				t.Fatal(err)
			}
			got := mainProtection.compare(sources)
			if !slices.Equal(got, tt.want) {
				t.Errorf("problems:\n got %q\nwant %q", got, tt.want)
			}
		})
	}
}

// The stricter mode for a second maintainer or rc.1 still reports missing
// approvals, code-owner review and the release-evidence checks.
func TestProtectionCompareStrict(t *testing.T) {
	t.Parallel()
	strict := mainProtection
	strict.RequiredApprovals = 1
	strict.CodeOwnerReview = true
	strict.RequiredChecks = append(slices.Clone(mainProtection.RequiredChecks), "acceptance-criteria coverage", "release evidence")
	sources, err := readProtection(t.Context(), fakeAPI(t, map[string]string{pathClassic: "classic-weak.json"}), "octo/halvo", "main")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"pull request reviews: review from code owners (.github/CODEOWNERS) not required",
		"pull request reviews: stale approvals are not dismissed on new pushes",
		`status checks: "web checks" not required`,
		`status checks: "task scope" not required`,
		`status checks: "in-repo branch" not required`,
		`status checks: "acceptance-criteria coverage" not required`,
		`status checks: "release evidence" not required`,
		"force pushes are allowed",
		"signed commits not required",
	}
	if got := strict.compare(sources); !slices.Equal(got, want) {
		t.Errorf("problems:\n got %q\nwant %q", got, want)
	}
	none, err := readProtection(t.Context(), fakeAPI(t, map[string]string{}), "octo/halvo", "main")
	if err != nil {
		t.Fatal(err)
	}
	if got := strict.compare(none); !slices.Contains(got, "pull request reviews: at least 1 approval(s) not required") {
		t.Errorf("strict mode without protection does not report the missing approval: %q", got)
	}
}

// The branch rules listing is read page by page until a page holds fewer
// than rulesPerPage rules, so rules beyond the first page are not lost.
func TestProtectionRulesPagination(t *testing.T) {
	t.Parallel()
	filler := make([]map[string]any, 0, rulesPerPage)
	for range rulesPerPage {
		filler = append(filler, map[string]any{"type": "creation", "ruleset_id": 7})
	}
	page1, err := json.Marshal(filler)
	if err != nil {
		t.Fatal(err)
	}
	page2, err := os.ReadFile(filepath.Join("testdata", "protection", "rules-full.json"))
	if err != nil {
		t.Fatal(err)
	}
	ruleset42, err := os.ReadFile(filepath.Join("testdata", "protection", "ruleset-42-active.json"))
	if err != nil {
		t.Fatal(err)
	}
	ruleset7, err := os.ReadFile(filepath.Join("testdata", "protection", "ruleset-7-active.json"))
	if err != nil {
		t.Fatal(err)
	}
	pages := map[string][]byte{
		pathRules: page1,
		"repos/octo/halvo/rules/branches/main?per_page=100&page=2": page2,
		pathRuleset42: ruleset42,
		pathRuleset7:  ruleset7,
	}
	get := func(_ context.Context, path string) ([]byte, error) {
		if data, ok := pages[path]; ok {
			return data, nil
		}
		return nil, errAPINotFound
	}
	sources, err := readProtection(t.Context(), get, "octo/halvo", "main")
	if err != nil {
		t.Fatal(err)
	}
	if got := mainProtection.compare(sources); len(got) != 0 {
		t.Errorf("the rules of page 2 were not read: %q", got)
	}
}

// An API failure other than a 404 (no token, no permission, rate limit) is
// an error, never an empty protection that merely reports gaps.
func TestProtectionAPIErrors(t *testing.T) {
	t.Parallel()
	for name, files := range map[string]map[string]string{
		"classic":  {pathClassic: "error:HTTP 403"},
		"rules":    {pathClassic: "classic-ok.json", pathRules: "error:HTTP 403"},
		"ruleset":  {pathRules: "rules-full.json", pathRuleset42: "error:HTTP 500"},
		"bad json": {pathClassic: "rules-full.json"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := readProtection(t.Context(), fakeAPI(t, files), "octo/halvo", "main"); err == nil {
				t.Fatal("readProtection succeeded")
			}
		})
	}
}

// The policy in code, the record in docs/release/branch-protection.md and
// the CI job names it requires stay equal.
func TestProtectionPolicyDocumented(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile(filepath.Join(repoRoot, "docs", "release", "branch-protection.md"))
	if err != nil {
		t.Fatal(err)
	}
	workflows, err := os.OpenRoot(filepath.Join(repoRoot, ".github", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = workflows.Close() })
	jobNames, err := workflowJobNames(workflows.FS())
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range mainProtection.RequiredChecks {
		if count := jobNames[normalizeWorkflowJobName(check)]; count != 1 {
			t.Errorf("required check %q names %d workflow jobs, want exactly one", check, count)
		}
		if !strings.Contains(string(doc), "`"+check+"`") {
			t.Errorf("branch-protection.md does not list the required check `%s`", check)
		}
	}
	for _, phrase := range []string{
		"pull request before merging",
		"no approving review",
		"stricter mode",
		"review from code owners",
		"dismiss stale",
		"force pushes blocked",
		"deletion blocked",
		"signed commits",
		"no bypass",
	} {
		if !strings.Contains(strings.ToLower(string(doc)), phrase) {
			t.Errorf("branch-protection.md does not state %q", phrase)
		}
	}
}

func workflowJobNames(workflows fs.FS) (map[string]int, error) {
	entries, err := fs.ReadDir(workflows, ".")
	if err != nil {
		return nil, err
	}
	jobNames := map[string]int{}
	for _, entry := range entries {
		ext := filepath.Ext(entry.Name())
		if entry.IsDir() || (ext != ".yml" && ext != ".yaml") {
			continue
		}
		data, err := fs.ReadFile(workflows, entry.Name())
		if err != nil {
			return nil, err
		}
		var wf struct {
			Jobs map[string]struct {
				Name string `yaml:"name"`
			} `yaml:"jobs"`
		}
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		if err := decoder.Decode(&wf); err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		if err := decoder.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: expected exactly one workflow document", entry.Name())
		}
		for id, job := range wf.Jobs {
			name := job.Name
			if name == "" {
				name = id
			}
			jobNames[normalizeWorkflowJobName(name)]++
		}
	}
	return jobNames, nil
}

func normalizeWorkflowJobName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func TestProtectionWorkflowJobNamesCountDuplicateAcrossFiles(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"lint and test", "Lint and Test", "lint and test "} {
		t.Run(fmt.Sprintf("%q", name), func(t *testing.T) {
			files := fstest.MapFS{
				"ci.yml":      {Data: []byte("jobs: {scope: {name: task scope}}")},
				"lint.yml":    {Data: []byte("jobs: {review: {name: lint and test}}")},
				"extra.yaml":  {Data: fmt.Appendf(nil, "jobs: {extra: {name: %q}, implicit: {}}", name)},
				"ignored.txt": {Data: []byte("jobs: {ignored: {name: lint and test}}")},
			}
			got, err := workflowJobNames(files)
			if err != nil {
				t.Fatal(err)
			}
			if got["lint and test"] != 2 || got["implicit"] != 1 {
				t.Errorf("job counts = %v, want the duplicate check and implicit job name", got)
			}
		})
	}
}

func TestProtectionWorkflowJobNamesRejectMultipleDocuments(t *testing.T) {
	t.Parallel()
	files := fstest.MapFS{
		"lint.yml":  {Data: []byte("jobs: {review: {name: lint and test}}")},
		"extra.yml": {Data: []byte("jobs: {first: {name: other check}}\n---\njobs: {second: {name: lint and test}}\n")},
	}
	if got, err := workflowJobNames(files); err == nil || !strings.Contains(err.Error(), "extra.yml: expected exactly one workflow document") {
		t.Errorf("job counts = %v, error = %v, want the multi-document file refused", got, err)
	}
}

// T-L03 (G6-2): the files that decide what CI runs, the release tool and
// the update policy need Jonas's review like the S-16 paths.
func TestCodeOwnersCoverReleaseGates(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(repoRoot, ".github", "CODEOWNERS"))
	if err != nil {
		t.Fatal(err)
	}
	owners := map[string][]string{}
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		owners[fields[0]] = fields[1:]
	}
	for _, path := range []string{
		"/.github/", "/deploy/ci-runner/", "/Taskfile.yml", "/taskfiles/", "/tools/release/", "/tools/repocheck/",
		"/CODEOWNERS", "/docs/CODEOWNERS", "/scripts/split/branch-protection.sh",
		"/renovate.json", "/docs/release/branch-protection.md",
	} {
		if !slices.Equal(owners[path], []string{"@fackelmeyer"}) {
			t.Errorf("CODEOWNERS: %s owned by %q, want exactly @fackelmeyer", path, owners[path])
		}
	}
}
