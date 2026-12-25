// peerrun finds the run of another workflow for the same head commit and
// waits until it has finished, so the ac-coverage job can read its AC
// results (SPEC-0015 D22, D24, D35; TASK-0431). `E, online` ACs pass only
// in e2e-eggs.yml, a workflow of its own; the PR to main, a release
// candidate and a manual evidence run need its results for the same tree.
//
// Only a trusted run counts: one of this repository's workflow file, from
// a branch of this repository (never a fork), started by an allowed event
// for the same context (the same pull request and branch, or the same ref
// for push and workflow_dispatch). The newest trusted run decides, fail
// closed: it must have finished with success; a failed newest run is never
// replaced by an older green one.
//
// It writes run_id=<id> to $GITHUB_OUTPUT, or run_id= when there is no
// successful run to read: no trusted run for the commit, the newest one did
// not succeed, or it did not finish within -wait. accheck then reports the
// gap; a D24 e2e-eggs evidence file of the same tree still counts.
//
// With -into it answers another question (TASK-0627): was the newest ci.yml
// run of this pull request and head commit planned for this base branch? An
// edited pull request starts no ci.yml run, so after a changed base branch
// the old results still sit on the head commit. The required check
// `task scope` then fails until a run for the new base exists. The base of a
// run is the start of its title, "#<number> into <base>: " (run-name of
// ci.yml); the title of the pull request comes after it and cannot fake it.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// Repo is the repository part of a workflow run.
type Repo struct {
	FullName string `json:"full_name"`
}

// PullRequest is a pull request a workflow run belongs to.
type PullRequest struct {
	Number int  `json:"number"`
	Base   Base `json:"base"`
}

// Base is the pull request's base branch now, not when the run started.
type Base struct {
	Ref string `json:"ref"`
}

// Run is the part of a workflow run the selection needs.
type Run struct {
	ID             int64         `json:"id"`
	HeadSHA        string        `json:"head_sha"`
	HeadBranch     string        `json:"head_branch"`
	DisplayTitle   string        `json:"display_title"`
	Path           string        `json:"path"`
	Status         string        `json:"status"`
	Conclusion     string        `json:"conclusion"`
	Event          string        `json:"event"`
	HTMLURL        string        `json:"html_url"`
	Repository     Repo          `json:"repository"`
	HeadRepository Repo          `json:"head_repository"`
	PullRequests   []PullRequest `json:"pull_requests"`
}

// Context is the run of this workflow the other run must match.
type Context struct {
	Repo     string // owner/name; the run and its head must be in it
	Workflow string // file name below .github/workflows
	SHA      string // head commit
	Event    string // this run's event: pull_request, push or workflow_dispatch
	Ref      string // the PR's head branch, or the pushed or dispatched ref name
	PR       int    // the pull request number (pull_request only)
}

// Trusted reports whether r is a run of the same workflow, repository and
// context; it never trusts a fork, pull_request_target or another file.
func (c Context) Trusted(r Run) bool {
	if r.HeadSHA != c.SHA || r.Path != ".github/workflows/"+c.Workflow ||
		r.Repository.FullName != c.Repo || r.HeadRepository.FullName != c.Repo || r.HeadBranch != c.Ref {
		return false
	}
	switch c.Event {
	case "pull_request":
		if r.Event != "pull_request" {
			return false
		}
		for _, pr := range r.PullRequests {
			if pr.Number == c.PR {
				return true
			}
		}
		return false
	case "push", "workflow_dispatch":
		return r.Event == "push" || r.Event == "workflow_dispatch"
	}
	return false
}

// Pick returns the newest trusted run of the context. It decides alone:
// whatever its state, no older run stands in for it.
func Pick(runs []Run, c Context) (Run, bool) {
	var best Run
	found := false
	for _, r := range runs {
		if !c.Trusted(r) {
			continue
		}
		if !found || r.ID > best.ID {
			best, found = r, true
		}
	}
	return best, found
}

