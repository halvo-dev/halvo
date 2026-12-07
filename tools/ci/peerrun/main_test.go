package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TASK-0431 AC-03: ac-coverage reads the e2e-eggs results of the same head
// commit; run 47435134130 missed SPEC-0002 AC-41 and SPEC-0004 AC-43 (E,
// online) although e2e-eggs run 47435132730 had passed on that commit.

const (
	sha  = "fbe31fc5c0ffee00000000000000000000000000"
	repo = "halvo-dev/halvo"
)

var prContext = Context{Repo: repo, Workflow: "e2e-eggs.yml", SHA: sha, Event: "pull_request", Ref: "integration/m5", PR: 1}

// trusted is a run that matches prContext.
func trusted(id int64, status, conclusion string) Run {
	return Run{
		ID: id, HeadSHA: sha, HeadBranch: "integration/m5", Path: ".github/workflows/e2e-eggs.yml",
		Status: status, Conclusion: conclusion, Event: "pull_request",
		Repository: Repo{FullName: repo}, HeadRepository: Repo{FullName: repo},
		PullRequests: []PullRequest{{Number: 1}},
	}
}

// TASK-0431 review P1: a run with the same SHA from another context is
// never selected, even when it is the newest one.
func TestUntrustedRunsAreIgnored(t *testing.T) {
	for name, change := range map[string]func(*Run){
		"fork head":                  func(r *Run) { r.HeadRepository.FullName = "attacker/fork" },
		"other repository":           func(r *Run) { r.Repository.FullName = "attacker/halvo" },
		"pull_request_target":        func(r *Run) { r.Event = "pull_request_target" },
		"schedule":                   func(r *Run) { r.Event = "schedule" },
		"workflow_dispatch for a PR": func(r *Run) { r.Event = "workflow_dispatch" },
		"other workflow file":        func(r *Run) { r.Path = ".github/workflows/untrusted.yml" },
		"same name elsewhere":        func(r *Run) { r.Path = "other/.github/workflows/e2e-eggs.yml" },
		"other branch":               func(r *Run) { r.HeadBranch = "other-branch" },
		"other pull request":         func(r *Run) { r.PullRequests = []PullRequest{{Number: 2}} },
		"no pull request":            func(r *Run) { r.PullRequests = nil },
		"other commit":               func(r *Run) { r.HeadSHA = "0000000000000000000000000000000000000001" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := trusted(99, "completed", "success")
			change(&bad)
			if _, ok := Pick([]Run{bad}, prContext); ok {
				t.Fatal("an untrusted run alone was selected")
			}
			r, ok := Pick([]Run{trusted(5, "completed", "success"), bad}, prContext)
			if !ok || r.ID != 5 {
				t.Errorf("Pick = %d, %v; want the trusted run 5", r.ID, ok)
			}
		})
	}
}

func TestPushAndDispatchContexts(t *testing.T) {
	for _, event := range []string{"push", "workflow_dispatch"} {
		c := Context{Repo: repo, Workflow: "e2e-eggs.yml", SHA: sha, Event: event, Ref: "v1.0.0-rc.1"}
		r := trusted(7, "completed", "success")
		r.HeadBranch, r.PullRequests = "v1.0.0-rc.1", nil
		for _, runEvent := range []string{"push", "workflow_dispatch"} {
			r.Event = runEvent
			if _, ok := Pick([]Run{r}, c); !ok {
				t.Errorf("%s context: a %s run of the ref was not selected", event, runEvent)
			}
		}
		for _, runEvent := range []string{"pull_request", "pull_request_target", "schedule"} {
			r.Event = runEvent
			if _, ok := Pick([]Run{r}, c); ok {
				t.Errorf("%s context: a %s run was selected", event, runEvent)
			}
		}
		r.Event, r.HeadBranch = "workflow_dispatch", "main"
		if _, ok := Pick([]Run{r}, c); ok {
			t.Errorf("%s context: a run of another ref was selected", event)
		}
	}
}

