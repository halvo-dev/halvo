package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
)

// TASK-0222 (SPEC-0006 D115, audit J-09) is an additive delta: moving an
// orphaned gateway repository off a lost node, one auth_trust operation and
// one event. The earlier closed-set tests exclude only this manifest.
var task0222Manifest = []spec0011Operation{
	{ID: "moveBackupRepository", Method: "POST", Path: "/api/application/backup-repositories/{repository_id}/move", Permission: permissions.AdminBackupsManage, Authenticated: true, Class: "auth_trust"},
}

var task0222EventNames = []string{"admin:backup-repository.move"}

func isTask0222Operation(id string) bool {
	return slices.ContainsFunc(task0222Manifest, func(op spec0011Operation) bool { return op.ID == id })
}

func withoutTask0222Events(entries []activityEntry) []activityEntry {
	return slices.DeleteFunc(slices.Clone(entries), func(e activityEntry) bool {
		return slices.Contains(task0222EventNames, e.Name)
	})
}

// TASK-0222 AC-01
// TASK-0222 AC-04
func TestTASK0222ContractDelta(t *testing.T) {
	panel := loadPanel(t, "contracts/openapi/panel.yaml")
	paths := lookup(panel, "paths")
	for _, op := range task0222Manifest {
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
		for _, want := range []apierrors.Code{apierrors.Conflict, apierrors.BackupRepositoryBusy, apierrors.NotFound, apierrors.ValidationFailed, apierrors.RootSessionRequired, apierrors.SudoRequired} {
			if !ok || !slices.Contains(codes, want) {
				t.Errorf("%s errors %v lack %s", op.ID, codes, want)
			}
		}
		if lookup(lookup(node, "responses"), "200") == nil {
			t.Errorf("%s answers 200", op.ID)
		}
	}
	schemas := lookup(lookup(panel, "components"), "schemas")
	for name, want := range map[string][]string{
		"BackupRepositoryMoveRequest": {"node_id"},
		"BackupRepositoryMoveResult":  {"node_id", "previous_node_id", "repository_id", "target_id"},
	} {
		s := lookup(schemas, name)
		if s == nil || lookup(s, "additionalProperties") == nil || lookup(s, "additionalProperties").Value != "false" {
			t.Fatalf("%s must be a closed object", name)
		}
		got := names(lookup(s, "required"))
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s required %v", name, got)
		}
	}
	entries, err := parseActivity(strings.NewReader(contractText(t, "contracts/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries)-len(withoutTask0222Events(entries)) != len(task0222EventNames) {
		t.Fatal("TASK-0222 events missing or duplicated")
	}
	d, ok := activity.Describe(activity.AdminBackupRepositoryMove)
	if !ok || d.Scope != "admin" || d.EmittedBy != "panel/backups" || d.NodeAllowed || !d.Webhook || d.Mail != "" || !slices.Equal(d.Subjects, []string{"backup_target", "node"}) {
		t.Fatalf("TASK-0222 event: %+v", d)
	}
	var keys []string
	for k, p := range d.Properties {
		if p.Optional || p.Type != "id" {
			t.Errorf("%s: %+v", k, p)
		}
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"repository_id", "source_node_id"}) || d.Properties["repository_id"].Prefix != "brp" || d.Properties["source_node_id"].Prefix != "node" {
		t.Errorf("properties %v", d.Properties)
	}
}
