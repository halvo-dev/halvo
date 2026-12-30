package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// TASK-0627 AC-06: a pull request runs only the jobs its change can affect,
// so a set of green results no longer shows that everything ran. The last
// job of ci.yml therefore writes a verdict that names the tested commit, the
// event, the CI plan, the result of every job and the digest of every result
// file. Release mode accepts CI results only together with the verdict of a
// green full run on exactly the candidate commit.
const (
	verdictDir  = "ci-verdict"
	verdictFile = "verdict.json"
	// internalNotesLeg marks the maintainer's own supplement for tests that
	// need the internal notes (docs/release/beta.md). No CI run has it.
	internalNotesLeg = "internal-notes"
)

// releaseRepository builds and publishes the releases (tools/release has the
// same constant); a run of a fork or of the archive proves nothing for them.
const releaseRepository = "halvo-dev/halvo"

// fullRunRefs are the events that start a full run of ci.yml and the refs
// they can have there. TestVerdictEventsMatchTheWorkflow compares the events.
var fullRunRefs = map[string]*regexp.Regexp{
	"push":              regexp.MustCompile(`^refs/(heads/main|tags/v.*-rc\..*)$`),
	"schedule":          regexp.MustCompile(`^refs/heads/main$`),
	"workflow_dispatch": regexp.MustCompile(`^refs/(heads|tags)/.+$`),
}

// gatesJobs are the planned jobs of release-gates.yml: they are in the plan of
// a run of ci.yml, but not among its jobs.
var gatesJobs = []string{"release-gates"}

type ciVerdict struct {
	Repository string `json:"repository"`

	Commit  string            `json:"commit"`
	Event   string            `json:"event"`
	Ref     string            `json:"ref"`
	RunID   int64             `json:"run_id"`
	Attempt int64             `json:"run_attempt"`
	Full    bool              `json:"full"`
	Plan    map[string]bool   `json:"plan"`
	Jobs    map[string]string `json:"jobs"`
	Files   map[string]string `json:"files"`
}

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// eventOnlyJobs do not run for every event and have no entry in the plan.
// `bot license audit` runs on main, tags and the weekly run; pull requests
// audit the same licenses in release-gates.yml. `rootless Docker install and
// update` runs for everything except pull requests.
var eventOnlyJobs = []string{"bot-licenses", "rootless-install"}

