package main

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// task0450Manifest is the SPEC-0015 D36–D41 (wow additions 2026-12,
// TASK-0450) operation delta. Like D67's, it is additive: the earlier
// closed-set tests add exactly this manifest and nothing else.
var task0450Manifest = []spec0011Operation{
	{ID: "markDashboardSeen", Method: "POST", Path: "/api/client/account/dashboard-seen", Class: "account_settings", Transfer: transferAllowed, Status: 200, Response: "DashboardVisit", Authenticated: true},
	{ID: "getActivitySummary", Method: "GET", Path: "/api/client/activity/summary", Class: "client", Transfer: transferAllowed, Status: 200, Response: "ActivitySummary", Authenticated: true},
	{ID: "createBackupComparison", Method: "POST", Path: "/api/client/servers/{server_id}/backups/{backup_id}/comparison", Class: "client", Transfer: transferConflict, Status: 202, Response: "BackupComparison", Permission: permissions.ServerBackupsRestore, Authenticated: true},
	{ID: "getBackupComparison", Method: "GET", Path: "/api/client/servers/{server_id}/backups/{backup_id}/comparison", Class: "client", Transfer: transferAllowed, Status: 200, Response: "BackupComparison", Permission: permissions.ServerBackupsRestore, Authenticated: true},
	{ID: "restoreBackupWithSafetyBackup", Method: "POST", Path: "/api/client/servers/{server_id}/backups/{backup_id}/restore-with-backup", Class: "client", Transfer: transferConflict, Status: 202, Request: "RestoreWithBackupRequest", Response: "RestoreWithBackup", Permission: permissions.ServerBackupsRestore, Authenticated: true},
}

// task0450NodeMaintenance are the delta's operations that reach the node.
var task0450NodeMaintenance = []string{"createBackupComparison", "restoreBackupWithSafetyBackup"}

// task0450NotRecorded are the delta's write operations that record nothing.
var task0450NotRecorded = []string{"createBackupComparison", "markDashboardSeen"}

func task0450IDs() []string {
	var ids []string
	for _, op := range task0450Manifest {
		ids = append(ids, op.ID)
	}
	return ids
}

