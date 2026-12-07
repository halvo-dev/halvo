package main

import (
	"encoding/json"
	"slices"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
)

// spec0010Manifest is every SPEC-0010 operation of TASK-0090
// (testdata/spec0010-operations.json), in the spec0009Operation shape:
// route, access class, owner task, permission, every error code, success
// status and JSON body schemas.
var spec0010Manifest = func() []spec0009Operation {
	text, err := readRepositoryFile("tools/gen/testdata/spec0010-operations.json")
	if err != nil {
		panic(err)
	}
	var entries []spec0009Operation
	if err := json.Unmarshal([]byte(text), &entries); err != nil {
		panic(err)
	}
	return entries
}()

// isSpec0010Operation reports whether an operation ID is one of TASK-0090's.
func isSpec0010Operation(id string) bool {
	return slices.ContainsFunc(spec0010Manifest, func(op spec0009Operation) bool { return op.ID == id })
}

// spec0010ErrorStatuses are the codes of SPEC-0010 § Contract delta and the
// role limit TASK-0090 adds for D1's bounds.
var spec0010ErrorStatuses = map[apierrors.Code]int{
	"role_in_use": 409, "role_permission_not_held": 403, "role_limit_reached": 409,
	"target_not_dominated": 403, "logs_not_found": 404, "branding_invalid": 422,
}

// spec0010PermissionKeys are the new admin keys of § Contract delta (D2).
var spec0010PermissionKeys = []permissions.Permission{
	"admin.users.manage", "admin.roles.read", "admin.roles.manage", "admin.nodes.read", "admin.backup_targets.read",
	"admin.database_hosts.read", "admin.webhooks.read", "admin.api_keys.read", "admin.settings.read",
	"admin.health.read", "admin.logs.read",
}

// spec0010AddedErrors are the codes SPEC-0010 adds to earlier operations:
// D40 makes the setup resend a dominance-checked mutation.
var spec0010AddedErrors = map[string][]apierrors.Code{
	"resendAdminAccountSetup": {"target_not_dominated"},
}

// withSpec0010Errors adds spec0010AddedErrors to an earlier operation's
// frozen error list; withSpec0009Errors calls it, so every historical test
// that extends its frozen list sees the SPEC-0010 additions too.
func withSpec0010Errors(id string, frozen []apierrors.Code) []apierrors.Code {
	added := spec0010AddedErrors[id]
	if len(added) == 0 {
		return withSpec0011Errors(id, frozen)
	}
	codes := append(slices.Clone(frozen), added...)
	slices.Sort(codes)
	return withSpec0011Errors(id, slices.Compact(codes))
}

// withSpec0010Permission returns an earlier read operation's permission after
// the sanctioned manage → read re-annotation (D2, D3; permissionReannotations).
func withSpec0010Permission(id string, frozen permissions.Permission) permissions.Permission {
	if move, ok := permissionReannotations[id]; ok && string(frozen) == move[0] {
		return permissions.Permission(move[1])
	}
	return frozen
}

// withSpec0010Description adds the SPEC-0010 fields of § Permission
// implications to an earlier frozen catalog entry.
func withSpec0010Description(d permissions.Description) permissions.Description {
	if d.Scope != permissions.AdminScope {
		return d
	}
	row, listed := implicationRowFor(string(d.Key))
	if !listed {
		row = implicationRow{nodeScoped: readKeyNodeScoped(string(d.Key))}
	}
	d.Implies = nil
	for _, key := range row.implies {
		d.Implies = append(d.Implies, permissions.Permission(key))
	}
	d.NodeScoped = row.nodeScoped
	return d
}

// spec0010Events are the SPEC-0010 events (D21, D50) with their subjects and
// emitter: role events and assignments in authz (TASK-0091), user
// transitions in the auth.Admin services (TASK-0155, TASK-0092), health and
// logs in the admin module (TASK-0093).
var spec0010Events = map[string]struct {
	subjects  []string
	emittedBy string
}{
	"admin:role.create":         {[]string{"role"}, "panel/authz"},
	"admin:role.update":         {[]string{"role"}, "panel/authz"},
	"admin:role.delete":         {[]string{"role"}, "panel/authz"},
	"admin:user.role-assign":    {[]string{"user", "role"}, "panel/authz"},
	"admin:user.role-remove":    {[]string{"user", "role"}, "panel/authz"},
	"admin:user.update":         {[]string{"user"}, "panel/auth"},
	"admin:user.delete":         {[]string{"user"}, "panel/auth"},
	"admin:user.suspend":        {[]string{"user"}, "panel/auth"},
	"admin:user.unsuspend":      {[]string{"user"}, "panel/auth"},
	"admin:user.mfa-reset":      {[]string{"user"}, "panel/auth"},
	"admin:user.root-grant":     {[]string{"user"}, "panel/auth"},
	"admin:user.root-revoke":    {[]string{"user"}, "panel/auth"},
	"admin:logs.delete":         {[]string{}, "panel/admin"},
	"admin:health.refresh":      {[]string{}, "panel/admin"},
	"admin:health.token-rotate": {[]string{}, "panel/admin"},
}

const (
	spec0010EventCount   = 15 // len(spec0010Events), checked in TestSPEC0010ActivityDelta
	spec0010SettingCount = 11
)
