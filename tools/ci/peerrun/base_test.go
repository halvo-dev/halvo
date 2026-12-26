package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// ciRun is a ci.yml run of pull request 1 started for the base branch into,
// while the pull request now targets base.
func ciRun(id int64, into, base, status, conclusion string) Run {
	r := trusted(id, status, conclusion)
	r.Path = ".github/workflows/ci.yml"
	r.DisplayTitle = "#1 into " + into + ": fix: a title into main: x"
	r.PullRequests[0].Base.Ref = base
	return r
}

// Task: TASK-0627 AC-10
//
// The steps of a pull request whose base branch changes. Each row is one run
// of the check `task scope`; runs are the ci.yml runs that exist then.
func TestChangedBaseNeedsAFreshRun(t *testing.T) {
	const a, b = "main", "integration/m6"
	oldA := ciRun(10, a, b, "completed", "success")
	for _, tc := range []struct {
		name string
		into string
		runs []Run
		ok   bool
	}{
		{"opened for A", a, []Run{ciRun(10, a, a, "in_progress", "")}, true},
		{"base changed to B, green on A", b, []Run{oldA}, false},
		{"text edited afterwards", b, []Run{oldA}, false},
		{"reopened: a run for B exists", b, []Run{oldA, ciRun(11, b, b, "queued", "")}, true},
		{"text edited while B is red", b, []Run{oldA, ciRun(11, b, b, "completed", "failure")}, true},
		{"changed back to A after a red run for B", a, []Run{ciRun(10, a, a, "completed", "success"), ciRun(11, b, a, "completed", "failure")}, false},
		{"changed back to A before any run for B", a, []Run{ciRun(10, a, a, "completed", "success")}, true},
		// "Re-run jobs" repeats the old event with the old base branch.
		{"outdated check started again", a, []Run{oldA}, false},
		{"no run of this commit", a, nil, false},
		{"title of a run before this rule", a, []Run{func() Run { r := ciRun(10, a, a, "completed", "success"); r.DisplayTitle = "fix: x"; return r }()}, false},
		{"title names another pull request", a, []Run{func() Run {
			r := ciRun(10, a, a, "completed", "success")
			r.DisplayTitle = "#11 into main: x"
			return r
		}()}, false},
		{"base branch with the same start", "main", []Run{ciRun(10, "main-2", "main", "completed", "success")}, false},
		{"run of a fork", a, []Run{func() Run {
			r := ciRun(10, a, a, "completed", "success")
			r.HeadRepository.FullName = "attacker/fork"
			return r
		}()}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := server(t, http.StatusOK, tc.runs)
			clock := &fakeClock{}
			code, output, log := run(t, srv, clock, "-workflow", "ci.yml", "-into", tc.into, "-wait", "1m", "-interval", "15s")
			if output != "" {
				t.Errorf("wrote the output %q", output)
			}
			if tc.ok {
				if code != 0 || len(clock.waits) != 0 {
					t.Fatalf("exit %d after waits %v\n%s", code, clock.waits, log)
				}
				return
			}
			if code != 1 || len(clock.waits) != 4 || !strings.Contains(log, "Close and reopen the pull request, or push a commit") {
				t.Fatalf("exit %d after waits %v\n%s", code, clock.waits, log)
			}
		})
	}
}

// ci.yml and this check start together: its run can appear a moment later.
func TestBaseCheckWaitsForTheNewRun(t *testing.T) {
	old := []Run{ciRun(10, "main", "next", "completed", "success")}
	srv, seen := server(t, http.StatusOK, old, old, append([]Run{ciRun(11, "next", "next", "queued", "")}, old...))
	clock := &fakeClock{}
	if code, _, log := run(t, srv, clock, "-workflow", "ci.yml", "-into", "next", "-interval", "10s"); code != 0 || len(*seen) != 3 || clock.waits[1] != 10*time.Second {
		t.Fatalf("exit %d after %d requests, waits %v\n%s", code, len(*seen), clock.waits, log)
	}
}

// Without an answer from the API nothing is known, so the check fails.
func TestBaseCheckFailsWithoutTheAPI(t *testing.T) {
	srv, _ := server(t, http.StatusForbidden)
	if code, _, log := run(t, srv, &fakeClock{}, "-workflow", "ci.yml", "-into", "main", "-wait", "30s"); code != 1 || !strings.Contains(log, "HTTP 403") {
		t.Fatalf("exit %d\n%s", code, log)
	}
}

func TestBaseCheckArguments(t *testing.T) {
	srv, seen := server(t, http.StatusOK, nil)
	for _, args := range [][]string{
		{"-into", ""},
		{"-into", "a b"},
		{"-into", "main", "-event", "push", "-pr", "0"},
	} {
		if code, _, _ := run(t, srv, &fakeClock{}, args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
	if len(*seen) != 0 {
		t.Errorf("%d requests for invalid arguments", len(*seen))
	}
}
