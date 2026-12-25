package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The KVM fresh-VM job (ci.yml fresh-vm) keeps its report as an artifact
// on success and on failure, not only in the job summary: one upload step,
// if: always(), whose path is the directory the report is written to, and
// which never carries the throwaway key directory.
//
// Task: TASK-0516 AC-05
func TestFreshVMReportArtifact(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string            `yaml:"name"`
				If   string            `yaml:"if"`
				Uses string            `yaml:"uses"`
				Run  string            `yaml:"run"`
				With map[string]string `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	job, ok := wf.Jobs["fresh-vm"]
	if !ok {
		t.Fatal("ci.yml has no fresh-vm job")
	}
	const (
		work   = `WORK="${RUNNER_TEMP}/fresh-vm"`
		report = `${RUNNER_TEMP}/fresh-vm/artifacts/report.md`
		dir    = `${{ runner.temp }}/fresh-vm/artifacts/`
	)
	ran, summarized, uploads := false, false, 0
	for _, s := range job.Steps {
		if strings.Contains(s.Run, "task test:fresh-vm") && strings.Contains(s.Run, work) {
			ran = true
		}
		if strings.Contains(s.Run, report) && strings.Contains(s.Run, "GITHUB_STEP_SUMMARY") {
			summarized = true
		}
		if !strings.HasPrefix(s.Uses, "actions/upload-artifact@") {
			continue
		}
		uploads++
		if s.If != "always()" {
			t.Errorf("step %q: if = %q, want always() (report kept on success and failure)", s.Name, s.If)
		}
		if s.With["path"] != dir {
			t.Errorf("step %q: path = %q, want %q (the directory report.md is written to)", s.Name, s.With["path"], dir)
		}
		if s.With["name"] != "fresh-vm-artifacts" {
			t.Errorf("step %q: artifact name = %q", s.Name, s.With["name"])
		}
		if strings.Contains(strings.ToLower(s.With["path"]), "key") {
			t.Errorf("step %q uploads a key directory: %q", s.Name, s.With["path"])
		}
	}
	if !ran || !summarized {
		t.Errorf("fresh-vm job no longer runs task test:fresh-vm with %s (%v) or summarizes %s (%v)", work, ran, report, summarized)
	}
	if uploads != 1 {
		t.Errorf("fresh-vm job has %d upload steps, want exactly 1", uploads)
	}
}
