package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// runProtection reads the protection of the default branch through the
// GitHub API (`gh api`, GET only) and compares it with the policy recorded
// in docs/release/branch-protection.md (T-L03, G6 walk-through gap G6-2).
// It never changes a GitHub setting and runs in no CI job: Jonas runs it
// before a release with a token that may read the branch protection.
func runProtection(ctx context.Context, args []string, stdout io.Writer) error {
	fs := newFlags("protection")
	repo := fs.String("repo", "{owner}/{repo}", "OWNER/NAME; the default lets gh resolve the repository of the current checkout")
	branch := fs.String("branch", "main", "protected branch")
	if err := fs.Parse(args); err != nil {
		return err
	}
	got, err := readProtection(ctx, ghAPI, *repo, *branch)
	if err != nil {
		return err
	}
	problems := mainProtection.compare(got)
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, p)
	}
	if len(problems) > 0 {
		return fmt.Errorf("protection: %d problem(s) on %s", len(problems), *branch)
	}
	_, err = fmt.Fprintf(stdout, "branch protection of %s ok\n", *branch)
	return err
}

// protectionPolicy is the required protection of main. Keep it equal to
// docs/release/branch-protection.md (TestProtectionPolicyDocumented).
type protectionPolicy struct {
	PullRequest       bool // a pull request is required before merging
	RequiredApprovals int
	CodeOwnerReview   bool
	DismissStale      bool
	RequiredChecks    []string // CI job names in .github/workflows
	BlockForcePush    bool
	BlockDeletion     bool
	SignedCommits     bool
}

// mainProtection is the solo-maintainer mode Jonas chose on 2026-12-07: a
// pull request is required, but no approval, because the only code owner
// cannot approve his own pull requests. The s16 review check enforces the
// code owner's label for S-16 changes. The two release-evidence checks
// (SPEC-0015 D35) fail every non-draft pull request to main until rc.1, so
// they are not required yet. Both come back with a second maintainer or
// rc.1 (docs/release/branch-protection.md, "Stricter mode").
var mainProtection = protectionPolicy{
	PullRequest:       true,
	RequiredApprovals: 0,
	CodeOwnerReview:   false,
	DismissStale:      true,
	RequiredChecks:    []string{"lint and test", "web checks", "task scope", "in-repo branch", "s16 review"},
	BlockForcePush:    true,
	BlockDeletion:     true,
	SignedCommits:     true,
}

// protectionSource is what one source of rules enforces on the branch:
// the classic branch protection or one active repository ruleset.
type protectionSource struct {
	Name              string
	Bypass            []string // who may bypass it; a bypassable source enforces nothing
	PullRequest       bool
	RequiredApprovals int
	CodeOwnerReview   bool
	DismissStale      bool
	RequiredChecks    []string // checks bound to GitHub Actions (githubActionsAppID)
	UnboundChecks     []string // required by name only: any app or commit status can satisfy them
	BlockForcePush    bool
	BlockDeletion     bool
	SignedCommits     bool
}

// githubActionsAppID is the GitHub App ID of GitHub Actions. A required check
// bound to it can only be satisfied by a check run of a workflow, not by a
// commit status that any token with statuses:write could post.
const githubActionsAppID = 15368

// addCheck records a required check as bound or unbound to GitHub Actions.
func (s *protectionSource) addCheck(context string, appID *int64) {
	if appID != nil && *appID == githubActionsAppID {
		if !slices.Contains(s.RequiredChecks, context) {
			s.RequiredChecks = append(s.RequiredChecks, context)
		}
		return
	}
	if !slices.Contains(s.UnboundChecks, context) {
		s.UnboundChecks = append(s.UnboundChecks, context)
	}
}

