// The SPEC-0010 role handlers (TASK-0091, D1, D4, D5, D48): they replace
// the roles stubs. They check admin.roles.manage before they read a body and
// decide nothing else themselves: every permission, the grant rule, the node
// rules, the limits and the revocation are authz.Roles' (S-01).

package http

import (
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// WithRoles wires the role writer into h and returns h (app.go). Without
// it the role operations answer 501 not_implemented, as the stubs did.
func (h *Handlers) WithRoles(roles *authz.Roles) *Handlers {
	h.rolesSvc = roles
	return h
}

// roles returns the wired role writer, or answers 501 and returns nil.
func (h *Handlers) roles(w http.ResponseWriter, r *http.Request) *authz.Roles {
	if h.rolesSvc == nil {
		h.spec0010Unavailable(w, r)
	}
	return h.rolesSvc
}

// ListRoles implements GET /api/application/roles (admin.roles.read).
func (h *Handlers) ListRoles(w http.ResponseWriter, r *http.Request, params openapi.ListRolesParams) {
	svc := h.roles(w, r)
	if svc == nil {
		return
	}
	after, limit, err := page.Params(params.Limit, params.Cursor, ids.Role)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	list, err := svc.List(r.Context(), authz.SubjectFrom(r.Context()), after, limit+1)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.RoleList{Data: make([]openapi.Role, 0, min(len(list), limit))}
	if len(list) > limit {
		list = list[:limit]
		out.NextCursor = page.Cursor(list[len(list)-1].ID)
	}
	for _, role := range list {
		out.Data = append(out.Data, roleJSON(role))
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// CreateRole implements POST /api/application/roles (admin.roles.manage).
func (h *Handlers) CreateRole(w http.ResponseWriter, r *http.Request) {
	svc := h.roles(w, r)
	if svc == nil || !h.allow(w, r, permissions.AdminRolesManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseRoleInput(obj, true)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	role, err := svc.Create(r.Context(), authz.SubjectFrom(r.Context()), in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusCreated, roleJSON(role))
}

// GetRole implements GET /api/application/roles/{role_id}
// (admin.roles.read).
func (h *Handlers) GetRole(w http.ResponseWriter, r *http.Request, roleID openapi.RoleID) {
	svc := h.roles(w, r)
	if svc == nil {
		return
	}
	role, err := svc.Get(r.Context(), authz.SubjectFrom(r.Context()), roleID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, roleJSON(role))
}

// UpdateRole implements PATCH /api/application/roles/{role_id}
// (admin.roles.manage).
func (h *Handlers) UpdateRole(w http.ResponseWriter, r *http.Request, roleID openapi.RoleID) {
	svc := h.roles(w, r)
	if svc == nil || !h.allow(w, r, permissions.AdminRolesManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseRoleInput(obj, false)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	role, err := svc.Update(r.Context(), authz.SubjectFrom(r.Context()), roleID, in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, roleJSON(role))
}

// DeleteRole implements DELETE /api/application/roles/{role_id}
// (admin.roles.manage).
func (h *Handlers) DeleteRole(w http.ResponseWriter, r *http.Request, roleID openapi.RoleID) {
	svc := h.roles(w, r)
	if svc == nil {
		return
	}
	if err := svc.Delete(r.Context(), authz.SubjectFrom(r.Context()), roleID); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ParseRoleInput reads a RoleCreate (create) or RoleUpdate strictly: the
// members' types and shapes; the values are authz.Roles' to check.
func ParseRoleInput(obj jsonbody.Object, create bool) (authz.RoleInput, error) {
	var f jsonbody.Fields
	var in authz.RoleInput
	f.Only("", obj, "name", "description", "permissions", "nodes")
	if s, ok := f.String("", obj, "name", create); ok {
		in.Name = &s
	}
	if s, ok := f.String("", obj, "description", false); ok {
		in.Description = &s
	}
	if v, ok := obj["permissions"]; ok {
		list, isList := stringArray(v)
		if !isList {
			f.Add("/permissions", apierrors.ValidationFailed)
		} else {
			in.Permissions = &list
		}
	} else if create {
		f.Add("/permissions", apierrors.ValidationFailed)
	}
	if _, ok := obj["nodes"]; ok {
		if nodes, ok := f.Object("", obj, "nodes"); ok {
			f.Only("/nodes", nodes, "all", "node_ids")
			all, isBool := nodes["all"].(bool)
			if !isBool {
				f.Add("/nodes/all", apierrors.ValidationFailed)
			}
			list, isList := stringArray(nodes["node_ids"])
			if !isList {
				f.Add("/nodes/node_ids", apierrors.ValidationFailed)
			}
			in.Nodes = &authz.NodeScope{All: all, NodeIDs: list}
		}
	}
	if err := f.Err(); err != nil {
		return authz.RoleInput{}, err
	}
	return in, nil
}

// stringArray reads a JSON array of strings (an absent member is not one).
func stringArray(v any) ([]string, bool) {
	arr, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		s, ok := e.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func roleJSON(role authz.Role) openapi.Role {
	nodes := openapi.RoleNodeScope{All: role.Nodes.All, NodeIds: []openapi.NodeID{}}
	if !role.Nodes.All {
		nodes.NodeIds = append(nodes.NodeIds, role.Nodes.NodeIDs...)
	}
	perms := make([]openapi.AdminPermission, 0, len(role.Permissions))
	perms = append(perms, role.Permissions...)
	return openapi.Role{
		Id: role.ID, Name: role.Name, Description: role.Description, Permissions: perms,
		Nodes: nodes, UserCount: role.UserCount, CreatedAt: role.CreatedAt.UTC(),
	}
}
