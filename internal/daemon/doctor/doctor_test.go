package doctor

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/resources"
)

func healthy() Facts {
	yes := true
	return Facts{QuotaMode: "project_quota", Probed: true, MemoryBytes: 4 << 30, DockerReachable: true, DockerRootSeparate: &yes,
		Userland: resources.UserlandDisabled, THP: resources.THPMadvise, Controllers: []string{"cpuset", "cpu", "io", "memory", "pids"}, ControllersKnown: true, Burst: true}
}

func status(checks []Check, id string) string {
	for _, c := range checks {
		if c.ID == id {
			return c.Status
		}
	}
	return ""
}

// AC-22: every cell of the § 13 table on fixture facts, the exit codes and
// the proto mapping.
// AC: SPEC-0004 AC-22
func TestChecksTable(t *testing.T) {
	if c := Checks(healthy()); ExitCode(c) != 0 || len(c) != 7 {
		t.Fatal(c)
	}
	no := false
	cases := []struct {
		id, want string
		mutate   func(*Facts)
	}{
		{"disk_quota", Warning, func(f *Facts) { f.QuotaMode = "project_quota_without_userns" }},
		{"disk_quota", Warning, func(f *Facts) { f.QuotaMode = "measured" }},
		{"disk_quota", Failed, func(f *Facts) { f.ProbeConflict = true }},
		{"disk_quota", Failed, func(f *Facts) { f.ProbeFailed = true }},
		{"memory", Failed, func(f *Facts) { f.MemoryBytes = 2047 << 20 }},
		{"memory", OK, func(f *Facts) { f.MemoryBytes = 2048 << 20 }},
		{"docker_data_root", Warning, func(f *Facts) { f.DockerRootSeparate = &no }},
		{"docker_data_root", Failed, func(f *Facts) { f.DockerReachable = false }},
		{"userland_proxy", Warning, func(f *Facts) { f.Userland = resources.UserlandEnabled }},
		{"userland_proxy", Warning, func(f *Facts) { f.Userland = resources.UserlandUnknown }},
		{"transparent_huge_pages", Warning, func(f *Facts) { f.THP = resources.THPAlways }},
		{"transparent_huge_pages", Warning, func(f *Facts) { f.THP = resources.THPNever }},
		{"transparent_huge_pages", Warning, func(f *Facts) { f.THP = resources.THPUnknown }},
		{"cgroup", Warning, func(f *Facts) { f.Burst = false }},
		{"cgroup", Failed, func(f *Facts) { f.Controllers = []string{"cpu", "memory"} }},
		{"cgroup", Failed, func(f *Facts) { f.ControllersKnown = false }},
		{"legacy_volumes", Warning, func(f *Facts) { f.Migrations = map[string]Migration{"srv_a": {Phase: "copying"}} }},
		{"legacy_volumes", Warning, func(f *Facts) { f.Migrations = map[string]Migration{"srv_a": {Phase: "awaiting_start"}} }},
		{"legacy_volumes", OK, func(f *Facts) { f.Migrations = map[string]Migration{"srv_a": {Phase: "done"}} }},
		{"legacy_volumes", Failed, func(f *Facts) {
			f.Migrations = map[string]Migration{"srv_a": {Phase: "failed", ErrorCode: "disk_usage_above_limit"}, "srv_b": {Phase: "copying"}}
		}},
	}
	for _, c := range cases {
		f := healthy()
		c.mutate(&f)
		checks := Checks(f)
		if got := status(checks, c.id); got != c.want {
			t.Errorf("%s: %s, want %s", c.id, got, c.want)
		}
		want := map[string]int{OK: 0, Warning: 1, Failed: 2}[c.want]
		if ExitCode(checks) != want {
			t.Errorf("%s %s: exit %d", c.id, c.want, ExitCode(checks))
		}
	}
	p := Proto(Checks(healthy()))
	seen := map[daemonv1.NodeCheckId]bool{}
	for _, c := range p {
		if c.GetId() == daemonv1.NodeCheckId_NODE_CHECK_ID_UNSPECIFIED || c.GetStatus() != daemonv1.CheckStatus_CHECK_STATUS_OK || seen[c.GetId()] {
			t.Fatal("proto mapping", c)
		}
		seen[c.GetId()] = true
	}
	var b bytes.Buffer
	if err := Print(&b, Checks(healthy()), true); err != nil {
		t.Fatal(err)
	}
	var out struct{ Checks []Check }
	if err := json.Unmarshal(b.Bytes(), &out); err != nil || len(out.Checks) != 7 {
		t.Fatal(err, b.String())
	}
}

// SPEC-0012 D16, D45(2): doctor --quick fails (exit 2) on a missing node
// identity or Docker and passes with warnings only.
func TestQuickChecks(t *testing.T) {
	good := QuickFacts{Controllers: []string{"cpu", "cpuset", "memory"}, ControllersKnown: true, Burst: true}
	if checks := QuickChecks(good); ExitCode(checks) != 0 || len(checks) != 3 {
		t.Fatalf("good: %+v", checks)
	}
	warn := good
	warn.Burst = false
	if ExitCode(QuickChecks(warn)) != 1 {
		t.Fatal("burst warning")
	}
	for _, q := range []QuickFacts{
		{Enrollment: errors.New("no node.json"), Controllers: good.Controllers, ControllersKnown: true, Burst: true},
		{Docker: errors.New("docker is not reachable"), Controllers: good.Controllers, ControllersKnown: true, Burst: true},
		{},
	} {
		if checks := QuickChecks(q); ExitCode(checks) != 2 {
			t.Errorf("%+v: %+v", q, checks)
		}
	}
}