// problem says why the verdict is no proof of a full run on commit; mapped
// are the jobs whose results the release check reads.
func (v ciVerdict) problem(commit string, mapped map[string]proofJob) error {
	switch {
	case v.Commit != commit:
		return fmt.Errorf("the CI run tested commit %q, the candidate is %s", v.Commit, commit)
	case strings.HasPrefix(v.Event, "pull_request"):
		return errors.New("a pull request run is no release evidence, it tests a merge commit")
	case v.Repository != releaseRepository:
		return fmt.Errorf("the CI run belongs to the repository %q, want %s", v.Repository, releaseRepository)
	case v.RunID <= 0 || v.Attempt <= 0:
		return fmt.Errorf("the CI run has the id %d and the attempt %d", v.RunID, v.Attempt)
	case fullRunRefs[v.Event] == nil:
		return fmt.Errorf("the event %q starts no full CI run", v.Event)
	case !fullRunRefs[v.Event].MatchString(v.Ref):
		return fmt.Errorf("a CI run for the event %s cannot have the ref %q", v.Event, v.Ref)
	case !v.Full:
		return errors.New("a reduced CI run is no release evidence, start a full run of the candidate commit")
	case len(v.Plan) == 0:
		return errors.New("the CI run has no plan")
	}
	for _, job := range sortedKeys(v.Plan) {
		if !v.Plan[job] {
			return fmt.Errorf("the plan of the CI run left out %s, so it was no full run", job)
		}
		if _, ok := v.Jobs[job]; !ok && !slices.Contains(gatesJobs, job) {
			return fmt.Errorf("the CI run has no result of the planned job %s", job)
		}
	}
	for _, job := range sortedKeys(v.Jobs) {
		if result := v.Jobs[job]; result != "success" && (result != "skipped" || !slices.Contains(eventOnlyJobs, job)) {
			return fmt.Errorf("CI job %s ended as %q", job, result)
		}
	}
	for _, job := range sortedKeys(mapped) {
		if v.Jobs[job] != "success" {
			return fmt.Errorf("the CI run has no successful job %s", job)
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// artifactJob splits "ac-results-<job>[--<leg>]".
func artifactJob(dir string) (job, leg string, ok bool) {
	name, ok := strings.CutPrefix(dir, "ac-results-")
	if !ok {
		return "", "", false
	}
	job, leg, _ = strings.Cut(name, "--")
	return job, leg, true
}

// resultDigests hashes the result files of the jobs that known accepts. The
// results of other workflows (e2e-eggs.yml) are not this run's to vouch for,
// and release mode reads none of them.
func resultDigests(dir string, known func(job string) bool) (map[string]string, error) {
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		top, _, nested := strings.Cut(rel, "/")
		job, leg, ok := artifactJob(top)
		if !nested || !ok || leg == internalNotesLeg || !known(job) || d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", rel)
		}
		data, err := read(dir, rel)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		files[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	return files, err
}

// checkVerdict compares the downloaded results with the verdict of their run.
func checkVerdict(dir, commit string, mapped map[string]proofJob) error {
	data, err := read(dir, verdictDir+"/"+verdictFile)
	if err != nil {
		return fmt.Errorf("the CI results have no verdict of a full run (artifact %s): %w", verdictDir, err)
	}
	var v ciVerdict
	if err := json.Unmarshal(data, &v); err != nil {
		return fmt.Errorf("%s/%s: %w", verdictDir, verdictFile, err)
	}
	if err := v.problem(commit, mapped); err != nil {
		return err
	}
	files, err := resultDigests(dir, func(job string) bool { _, ok := v.Jobs[job]; return ok })
	if err != nil {
		return err
	}
	for _, name := range sortedKeys(files) {
		if v.Files[name] != files[name] {
			return fmt.Errorf("%s is not the file the CI run %d recorded", name, v.RunID)
		}
	}
	for _, name := range sortedKeys(v.Files) {
		if _, ok := files[name]; !ok {
			return fmt.Errorf("%s of CI run %d is missing", name, v.RunID)
		}
	}
	return nil
}

// writeVerdict runs in the last job of ci.yml. needs is toJSON(needs) of that
// job. It refuses to write a verdict that release mode would not accept from
// the same commit, so the artifact exists for a green full run only. A full
// run of a pull request or of another repository gets one that names its
// origin.
func writeVerdict(root, needs, results, out string, env func(string) string) error {
	var jobs map[string]struct {
		Result  string            `json:"result"`
		Outputs map[string]string `json:"outputs"`
	}
	if err := json.Unmarshal([]byte(needs), &jobs); err != nil {
		return fmt.Errorf("needs: %w", err)
	}
	v := ciVerdict{Repository: env("GITHUB_REPOSITORY"), Commit: env("GITHUB_SHA"), Event: env("GITHUB_EVENT_NAME"), Ref: env("GITHUB_REF"), Jobs: map[string]string{}}
	if !fullSHA.MatchString(v.Commit) {
		return fmt.Errorf("GITHUB_SHA %q is no commit", v.Commit)
	}
	var err error
	if v.RunID, err = strconv.ParseInt(env("GITHUB_RUN_ID"), 10, 64); err != nil {
		return fmt.Errorf("GITHUB_RUN_ID: %w", err)
	}
	if v.Attempt, err = strconv.ParseInt(env("GITHUB_RUN_ATTEMPT"), 10, 64); err != nil {
		return fmt.Errorf("GITHUB_RUN_ATTEMPT: %w", err)
	}
	plan := jobs["changes"].Outputs
	v.Full = plan["full"] == "true"
	if err := json.Unmarshal([]byte(plan["jobs"]), &v.Plan); err != nil {
		return fmt.Errorf("the plan of this run: %w", err)
	}
	for name, job := range jobs {
		v.Jobs[name] = job.Result
	}
	mapping, err := loadProofMapping(root)
	if err != nil {
		return err
	}
	judged := v
	judged.Repository = releaseRepository
	if v.Event == "pull_request" {
		judged.Event, judged.Ref = "push", "refs/heads/main"
	}
	if err := judged.problem(v.Commit, mapping.jobs); err != nil {
		return err
	}
	if v.Files, err = resultDigests(results, func(job string) bool { _, ok := v.Jobs[job]; return ok }); err != nil {
		return err
	}
	if len(v.Files) == 0 {
		return errors.New("the run has no result files")
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
		return err
	}
	return os.WriteFile(out, append(data, '\n'), 0o600)
}