func TestPickNewestDecides(t *testing.T) {
	r, ok := Pick([]Run{trusted(1, "completed", "success"), trusted(3, "completed", "failure"), trusted(2, "completed", "success")}, prContext)
	if !ok || r.ID != 3 {
		t.Errorf("Pick = %d, %v; want the newest run 3, also when it failed", r.ID, ok)
	}
	if _, ok := Pick(nil, prContext); ok {
		t.Error("Pick of no runs")
	}
}

// fakeClock advances only when the code under test waits.
type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	waits []time.Duration
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Wait(_ context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waits = append(c.waits, d)
	c.now = c.now.Add(d)
	return nil
}

// server answers the run listing with the next page of pages (the last one
// repeats) and records the requests.
func server(t *testing.T, status int, pages ...[]Run) (*httptest.Server, *[]*http.Request) {
	t.Helper()
	var mu sync.Mutex
	var seen []*http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n := len(seen)
		seen = append(seen, r)
		mu.Unlock()
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		page := pages[min(n, len(pages)-1)]
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(page), "workflow_runs": page})
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func run(t *testing.T, srv *httptest.Server, clock Clock, args ...string) (int, string, string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "output")
	env := map[string]string{
		"GITHUB_REPOSITORY": repo,
		"GITHUB_API_URL":    srv.URL,
		"GITHUB_TOKEN":      "token-value",
		"GITHUB_OUTPUT":     out,
	}
	var stdout, stderr bytes.Buffer
	base := []string{"-workflow", "e2e-eggs.yml", "-sha", sha, "-event", "pull_request", "-ref", "integration/m5", "-pr", "1", "-wait", "10m", "-interval", "30s"}
	code := cli(t.Context(), append(base, args...), func(k string) string { return env[k] }, clock, &stdout, &stderr)
	data, _ := os.ReadFile(out) //nolint:gosec // the test's own output file
	return code, string(data), stdout.String() + stderr.String()
}

func TestFinishedRun(t *testing.T) {
	srv, seen := server(t, http.StatusOK, []Run{
		trusted(47435132730, "completed", "success"),
		trusted(47435132000, "completed", "failure"),
	})
	clock := &fakeClock{}
	code, output, log := run(t, srv, clock)
	if code != 0 || output != "run_id=47435132730\n" {
		t.Fatalf("exit %d, output %q\n%s", code, output, log)
	}
	if len(clock.waits) != 0 {
		t.Errorf("waited %v for a finished run", clock.waits)
	}
	r := (*seen)[0]
	if r.URL.Path != "/repos/halvo-dev/halvo/actions/workflows/e2e-eggs.yml/runs" || r.URL.Query().Get("head_sha") != sha {
		t.Errorf("request %s", r.URL)
	}
	if r.Header.Get("Authorization") != "Bearer token-value" {
		t.Errorf("authorization %q", r.Header.Get("Authorization"))
	}
	if strings.Contains(log, "token-value") {
		t.Error("the token reached the log")
	}
}

func TestWaitsForTheRunningRun(t *testing.T) {
	running := []Run{trusted(7, "in_progress", ""), trusted(5, "completed", "success")}
	done := []Run{trusted(7, "completed", "success"), trusted(5, "completed", "success")}
	srv, seen := server(t, http.StatusOK, running, running, done)
	clock := &fakeClock{}
	code, output, log := run(t, srv, clock)
	if code != 0 || output != "run_id=7\n" {
		t.Fatalf("exit %d, output %q\n%s", code, output, log)
	}
	if len(*seen) != 3 || len(clock.waits) != 2 || clock.waits[0] != 30*time.Second {
		t.Errorf("%d requests, waits %v", len(*seen), clock.waits)
	}
}

