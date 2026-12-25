package main

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Task: TASK-0345 AC-01
func TestWorkflowSharedWrites(t *testing.T) {
	t.Parallel()
	commands := map[string]string{
		"go package":             "go run ./tools/release publish-channel -version 1.2.0",
		"go directory":           "go -C tools/release run . publish-channel -version 1.2.0",
		"binary":                 "./bin/halvo-release publish-channel -version 1.2.0",
		"echo publisher":         "echo publish-channel",
		"multiline publisher":    "go run ./tools/release \\\n  publish-channel -version 1.2.0",
		"latest edit":            "gh release edit v1.2.0 --latest",
		"latest false":           "gh release edit v1.2.0 --latest=false",
		"undraft spaced":         "gh release edit v1.2.0 --draft false",
		"channel edit":           "gh release edit channels --title Channels",
		"channel upload":         "gh release upload channels --clobber stable.json",
		"quoted channel":         "gh release upload 'channels' --clobber stable.json",
		"options before channel": "gh release upload --repo owner/halvo --clobber \"channels\" stable.json",
		"channel create":         "gh release create --repo owner/halvo channels --prerelease",
		"channel draft":          "gh release create channels --draft",
		"channel asset deletion": "gh release delete-asset channels stable.json --yes",
		"channel deletion":       "gh release delete channels --yes",
		"version deletion":       "gh release delete v1.2.0 --yes",
		"version asset deletion": "gh release delete-asset v1.2.0 manifest.json --yes",
		"implicit latest":        "gh release create v1.2.0 --title Release",
		"short draft flag":       "gh release create v1 -d",
		"draft in release notes": "gh release create v1.2.0 --notes 'text --draft hidden'",
		"draft in comment":       "gh release create v1.2.0 # --draft",
		"end of options":         "gh release create v1.2.0 -- --draft",
		"split publisher invocation": `go run ./tools/release publish-\
channel`,
		"split channel tag": `gh release upload chan\
nels stable.json`,
		"escaped backslash": `gh release create v1.2.0 \\
--draft`,
		"method in field data":    "gh api repos/owner/halvo/releases -f 'note=text --method GET'",
		"api upload":              "gh api https://uploads.github.com/repos/owner/halvo/releases/123/assets?name=stable.json --input stable.json",
		"api asset patch":         "gh api -X PATCH repos/owner/halvo/releases/assets/123 -f name=stable.json",
		"api release patch":       "gh api repos/owner/halvo/releases/123 --method=PATCH -F make_latest=true",
		"api implicit post":       "gh api repos/owner/halvo/releases -f tag_name=channels",
		"api delete":              "gh api -XDELETE repos/owner/halvo/releases/assets/123",
		"api dynamic method":      "gh api --method \"$METHOD\" repos/owner/halvo/releases/123",
		"api multiline":           "gh api \\\n  --method PATCH \\\n  repos/owner/halvo/releases/123 -f make_latest=true",
		"absolute gh":             "/usr/bin/gh release upload channels stable.json",
		"gh global flag":          "gh --repo owner/halvo release edit v1.2.0 --latest=true",
		"release persistent flag": "gh release -R owner/halvo upload channels stable.json",
	}
	for _, flag := range []string{"-d", "--data", "--data-raw", "--data-binary", "--data-urlencode", "--data-ascii", "-T", "--upload-file", "-F", "--form", "--form-string", "--json"} {
		commands["curl body "+flag] = "curl " + flag + " payload https://uploads.github.com/repos/owner/halvo/releases/123/assets?name=stable.json"
	}
	for name, command := range map[string]string{
		"curl patch":           "curl -X PATCH https://api.github.com/repos/owner/halvo/releases/123",
		"curl attached method": "curl -XDELETE https://api.github.com/repos/owner/halvo/releases/assets/123",
		"curl head":            "curl --request HEAD https://uploads.github.com/repos/owner/halvo/releases/123/assets",
		"curl bundled method":  "curl -fsSXPATCH https://api.github.com/repos/owner/halvo/releases/123",
		"curl long method":     "curl --request=POST https://uploads.github.com/repos/owner/halvo/releases/123/assets",
		"curl quoted query":    "curl 'https://uploads.github.com/repos/owner/halvo/releases/123/assets?name=x&label=y' --data-binary @stable.json",
		"curl method variable": "curl -X \"$METHOD\" https://api.github.com/repos/owner/halvo/releases/123",
		"curl url option":      "curl --url=https://api.github.com/repos/owner/halvo/releases/123 --request PATCH",
		"curl schemeless url":  "curl -X DELETE api.github.com/repos/owner/halvo/releases/assets/123",
		"curl data with get":   "curl -X GET -d payload https://api.github.com/repos/owner/halvo/releases/123",
		"curl attached data":   "curl -dpayload https://api.github.com/repos/owner/halvo/releases/123",
		"curl inline data":     "curl --data-binary=@stable.json https://api.github.com/repos/owner/halvo/releases/123",
		"curl attached upload": "curl -Tstable.json https://uploads.github.com/repos/owner/halvo/releases/123/assets",
		"curl attached form":   "curl -Ffile=@stable.json https://uploads.github.com/repos/owner/halvo/releases/123/assets",
		"curl later command":   "curl -- https://api.github.com/repos/owner/halvo/releases; curl -X PATCH https://api.github.com/repos/owner/halvo/releases/123",
		"curl after wget":      "wget https://api.github.com/repos/owner/halvo/releases; curl -X PATCH https://api.github.com/repos/owner/halvo/releases/123",
		"wget after curl":      "curl https://api.github.com/repos/owner/halvo/releases; wget --method=DELETE https://api.github.com/repos/owner/halvo/releases/123",
		"curl before command":  "curl -d payload https://api.github.com/repos/owner/halvo/releases; echo done",
		"wget post data":       "wget --post-data=payload https://api.github.com/repos/owner/halvo/releases",
		"wget post file":       "wget --post-file stable.json https://uploads.github.com/repos/owner/halvo/releases/123/assets",
		"wget method":          "wget --method PATCH https://api.github.com/repos/owner/halvo/releases/123",
		"wget inline method":   "wget --method=DELETE https://api.github.com/repos/owner/halvo/releases/assets/123",
		"wget head":            "wget --method=HEAD https://api.github.com/repos/owner/halvo/releases/123",
		"wget body":            "wget --body-file=stable.json --method=POST https://uploads.github.com/repos/owner/halvo/releases/123/assets",
		"wget quoted query":    "wget 'https://uploads.github.com/repos/owner/halvo/releases/123/assets?name=x&label=y' --post-file=stable.json",
		"absolute curl":        "/usr/bin/curl -X PATCH https://api.github.com/repos/owner/halvo/releases/123",
	} {
		commands[name] = command
	}
	for name, command := range commands {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, job := range []string{"build", "upload", "publish"} {
				t.Run(job, func(t *testing.T) {
					wf := publicationWorkflow(t)
					j := wf.Jobs[job]
					j.Steps = append([]workflowStep{{Run: command}}, j.Steps...)
					wf.Jobs[job] = j
					want := "outside the publish job"
					if job == "publish" {
						want = "before release:verify"
					}
					checkPublicationProblem(t, wf, want)
				})
			}
			wf := publicationWorkflow(t)
			j := wf.Jobs["publish"]
			j.Steps = append(j.Steps, workflowStep{Run: command})
			j.Concurrency = nil
			wf.Jobs["publish"] = j
			checkPublicationProblem(t, wf, "global concurrency group")
			publisher := strings.Contains(command, "publish-channel") || name == "split publisher invocation"
			if !publisher {
				j.Concurrency = publicationWorkflow(t).Jobs["publish"].Concurrency
				wf.Jobs["publish"] = j
				checkPublicationProblem(t, wf, "unconditional shared publication")
			}
		})
	}
}

