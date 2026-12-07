package main

import (
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// TASK-0240 (audit J-10) amends the v1.10 contracts additively: one
// NodeCheckId value (firewall), one FirewallManager enum and two NodeCheck
// fields that carry the firewall check's manager and blocked ports, in
// NodeLink and in the panel's NodeCheck schema.

// TASK-0240 AC-02
func TestTASK0240ContractDelta(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	ids := file.Enums().ByName("NodeCheckId").Values()
	if v := ids.ByNumber(9); v == nil || v.Name() != "NODE_CHECK_ID_FIREWALL" || ids.Len() != 10 {
		t.Errorf("NodeCheckId 9 = %v (%d values)", v, ids.Len())
	}
	manager := file.Enums().ByName("FirewallManager")
	if manager == nil || manager.Values().Len() != 3 ||
		manager.Values().ByNumber(1).Name() != "FIREWALL_MANAGER_UFW" || manager.Values().ByNumber(2).Name() != "FIREWALL_MANAGER_FIREWALLD" {
		t.Errorf("FirewallManager = %v", manager)
	}
	check := file.Messages().ByName("NodeCheck")
	if check.Fields().Len() != 4 {
		t.Errorf("NodeCheck has %d fields", check.Fields().Len())
	}
	for i, c := range []struct {
		name string
		kind protoreflect.Kind
		list bool
	}{
		{"firewall_manager", protoreflect.EnumKind, false},
		{"firewall_blocked_ports", protoreflect.Uint32Kind, true},
	} {
		f := check.Fields().ByNumber(protoreflect.FieldNumber(3 + i))
		if f == nil || string(f.Name()) != c.name || f.Kind() != c.kind || f.IsList() != c.list {
			t.Errorf("NodeCheck.%d = %v", 3+i, f)
		}
	}

	schema := lookup(lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas"), "NodeCheck")
	props := lookup(schema, "properties")
	if got := mappingKeys(props); !slices.Equal(got, []string{"id", "status", "firewall_manager", "firewall_blocked_ports"}) {
		t.Errorf("NodeCheck properties %v", got)
	}
	// Additive: the new properties stay optional.
	var required []string
	for _, n := range lookup(schema, "required").Content {
		required = append(required, n.Value)
	}
	if !slices.Equal(required, []string{"id", "status"}) {
		t.Errorf("NodeCheck required %v", required)
	}
	var idValues []string
	for _, n := range lookup(lookup(props, "id"), "enum").Content {
		idValues = append(idValues, n.Value)
	}
	if !slices.Equal(idValues, []string{"disk_quota", "docker_data_root", "userland_proxy", "transparent_huge_pages", "cgroup", "legacy_volumes", "memory", "runtime_advisories", "firewall"}) {
		t.Errorf("NodeCheck.id enum %v", idValues)
	}
	ports := lookup(props, "firewall_blocked_ports")
	items := lookup(ports, "items")
	if lookup(ports, "minItems").Value != "1" || lookup(ports, "maxItems").Value != "2" || lookup(ports, "uniqueItems").Value != "true" ||
		lookup(items, "minimum").Value != "1" || lookup(items, "maximum").Value != "65535" {
		t.Error("firewall_blocked_ports bounds")
	}
	panel := contractText(t, "contracts/openapi/panel.yaml")
	for _, want := range []string{"NodeCheckIdFirewall", "NodeCheckFirewallManagerUfw", "NodeCheckFirewallManagerFirewalld"} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel.yaml lacks %q", want)
		}
	}
}
