package main

import (
	"testing"

	"github.com/halvo/halvo/gen/permissions"
)

// TASK-0343 (SPEC-0004 D90) adds two read operations.
var task0343Manifest = []spec0011Operation{
	{ID: "getServerResourceHistory", Method: "GET", Path: "/api/client/servers/{server_id}/resources/history", Permission: permissions.ServerConsoleRead, Authenticated: true, Class: "client"},
	{ID: "getAdminServerResourceHistory", Method: "GET", Path: "/api/application/servers/{server_id}/resources/history", Permission: permissions.AdminServersRead, Authenticated: true, Class: "application"},
}

// Task: TASK-0343 AC-03
// Task: TASK-0343 AC-04
func TestTASK0343ContractDelta(t *testing.T) {
	panel := loadPanel(t, "contracts/openapi/panel.yaml")
	paths := lookup(panel, "paths")
	for _, op := range task0343Manifest {
		rules := permissions.OperationRules(op.ID)
		if len(rules) != 1 || rules[0].Method != op.Method || rules[0].Path != op.Path || rules[0].Permission != op.Permission || !rules[0].Authenticated || rules[0].None {
			t.Fatalf("%s rule: %+v", op.ID, rules)
		}
		if class, ok := permissions.OperationClass(op.ID); !ok || string(class) != op.Class {
			t.Errorf("%s access class: %s", op.ID, class)
		}
		node := operationNode(t, paths, op.ID)
		security := lookup(node, "security")
		if security == nil || len(security.Content) != 2 || lookup(security.Content[0], "session") == nil || lookup(security.Content[1], "apiKeyBearer") == nil {
			t.Errorf("%s must accept sessions and API keys", op.ID)
		}
		if lookup(lookup(node, "responses"), "200") == nil {
			t.Errorf("%s must answer 200", op.ID)
		}
	}
}
