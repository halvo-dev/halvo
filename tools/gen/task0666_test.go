package main

import (
	"slices"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
)

// task0666Operations pins the one operation of TASK-0666.
var task0666Operations = []spec0011Operation{
	{ID: "listAdminUserIdentities", Method: "GET", Path: "/api/application/users/{user_id}/identities", Authenticated: true, Permission: "admin.users.identity_unlink", Class: "account_read", Status: 200, Response: "AdminUserIdentityList", Errors: []apierrors.Code{
		"account_suspended", "api_key_not_allowed", "bad_request", "forbidden", "internal", "maintenance", "mfa_required", "not_found", "rate_limited", "target_not_dominated", "unauthorized", "validation_failed",
	}},
}

// The list of a user's sign-in providers needs a session and the permission of
// the unlink that it is for. It names the provider and the time of linking, and
// nothing that the provider says about the user.
//
// Task: TASK-0666 AC-01 AC-02
func TestTASK0666Identities(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	for _, entry := range task0666Operations {
		op := lookup(lookup(paths, entry.Path), strings.ToLower(entry.Method))
		requireTask0509Value(t, op, "operationId", entry.ID)
		requireTask0509Value(t, op, "x-halvo-permission", string(entry.Permission))
		requireTask0509Value(t, op, "x-halvo-access", entry.Class)
		requireTask0509Value(t, op, "x-halvo-transfer", "allowed")
		if security := lookup(op, "security"); security == nil || len(security.Content) != 1 || lookup(security.Content[0], "session") == nil {
			t.Errorf("%s accepts more than a session", entry.ID)
		}
		success := lookup(lookup(op, "responses"), "200")
		requireTask0509Value(t, lookup(lookup(lookup(success, "content"), "application/json"), "schema"), "$ref", componentPrefix+entry.Response)
		if class, _ := permissions.OperationClass(entry.ID); class != permissions.ClassAccountRead {
			t.Errorf("%s class %s", entry.ID, class)
		}
		if codes, _ := apierrors.OperationErrors(entry.ID); !slices.Equal(codes, entry.Errors) {
			t.Errorf("%s errors = %v, want %v", entry.ID, codes, entry.Errors)
		}
	}
	unlink := lookup(lookup(paths, "/api/application/users/{user_id}/identities/{idp_id}"), "delete")
	requireTask0509Value(t, unlink, "x-halvo-permission", string(task0666Operations[0].Permission))
	closedObject(t, schemas, "AdminUserIdentity", "id idp_id idp_name kind created_at", "id idp_id idp_name kind created_at")
	closedObject(t, schemas, "AdminUserIdentityList", "data", "data")
}

// The picture fields are optional and say so: a panel before TASK-0548 leaves
// them out. AvatarUrl says it for avatar_url (TestTASK0514AvatarShapes).
//
// Task: TASK-0666 AC-01
func TestTASK0666AvatarFields(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	uploads := map[string][]string{"Account": {"avatar_upload_enabled", "has_uploaded_avatar"}, "AdminUser": {"has_uploaded_avatar"}}
	requireTask0511Optional(t, schemas, uploads)
	requireTask0511Optional(t, schemas, map[string][]string{"UserDirectoryEntry": {"avatar_url"}})
	for schema, fields := range uploads {
		for _, field := range fields {
			requireTask0509Value(t, lookup(lookup(lookup(schemas, schema), "properties"), field), "type", "boolean")
			requireTask0511Absent(t, schemas, schema, field, "Absent from a panel without account pictures.")
		}
	}
	for i := 0; i < len(schemas.Content); i += 2 {
		schema := schemas.Content[i].Value
		for _, field := range []string{"avatar_upload_enabled", "has_uploaded_avatar"} {
			got := lookup(lookup(schemas.Content[i+1], "properties"), field) != nil
			if want := slices.Contains(uploads[schema], field); got != want {
				t.Errorf("%s has %s = %v, want %v", schema, field, got, want)
			}
		}
	}
}
