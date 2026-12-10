package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

const s16ReviewLabel = "s16-reviewed"

// GitHub caps the files endpoint at 3,000 entries. At the cap a listing is
// insufficient proof that there are no other changed paths.
const maxS16PRFiles = 3000

type s16ReviewInput struct {
	Head         string             `json:"head"`
	Ref          string             `json:"ref"`
	FileCount    int                `json:"file_count"`
	LabelPresent bool               `json:"label_present"`
	Files        []s16ChangedFile   `json:"files"`
	Timeline     []s16TimelineEvent `json:"timeline"`
	Activity     []s16Activity      `json:"activity"`
}

type s16ChangedFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
}

type s16TimelineEvent struct {
	Event     string    `json:"event"`
	SHA       string    `json:"sha"`
	CreatedAt time.Time `json:"created_at"`
	Actor     struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"actor"`
	Label struct {
		Name string `json:"name"`
	} `json:"label"`
}

type s16Activity struct {
	Ref       string    `json:"ref"`
	After     string    `json:"after"`
	Timestamp time.Time `json:"timestamp"`
}

func runS16Review(stdin io.Reader) ([]string, error) {
	var in s16ReviewInput
	decoder := json.NewDecoder(stdin)
	if err := decoder.Decode(&in); err != nil {
		return nil, fmt.Errorf("read S-16 pull request evidence: %w", err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, fmt.Errorf("expected one S-16 pull request evidence document")
	}
	owners, err := os.ReadFile(".github/CODEOWNERS")
	if err != nil {
		return nil, err
	}
	if problem := checkS16Review(in, string(owners)); problem != "" {
		return []string{problem}, nil
	}
	return nil, nil
}

func checkS16Review(in s16ReviewInput, codeOwners string) string {
	if in.Files == nil || in.FileCount != len(in.Files) || in.FileCount >= maxS16PRFiles {
		return "S-16 review: incomplete changed-files list"
	}
	owners, err := parseS16CodeOwners(codeOwners)
	if err != nil {
		return "S-16 review: " + err.Error()
	}
	var protected []string
	seen := make(map[string]bool, len(in.Files))
	for _, file := range in.Files {
		if file.Filename == "" || seen[file.Filename] {
			return "S-16 review: incomplete changed-files list"
		}
		seen[file.Filename] = true
		for _, name := range []string{file.Filename, file.PreviousFilename} {
			// The S-16 paths and the gate's workflow and ownership files
			// stay protected even if a CODEOWNERS rule is missing.
			if matchAny(securityCriticalPaths, name) || s16CodeOwnerRuleForPath(owners, name) != nil ||
				matchGlob(".github/**", name) || name == "CODEOWNERS" || name == "docs/CODEOWNERS" {
				protected = append(protected, name)
			}
		}
	}
	if len(protected) == 0 {
		return ""
	}
	const reviewNeeded = "S-16 review: a code owner must apply s16-reviewed after the latest push"
	if !in.LabelPresent {
		return reviewNeeded
	}
	label, pushedAt := s16ReviewEvidence(in)
	if pushedAt.IsZero() {
		return "S-16 review: cannot confirm the latest push of the current head from GitHub"
	}
	if label == nil || label.Event != "labeled" || label.Actor.Type != "User" || !label.CreatedAt.After(pushedAt) {
		return reviewNeeded
	}
	for _, name := range protected {
		if !ownsS16Path(owners, name, label.Actor.Login) {
			return reviewNeeded
		}
	}
	return ""
}

func s16ReviewEvidence(in s16ReviewInput) (*s16TimelineEvent, time.Time) {
	if in.Head == "" || in.Ref == "" || len(in.Activity) != 1 {
		return nil, time.Time{}
	}
	activity := in.Activity[0]
	if activity.Ref != in.Ref || activity.After != in.Head || activity.Timestamp.IsZero() {
		return nil, time.Time{}
	}
	// GitHub's branch activity supplies the server-side timestamp for ordinary
	// pushes. The timeline's committed records carry author/committer dates,
	// so neither those dates nor the position of a commit proves push order.
	pushedAt := activity.Timestamp
	var label *s16TimelineEvent
	headSeen := false
	for _, event := range in.Timeline {
		switch event.Event {
		case "committed":
			headSeen = headSeen || event.SHA == in.Head
		case "head_ref_force_pushed":
			if event.CreatedAt.IsZero() {
				return nil, time.Time{}
			}
			if event.CreatedAt.After(pushedAt) {
				pushedAt = event.CreatedAt
			}
		case "labeled", "unlabeled":
			if event.Label.Name == s16ReviewLabel {
				label = &event
			}
		}
	}
	if !headSeen {
		return nil, time.Time{}
	}
	return label, pushedAt
}

type s16CodeOwnersRule struct {
	path      string
	directory bool
	owners    []string
}

// This repository uses root-anchored literal CODEOWNERS rules. A new pattern
// syntax needs explicit support so a later rule cannot be silently ignored.
func parseS16CodeOwners(content string) ([]s16CodeOwnersRule, error) {
	var rules []s16CodeOwnersRule
	for line := range strings.SplitSeq(content, "\n") {
		patternAndOwners, _, _ := strings.Cut(line, "#")
		fields := strings.Fields(patternAndOwners)
		if len(fields) == 0 {
			continue
		}
		pattern := fields[0]
		if !strings.HasPrefix(pattern, "/") || pattern == "/" || strings.ContainsAny(pattern, "*?[]\\!") {
			return nil, fmt.Errorf("unsupported CODEOWNERS pattern %q", pattern)
		}
		rules = append(rules, s16CodeOwnersRule{strings.Trim(pattern, "/"), strings.HasSuffix(pattern, "/"), fields[1:]})
	}
	return rules, nil
}

func ownsS16Path(rules []s16CodeOwnersRule, name, login string) bool {
	rule := s16CodeOwnerRuleForPath(rules, name)
	return login != "" && rule != nil && slices.ContainsFunc(rule.owners, func(owner string) bool {
		return strings.EqualFold(owner, "@"+login)
	})
}

func s16CodeOwnerRuleForPath(rules []s16CodeOwnersRule, name string) *s16CodeOwnersRule {
	for i := len(rules) - 1; i >= 0; i-- {
		rule := &rules[i]
		if (!rule.directory && name == rule.path) || strings.HasPrefix(name, rule.path+"/") {
			return rule
		}
	}
	return nil
}
