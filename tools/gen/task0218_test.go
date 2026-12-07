package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
)

// TASK-0218 (SPEC-0006 D114, SPEC-0011 D50, audit F-02) is an additive
// delta: node decommission and deletion, two auth_trust operations and two
// events. The earlier closed-set tests exclude only this manifest.
var task0218Manifest = []spec0011Operation{
	{ID: "decommissionNode", Method: "POST", Path: "/api/application/nodes/{node_id}/decommission", Permission: permissions.AdminNodesManage, Authenticated: true, Class: "auth_trust"},
	{ID: "deleteNode", Method: "DELETE", Path: "/api/application/nodes/{node_id}", Permission: permissions.AdminNodesManage, Authenticated: true, Class: "auth_trust"},
}

var task0218EventNames = []string{"admin:node.decommission", "admin:node.delete"}

func isTask0218Operation(id string) bool {
	return slices.ContainsFunc(task0218Manifest, func(op spec0011Operation) bool { return op.ID == id })
}

func withoutTask0218Events(entries []activityEntry) []activityEntry {
	return slices.DeleteFunc(slices.Clone(entries), func(e activityEntry) bool {
		return slices.Contains(task0218EventNames, e.Name)
	})
}

// TASK-0218 AC-01
// TASK-0218 AC-04
func TestTASK0218ContractDelta(t *testing.T) {
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	for _, op := range task0218Manifest {
		rules := permissions.OperationRules(op.ID)
		if len(rules) != 1 || rules[0].Method != op.Method || rules[0].Path != op.Path || !rules[0].Authenticated || rules[0].Permission != op.Permission || rules[0].None {
			t.Fatalf("%s rule: %+v", op.ID, rules)
		}
		if class, ok := permissions.OperationClass(op.ID); !ok || string(class) != op.Class {
			t.Errorf("%s access class: %s", op.ID, class)
		}
		node := operationNode(t, paths, op.ID)
		security := lookup(node, "security")
		if security == nil || len(security.Content) != 1 || lookup(security.Content[0], "session") == nil {
			t.Errorf("%s must accept a session only (no API key)", op.ID)
		}
		codes, ok := apierrors.OperationErrors(op.ID)
		if !ok || !slices.Contains(codes, apierrors.Conflict) || !slices.Contains(codes, apierrors.RootSessionRequired) || !slices.Contains(codes, apierrors.SudoRequired) {
			t.Errorf("%s errors: %v", op.ID, codes)
		}
	}
	if lookup(lookup(operationNode(t, paths, "decommissionNode"), "responses"), "200") == nil ||
		lookup(lookup(operationNode(t, paths, "deleteNode"), "responses"), "204") == nil {
		t.Error("decommissionNode answers 200, deleteNode 204")
	}
	entries, err := parseActivity(strings.NewReader(contractText(t, "contracts/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries)-len(withoutTask0218Events(entries)) != 2 {
		t.Fatal("TASK-0218 events missing or duplicated")
	}
	want := map[string]struct {
		emitter string
		props   []string
	}{
		"admin:node.decommission": {"panel/servers", []string{"node_local_repositories_lost", "servers_purged", "transfers_finished"}},
		"admin:node.delete":       {"panel/infra", []string{"name"}},
	}
	for _, name := range task0218EventNames {
		d, ok := activity.Describe(activity.Name(name))
		if !ok || d.Scope != "admin" || d.EmittedBy != want[name].emitter || d.NodeAllowed || !d.Webhook || d.Mail != "" || !slices.Equal(d.Subjects, []string{"node"}) {
			t.Fatalf("TASK-0218 event %s: %+v", name, d)
		}
		var keys []string
		for k, p := range d.Properties {
			if p.Optional {
				t.Errorf("%s.%s is optional", name, k)
			}
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, want[name].props) {
			t.Errorf("%s properties %v", name, keys)
		}
	}
}
