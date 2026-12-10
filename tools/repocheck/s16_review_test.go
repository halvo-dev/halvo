package main

import (
	"strings"
	"testing"
	"time"
)

func TestS16Review(t *testing.T) {
	const (
		head = "current-head"
		ref  = "refs/heads/task/branch"
	)
	pushTime := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	before, after := pushTime.Add(-time.Second), pushTime.Add(time.Second)
	label := func(event, login string, at time.Time) s16TimelineEvent {
		e := s16TimelineEvent{Event: event, CreatedAt: at}
		e.Actor.Login, e.Actor.Type = login, "User"
		e.Label.Name = s16ReviewLabel
		return e
	}
	committed := s16TimelineEvent{Event: "committed", SHA: head}
	ownerLabel := label("labeled", "Reviewer", after)
	botLabel := ownerLabel
	botLabel.Actor.Type = "Bot"
	push := s16Activity{Ref: ref, After: head, Timestamp: pushTime}
	protected := s16ChangedFile{Filename: "internal/daemon/fs/write.go"}
	owners := "/internal/daemon/fs/ @reviewer\n/internal/daemon/sftp/ @other @reviewer\n/internal/daemon/archive/ @other"
	for _, tt := range []struct {
		name     string
		files    []s16ChangedFile
		timeline []s16TimelineEvent
		activity []s16Activity
		count    int
		want     string
	}{
		{"no S-16 path", []s16ChangedFile{{Filename: "internal/daemon/fsutil/util.go"}}, nil, nil, 1, ""},
		{"no label", []s16ChangedFile{protected}, []s16TimelineEvent{committed}, []s16Activity{push}, 1, "apply s16-reviewed"},
		{"non-owner", []s16ChangedFile{protected}, []s16TimelineEvent{committed, label("labeled", "visitor", after)}, []s16Activity{push}, 1, "apply s16-reviewed"},
		// A regular GitHub user with write access can apply the label. The
		// resulting event is still insufficient without CODEOWNERS ownership.
		{"non-owner write-role machine user", []s16ChangedFile{protected}, []s16TimelineEvent{committed, label("labeled", "agent-machine-user", after)}, []s16Activity{push}, 1, "apply s16-reviewed"},
		{"bot with owner login", []s16ChangedFile{protected}, []s16TimelineEvent{committed, botLabel}, []s16Activity{push}, 1, "apply s16-reviewed"},
		{"label before push despite timeline position", []s16ChangedFile{protected}, []s16TimelineEvent{committed, label("labeled", "reviewer", before)}, []s16Activity{push}, 1, "apply s16-reviewed"},
		{"label after push despite timeline position", []s16ChangedFile{protected}, []s16TimelineEvent{ownerLabel, committed}, []s16Activity{push}, 1, ""},
		{"label before force push", []s16ChangedFile{protected}, []s16TimelineEvent{committed, ownerLabel, {Event: "head_ref_force_pushed", CreatedAt: after.Add(time.Second)}}, []s16Activity{push}, 1, "apply s16-reviewed"},
		{"label after force push", []s16ChangedFile{protected}, []s16TimelineEvent{committed, {Event: "head_ref_force_pushed", CreatedAt: pushTime}, ownerLabel}, []s16Activity{push}, 1, ""},
		{"force push with unknown time", []s16ChangedFile{protected}, []s16TimelineEvent{committed, ownerLabel, {Event: "head_ref_force_pushed"}}, []s16Activity{push}, 1, "cannot confirm"},
		{"unlabeled", []s16ChangedFile{protected}, []s16TimelineEvent{committed, ownerLabel, label("unlabeled", "visitor", after)}, []s16Activity{push}, 1, "apply s16-reviewed"},
		{"reapplied by non-owner", []s16ChangedFile{protected}, []s16TimelineEvent{committed, ownerLabel, label("unlabeled", "reviewer", after), label("labeled", "visitor", after)}, []s16Activity{push}, 1, "apply s16-reviewed"},
		{"same second as push", []s16ChangedFile{protected}, []s16TimelineEvent{committed, label("labeled", "reviewer", pushTime)}, []s16Activity{push}, 1, "apply s16-reviewed"},
		{"missing push", []s16ChangedFile{protected}, []s16TimelineEvent{committed, ownerLabel}, nil, 1, "cannot confirm"},
		{"activity for previous head", []s16ChangedFile{protected}, []s16TimelineEvent{committed, ownerLabel}, []s16Activity{{Ref: ref, After: "old", Timestamp: pushTime}}, 1, "cannot confirm"},
		{"activity for another branch", []s16ChangedFile{protected}, []s16TimelineEvent{committed, ownerLabel}, []s16Activity{{Ref: "refs/heads/another", After: head, Timestamp: pushTime}}, 1, "cannot confirm"},
		{"missing head in timeline", []s16ChangedFile{protected}, []s16TimelineEvent{ownerLabel}, []s16Activity{push}, 1, "cannot confirm"},
		{"rename out of protected path", []s16ChangedFile{{Filename: "docs/write.go", PreviousFilename: protected.Filename}}, []s16TimelineEvent{committed}, []s16Activity{push}, 1, "apply s16-reviewed"},
		{"actor owns all protected paths", []s16ChangedFile{protected, {Filename: "internal/daemon/sftp/x.go"}}, []s16TimelineEvent{committed, ownerLabel}, []s16Activity{push}, 2, ""},
		{"actor owns only one protected path", []s16ChangedFile{protected, {Filename: "internal/daemon/archive/x.go"}}, []s16TimelineEvent{committed, ownerLabel}, []s16Activity{push}, 2, "apply s16-reviewed"},
		{"incomplete files", []s16ChangedFile{{Filename: "README.md"}}, nil, nil, 2, "incomplete"},
		{"repeated file from shifted pages", []s16ChangedFile{{Filename: "README.md"}, {Filename: "README.md"}}, nil, nil, 2, "incomplete"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := s16ReviewInput{Head: head, Ref: ref, FileCount: tt.count, LabelPresent: true, Files: tt.files, Timeline: tt.timeline, Activity: tt.activity}
			if got := checkS16Review(in, owners); (tt.want == "" && got != "") || !strings.Contains(got, tt.want) {
				t.Errorf("checkS16Review() = %q, want %q", got, tt.want)
			}
		})
	}
	in := s16ReviewInput{Head: head, Ref: ref, FileCount: 1, Files: []s16ChangedFile{protected}, Timeline: []s16TimelineEvent{committed, ownerLabel}, Activity: []s16Activity{push}}
	if got := checkS16Review(in, owners); !strings.Contains(got, "apply s16-reviewed") {
		t.Errorf("current labels disagree with timeline: %q, want review required", got)
	}
}