// compare returns one line per requirement no source enforces without a
// bypass. GitHub applies every source, so each requirement may come from a
// different one.
func (p protectionPolicy) compare(sources []protectionSource) []string {
	var problems []string
	var enforcing []protectionSource
	for _, s := range sources {
		if len(s.Bypass) > 0 {
			problems = append(problems, fmt.Sprintf("%s can be bypassed by %s; its rules are not counted", s.Name, strings.Join(s.Bypass, ", ")))
			continue
		}
		enforcing = append(enforcing, s)
	}
	enforced := func(f func(protectionSource) bool) bool { return slices.ContainsFunc(enforcing, f) }
	if p.PullRequest && !enforced(func(s protectionSource) bool { return s.PullRequest }) {
		problems = append(problems, "pull request before merging not required")
	}
	if p.RequiredApprovals > 0 && !enforced(func(s protectionSource) bool { return s.RequiredApprovals >= p.RequiredApprovals }) {
		problems = append(problems, fmt.Sprintf("pull request reviews: at least %d approval(s) not required", p.RequiredApprovals))
	}
	if p.CodeOwnerReview && !enforced(func(s protectionSource) bool { return s.CodeOwnerReview }) {
		problems = append(problems, "pull request reviews: review from code owners (.github/CODEOWNERS) not required")
	}
	if p.DismissStale && !enforced(func(s protectionSource) bool { return s.DismissStale }) {
		problems = append(problems, "pull request reviews: stale approvals are not dismissed on new pushes")
	}
	for _, check := range p.RequiredChecks {
		switch {
		case enforced(func(s protectionSource) bool { return slices.Contains(s.RequiredChecks, check) }):
		case enforced(func(s protectionSource) bool { return slices.Contains(s.UnboundChecks, check) }):
			problems = append(problems, fmt.Sprintf("status checks: %q required, but not bound to GitHub Actions (app_id %d)", check, githubActionsAppID))
		default:
			problems = append(problems, fmt.Sprintf("status checks: %q not required", check))
		}
	}
	if p.BlockForcePush && !enforced(func(s protectionSource) bool { return s.BlockForcePush }) {
		problems = append(problems, "force pushes are allowed")
	}
	if p.BlockDeletion && !enforced(func(s protectionSource) bool { return s.BlockDeletion }) {
		problems = append(problems, "branch deletion is allowed")
	}
	if p.SignedCommits && !enforced(func(s protectionSource) bool { return s.SignedCommits }) {
		problems = append(problems, "signed commits not required")
	}
	return problems
}

// errAPINotFound is a 404 of the GitHub API: no classic protection.
var errAPINotFound = errors.New("not found")

// apiGet performs one GET of the GitHub REST API and returns the body.
type apiGet func(ctx context.Context, path string) ([]byte, error)

