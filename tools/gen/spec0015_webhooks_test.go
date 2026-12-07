package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
)

// D67 is an additive M8 delta; the earlier manifests and frozen snapshots
// stay unchanged. The earlier closed-set tests exclude only this manifest.
var spec0015D67Manifest = []spec0011Operation{
	{ID: "redeliverAdminWebhookDelivery", Method: "POST", Path: "/api/application/webhooks/{webhook_id}/deliveries/{delivery_id}/redeliver", Permission: permissions.AdminWebhooksManage, Authenticated: true, Class: "application"},
	{ID: "redeliverServerWebhookDelivery", Method: "POST", Path: "/api/client/servers/{server_id}/webhooks/{webhook_id}/deliveries/{delivery_id}/redeliver", Permission: permissions.ServerWebhooksManage, Authenticated: true, Class: "client"},
}

var spec0015D67EventNames = []string{"admin:webhook.redeliver", "server:webhook.redeliver"}

func withoutD67Events(entries []activityEntry) []activityEntry {
	return slices.DeleteFunc(slices.Clone(entries), func(e activityEntry) bool {
		return slices.Contains(spec0015D67EventNames, e.Name)
	})
}

// TASK-0191 AC-02 (D67).

// AC: SPEC-0008 AC-11
// TASK-0191 AC-04 (D67).
// AC: SPEC-0008 AC-11
func TestD67AdditiveManifest(t *testing.T) {
	if len(spec0015D67Manifest) != 2 || len(spec0015D67EventNames) != 2 {
		t.Fatal("D67 adds exactly two operations and events")
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	for _, op := range spec0015D67Manifest {
		rules := permissions.OperationRules(op.ID)
		if len(rules) != 1 || rules[0].Method != op.Method || rules[0].Path != op.Path || !rules[0].Authenticated || rules[0].Permission != op.Permission || rules[0].None {
			t.Fatalf("%s rule: %+v", op.ID, rules)
		}
		if class, ok := permissions.OperationClass(op.ID); !ok || string(class) != op.Class {
			t.Errorf("%s access class: %s", op.ID, class)
		}
		node := operationNode(t, paths, op.ID)
		if lookup(lookup(node, "responses"), "201") == nil {
			t.Errorf("%s has no 201 response", op.ID)
		}
		if op.Class == "client" && lookup(node, "x-halvo-node-maintenance").Value != "allowed" {
			t.Error("panel-only server redelivery must allow node maintenance")
		}
		foundKey := false
		for _, p := range lookup(node, "parameters").Content {
			if ref := lookup(p, "$ref"); ref != nil && ref.Value == "#/components/parameters/IdempotencyKey" {
				foundKey = true
			}
		}
		codes, ok := apierrors.OperationErrors(op.ID)
		if !foundKey || !ok || !slices.Contains(codes, apierrors.IdempotencyKeyReused) || !slices.Contains(codes, apierrors.Conflict) {
			t.Errorf("%s lacks call key or refusal errors", op.ID)
		}
	}
	entries, err := parseActivity(strings.NewReader(contractText(t, "contracts/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries)-len(withoutD67Events(entries)) != 2 {
		t.Fatal("D67 events missing or duplicated")
	}
	for _, name := range spec0015D67EventNames {
		d, ok := activity.Describe(activity.Name(name))
		scope, _, _ := strings.Cut(name, ":")
		subjects := []string{"webhook"}
		if scope == "server" {
			subjects = []string{"server", "webhook"}
		}
		if !ok || d.Scope != scope || d.EmittedBy != "panel/webhooks" || d.NodeAllowed || d.Webhook || d.Mail != "" || !slices.Equal(d.Subjects, subjects) || len(d.Properties) != 2 {
			t.Fatalf("D67 event %s: %+v", name, d)
		}
		for _, key := range []string{"delivery_id", "redelivery_id"} {
			p := d.Properties[key]
			if p.Type != "id" || p.Prefix != "whd" || p.Optional {
				t.Errorf("%s.%s: %+v", name, key, p)
			}
		}
	}
}
