package main

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

const workflowFile = "../../.github/workflows/egg-catalog.yml"

type wfStep struct {
	Uses string         `yaml:"uses"`
	Run  string         `yaml:"run"`
	With map[string]any `yaml:"with"`
	Env  map[string]any `yaml:"env"`
}

type wfJob struct {
	If          string            `yaml:"if"`
	Needs       string            `yaml:"needs"`
	RunsOn      string            `yaml:"runs-on"`
	Permissions map[string]string `yaml:"permissions"`
	Env         map[string]any    `yaml:"env"`
	Steps       []wfStep          `yaml:"steps"`
}

type wfDoc struct {
	On          map[string]any    `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Env         map[string]any    `yaml:"env"`
	Jobs        map[string]wfJob  `yaml:"jobs"`
}

var pinnedAction = regexp.MustCompile(`^[a-z0-9-]+/[a-z0-9-]+@[0-9a-f]{40}$`)

// TestWorkflowNeverSigns pins .github/workflows/egg-catalog.yml: no secret
// input, no write permission to the repository or its releases, no signing
// or upload step, hosted runners, pinned actions and no persisted checkout
// credentials. The private key therefore never reaches CI or its logs. Only
// the attest job holds id-token and attestations: it runs on a push to main
// only, after build, and runs no repository code (review S2).
// Task: TASK-0619 NEG-01
// AC: SPEC-0012 AC-10
func TestWorkflowNeverSigns(t *testing.T) {
	raw, err := os.ReadFile(workflowFile)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, banned := range []string{"secrets.", "secrets:", "github.token", "GITHUB_TOKEN", "GH_TOKEN", "minisign", "seckey", "pull_request_target", "workflow_run"} {
		if strings.Contains(text, banned) {
			t.Errorf("the workflow mentions %q", banned)
		}
	}
	var wf wfDoc
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(wf.Permissions, map[string]string{"contents": "read"}) {
		t.Errorf("workflow permissions %v, want contents: read only", wf.Permissions)
	}
	if got := slices.Sorted(maps.Keys(wf.Jobs)); !slices.Equal(got, []string{"attest", "build", "check-live"}) {
		t.Fatalf("jobs %v, want attest, build and check-live", got)
	}
	wantPerms := map[string]map[string]string{
		"build":      {"contents": "read"},
		"attest":     {"contents": "read", "id-token": "write", "attestations": "write"},
		"check-live": {"contents": "read"},
	}
	attest := wf.Jobs["attest"]
	if attest.If != "github.event_name == 'push' && github.ref == 'refs/heads/main'" || attest.Needs != "build" {
		t.Errorf("jobs.attest runs if %q after %q, want only on a push to main after build", attest.If, attest.Needs)
	}
	for i, st := range attest.Steps {
		if strings.HasPrefix(st.Uses, "actions/checkout@") || strings.Contains(st.Run, "task ") || strings.Contains(st.Run, "go ") {
			t.Errorf("jobs.attest.steps[%d] checks out or runs repository code", i)
		}
	}
	for name, job := range wf.Jobs {
		if !maps.Equal(job.Permissions, wantPerms[name]) {
			t.Errorf("jobs.%s.permissions %v, want %v", name, job.Permissions, wantPerms[name])
		}
		if job.RunsOn != "ubuntu-24.04" {
			t.Errorf("jobs.%s runs on %q, want the hosted ubuntu-24.04", name, job.RunsOn)
		}
		for i, s := range job.Steps {
			if s.Uses != "" && !pinnedAction.MatchString(s.Uses) {
				t.Errorf("jobs.%s.steps[%d]: %s is not pinned to a commit", name, i, s.Uses)
			}
			if strings.HasPrefix(s.Uses, "actions/checkout@") {
				if v, ok := s.With["persist-credentials"].(bool); !ok || v {
					t.Errorf("jobs.%s.steps[%d]: checkout must set persist-credentials: false", name, i)
				}
			}
			for _, banned := range []string{"gh ", "curl", "eggcatalog sign", "eggcatalog assets", " sign ", "release upload"} {
				if strings.Contains(s.Run, banned) {
					t.Errorf("jobs.%s.steps[%d] runs %q: CI never signs or uploads", name, i, banned)
				}
			}
		}
	}
	// The build job runs on the catalog inputs; check-live is scheduled.
	for _, trigger := range []string{"push", "pull_request", "schedule", "workflow_dispatch"} {
		if _, ok := wf.On[trigger]; !ok {
			t.Errorf("on.%s is missing", trigger)
		}
	}
	if !strings.Contains(wf.Jobs["build"].Steps[3].Run, "task eggcatalog:build") || !strings.Contains(wf.Jobs["check-live"].Steps[3].Run, "task eggcatalog:check-live") {
		t.Error("the jobs no longer run task eggcatalog:build and task eggcatalog:check-live")
	}
}

// TestTaskfileWiring: Taskfile.yml includes taskfiles/egg-catalog.yml flat,
// so the documented task names exist, and no catalog task signs.
func TestTaskfileWiring(t *testing.T) {
	root, err := os.ReadFile("../../Taskfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(root), "taskfile: ./taskfiles/egg-catalog.yml\n    flatten: true") {
		t.Fatal("Taskfile.yml does not include taskfiles/egg-catalog.yml with flatten: true")
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "taskfiles", "egg-catalog.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var tf struct {
		Tasks map[string]any `yaml:"tasks"`
	}
	if err := yaml.Unmarshal(raw, &tf); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(tf.Tasks)); !slices.Equal(got, []string{"eggcatalog:build", "eggcatalog:check-live", "eggcatalog:verify"}) {
		t.Fatalf("tasks %v", got)
	}
	if strings.Contains(string(raw), " sign ") || strings.Contains(string(raw), "seckey") {
		t.Fatal("a catalog task signs")
	}
}