// TASK-0431 review P1: only success counts, and a newest run that did not
// succeed is never replaced by an older green one (fail closed).
func TestNewestRunMustSucceed(t *testing.T) {
	for _, conclusion := range []string{"failure", "timed_out", "neutral", "cancelled", "skipped", "action_required", "startup_failure", "stale"} {
		t.Run(conclusion, func(t *testing.T) {
			srv, _ := server(t, http.StatusOK, []Run{trusted(7, "completed", conclusion), trusted(5, "completed", "success")})
			code, output, log := run(t, srv, &fakeClock{})
			if code != 0 || output != "run_id=\n" || !strings.Contains(log, "no older run stands in") {
				t.Fatalf("exit %d, output %q\n%s", code, output, log)
			}
		})
	}
	// While the newest runs, the older green one does not count either.
	srv, _ := server(t, http.StatusOK, []Run{trusted(7, "in_progress", ""), trusted(5, "completed", "success")},
		[]Run{trusted(7, "completed", "failure"), trusted(5, "completed", "success")})
	if code, output, log := run(t, srv, &fakeClock{}); code != 0 || output != "run_id=\n" {
		t.Fatalf("exit %d, output %q\n%s", code, output, log)
	}
}

// The reviewer's counter-test over HTTP: only untrusted runs, newest first.
func TestUntrustedRunsOverHTTP(t *testing.T) {
	fork := trusted(99, "completed", "success")
	fork.HeadRepository.FullName = "attacker/fork"
	target := trusted(98, "completed", "success")
	target.Event = "pull_request_target"
	file := trusted(97, "completed", "success")
	file.Path = ".github/workflows/untrusted.yml"
	branch := trusted(96, "completed", "success")
	branch.HeadBranch = "other-branch"
	srv, _ := server(t, http.StatusOK, []Run{fork, target, file, branch})
	code, output, log := run(t, srv, &fakeClock{})
	if code != 0 || output != "run_id=\n" || !strings.Contains(log, "no trusted") {
		t.Fatalf("exit %d, output %q\n%s", code, output, log)
	}
}

func TestGivesUpAtTheDeadline(t *testing.T) {
	srv, seen := server(t, http.StatusOK, []Run{trusted(7, "queued", "")})
	clock := &fakeClock{}
	code, output, log := run(t, srv, clock, "-wait", "95s")
	if code != 0 || output != "run_id=\n" || !strings.Contains(log, "did not finish within 1m35s") {
		t.Fatalf("exit %d, output %q\n%s", code, output, log)
	}
	// 30 s, 30 s, 30 s, then the remaining 5 s; one last look at 95 s.
	want := []time.Duration{30 * time.Second, 30 * time.Second, 30 * time.Second, 5 * time.Second}
	if len(clock.waits) != len(want) || clock.waits[3] != want[3] || len(*seen) != 5 {
		t.Errorf("waits %v, %d requests", clock.waits, len(*seen))
	}
}

func TestNoRunOfTheCommit(t *testing.T) {
	srv, _ := server(t, http.StatusOK, nil)
	code, output, log := run(t, srv, &fakeClock{})
	if code != 0 || output != "run_id=\n" || !strings.Contains(log, "no trusted") {
		t.Fatalf("exit %d, output %q\n%s", code, output, log)
	}
}

func TestAPIFailure(t *testing.T) {
	srv, _ := server(t, http.StatusForbidden)
	code, output, log := run(t, srv, &fakeClock{})
	if code != 1 || output != "run_id=\n" || !strings.Contains(log, "HTTP 403") {
		t.Fatalf("exit %d, output %q\n%s", code, output, log)
	}
}