// ghAPI runs `gh api --method GET`; gh supplies authentication and resolves
// {owner}/{repo} from the current checkout.
func ghAPI(ctx context.Context, path string) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "gh", "api", "--method", "GET", "-H", "Accept: application/vnd.github+json", path) //nolint:gosec // fixed binary; the path is built from flags of the person running the check
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if strings.Contains(stderr.String(), "HTTP 404") {
			return nil, errAPINotFound
		}
		return nil, fmt.Errorf("gh api %s: %w: %s", path, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// readProtection collects the classic branch protection and the active
// rulesets that apply to the branch.
func readProtection(ctx context.Context, get apiGet, repo, branch string) ([]protectionSource, error) {
	var sources []protectionSource
	base := "repos/" + repo
	data, err := get(ctx, base+"/branches/"+branch+"/protection")
	switch {
	case errors.Is(err, errAPINotFound):
	case err != nil:
		return nil, err
	default:
		s, err := parseClassicProtection(data)
		if err != nil {
			return nil, fmt.Errorf("branch protection: %w", err)
		}
		sources = append(sources, s)
	}
	rules, found, err := readBranchRules(ctx, get, base+"/rules/branches/"+branch)
	if err != nil {
		return nil, err
	}
	if found {
		for _, id := range rulesetIDs(rules) {
			data, err := get(ctx, base+"/rulesets/"+strconv.FormatInt(id, 10))
			if err != nil {
				return nil, fmt.Errorf("ruleset %d: %w", id, err)
			}
			rs, err := parseRuleset(data)
			if err != nil {
				return nil, fmt.Errorf("ruleset %d: %w", id, err)
			}
			if rs.Enforcement != "active" {
				continue // "evaluate" only reports; "disabled" does nothing
			}
			sources = append(sources, rulesetSource(rs, rules))
		}
	}
	return sources, nil
}

type enabledFlag struct {
	Enabled bool `json:"enabled"`
}

// classicCheck is one required check of the classic branch protection.
type classicCheck struct {
	Context string `json:"context"`
	AppID   *int64 `json:"app_id"`
}

// classicProtection is GET /repos/{owner}/{repo}/branches/{branch}/protection.
type classicProtection struct {
	RequiredStatusChecks *struct {
		Contexts []string       `json:"contexts"`
		Checks   []classicCheck `json:"checks"`
	} `json:"required_status_checks"`
	EnforceAdmins              enabledFlag `json:"enforce_admins"`
	RequiredPullRequestReviews *struct {
		DismissStaleReviews          bool `json:"dismiss_stale_reviews"`
		RequireCodeOwnerReviews      bool `json:"require_code_owner_reviews"`
		RequiredApprovingReviewCount int  `json:"required_approving_review_count"`
		BypassPullRequestAllowances  *struct {
			Users []struct {
				Login string `json:"login"`
			} `json:"users"`
			Teams []struct {
				Slug string `json:"slug"`
			} `json:"teams"`
			Apps []struct {
				Slug string `json:"slug"`
			} `json:"apps"`
		} `json:"bypass_pull_request_allowances"`
	} `json:"required_pull_request_reviews"`
	RequiredSignatures enabledFlag  `json:"required_signatures"`
	AllowForcePushes   enabledFlag  `json:"allow_force_pushes"`
	AllowDeletions     *enabledFlag `json:"allow_deletions"`
}

func parseClassicProtection(data []byte) (protectionSource, error) {
	var c classicProtection
	if err := json.Unmarshal(data, &c); err != nil {
		return protectionSource{}, err
	}
	s := protectionSource{
		Name:           "classic branch protection",
		BlockForcePush: !c.AllowForcePushes.Enabled,
		// A missing allow_deletions object is not proof that deletion is blocked.
		BlockDeletion: c.AllowDeletions != nil && !c.AllowDeletions.Enabled,
		SignedCommits: c.RequiredSignatures.Enabled,
	}
	if !c.EnforceAdmins.Enabled {
		s.Bypass = append(s.Bypass, "repository administrators (enforce_admins off)")
	}
	if r := c.RequiredPullRequestReviews; r != nil {
		s.PullRequest = true
		s.RequiredApprovals = r.RequiredApprovingReviewCount
		s.CodeOwnerReview = r.RequireCodeOwnerReviews
		s.DismissStale = r.DismissStaleReviews
		if a := r.BypassPullRequestAllowances; a != nil {
			for _, u := range a.Users {
				s.Bypass = append(s.Bypass, "user "+u.Login)
			}
			for _, t := range a.Teams {
				s.Bypass = append(s.Bypass, "team "+t.Slug)
			}
			for _, app := range a.Apps {
				s.Bypass = append(s.Bypass, "app "+app.Slug)
			}
		}
	}
	if sc := c.RequiredStatusChecks; sc != nil {
		// checks carries the app binding; contexts is the legacy name list
		// GitHub derives from it, so a name only in contexts is unbound.
		for _, ch := range sc.Checks {
			s.addCheck(ch.Context, ch.AppID)
		}
		for _, name := range sc.Contexts {
			if !slices.ContainsFunc(sc.Checks, func(ch classicCheck) bool { return ch.Context == name }) {
				s.addCheck(name, nil)
			}
		}
	}
	return s, nil
}

// branchRule is one entry of GET /repos/{owner}/{repo}/rules/branches/{branch}.
type branchRule struct {
	Type       string          `json:"type"`
	RulesetID  int64           `json:"ruleset_id"`
	Parameters json.RawMessage `json:"parameters"`
}

// rulesPerPage is the page size of the branch rules listing (the API maximum).
const rulesPerPage = 100

// maxRulePages bounds the pagination; GitHub allows far fewer rules per branch.
const maxRulePages = 50

// readBranchRules reads every page of GET .../rules/branches/{branch}. found
// is false when the endpoint answers 404 (no rules).
func readBranchRules(ctx context.Context, get apiGet, path string) (rules []branchRule, found bool, err error) {
	for page := 1; page <= maxRulePages; page++ {
		data, err := get(ctx, fmt.Sprintf("%s?per_page=%d&page=%d", path, rulesPerPage, page))
		if errors.Is(err, errAPINotFound) && page == 1 {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		pageRules, err := parseBranchRules(data)
		if err != nil {
			return nil, false, fmt.Errorf("branch rules page %d: %w", page, err)
		}
		rules = append(rules, pageRules...)
		if len(pageRules) < rulesPerPage {
			return rules, true, nil
		}
	}
	return nil, false, fmt.Errorf("branch rules: more than %d pages", maxRulePages)
}

func parseBranchRules(data []byte) ([]branchRule, error) {
	var rules []branchRule
	if err := json.Unmarshal(data, &rules); err != nil {
		return nil, err
	}
	return rules, nil
}

func rulesetIDs(rules []branchRule) []int64 {
	var ids []int64
	for _, r := range rules {
		if !slices.Contains(ids, r.RulesetID) {
			ids = append(ids, r.RulesetID)
		}
	}
	return ids
}

// ruleset is GET /repos/{owner}/{repo}/rulesets/{id}.
type ruleset struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Enforcement  string `json:"enforcement"`
	BypassActors []struct {
		ActorID   *int64 `json:"actor_id"`
		ActorType string `json:"actor_type"`
	} `json:"bypass_actors"`
}

func parseRuleset(data []byte) (ruleset, error) {
	var rs ruleset
	if err := json.Unmarshal(data, &rs); err != nil {
		return ruleset{}, err
	}
	return rs, nil
}

// rulesetSource folds the rules of one ruleset into a source. A rule whose
// parameters do not parse counts as absent, so the comparison fails closed.
func rulesetSource(rs ruleset, rules []branchRule) protectionSource {
	s := protectionSource{Name: fmt.Sprintf("ruleset %q (%d)", rs.Name, rs.ID)}
	for _, a := range rs.BypassActors {
		actor := a.ActorType
		if a.ActorID != nil {
			actor += " " + strconv.FormatInt(*a.ActorID, 10)
		}
		s.Bypass = append(s.Bypass, actor)
	}
	for _, r := range rules {
		if r.RulesetID != rs.ID {
			continue
		}
		switch r.Type {
		case "pull_request":
			var p struct {
				RequiredApprovingReviewCount int  `json:"required_approving_review_count"`
				RequireCodeOwnerReview       bool `json:"require_code_owner_review"`
				DismissStaleReviewsOnPush    bool `json:"dismiss_stale_reviews_on_push"`
			}
			s.PullRequest = true
			if json.Unmarshal(r.Parameters, &p) == nil {
				s.RequiredApprovals = max(s.RequiredApprovals, p.RequiredApprovingReviewCount)
				s.CodeOwnerReview = s.CodeOwnerReview || p.RequireCodeOwnerReview
				s.DismissStale = s.DismissStale || p.DismissStaleReviewsOnPush
			}
		case "required_status_checks":
			var p struct {
				RequiredStatusChecks []struct {
					Context       string `json:"context"`
					IntegrationID *int64 `json:"integration_id"`
				} `json:"required_status_checks"`
			}
			if json.Unmarshal(r.Parameters, &p) == nil {
				for _, c := range p.RequiredStatusChecks {
					s.addCheck(c.Context, c.IntegrationID)
				}
			}
		case "non_fast_forward":
			s.BlockForcePush = true
		case "deletion":
			s.BlockDeletion = true
		case "required_signatures":
			s.SignedCommits = true
		}
	}
	return s
}
