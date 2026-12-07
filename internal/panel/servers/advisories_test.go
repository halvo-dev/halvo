package servers_test

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func runcMatch(id string) *daemonv1.RuntimeAdvisoryMatch {
	return &daemonv1.RuntimeAdvisoryMatch{Id: id, Severity: daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_HIGH,
		Matches: []*daemonv1.RuntimeComponentMatch{{Component: daemonv1.RuntimeComponent_RUNTIME_COMPONENT_RUNC, Installed: "1.2.5", Fixed: "1.2.8"}}}
}

func advisoryReport(list daemonv1.AdvisoryListState, matches ...*daemonv1.RuntimeAdvisoryMatch) *daemonv1.NodeRuntimeReport {
	r := &daemonv1.NodeRuntimeReport{AdvisoryList: list, RuntimeAdvisories: matches,
		RuntimeVersions: &daemonv1.RuntimeVersions{Docker: "29.4.3", Containerd: "v2.1.4", Runc: "1.2.5", Kernel: "6.8.0-87-generic"}}
	if list == daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_VERIFIED || list == daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_OUTDATED {
		r.AdvisoriesIssuedAt = timestamppb.New(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC))
	}
	return r
}

func checkStatus(n map[string]any, id string) string {
	checks, _ := n["checks"].([]any)
	for _, c := range checks {
		m, _ := c.(map[string]any)
		if m["id"] == id {
			s, _ := m["status"].(string)
			return s
		}
	}
	return ""
}

// SPEC-0012 D54 (S-14, T-C01, T-C02): the D54 part of the NodeRuntimeReport
// is stored and served on the node (null before), the runtime_advisories
// entry of Node.checks follows every report, and a report outside the
// bounds is dropped without closing the link.
func TestNodeRuntimeAdvisories(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	if n := w.node(); n["runtime_advisories"] != nil || n["advisory_list"] != nil || n["runtime_versions"] != nil {
		t.Fatalf("advisory fields before a report: %v", n)
	}
	send := func(r *daemonv1.NodeRuntimeReport) {
		t.Helper()
		if err := w.process(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: r}}); err != nil {
			t.Fatalf("the report closed the link: %v", err)
		}
	}
	verified := daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_VERIFIED
	send(advisoryReport(verified, runcMatch("CVE-2025-31133"), runcMatch("CVE-2025-52565"), runcMatch("CVE-2025-52881")))
	n := w.node()
	matches, _ := n["runtime_advisories"].([]any)
	first, _ := matches[0].(map[string]any)
	comps, _ := first["matches"].([]any)
	comp, _ := comps[0].(map[string]any)
	versions, _ := n["runtime_versions"].(map[string]any)
	if len(matches) != 3 || first["id"] != "CVE-2025-31133" || first["severity"] != "high" ||
		comp["component"] != "runc" || comp["installed"] != "1.2.5" || comp["fixed"] != "1.2.8" ||
		n["advisory_list"] != "verified" || n["advisories_issued_at"] != "2026-11-20T00:00:00Z" || versions["kernel"] != "6.8.0-87-generic" {
		t.Fatalf("node advisories: %v", n)
	}
	if s := checkStatus(n, "runtime_advisories"); s != "warning" {
		t.Fatalf("runtime_advisories check %q", s)
	}
	if s := checkStatus(n, "memory"); s != "ok" {
		t.Fatalf("the other checks were changed: memory %q", s)
	}

	// Invalid reports are dropped (S-07): the stored state stays.
	for name, bad := range map[string]*daemonv1.NodeRuntimeReport{
		"bad id":                      advisoryReport(verified, &daemonv1.RuntimeAdvisoryMatch{Id: "CVE-1", Severity: daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_HIGH, Matches: runcMatch("CVE-2025-31133").Matches}),
		"no severity":                 advisoryReport(verified, &daemonv1.RuntimeAdvisoryMatch{Id: "CVE-2025-31133", Matches: runcMatch("CVE-2025-31133").Matches}),
		"no match":                    advisoryReport(verified, &daemonv1.RuntimeAdvisoryMatch{Id: "CVE-2025-31133", Severity: daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_HIGH}),
		"duplicate id":                advisoryReport(verified, runcMatch("CVE-2025-31133"), runcMatch("CVE-2025-31133")),
		"control char":                advisoryReport(verified, &daemonv1.RuntimeAdvisoryMatch{Id: "CVE-2025-31133", Severity: daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_HIGH, Matches: []*daemonv1.RuntimeComponentMatch{{Component: daemonv1.RuntimeComponent_RUNTIME_COMPONENT_RUNC, Installed: "1.2.5\x1b[31m", Fixed: "1.2.8"}}}),
		"matches unlisted":            advisoryReport(daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_MISSING, runcMatch("CVE-2025-31133")),
		"fields without a list state": {RuntimeAdvisories: []*daemonv1.RuntimeAdvisoryMatch{runcMatch("CVE-2025-31133")}},
		"long version": advisoryReport(verified, &daemonv1.RuntimeAdvisoryMatch{Id: "CVE-2025-31133", Severity: daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_HIGH,
			Matches: []*daemonv1.RuntimeComponentMatch{{Component: daemonv1.RuntimeComponent_RUNTIME_COMPONENT_RUNC, Installed: strings.Repeat("1", 65), Fixed: "1.2.8"}}}),
	} {
		send(bad)
		if got, _ := w.node()["runtime_advisories"].([]any); len(got) != 3 {
			t.Fatalf("%s: an invalid report was stored: %v", name, got)
		}
	}

	// Fixed on the host: the warning and the check clear.
	send(advisoryReport(verified))
	n = w.node()
	if got, _ := n["runtime_advisories"].([]any); len(got) != 0 || checkStatus(n, "runtime_advisories") != "ok" {
		t.Fatalf("after the fix: %v", n)
	}
	// No verified list: a warning without matches.
	send(advisoryReport(daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_KEYS_MISSING))
	n = w.node()
	if n["advisory_list"] != "keys_missing" || n["advisories_issued_at"] != nil || checkStatus(n, "runtime_advisories") != "warning" {
		t.Fatalf("keys missing: %v", n)
	}
	// A node that does not check advisories clears the fields.
	send(&daemonv1.NodeRuntimeReport{})
	if n = w.node(); n["runtime_advisories"] != nil || n["advisory_list"] != nil {
		t.Fatalf("a report without advisories kept them: %v", n)
	}
}

// A Hello's runtime_advisories check may be ok or warning, never failed
// (ADR-0030: warn only); a failed one is refused like any invalid fact.
func TestHelloRuntimeAdvisoryCheck(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("node-adv")
	sys := paneltest.System()
	sys.Checks = append(sys.Checks, &daemonv1.NodeCheck{Id: daemonv1.NodeCheckId_NODE_CHECK_ID_RUNTIME_ADVISORIES, Status: daemonv1.CheckStatus_CHECK_STATUS_WARNING})
	d.SystemInfo = sys
	d.MustHello(t)
	sys.Checks[len(sys.Checks)-1].Status = daemonv1.CheckStatus_CHECK_STATUS_FAILED
	if _, err := d.Hello(nil, nil); err == nil {
		t.Fatal("a failed runtime_advisories check was accepted")
	}
}