func TestArguments(t *testing.T) {
	srv, seen := server(t, http.StatusOK, nil)
	for _, args := range [][]string{
		{"-sha", "HEAD"},
		{"-sha", sha[:12]},
		{"-workflow", "../ci.yml"},
		{"-workflow", "e2e-eggs"},
		{"-interval", "0s"},
		{"-event", "pull_request_target"},
		{"-event", "schedule"},
		{"-ref", ""},
		{"-ref", "a b"},
		{"-pr", "0"},
		{"-event", "push", "-ref", "main"}, // -pr 1 outside a pull request
		{"extra"},
	} {
		if code, _, _ := run(t, srv, &fakeClock{}, args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
	if len(*seen) != 0 {
		t.Errorf("%d requests for invalid arguments", len(*seen))
	}
}

// pagedServer serves pages[n] at ?page=n (no page parameter is page 0) and
// links each page to the next one, or to next(n) when it is set.
func pagedServer(t *testing.T, pages [][]Run, next func(srv *httptest.Server, n int) string) (*httptest.Server, *[]*http.Request) {
	t.Helper()
	var mu sync.Mutex
	var seen []*http.Request
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r)
		mu.Unlock()
		n := 0
		if p := r.URL.Query().Get("page"); p != "" {
			_, _ = fmt.Sscan(p, &n)
		}
		link := ""
		switch {
		case next != nil:
			link = next(srv, n)
		case n+1 < len(pages):
			q := r.URL.Query()
			q.Set("page", fmt.Sprint(n+1))
			link = srv.URL + r.URL.Path + "?" + q.Encode()
		}
		if link != "" {
			w.Header().Set("Link", `<`+link+`>; rel="next", <`+srv.URL+`/last>; rel="last"`)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 999, "workflow_runs": pages[min(n, len(pages)-1)]})
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func forks(from int64, n int) []Run {
	out := make([]Run, 0, n)
	for i := range n {
		r := trusted(from+int64(i), "completed", "success")
		r.HeadRepository.FullName = "attacker/fork"
		out = append(out, r)
	}
	return out
}

// TASK-0431 review P2: 100 newer untrusted runs on page 1 do not hide the
// trusted run on page 2; the API filters by commit, branch and event.
func TestTrustedRunOnTheSecondPage(t *testing.T) {
	srv, seen := pagedServer(t, [][]Run{forks(1000, 100), {trusted(42, "completed", "success")}}, nil)
	code, output, log := run(t, srv, &fakeClock{})
	if code != 0 || output != "run_id=42\n" {
		t.Fatalf("exit %d, output %q\n%s", code, output, log)
	}
	if len(*seen) != 2 {
		t.Fatalf("%d requests, want 2", len(*seen))
	}
	q := (*seen)[0].URL.Query()
	if q.Get("head_sha") != sha || q.Get("branch") != "integration/m5" || q.Get("event") != "pull_request" || q.Get("per_page") != "100" {
		t.Errorf("filters %v", q)
	}
	if (*seen)[1].Header.Get("Authorization") != "Bearer token-value" {
		t.Error("page 2 without the token")
	}
}

// The highest trusted run ID decides across pages, fail closed.
func TestNewestAcrossPages(t *testing.T) {
	srv, _ := pagedServer(t, [][]Run{append(forks(1000, 99), trusted(5, "completed", "success")), {trusted(200, "completed", "failure")}}, nil)
	if code, output, log := run(t, srv, &fakeClock{}); code != 0 || output != "run_id=\n" {
		t.Fatalf("exit %d, output %q\n%s", code, output, log)
	}
}

// A next link to another host is never followed: the token stays home.
func TestForeignNextLink(t *testing.T) {
	var foreign int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		foreign++
		_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []Run{trusted(42, "completed", "success")}})
	}))
	t.Cleanup(other.Close)
	srv, _ := pagedServer(t, [][]Run{forks(1000, 100)}, func(_ *httptest.Server, n int) string {
		if n == 0 {
			return other.URL + "/repos/halvo-dev/halvo/actions/workflows/e2e-eggs.yml/runs?page=1"
		}
		return ""
	})
	code, output, log := run(t, srv, &fakeClock{})
	if code != 1 || output != "run_id=\n" || !strings.Contains(log, "is not on") || foreign != 0 {
		t.Fatalf("exit %d, output %q, %d foreign requests\n%s", code, output, foreign, log)
	}
}

// A listing longer than the page limit decides nothing.
func TestPageLimit(t *testing.T) {
	pages := make([][]Run, maxPages+1)
	for i := range pages {
		pages[i] = forks(int64(1000+100*i), 100)
	}
	pages[maxPages] = []Run{trusted(42, "completed", "success")}
	srv, seen := pagedServer(t, pages, nil)
	code, output, log := run(t, srv, &fakeClock{})
	if code != 1 || output != "run_id=\n" || !strings.Contains(log, "more than 10 pages") || len(*seen) != maxPages {
		t.Fatalf("exit %d, output %q, %d requests\n%s", code, output, len(*seen), log)
	}
}
