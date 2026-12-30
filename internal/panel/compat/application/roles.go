package application

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/admin"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The roles of Pelican. Only Pelican has these routes.

// ListRoles is A72.
func (h *Handler) ListRoles(ctx context.Context, call *core.Call) (core.Reply, error) {
	all, err := h.allRoles(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	page, meta, err := h.pageByNumber(ctx, call, identity.Role, keys(all), nil)
	if err != nil {
		return core.Reply{}, err
	}
	items, err := h.roleItems(ctx, call.Query.Include, pickKeys(all, page))
	return core.Reply{Body: compat.ApplicationRolePage{Data: inOrder(items, page), Meta: meta}}, err
}

// GetRole is A73.
func (h *Handler) GetRole(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Role, "role")
	if err != nil {
		return core.Reply{}, err
	}
	item, err := h.role(ctx, call, id)
	return core.Reply{Body: item}, err
}

// CreateRole is A74. The role counts on every node, as an upstream one.
func (h *Handler) CreateRole(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode(call, invalidRolePermissions, func(in compat.RoleRequest) []core.Invalid {
		if in.Permissions.Set {
			return nil
		}
		return []core.Invalid{missingValue("permissions")} // a native role holds at least one
	})
	if err != nil {
		return core.Reply{}, err
	}
	list := storedPermissions(nil, in.Permissions.Value)
	created, err := h.Roles.Create(ctx, call.Subject, authz.RoleInput{Name: &in.Name.Value, Permissions: &list})
	if err != nil {
		return core.Reply{}, refusedRole(err)
	}
	item, err := h.role(ctx, call, created.ID)
	if err != nil {
		return core.Reply{}, err
	}
	meta, err := h.resource(ctx, call, item.Attributes.ID)
	return core.Reply{Body: compat.ApplicationRoleCreated{Attributes: item.Attributes, Meta: meta}}, err
}

// UpdateRole is A75. A list of permissions replaces the names that an answer
// has for the role; what else the role holds, stays.
func (h *Handler) UpdateRole(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Role, "role")
	if err != nil {
		return core.Reply{}, err
	}
	in, err := core.Decode(call, invalidRolePermissions)
	if err != nil {
		return core.Reply{}, err
	}
	change := authz.RoleInput{Name: &in.Name.Value}
	if names, ok := in.Permissions.Get(); ok {
		// Under the lock of the role: what stays is what it holds then, not what
		// somebody else has taken from it since a read.
		change.PermissionsFrom = func(stored []string) []string {
			if list := storedPermissions(stored, names); !sameGrants(list, stored) {
				return list
			}
			return stored
		}
	}
	if _, err := h.Roles.Update(ctx, call.Subject, id, change); err != nil {
		return core.Reply{}, refusedRole(err)
	}
	item, err := h.role(ctx, call, id)
	return core.Reply{Body: item}, err
}

// DeleteRole is A76.
func (h *Handler) DeleteRole(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Role, "role")
	if err != nil {
		return core.Reply{}, err
	}
	if err := h.Roles.Delete(ctx, call.Subject, id); err != nil {
		return core.Reply{}, err
	}
	h.retire(ctx, identity.Role, id)
	return core.Reply{}, nil
}

// AssignUserRoles is A06: the user has these roles besides those they have.
func (h *Handler) AssignUserRoles(ctx context.Context, call *core.Call) (core.Reply, error) {
	return h.changeUserRoles(ctx, call, func(userID string, roleIDs []string) error {
		return h.AdminUsers.ChangeRoles(ctx, call.Subject, userID, roleIDs, nil)
	})
}

// RemoveUserRoles is A07. A role that the user does not have is no error.
func (h *Handler) RemoveUserRoles(ctx context.Context, call *core.Call) (core.Reply, error) {
	return h.changeUserRoles(ctx, call, func(userID string, roleIDs []string) error {
		return h.AdminUsers.ChangeRoles(ctx, call.Subject, userID, nil, roleIDs)
	})
}

func (h *Handler) changeUserRoles(ctx context.Context, call *core.Call, change func(userID string, roleIDs []string) error) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.User, "user")
	if err != nil {
		return core.Reply{}, err
	}
	var failed error
	var roleIDs []string
	_, err = core.Decode(call, func(in compat.UserRolesRequest) (invalid []core.Invalid) {
		found, err := h.Identity.NativeIDs(ctx, identity.Role, in.Roles.Value...)
		if err != nil {
			failed = err
			return nil
		}
		for i, number := range in.Roles.Value {
			roleID, ok := found[number]
			if !ok {
				invalid = append(invalid, unknownNumber("roles."+strconv.Itoa(i)))
			}
			roleIDs = append(roleIDs, roleID)
		}
		return invalid
	})
	if err := firstError(failed, err); err != nil {
		return core.Reply{}, err
	}
	if err := change(id, roleIDs); err != nil {
		if problem.CodeOf(err) == apierrors.ValidationFailed { // a role that was deleted meanwhile
			err = core.Refuse(unknownNumber("roles"))
		}
		return core.Reply{}, err
	}
	return h.user(ctx, call, id)
}

// refusedRole names the field of a name that another role has.
func refusedRole(err error) error {
	if errors.Is(err, authz.ErrRoleNameTaken) {
		return core.Refuse(takenValue("name"))
	}
	return core.RefuseField(err, nil)
}

