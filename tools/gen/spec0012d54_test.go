package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// SPEC-0012 D54 (S-14) amends the contracts additively after the SPEC-0014
// freeze: one daemon node event, four NodeRuntimeReport fields, one
// NodeCheckId and one NotificationKind and SystemBannerKind value each.
var spec0012D54RuntimeReportFields = []string{"runtime_versions", "runtime_advisories", "advisory_list", "advisories_issued_at"}

// D54: the contract delta, number by number.
func TestSPEC0012D54ContractDelta(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	report := file.Messages().ByName("NodeRuntimeReport")
	for i, c := range []struct {
		name string
		kind protoreflect.Kind
		list bool
	}{
		{"runtime_versions", protoreflect.MessageKind, false},
		{"runtime_advisories", protoreflect.MessageKind, true},
		{"advisory_list", protoreflect.EnumKind, false},
		{"advisories_issued_at", protoreflect.MessageKind, false},
	} {
		f := report.Fields().ByNumber(protoreflect.FieldNumber(5 + i))
		if f == nil || string(f.Name()) != c.name || f.Kind() != c.kind || f.IsList() != c.list {
			t.Errorf("NodeRuntimeReport.%d = %v", 5+i, f)
		}
	}
	check := file.Enums().ByName("NodeCheckId").Values().ByNumber(8)
	if check == nil || check.Name() != "NODE_CHECK_ID_RUNTIME_ADVISORIES" {
		t.Errorf("NodeCheckId 8 = %v", check)
	}
	for enum, want := range map[protoreflect.Name]int{"RuntimeComponent": 5, "AdvisorySeverity": 5, "AdvisoryListState": 5} {
		if e := file.Enums().ByName(enum); e == nil || e.Values().Len() != want {
			t.Errorf("%s = %v", enum, e)
		}
	}
	d, ok := activity.Describe(activity.NodeRuntimeVulnerable)
	if !ok || d.EmittedBy != "daemon" || !d.NodeAllowed || d.Scope != "admin" || !slices.Equal(d.Subjects, []string{"node"}) ||
		d.Properties["advisories"].Type != "string_list" || d.Properties["advisory_count"].Type != "int" || len(d.Properties) != 2 {
		t.Errorf("node:runtime_vulnerable = %+v", d)
	}
	panel := contractText(t, "contracts/openapi/panel.yaml")
	for _, want := range []string{"node_runtime_vulnerable]", "NotificationKindNodeRuntimeVulnerable", "SystemBannerNodeRuntimeVulnerable",
		"NodeCheckIdRuntimeAdvisories", "RuntimeAdvisoryMatch:", "AdvisoryListState:"} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel.yaml lacks %q", want)
		}
	}
}