// Clock is the time source of the wait; tests replace it.
type Clock interface {
	Now() time.Time
	Wait(ctx context.Context, d time.Duration) error
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// Wait polls an external API between requests; it is not a test sleep.
func (realClock) Wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("wait: %w", ctx.Err())
	case <-t.C:
		return nil
	}
}

// Finder lists the runs of one workflow for one commit.
type Finder struct {
	API      string // e.g. https://api.github.com
	Repo     string // owner/name
	Workflow string // file name, e.g. e2e-eggs.yml
	Token    string
	Client   *http.Client
}

var (
	repoRe     = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	workflowRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+\.ya?ml$`)
	shaRe      = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// maxPages bounds the listing; a listing that is longer decides nothing.
const maxPages = 10

// Runs returns every run of the workflow for the context's commit and
// branch (and event for a pull request), filtered by the API and read page
// by page. It follows only rel="next" links on the API's own origin, so the
// token never goes to another host, and fails when more than maxPages pages
// would be needed: the newest trusted run may be on a page it did not read.
func (f Finder) Runs(ctx context.Context, c Context) ([]Run, error) {
	base, err := url.Parse(strings.TrimRight(f.API, "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("list runs: API URL %q", f.API)
	}
	q := url.Values{"head_sha": {c.SHA}, "branch": {c.Ref}, "per_page": {"100"}}
	if c.Event == "pull_request" {
		q.Set("event", "pull_request")
	}
	next := fmt.Sprintf("%s/repos/%s/actions/workflows/%s/runs?%s", base.String(), f.Repo, url.PathEscape(f.Workflow), q.Encode())
	var runs []Run
	for page := 0; next != ""; page++ {
		if page == maxPages {
			return nil, fmt.Errorf("list runs: more than %d pages; nothing decided", maxPages)
		}
		var got []Run
		got, next, err = f.page(ctx, next)
		if err != nil {
			return nil, err
		}
		runs = append(runs, got...)
		if next == "" {
			break
		}
		u, err := url.Parse(next)
		if err != nil || u.Scheme != base.Scheme || u.Host != base.Host {
			return nil, fmt.Errorf("list runs: next page %q is not on %s", next, base.Host)
		}
	}
	return runs, nil
}

var linkRe = regexp.MustCompile(`<([^>]*)>\s*;\s*rel="?next"?`)

// page reads one page of runs and its rel="next" link.
func (f Finder) page(ctx context.Context, u string) ([]Run, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", fmt.Errorf("list runs: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if f.Token != "" {
		req.Header.Set("Authorization", "Bearer "+f.Token)
	}
	resp, err := f.Client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("list runs: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, "", fmt.Errorf("list runs: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("list runs: HTTP %d", resp.StatusCode)
	}
	var page struct {
		Runs []Run `json:"workflow_runs"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return nil, "", fmt.Errorf("list runs: %w", err)
	}
	next := ""
	for _, part := range strings.Split(resp.Header.Get("Link"), ",") {
		if m := linkRe.FindStringSubmatch(part); m != nil {
			next = m[1]
		}
	}
	return page.Runs, next, nil
}

