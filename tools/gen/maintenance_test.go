package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
)

// SPEC-0014 D70 (TASK-0183): the generated set of node_maintenance
// operations is exactly the D70 list, every one is a client mutation of a
// server, and Node, NodeSettingsUpdate and Server carry the new fields.
func TestSPEC0014NodeMaintenanceOperations(t *testing.T) {
	got := permissions.NodeMaintenanceOperations()
	want := slices.Clone(spec0014NodeMaintenanceOperations)
	want = append(want, task0450NodeMaintenance...)                   // SPEC-0015 D38, D39 (TASK-0450)
	want = append(want, "createConsoleLogToken", "sendServerCommand") // TASK-0508
	want = append(want, "deleteAllServerBackups")                     // TASK-0509
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("NodeMaintenanceOperations = %v, want %v", got, want)
	}
	for _, id := range got {
		if !permissions.NodeMaintenance(id) {
			t.Errorf("NodeMaintenance(%s) = false", id)
		}
		rules := permissions.OperationRules(id)
		if len(rules) == 0 {
			t.Errorf("%s has no rule", id)
		}
		for _, r := range rules {
			if !strings.HasPrefix(r.Path, clientServerPathStart) || r.Method == "GET" {
				t.Errorf("%s = %+v is not a client server mutation", id, r)
			}
		}
	}
	if permissions.NodeMaintenance("getServer") || permissions.NodeMaintenance("updateNodeSettings") {
		t.Error("reads and application operations never answer node_maintenance")
	}
	schemas := lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas")
	for _, c := range []struct{ schema, property, kind string }{
		{"Node", "maintenance_mode", "boolean"},
		{"NodeSettingsUpdate", "maintenance_mode", "[boolean, null]"},
		{"Server", "node_maintenance", "boolean"},
	} {
		s := lookup(schemas, c.schema)
		p := lookup(lookup(s, "properties"), c.property)
		if p == nil {
			t.Fatalf("%s.%s missing", c.schema, c.property)
		}
		if slices.Contains(names(lookup(s, "required")), c.property) {
			t.Errorf("%s.%s must stay optional (additive)", c.schema, c.property)
		}
		typ := lookup(p, "type")
		var kind string
		if len(typ.Content) > 0 {
			kind = "[" + strings.Join(names(typ), ", ") + "]"
		} else {
			kind = typ.Value
		}
		if kind != c.kind {
			t.Errorf("%s.%s type %s, want %s", c.schema, c.property, kind, c.kind)
		}
	}
}

// The generator rules (D73): a missing annotation, refused without the
// code, allowed with it, allowed with node_offline, the code or the
// annotation outside client server mutations, and a value outside
// refused|allowed are refused.
func TestAttackSPEC0014NodeMaintenanceValidator(t *testing.T) {
	base := contractText(t, "contracts/openapi/panel.yaml")
	for _, tc := range []struct{ name, text, want string }{
		{"missing annotation", inOperation(t, base, "updateSubuser", "      x-halvo-node-maintenance: allowed\n", ""), "updateSubuser: missing x-halvo-node-maintenance"},
		{"refused without the code", inOperation(t, base, "createBackup", "node_maintenance, ", ""), "createBackup: x-halvo-node-maintenance refused if and only if"},
		{"allowed with the code", inOperation(t, base, "createBackup", "x-halvo-node-maintenance: refused", "x-halvo-node-maintenance: allowed"), "createBackup: x-halvo-node-maintenance refused if and only if"},
		{"allowed with node_offline", inOperation(t, inOperation(t, base, "powerServer", "node_maintenance, ", ""), "powerServer", "x-halvo-node-maintenance: refused", "x-halvo-node-maintenance: allowed"), "powerServer: an operation that answers node_offline"},
		{"code on a read", inOperation(t, base, "getServer", "not_found, ", "node_maintenance, not_found, "), "getServer: node_maintenance is only for client server mutations"},
		{"annotation on the application API", inOperation(t, base, "updateNodeSettings", "x-halvo-transfer: allowed", "x-halvo-transfer: allowed\n      x-halvo-node-maintenance: allowed"), "updateNodeSettings: x-halvo-node-maintenance is only for client server mutations"},
		{"unknown value", inOperation(t, base, "createBackup", "x-halvo-node-maintenance: refused", "x-halvo-node-maintenance: admins"), "must be refused or allowed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			operations, err := validateOpenAPIText(t, tc.text)
			if err == nil {
				err = checkNodeMaintenance(operations)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	operations, err := validateOpenAPIText(t, base)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkNodeMaintenance(operations); err != nil {
		t.Fatal(err)
	}
}