// Task: TASK-0345 AC-01
func TestWorkflowPublisherInvocation(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		"go run ./tools/release publish-channel",
		"go -C tools/release run . publish-channel",
		"./bin/halvo-release publish-channel",
		`go run ./tools/release publish-\
channel`,
		"go run ./tools/release \\\n  publish-channel",
	} {
		t.Run(command, func(t *testing.T) {
			wf := publicationWorkflow(t)
			j := wf.Jobs["publish"]
			for i := range j.Steps {
				j.Steps[i].Run = strings.Replace(j.Steps[i].Run, "go -C tools/release run . publish-channel", command, 1)
			}
			wf.Jobs["publish"] = j
			data, err := yaml.Marshal(wf)
			if err != nil {
				t.Fatal(err)
			}
			if p := checkWorkflow(data); len(p) > 0 {
				t.Fatalf("protected publisher refused: %v", p)
			}
		})
	}
}

// Task: TASK-0345 AC-01
func TestWorkflowAllowsDraftAssetsAndReads(t *testing.T) {
	t.Parallel()
	for _, command := range []string{
		"gh release create v1.2.0 --draft --latest=false",
		"gh release create v1.2.0 --notes '' --draft",
		"gh release upload v1.2.0 manifest.json manifest.json.sigs",
		"gh release download channels --pattern stable.json",
		"gh release view channels",
		"gh api repos/owner/halvo/releases/123/assets",
		"gh api repos/owner/halvo/releases -X GET -f per_page=100",
		"gh api --method=HEAD repos/owner/halvo/releases/assets/123",
		"curl -fsS https://api.github.com/repos/owner/halvo/releases/123",
		"curl -X GET https://api.github.com/repos/owner/halvo/releases/123",
		"curl -XGET https://api.github.com/repos/owner/halvo/releases/123",
		"curl -X POST -d payload https://api.github.com/repos/owner/halvo/issues",
		"curl -X POST -d payload https://api.github.com.evil.example/repos/owner/halvo/releases",
		"wget --method=GET https://api.github.com/repos/owner/halvo/releases/123",
		"wget -T 10 https://api.github.com/repos/owner/halvo/releases/123",
	} {
		t.Run(command, func(t *testing.T) {
			wf := publicationWorkflow(t)
			j := wf.Jobs["upload"]
			j.Steps = append(j.Steps, workflowStep{Run: command})
			wf.Jobs["upload"] = j
			data, err := yaml.Marshal(wf)
			if err != nil {
				t.Fatal(err)
			}
			if p := checkWorkflow(data); len(p) > 0 {
				t.Fatalf("draft asset or read refused: %v", p)
			}
		})
	}
}

func publicationWorkflow(t *testing.T) workflowDoc {
	t.Helper()
	var wf workflowDoc
	if err := yaml.Unmarshal([]byte(readWorkflow(t)), &wf); err != nil {
		t.Fatal(err)
	}
	return wf
}

func checkPublicationProblem(t *testing.T, wf workflowDoc, want string) {
	t.Helper()
	data, err := yaml.Marshal(wf)
	if err != nil {
		t.Fatal(err)
	}
	if p := strings.Join(checkWorkflow(data), "\n"); !strings.Contains(p, want) {
		t.Fatalf("problems %q, want %q", p, want)
	}
}