// Await returns the newest trusted run of the context once it has finished
// with success, waiting for it while it runs, up to wait. ok is false when
// there is nothing to read: no trusted run, a newest run that did not
// succeed, or one still running at the deadline.
func Await(ctx context.Context, f Finder, c Context, wait, interval time.Duration, clock Clock, log io.Writer) (Run, bool, error) {
	deadline := clock.Now().Add(wait)
	for {
		runs, err := f.Runs(ctx, c)
		if err != nil {
			return Run{}, false, err
		}
		r, found := Pick(runs, c)
		if !found {
			_, _ = fmt.Fprintf(log, "no trusted %s run of %s (%s %s)\n", f.Workflow, c.SHA, c.Event, c.Ref)
			return Run{}, false, nil
		}
		if r.Status == "completed" {
			if r.Conclusion != "success" {
				_, _ = fmt.Fprintf(log, "the newest %s run %d ended %q; no older run stands in: %s\n", f.Workflow, r.ID, r.Conclusion, r.HTMLURL)
				return Run{}, false, nil
			}
			_, _ = fmt.Fprintf(log, "%s run %d (%s, success): %s\n", f.Workflow, r.ID, r.Event, r.HTMLURL)
			return r, true, nil
		}
		now := clock.Now()
		if !now.Before(deadline) {
			_, _ = fmt.Fprintf(log, "%s run %d did not finish within %s (%s)\n", f.Workflow, r.ID, wait, r.Status)
			return Run{}, false, nil
		}
		_, _ = fmt.Fprintf(log, "waiting for %s run %d (%s)\n", f.Workflow, r.ID, r.Status)
		if err := clock.Wait(ctx, min(interval, deadline.Sub(now))); err != nil {
			return Run{}, false, err
		}
	}
}

// ranInto reports whether r was started for the base branch into, and
// whether the pull request still has that base. The second part refuses an
// outdated run of the check that someone starts again.
func (c Context) ranInto(r Run, into string) bool {
	if !strings.HasPrefix(r.DisplayTitle, fmt.Sprintf("#%d into %s: ", c.PR, into)) {
		return false
	}
	for _, pr := range r.PullRequests {
		if pr.Number == c.PR {
			return pr.Base.Ref == into
		}
	}
	return false
}

// AwaitBase waits until the newest trusted run was started for the base
// branch into. This check and ci.yml start on the same event, so the run can
// appear a little later. Whether that run passes is for its own checks.
func AwaitBase(ctx context.Context, f Finder, c Context, into string, wait, interval time.Duration, clock Clock, log io.Writer) error {
	deadline := clock.Now().Add(wait)
	for {
		runs, err := f.Runs(ctx, c)
		r, found := Pick(runs, c)
		switch {
		case err != nil:
		case !found:
			err = fmt.Errorf("no %s run of commit %s for this pull request", c.Workflow, c.SHA)
		case !c.ranInto(r, into):
			err = fmt.Errorf("the newest %s run %d of commit %s, titled %q, was not started for the base branch %q", c.Workflow, r.ID, c.SHA, r.DisplayTitle, into)
		default:
			_, _ = fmt.Fprintf(log, "%s run %d was started for the base branch %q: %s\n", c.Workflow, r.ID, into, r.HTMLURL)
			return nil
		}
		now := clock.Now()
		if !now.Before(deadline) {
			return err
		}
		if err := clock.Wait(ctx, min(interval, deadline.Sub(now))); err != nil {
			return err
		}
	}
}

func main() {
	os.Exit(cli(context.Background(), os.Args[1:], os.Getenv, realClock{}, os.Stdout, os.Stderr))
}

