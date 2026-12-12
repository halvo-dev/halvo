package main

import (
	"slices"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
)

var task0491Operation = spec0011Operation{
	ID: "exportAdminUser", Method: "GET", Path: "/api/application/users/{user_id}/export",
	Permission: permissions.AdminUsersExport, Authenticated: true,
}

var task0491PermissionKeys = []permissions.Permission{task0491Operation.Permission}

// TestTASK0491ContractDelta covers the session-only export (AC-01), the
// admin audit event (AC-02) and the dedicated role permission (AC-03).
func TestTASK0491ContractDelta(t *testing.T) {
	op := task0491Operation
	panel := loadPanel(t, "contracts/openapi/panel.yaml")
	node := operationNode(t, lookup(panel, "paths"), op.ID)
	security := lookup(node, "security")
	if security == nil || len(security.Content) != 1 || lookup(security.Content[0], "session") == nil {
		t.Error("admin export must accept only a session")
	}
	class, _ := permissions.OperationClass(op.ID)
	if access, _ := permissions.ClassAccess(class, permissions.CredentialAuthenticated); access != permissions.AccessSudo {
		t.Errorf("admin export access = %s, want sudo", access)
	}
	success := lookup(lookup(node, "responses"), "200")
	body := lookup(lookup(lookup(success, "content"), "application/json"), "schema")
	if ref, _ := stringValue(lookup(body, "$ref")); ref != componentPrefix+"AccountExport" {
		t.Errorf("admin export schema = %q, want AccountExport", ref)
	}
	schemas := lookup(lookup(panel, "components"), "schemas")
	for _, marker := range []struct{ schema, field string }{
		{"AccountExport", "ip_redacted"},
		{"ApiKey", "allowed_ips_redacted"},
	} {
		schema := lookup(schemas, marker.schema)
		field := lookup(lookup(schema, "properties"), marker.field)
		kind, _ := stringValue(lookup(field, "type"))
		enum := lookup(field, "enum")
		if kind != "boolean" || enum == nil || len(enum.Content) != 1 || enum.Content[0].Tag != "!!bool" || enum.Content[0].Value != "true" ||
			slices.Contains(names(lookup(schema, "required")), marker.field) {
			t.Errorf("%s.%s must be optional and permit only true", marker.schema, marker.field)
		}
	}
	key := lookup(schemas, "ApiKey")
	allowlist := lookup(lookup(key, "properties"), "allowed_ips")
	if kind, _ := stringValue(lookup(allowlist, "type")); kind != "array" || !slices.Contains(names(lookup(key, "required")), "allowed_ips") {
		t.Error("ApiKey.allowed_ips must remain a required array")
	}
	headers := lookup(success, "headers")
	if ref, _ := stringValue(lookup(lookup(headers, "Content-Disposition"), "$ref")); ref != "#/components/headers/AccountExportContentDisposition" {
		t.Errorf("admin export attachment header = %q", ref)
	}
	codes, _ := apierrors.OperationErrors(op.ID)
	for _, code := range []apierrors.Code{apierrors.Forbidden, apierrors.ApiKeyNotAllowed, apierrors.SudoRequired, apierrors.NotFound, apierrors.RateLimited, apierrors.TargetNotDominated, apierrors.NotImplemented} {
		if !slices.Contains(codes, code) {
			t.Errorf("admin export is missing %s", code)
		}
	}
	permission, ok := permissions.Describe(op.Permission)
	if !ok || permission.Scope != permissions.AdminScope || permission.NodeScoped || len(permission.Implies) != 0 ||
		!slices.Equal(permission.GrantableTo, []permissions.GrantTarget{permissions.AdminRole}) || permission.DescriptionEN == "" || permission.DescriptionDE == "" {
		t.Errorf("admin export permission: %+v", permission)
	}
	event, ok := activity.Describe(activity.AdminUserDataExport)
	if !ok || event.Scope != "admin" || event.EmittedBy != "panel/auth" || !slices.Equal(event.Subjects, []string{"user"}) ||
		len(event.Properties) != 0 || event.Webhook || event.Mail != "" || event.NodeAllowed || event.TestOnly {
		t.Errorf("admin export event: %+v", event)
	}
}