func TestS16ReviewGateDefinitionPaths(t *testing.T) {
	owners := readRepoFile(t, ".github/CODEOWNERS")
	for _, filename := range []string{
		".github/workflows/s16-review.yml", ".github/workflows/another.yaml", ".github/CODEOWNERS",
		"CODEOWNERS", "docs/CODEOWNERS", "tools/repocheck/tasks.go", "AGENTS.md", "Taskfile.yml",
		"taskfiles/attack-long.yml", "tools/release/protection.go", "scripts/split/branch-protection.sh",
		"deploy/ci-runner/job-hook.sh", "renovate.json", "docs/release/branch-protection.md", "CLAUDE.md",
	} {
		t.Run(filename, func(t *testing.T) {
			in := s16ReviewInput{FileCount: 1, Files: []s16ChangedFile{{Filename: filename}}}
			if got := checkS16Review(in, owners); !strings.Contains(got, "apply s16-reviewed") {
				t.Errorf("unlabeled change to the gate passed: %q", got)
			}
		})
	}
}

func TestS16ReviewGatedPathsHaveOwners(t *testing.T) {
	owners := readRepoFile(t, ".github/CODEOWNERS")
	rules, err := parseS16CodeOwners(owners)
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS", "scripts/split/branch-protection.sh"}
	for _, pattern := range securityCriticalPaths {
		paths = append(paths, strings.TrimSuffix(pattern, "/**")+"/gate-test.txt")
	}
	for _, rule := range rules {
		name := rule.path
		if rule.directory {
			name += "/gate-test.txt"
		}
		paths = append(paths, name)
	}
	const head, ref = "current-head", "refs/heads/task/branch"
	pushedAt := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	for _, name := range paths {
		t.Run(name, func(t *testing.T) {
			in := s16ReviewInput{Head: head, Ref: ref, FileCount: 1, Files: []s16ChangedFile{{Filename: name}}}
			if problem := checkS16Review(in, owners); !strings.Contains(problem, "apply s16-reviewed") {
				t.Fatalf("unlabeled change to a protected path: %q, want review required", problem)
			}
			in.LabelPresent = true
			in.Activity = []s16Activity{{Ref: ref, After: head, Timestamp: pushedAt}}
			label := s16TimelineEvent{Event: "labeled", CreatedAt: pushedAt.Add(time.Second)}
			label.Label.Name, label.Actor.Type = s16ReviewLabel, "User"
			rule := s16CodeOwnerRuleForPath(rules, name)
			if rule == nil {
				t.Fatal("protected path has no CODEOWNERS rule")
			}
			for _, owner := range rule.owners {
				login, ok := strings.CutPrefix(owner, "@")
				if !ok || strings.Contains(login, "/") {
					continue
				}
				label.Actor.Login = login
				in.Timeline = []s16TimelineEvent{{Event: "committed", SHA: head}, label}
				if checkS16Review(in, owners) == "" {
					return
				}
			}
			t.Fatal("no CODEOWNERS user can approve this gated path")
		})
	}
}

func TestS16ReviewCodeOwnersPrecedence(t *testing.T) {
	const ownerFile = "/internal/daemon/fs/ @reviewer # safety\n/internal/daemon/fs/private/ @other\n/internal/daemon/fs/unowned.go"
	rules, err := parseS16CodeOwners(ownerFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, login string
		want        bool
	}{
		{"internal/daemon/fs/file.go", "reviewer", true},
		{"internal/daemon/fs/private/file.go", "reviewer", false},
		{"internal/daemon/fs/private/file.go", "other", true},
		{"internal/daemon/fs/unowned.go", "reviewer", false},
		{"internal/daemon/fsutil/file.go", "reviewer", false},
	} {
		if got := ownsS16Path(rules, tt.name, tt.login); got != tt.want {
			t.Errorf("ownsS16Path(%q, %q) = %t, want %t", tt.name, tt.login, got, tt.want)
		}
	}
	if _, err := parseS16CodeOwners(ownerFile + "\n*.go @other"); err == nil {
		t.Error("an unsupported CODEOWNERS rule must fail closed")
	}
}
