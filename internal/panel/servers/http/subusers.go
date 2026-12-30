package http

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// Subusers (SPEC-0005 § Behavior 4) and the user directory (D23).

// SubuserJSON renders a membership without the picture: never a user ID (D52,
// T-B15).
func SubuserJSON(s authz.Subuser) openapi.Subuser {
	perms := make([]openapi.Permission, 0, len(s.Permissions))
	for _, p := range s.Permissions {
		perms = append(perms, openapi.Permission(p))
	}
	return openapi.Subuser{Id: s.ID, Email: s.Email, Permissions: perms, CreatedAt: s.CreatedAt.UTC(), UpdatedAt: s.UpdatedAt.UTC()}
}

// subusersJSON renders memberships of one server with the pictures viewer may
// see.
func (h *Handlers) subusersJSON(ctx context.Context, viewer authz.Subject, serverID string, list ...authz.Subuser) ([]openapi.Subuser, error) {
	addresses := map[string]string{}
	if h.avatars != nil {
		userIDs := make([]string, 0, len(list))
		for _, s := range list {
			userIDs = append(userIDs, s.UserID)
		}
		var err error
		if addresses, err = h.avatars(ctx, viewer, serverID, userIDs); err != nil {
			return nil, err
		}
	}
	out := make([]openapi.Subuser, 0, len(list))
	for _, s := range list {
		j := SubuserJSON(s)
		if a, ok := addresses[s.UserID]; ok {
			j.AvatarUrl = &a
		}
		out = append(out, j)
	}
	return out, nil
}

// writeSubuser answers with one membership as viewer sees it.
func (h *Handlers) writeSubuser(w http.ResponseWriter, r *http.Request, viewer authz.Subject, serverID string, s authz.Subuser) {
	list, err := h.subusersJSON(r.Context(), viewer, serverID, s)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, list[0])
}

// parsePermissions reads the permissions member: an array of at most 64
// strings. Catalog, grantability and duplicates are authz's (D16).
func parsePermissions(f *jsonbody.Fields, obj jsonbody.Object) []string {
	v, present := obj["permissions"]
	list, ok := v.([]any)
	if !present || !ok || len(list) > authz.MaxSubuserPermissions {
		f.Add("/permissions", apierrors.ValidationFailed)
		return nil
	}
	out := make([]string, 0, len(list))
	for i, e := range list {
		k, ok := e.(string)
		if !ok {
			f.Add("/permissions/"+strconv.Itoa(i), apierrors.ValidationFailed)
			continue
		}
		out = append(out, k)
	}
	return out
}

// ParseSubuserCreate reads a SubuserCreateRequest strictly.
func ParseSubuserCreate(obj jsonbody.Object) (servers.SubuserCreateInput, error) {
	var f jsonbody.Fields
	var in servers.SubuserCreateInput
	f.Only("", obj, "email", "permissions")
	if email, ok := f.String("", obj, "email", true); ok {
		if n := utf8.RuneCountInString(email); n < 3 || n > 254 {
			f.Add("/email", apierrors.ValidationFailed)
		}
		in.Email = email
	}
	in.Permissions = parsePermissions(&f, obj)
	return in, f.Err()
}

// ParseSubuserUpdate reads a SubuserUpdateRequest strictly.
func ParseSubuserUpdate(obj jsonbody.Object) ([]string, error) {
	var f jsonbody.Fields
	f.Only("", obj, "permissions")
	perms := parsePermissions(&f, obj)
	return perms, f.Err()
}

// ListSubusers implements GET /api/client/servers/{server_id}/subusers.
func (h *Handlers) ListSubusers(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	subj := authz.SubjectFrom(r.Context())
	list, err := h.svc.ListSubusers(r.Context(), subj, serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	data, err := h.subusersJSON(r.Context(), subj, serverID, list...)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, openapi.SubuserList{Data: data})
}

// GetSubuser returns one membership of the requested server.
func (h *Handlers) GetSubuser(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, subuserID openapi.SubuserID) {
	subj := authz.SubjectFrom(r.Context())
	sub, err := h.svc.GetSubuser(r.Context(), subj, serverID, subuserID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeSubuser(w, r, subj, serverID, sub)
}

// CreateSubuser implements POST /api/client/servers/{server_id}/subusers.
// After the permission check the attempt is charged (D52) and every answer
// waits for the 300 ms floor from the request start, so an existing and an
// unknown email look the same in status, body shape and timing.
func (h *Handlers) CreateSubuser(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, params openapi.CreateSubuserParams) {
	ctx := r.Context()
	start := h.svc.Clock.Now()
	subj := authz.SubjectFrom(ctx)
	srv, err := h.svc.AdmitSubuserCreate(ctx, subj, serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	floor := func() { _ = h.svc.WaitFloor(ctx, start, servers.SubuserFloor) }
	if params.IdempotencyKey != nil && !validIdempotencyKey(*params.IdempotencyKey) {
		floor()
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/Idempotency-Key", apierrors.ValidationFailed)))
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		floor()
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseSubuserCreate(obj)
	if err != nil {
		floor()
		problem.Write(w, r, h.logger, err)
		return
	}
	// Without the picture, for an admin too: the answer must not depend on
	// whether the account existed (D52).
	res, err := h.svc.CreateSubuser(ctx, subj, srv, in, params.IdempotencyKey, func(s authz.Subuser) ([]byte, error) {
		return json.Marshal(SubuserJSON(s))
	})
	floor()
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeCreated(w, res.Body)
}

// UpdateSubuser implements PATCH /api/client/servers/{server_id}/subusers/{subuser_id}.
func (h *Handlers) UpdateSubuser(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, subuserID openapi.SubuserID) {
	if !h.clientFirst(w, r, serverID, permissions.ServerSubusersUpdate) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	perms, err := ParseSubuserUpdate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	subj := authz.SubjectFrom(r.Context())
	sub, err := h.svc.UpdateSubuser(r.Context(), subj, serverID, subuserID, perms)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeSubuser(w, r, subj, serverID, sub)
}

// DeleteSubuser implements DELETE /api/client/servers/{server_id}/subusers/{subuser_id}.
func (h *Handlers) DeleteSubuser(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, subuserID openapi.SubuserID) {
	if err := h.svc.DeleteSubuser(r.Context(), authz.SubjectFrom(r.Context()), serverID, subuserID); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
