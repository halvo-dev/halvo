package main

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Task: TASK-0345 AC-01
func TestWorkflowWriteJobActions(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	for _, action := range []string{
		"actions/github-script@" + sha,
		"softprops/action-gh-release@" + sha,
		"ncipollo/release-action@" + sha,
		"unknown/action@" + sha,
		"actions/upload-artifact-extra@" + sha,
		"actions/upload-artifact/release@" + sha,
		"./.github/actions/release",
		"./.github/actions/upload-artifact",
	} {
		for _, job := range []string{"sign", "upload"} {
			t.Run(job+"/"+action, func(t *testing.T) {
				wf := workflowWithAction(t, job, action)
				checkPublicationProblem(t, wf, "action is not allowed in a job with a write token")
			})
		}
	}
	for name, tc := range map[string]struct{ job, ref, want string }{
		"unpinned installer":           {"sign", "sigstore/cosign-installer@v4", "not pinned to a commit SHA"},
		"different sigstore action":    {"sign", "sigstore/other-installer@" + sha, "action is not allowed"},
		"different installer revision": {"sign", "sigstore/cosign-installer@" + sha, "action is not allowed"},
		"installer in upload":          {"upload", "sigstore/cosign-installer@756fe2d284c7292c4e9b62c8a28f1e5629c59532", "action is not allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			checkPublicationProblem(t, workflowWithAction(t, tc.job, tc.ref), tc.want)
		})
	}
	for _, action := range []string{
		"actions/setup-go@" + sha,
		"actions/setup-node@" + sha,
		"actions/download-artifact@" + sha,
		"actions/upload-artifact@" + sha,
		"actions/attest-build-provenance@" + sha,
		"sigstore/cosign-installer@756fe2d284c7292c4e9b62c8a28f1e5629c59532",
	} {
		t.Run("allowed/"+action, func(t *testing.T) {
			assertWorkflowPasses(t, workflowWithAction(t, "sign", action))
		})
	}
	// An allowlisted checkout still violates the separate repository-code ban.
	wf := workflowWithAction(t, "sign", "actions/checkout@"+sha)
	checkPublicationProblem(t, wf, "a job with a write token runs repository or build code")
	// Read-only build jobs may use repository actions and other pinned actions.
	for _, action := range []string{"./.github/actions/build", "unknown/action@" + sha} {
		assertWorkflowPasses(t, workflowWithAction(t, "build", action))
	}
}

func workflowWithAction(t *testing.T, job, ref string) workflowDoc {
	t.Helper()
	wf := publicationWorkflow(t)
	j := wf.Jobs[job]
	step := workflowStep{Uses: ref}
	if strings.HasPrefix(ref, "actions/setup-go@") {
		step.With = map[string]any{"cache": false}
	}
	j.Steps = append(j.Steps, step)
	wf.Jobs[job] = j
	return wf
}

func assertWorkflowPasses(t *testing.T, wf workflowDoc) {
	t.Helper()
	data, err := yaml.Marshal(wf)
	if err != nil {
		t.Fatal(err)
	}
	if p := checkWorkflow(data); len(p) > 0 {
		t.Fatalf("workflow refused: %v", p)
	}
}