// TASK-0450 AC-01–AC-05: routes, permissions, access classes, transfer and
// maintenance annotations, bodies, the stub's not_implemented, the new
// response fields, the NodeLink command and outcome numbers, and the
// activity mapping (not_recorded, no new event).
// Task: TASK-0450 AC-01
// Task: TASK-0450 AC-02
// Task: TASK-0450 AC-03
// Task: TASK-0450 AC-04
// Task: TASK-0450 AC-05
// AC: SPEC-0015 AC-13
func TestTASK0450ContractDelta(t *testing.T) {
	panel := loadPanel(t, "contracts/openapi/panel.yaml")
	paths := lookup(panel, "paths")
	for _, op := range task0450Manifest {
		rules := permissions.OperationRules(op.ID)
		if len(rules) != 1 || rules[0].Method != op.Method || rules[0].Path != op.Path || rules[0].Permission != op.Permission || !rules[0].Authenticated || rules[0].None != (op.Permission == "") {
			t.Fatalf("%s rule: %+v", op.ID, rules)
		}
		if class, ok := permissions.OperationClass(op.ID); !ok || string(class) != op.Class {
			t.Errorf("%s access class %s, want %s", op.ID, class, op.Class)
		}
		if permissions.TransferConflict(op.ID) != (op.Transfer == transferConflict) {
			t.Errorf("%s transfer annotation", op.ID)
		}
		if permissions.NodeMaintenance(op.ID) != slices.Contains(task0450NodeMaintenance, op.ID) {
			t.Errorf("%s node maintenance annotation", op.ID)
		}
		codes, ok := apierrors.OperationErrors(op.ID)
		if !ok || !slices.Contains(codes, apierrors.NotImplemented) {
			t.Errorf("%s lacks the stub's not_implemented: %v", op.ID, codes)
		}
		node := operationNode(t, paths, op.ID)
		if d, _ := stringValue(lookup(node, "description")); !strings.HasPrefix(d, "SPEC-0015 D3") {
			t.Errorf("%s description does not name its SPEC-0015 decision", op.ID)
		}
		success := lookup(lookup(node, "responses"), strconv.Itoa(op.Status))
		schema := lookup(lookup(lookup(success, "content"), "application/json"), "schema")
		if schema == nil || lookup(schema, "$ref") == nil || lookup(schema, "$ref").Value != componentPrefix+op.Response {
			t.Errorf("%s response body", op.ID)
		}
		body := lookup(node, "requestBody")
		if (op.Request == "") != (body == nil) {
			t.Errorf("%s request body", op.ID)
		}
	}
	// S-01 (D37): the visit marker has no user parameter and refuses API keys.
	if security := lookup(operationNode(t, paths, "markDashboardSeen"), "security"); len(security.Content) != 1 || lookup(security.Content[0], "session") == nil {
		t.Error("markDashboardSeen must be session-only")
	}
	if lookup(operationNode(t, paths, "markDashboardSeen"), "parameters") != nil {
		t.Error("markDashboardSeen takes no parameter")
	}
	// D39: the pre-backup's limits are createBackup's.
	codes, _ := apierrors.OperationErrors("restoreBackupWithSafetyBackup")
	for _, code := range []apierrors.Code{apierrors.BackupLimitReached, apierrors.BackupStorageLimit, apierrors.ServerRestoring, apierrors.NodeOffline} {
		if !slices.Contains(codes, code) {
			t.Errorf("restoreBackupWithSafetyBackup lacks %s", code)
		}
	}
	// D36–D39: the new response fields.
	schemas := lookup(lookup(panel, "components"), "schemas")
	for schema, fields := range map[string][]string{
		"Node":    {"last_outage_started_at", "last_outage_ended_at"},
		"Account": {"last_visit_at", "dashboard_seen_at"},
		"Backup":  {"pre_restore_of"},
		"Restore": {"pre_backup_id"},
	} {
		s := lookup(schemas, schema)
		for _, f := range fields {
			if lookup(lookup(s, "properties"), f) == nil {
				t.Errorf("%s.%s missing", schema, f)
			}
			if r := lookup(s, "required"); r != nil {
				for _, n := range r.Content {
					if n.Value == f {
						t.Errorf("%s.%s must stay optional (additive)", schema, f)
					}
				}
			}
		}
	}
	// D40: no new event; the two writes that record nothing are not_recorded,
	// the safety-rope restore records the existing backup events.
	for _, id := range task0450NotRecorded {
		if !slices.Contains(genactivity.NotRecorded(), id) {
			t.Errorf("%s not in not_recorded", id)
		}
	}
	// D38: CompareBackup is the next Command action and result field.
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	for message, want := range map[string]map[string]protoreflect.FieldNumber{
		"Command":       {"compare_backup": 47},
		"CommandResult": {"compare_backup": 19},
	} {
		m := file.Messages().ByName(protoreflect.Name(message))
		for name, number := range want {
			f := m.Fields().ByName(protoreflect.Name(name))
			if f == nil || f.Number() != number {
				t.Errorf("%s.%s is not field %d", message, name, number)
			}
		}
	}
	// Review R2: a type change is part of changed and counted in type_changed,
	// in the outcome, its top-level rows and the panel result.
	for message, number := range map[string]protoreflect.FieldNumber{"CompareBackupOutcome": 11, "CompareTopLevel": 8} {
		if f := file.Messages().ByName(protoreflect.Name(message)).Fields().ByName("type_changed"); f == nil || f.Number() != number {
			t.Errorf("%s.type_changed is not field %d", message, number)
		}
	}
	for _, schema := range []string{"BackupComparisonResult", "BackupComparisonPath"} {
		if lookup(lookup(lookup(schemas, schema), "properties"), "type_changed") == nil {
			t.Errorf("%s.type_changed missing", schema)
		}
	}
	// Review R1: an unusable pre-backup never starts the restore; every
	// refusal names an existing code of the operation's catalog.
	desc, _ := stringValue(lookup(operationNode(t, paths, "restoreBackupWithSafetyBackup"), "description"))
	for _, want := range []string{"only when the pre-backup is usable", "incomplete false", "restorable_entry_ceiling", "The pre-backup is kept"} {
		if !strings.Contains(desc, want) {
			t.Errorf("restoreBackupWithSafetyBackup description lacks %q", want)
		}
	}
	for _, code := range []apierrors.Code{apierrors.BackupFailed, apierrors.BackupTooLarge, apierrors.BackupNotReady} {
		if _, ok := apierrors.Describe(code); !ok {
			t.Errorf("%s is not in the catalog", code)
		}
	}
	compare := file.Messages().ByName("CompareBackup")
	if compare == nil || compare.Fields().ByName("repository") == nil || compare.Fields().ByName("lease") == nil || compare.Fields().ByName("max_entries") == nil {
		t.Error("CompareBackup lacks repository access, lease or entry bound")
	}
}