func cli(ctx context.Context, args []string, getenv func(string) string, clock Clock, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("peerrun", flag.ContinueOnError)
	fs.SetOutput(stderr)
	workflow := fs.String("workflow", "", "workflow file of the other run, e.g. e2e-eggs.yml")
	sha := fs.String("sha", "", "head commit (40 hex digits)")
	event := fs.String("event", "", "this run's event: pull_request, push or workflow_dispatch")
	ref := fs.String("ref", "", "the pull request's head branch, or the pushed or dispatched ref name")
	pr := fs.Int("pr", 0, "the pull request number (pull_request only)")
	wait := fs.Duration("wait", 40*time.Minute, "how long to wait for a running run")
	into := fs.String("into", "", "pull_request only: fail unless the newest run was started for this base branch")
	interval := fs.Duration("interval", 30*time.Second, "time between two queries")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	repo := getenv("GITHUB_REPOSITORY")
	api := getenv("GITHUB_API_URL")
	if api == "" {
		api = "https://api.github.com"
	}
	switch {
	case fs.NArg() > 0:
		_, _ = fmt.Fprintf(stderr, "peerrun: unexpected argument %q\n", fs.Arg(0))
		return 2
	case !workflowRe.MatchString(*workflow):
		_, _ = fmt.Fprintf(stderr, "peerrun: -workflow %q is not a workflow file name\n", *workflow)
		return 2
	case !shaRe.MatchString(*sha):
		_, _ = fmt.Fprintf(stderr, "peerrun: -sha %q is not a commit\n", *sha)
		return 2
	case !repoRe.MatchString(repo):
		_, _ = fmt.Fprintf(stderr, "peerrun: GITHUB_REPOSITORY %q is not owner/name\n", repo)
		return 2
	case *event != "pull_request" && *event != "push" && *event != "workflow_dispatch":
		_, _ = fmt.Fprintf(stderr, "peerrun: -event %q is not pull_request, push or workflow_dispatch\n", *event)
		return 2
	case *ref == "" || len(*ref) > 255 || strings.ContainsAny(*ref, " \t\n"):
		_, _ = fmt.Fprintf(stderr, "peerrun: -ref %q is not a ref name\n", *ref)
		return 2
	case (*event == "pull_request") != (*pr > 0):
		_, _ = fmt.Fprintln(stderr, "peerrun: -pr is required for pull_request and only there")
		return 2
	case *into != "" && *event != "pull_request" || len(*into) > 255 || strings.ContainsAny(*into, " \t\n"):
		_, _ = fmt.Fprintf(stderr, "peerrun: -into %q is not the base branch of a pull request\n", *into)
		return 2
	case *wait < 0 || *interval <= 0:
		_, _ = fmt.Fprintln(stderr, "peerrun: -wait must not be negative and -interval must be positive")
		return 2
	}
	f := Finder{API: api, Repo: repo, Workflow: *workflow, Token: getenv("GITHUB_TOKEN"), Client: &http.Client{Timeout: time.Minute}}
	c := Context{Repo: repo, Workflow: *workflow, SHA: *sha, Event: *event, Ref: *ref, PR: *pr}
	if intoSet(fs) {
		if *into == "" {
			_, _ = fmt.Fprintln(stderr, "peerrun: -into names no base branch")
			return 2
		}
		if err := AwaitBase(ctx, f, c, *into, *wait, *interval, clock, stdout); err != nil {
			_, _ = fmt.Fprintf(stderr, "peerrun: %v\n", err)
			_, _ = fmt.Fprintf(stdout, "::error title=No CI run for this base branch::%s has no results for the base branch %q yet. Close and reopen the pull request, or push a commit, to start CI.\n", c.Workflow, *into)
			return 1
		}
		return 0
	}
	r, ok, err := Await(ctx, f, c, *wait, *interval, clock, stdout)
	id := ""
	if ok {
		id = fmt.Sprint(r.ID)
	}
	if out := getenv("GITHUB_OUTPUT"); out != "" {
		if werr := appendOutput(out, "run_id="+id+"\n"); werr != nil {
			_, _ = fmt.Fprintf(stderr, "peerrun: %v\n", werr)
			return 1
		}
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "peerrun: %v\n", err)
		return 1
	}
	return 0
}

// intoSet: an empty -into is a missing value, not another mode.
func intoSet(fs *flag.FlagSet) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == "into" })
	return set
}

func appendOutput(path, line string) error {
	fh, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600) //nolint:gosec // the runner's GITHUB_OUTPUT file
	if err != nil {
		return fmt.Errorf("output: %w", err)
	}
	if _, err := fh.WriteString(line); err != nil {
		_ = fh.Close()
		return fmt.Errorf("output: %w", err)
	}
	if err := fh.Close(); err != nil {
		return fmt.Errorf("output: %w", err)
	}
	return nil
}
