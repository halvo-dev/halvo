package http

import (
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Mounts (SPEC-0011 D15–D17, D19, D29, D32, D47(4), D47(5); TASK-0106).
// Every write decides its permission in the service before it changes
// anything (S-01); the bodies are read strictly.

// MountJSON renders a mount for admin.mounts.read holders.
func MountJSON(m infra.Mount) openapi.Mount {
	out := openapi.Mount{Id: m.ID, Name: m.Name, Description: m.Description, SourcePath: m.SourcePath, TargetPath: m.TargetPath,
		ReadOnly: m.ReadOnly, UserMountable: m.UserMountable, NodeIds: append([]string{}, m.NodeIDs...),
		EggIds: append([]string{}, m.EggIDs...), CreatedAt: m.CreatedAt.UTC()}
	return out
}

// ServerMountJSON renders a mount as a server sees it: never its host path, and
// of the reason why the node left it out only the code.
func ServerMountJSON(sm servers.ServerMount) openapi.ServerMount {
	out := openapi.ServerMount{MountId: sm.Mount.ID, Name: sm.Mount.Name, Description: sm.Mount.Description,
		TargetPath: sm.Mount.TargetPath, ReadOnly: sm.Mount.ReadOnly, UserMountable: sm.Mount.UserMountable, Enabled: sm.Enabled}
	if sm.SkippedReason != "" {
		reason := openapi.MountSkippedReason(sm.SkippedReason)
		out.SkippedReason = &reason
	}
	return out
}

func serverMountList(list []servers.ServerMount) openapi.ServerMountList {
	out := openapi.ServerMountList{Data: make([]openapi.ServerMount, 0, len(list))}
	for _, sm := range list {
		out.Data = append(out.Data, ServerMountJSON(sm))
	}
	return out
}

// parseMount reads a MountCreate (create) or MountUpdate strictly.
func parseMount(obj jsonbody.Object, create bool) (infra.MountInput, error) {
	var f jsonbody.Fields
	f.Only("", obj, "name", "description", "source_path", "target_path", "read_only", "user_mountable", "node_ids", "egg_ids")
	if !create && len(obj) == 0 {
		f.Add("", apierrors.ValidationFailed) // minProperties: 1
	}
	var in infra.MountInput
	str := func(name string, required bool) *string {
		if v, ok := f.String("", obj, name, required); ok {
			return &v
		}
		return nil
	}
	in.Name = str("name", create)
	in.Description = str("description", false)
	in.SourcePath = str("source_path", create)
	in.TargetPath = str("target_path", create)
	for name, dst := range map[string]**bool{"read_only": &in.ReadOnly, "user_mountable": &in.UserMountable} {
		if _, present := obj[name]; present {
			b := boolMember(&f, "", obj, name)
			*dst = &b
		}
	}
	for name, dst := range map[string]**[]string{"node_ids": &in.NodeIDs, "egg_ids": &in.EggIDs} {
		if _, present := obj[name]; !present {
			continue
		}
		arr, ok := obj[name].([]any)
		if !ok {
			f.Add("/"+name, apierrors.ValidationFailed)
			continue
		}
		list := make([]string, 0, len(arr))
		for i, v := range arr {
			s, ok := v.(string)
			if !ok {
				f.Add(jsonbody.Pointer("/"+name, itoa(i)), apierrors.ValidationFailed)
				continue
			}
			list = append(list, s)
		}
		*dst = &list
	}
	return in, f.Err()
}

// ListMounts implements GET /api/application/mounts.
func (h *Handlers) ListMounts(w http.ResponseWriter, r *http.Request, params openapi.ListMountsParams) {
	after, limit, err := page.Params(params.Limit, params.Cursor, ids.Mount)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	list, err := h.svc.ListMounts(r.Context(), authz.SubjectFrom(r.Context()), after, limit+1)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.MountList{Data: make([]openapi.Mount, 0, min(len(list), limit))}
	if len(list) > limit {
		list = list[:limit]
		out.NextCursor = page.Cursor(list[len(list)-1].ID)
	}
	for _, m := range list {
		out.Data = append(out.Data, MountJSON(m))
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// CreateMount implements POST /api/application/mounts.
func (h *Handlers) CreateMount(w http.ResponseWriter, r *http.Request) {
	if !h.adminFirst(w, r, permissions.AdminMountsManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := parseMount(obj, true)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	m, err := h.svc.CreateMount(r.Context(), authz.SubjectFrom(r.Context()), in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusCreated, MountJSON(m))
}

// GetMount implements GET /api/application/mounts/{mount_id}.
func (h *Handlers) GetMount(w http.ResponseWriter, r *http.Request, mountID openapi.MountID) {
	m, err := h.svc.GetMount(r.Context(), authz.SubjectFrom(r.Context()), mountID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, MountJSON(m))
}

// UpdateMount implements PATCH /api/application/mounts/{mount_id}.
func (h *Handlers) UpdateMount(w http.ResponseWriter, r *http.Request, mountID openapi.MountID) {
	if !h.adminFirst(w, r, permissions.AdminMountsManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := parseMount(obj, false)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	m, err := h.svc.UpdateMount(r.Context(), authz.SubjectFrom(r.Context()), mountID, in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, MountJSON(m))
}

// DeleteMount implements DELETE /api/application/mounts/{mount_id}.
func (h *Handlers) DeleteMount(w http.ResponseWriter, r *http.Request, mountID openapi.MountID) {
	if err := h.svc.DeleteMount(r.Context(), authz.SubjectFrom(r.Context()), mountID); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListAdminServerMounts implements GET /api/application/servers/{server_id}/mounts.
func (h *Handlers) ListAdminServerMounts(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	list, err := h.svc.ListAdminServerMounts(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, serverMountList(list))
}

// SetServerMounts implements PUT /api/application/servers/{server_id}/mounts.
func (h *Handlers) SetServerMounts(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	if !h.adminFirst(w, r, permissions.AdminMountsManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "mount_ids")
	var in servers.MountsInput
	if _, present := obj["mount_ids"]; !present {
		f.Add("/mount_ids", apierrors.ValidationFailed)
	} else {
		in.MountIDs = allocIDsOf(&f, obj, "mount_ids", ids.Mount, infra.MaxServerMounts)
		seen := map[string]bool{}
		for i, id := range in.MountIDs {
			if seen[id] {
				f.Add(jsonbody.Pointer("/mount_ids", itoa(i)), apierrors.ValidationFailed) // uniqueItems
			}
			seen[id] = true
		}
	}
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if in.MountIDs == nil {
		in.MountIDs = []string{}
	}
	list, err := h.svc.SetServerMounts(r.Context(), authz.SubjectFrom(r.Context()), serverID, in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, serverMountList(list))
}

// ListServerMounts implements GET /api/client/servers/{server_id}/mounts.
func (h *Handlers) ListServerMounts(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	list, err := h.svc.ListServerMounts(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, serverMountList(list))
}

// SetServerMount implements PUT /api/client/servers/{server_id}/mounts/{mount_id}.
func (h *Handlers) SetServerMount(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, mountID openapi.MountID) {
	if !h.clientFirst(w, r, serverID, permissions.ServerMountsUpdate) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "enabled")
	var enabled bool
	if _, present := obj["enabled"]; !present {
		f.Add("/enabled", apierrors.ValidationFailed)
	} else {
		enabled = boolMember(&f, "", obj, "enabled")
	}
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	sm, err := h.svc.SetServerMount(r.Context(), authz.SubjectFrom(r.Context()), serverID, mountID, enabled)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, ServerMountJSON(sm))
}
