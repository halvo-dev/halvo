package main

import (
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
)

const task0704Path = "/api/application/nodes/{node_id}/identity"

// task0704Operations pins the two operations of TASK-0704.
var task0704Operations = []spec0011Operation{
	{ID: "checkNodeAddress", Method: "POST", Path: task0704Path + "/check", Authenticated: true, Permission: "admin.nodes.manage", Class: "auth_trust", Status: 200, Request: "NodeAddressCheckRequest", Response: "NodeAddressCheck", Errors: []apierrors.Code{
		"account_suspended", "api_key_not_allowed", "bad_request", "cross_origin_rejected", "forbidden", "internal", "maintenance", "mfa_required", "not_found", "rate_limited", "root_session_required", "sudo_required", "unauthorized", "validation_failed",
	}},
	{ID: "updateNodeIdentity", Method: "PATCH", Path: task0704Path, Authenticated: true, Permission: "admin.nodes.manage", Class: "application", Status: 200, Request: "NodeIdentityUpdate", Response: "Node", Errors: []apierrors.Code{
		"account_suspended", "api_key_ip_denied", "api_key_not_allowed", "bad_request", "conflict", "cross_origin_rejected", "forbidden", "internal", "maintenance", "mfa_required", "not_found", "rate_limited", "root_session_required", "sudo_required", "token_invalid", "unauthorized", "validation_failed",
	}},
}

// An application key can rename a node. Only a session can check an address, and
// its answer names neither an address nor a cause, so that the panel does not
// become a port scanner.
//
// Task: TASK-0704 AC-02
func TestTASK0704NodeIdentity(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	schema := func(message string, content *yaml.Node) {
		t.Helper()
		requireTask0509Value(t, lookup(lookup(lookup(content, "content"), "application/json"), "schema"), "$ref", componentPrefix+message)
	}
	for _, entry := range task0704Operations {
		op := lookup(lookup(paths, entry.Path), strings.ToLower(entry.Method))
		requireTask0509Value(t, op, "operationId", entry.ID)
		requireTask0509Value(t, op, "x-halvo-permission", string(entry.Permission))
		requireTask0509Value(t, op, "x-halvo-access", entry.Class)
		requireTask0509Value(t, op, "x-halvo-transfer", "allowed")
		security := lookup(op, "security")
		if keys := entry.Class == "application"; security == nil || lookup(security.Content[0], "session") == nil || (len(security.Content) == 2) != keys {
			t.Errorf("%s: API keys accepted must be %v", entry.ID, keys)
		}
		schema(entry.Request, lookup(op, "requestBody"))
		schema(entry.Response, lookup(lookup(op, "responses"), "200"))
		if class, _ := permissions.OperationClass(entry.ID); string(class) != entry.Class {
			t.Errorf("%s class %s, want %s", entry.ID, class, entry.Class)
		}
		if codes, _ := apierrors.OperationErrors(entry.ID); !slices.Equal(codes, entry.Errors) {
			t.Errorf("%s errors = %v, want %v", entry.ID, codes, entry.Errors)
		}
	}
	closedObject(t, schemas, "NodeIdentityUpdate", "name public_url", "")
	requireTask0509Value(t, lookup(schemas, "NodeIdentityUpdate"), "minProperties", "1")
	closedObject(t, schemas, "NodeAddressCheckRequest", "public_url", "public_url")
	closedObject(t, schemas, "NodeAddressCheck", "result certificate", "result")
	closedObject(t, schemas, "NodeAddressCertificate", "names_host self_signed trusted valid_from expires_at", "names_host self_signed trusted valid_from expires_at")
	results := names(lookup(lookup(lookup(lookup(schemas, "NodeAddressCheck"), "properties"), "result"), "enum"))
	if want := []string{"node", "other_certificate", "unreachable", "blocked", "unknown_key"}; !slices.Equal(results, want) {
		t.Errorf("results %v, want %v", results, want)
	}
}