// invalidRolePermissions refuses a name without a native permission, and one
// whose permission is also that of other names (compat.RolePermission.With)
// that the request does not have: the role would hold more than it was asked
// for.
func invalidRolePermissions(in compat.RoleRequest) (out []core.Invalid) {
	known := map[string]compat.RolePermission{}
	for _, p := range compat.RolePermissions() {
		known[p.Name] = p
	}
	for i, name := range in.Permissions.Value {
		field := "permissions." + strconv.Itoa(i)
		p := known[name]
		if len(p.Native) == 0 {
			out = append(out, unknownValue(field))
			continue
		}
		for _, other := range p.With {
			if !slices.Contains(in.Permissions.Value, other) {
				out = append(out, core.Invalid{Field: field, Rule: "required_with", Detail: "The " + field + " needs " + other + " as well."})
				break
			}
		}
	}
	return out
}

// missingValue refuses a request without a field that Halvo needs.
func missingValue(field string) core.Invalid {
	return core.Invalid{Field: field, Rule: "required", Detail: "The " + readable(field) + " field is required."}
}

// storedPermissions are the native permissions of a role that has stored now
// and that a request gives the names. A permission that another one implies is
// not repeated.
func storedPermissions(stored []string, names []string) []string {
	native := map[string][]permissions.Permission{}
	for _, p := range compat.RolePermissions() {
		native[p.Name] = p.Native
	}
	before := permissionList(stored)
	var replaced, wanted []permissions.Permission
	for _, name := range compat.RoleNames(before...) {
		replaced = append(replaced, native[name]...)
	}
	for _, p := range before {
		if !slices.Contains(replaced, p) {
			wanted = append(wanted, p)
		}
	}
	for _, name := range names {
		wanted = append(wanted, native[name]...)
	}
	slices.Sort(wanted)
	wanted = slices.Compact(wanted)
	out := []string{}
	for _, p := range wanted {
		implied := slices.ContainsFunc(wanted, func(other permissions.Permission) bool {
			return other != p && slices.Contains(permissions.Expand(other), p)
		})
		if !implied {
			out = append(out, string(p))
		}
	}
	return out
}

func permissionList(stored []string) []permissions.Permission {
	out := make([]permissions.Permission, len(stored))
	for i, key := range stored {
		out[i] = permissions.Permission(key)
	}
	return out
}

// sameGrants reports whether two lists give the same permissions.
func sameGrants(a, b []string) bool {
	expanded := func(list []string) []permissions.Permission {
		out := permissions.Expand(permissionList(list)...)
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(expanded(a), expanded(b))
}

// allRoles returns every role by native ID. There are at most authz.MaxRoles.
func (h *Handler) allRoles(ctx context.Context, call *core.Call) (map[string]authz.Role, error) {
	list, err := core.Walk(ctx, func(ctx context.Context, cursor string) ([]authz.Role, string, error) {
		page, err := h.Roles.List(ctx, call.Subject, cursor, authz.MaxRoles)
		if err != nil || len(page) < authz.MaxRoles {
			return page, "", err
		}
		return page, page[len(page)-1].ID, nil
	})
	out := make(map[string]authz.Role, len(list))
	for _, r := range list {
		out[r.ID] = r
	}
	return out, err
}

func (h *Handler) role(ctx context.Context, call *core.Call, id string) (compat.ApplicationRoleItem, error) {
	r, err := h.Roles.Get(ctx, call.Subject, id)
	if err != nil {
		return compat.ApplicationRoleItem{}, err
	}
	items, err := h.roleItems(ctx, call.Query.Include, map[string]authz.Role{id: r})
	return items[id], err
}

func (h *Handler) roleItems(ctx context.Context, next core.Includes, roles map[string]authz.Role) (map[string]compat.ApplicationRoleItem, error) {
	numbers, err := h.Identity.Assign(ctx, identity.Role, keys(roles)...)
	if err != nil {
		return nil, err
	}
	out := make(map[string]compat.ApplicationRoleItem, len(roles))
	for id, r := range roles {
		role := compat.ApplicationRole{ID: numbers[id].Number, Name: r.Name, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
		names, err := core.Relate(ctx, next, "permissions", func(context.Context, core.Includes) (compat.ApplicationRolePermissionList, error) {
			list := compat.ApplicationRolePermissionList{Data: []compat.ApplicationRolePermissionItem{}}
			for _, name := range compat.RoleNames(permissionList(r.Permissions)...) {
				list.Data = append(list.Data, compat.ApplicationRolePermissionItem{
					Attributes: compat.ApplicationRolePermission{Name: name, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt},
				})
			}
			return list, nil
		})
		if err != nil {
			return nil, err
		}
		if names != nil {
			role.Relationships = &compat.ApplicationRoleRelationships{Permissions: names}
		}
		out[id] = compat.ApplicationRoleItem{Attributes: role}
	}
	return out, nil
}

// rolesOf returns the roles of each of the users.
func (h *Handler) rolesOf(ctx context.Context, call *core.Call, next core.Includes, users map[string]admin.UserRecord) (map[string]compat.ApplicationRoleList, error) {
	all, err := h.allRoles(ctx, call)
	if err != nil {
		return nil, err
	}
	items, err := h.roleItems(ctx, next, all)
	if err != nil {
		return nil, err
	}
	out := make(map[string]compat.ApplicationRoleList, len(users))
	for id, u := range users {
		held := make([]string, len(u.Roles))
		for i, r := range u.Roles {
			held[i] = r.ID
		}
		data, err := pick(call, items, held, func(r compat.ApplicationRoleItem) int64 { return r.Attributes.ID })
		if err != nil {
			return nil, err
		}
		out[id] = compat.ApplicationRoleList{Data: data}
	}
	return out, nil
}

// pickKeys is the part of m with these keys.
func pickKeys[T any](m map[string]T, list []string) map[string]T {
	out := make(map[string]T, len(list))
	for _, key := range list {
		if value, ok := m[key]; ok {
			out[key] = value
		}
	}
	return out
}
