// The handlers of an admin's actions on another user's preferences, keys,
// identities, reset mail and servers (TASK-0545). They parse strictly and call
// admin.Users; nothing here decides a permission.

package http

import (
	"net/http"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/admin"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// userAction runs one action of the request's admin and answers status without
// a body.
func (h *Handlers) userAction(w http.ResponseWriter, r *http.Request, status int, do func(svc *admin.Users, actor auth.AdminActor, subj authz.Subject) error) {
	svc := h.usersSvc(w, r)
	if svc == nil {
		return
	}
	actor, ok := h.actor(w, r)
	if !ok {
		return
	}
	if err := do(svc, actor, authz.SubjectFrom(r.Context())); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(status)
}

// userRead runs one read of the request's admin and answers its document,
// which no cache may keep.
func (h *Handlers) userRead(w http.ResponseWriter, r *http.Request, read func(svc *admin.Users, actor auth.AdminActor, subj authz.Subject) (any, error)) {
	svc := h.usersSvc(w, r)
	if svc == nil {
		return
	}
	actor, ok := h.actor(w, r)
	if !ok {
		return
	}
	out, err := read(svc, actor, authz.SubjectFrom(r.Context()))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, out)
}

// UpdateAdminUserPreferences implements PATCH
// /api/application/users/{user_id}/preferences (admin.users.preferences).
func (h *Handlers) UpdateAdminUserPreferences(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID) {
	if !h.allow(w, r, permissions.AdminUsersPreferences) {
		return
	}
	h.userRead(w, r, func(svc *admin.Users, actor auth.AdminActor, subj authz.Subject) (any, error) {
		obj, err := jsonbody.Read(r)
		if err != nil {
			return nil, err
		}
		in, err := ParseAdminUserPreferences(obj)
		if err != nil {
			return nil, err
		}
		u, err := svc.SetPreferences(r.Context(), actor, subj, userID, in)
		if err != nil {
			return nil, err
		}
		return adminUserJSON(u), nil
	})
}

// ParseAdminUserPreferences reads AdminUserPreferencesUpdate strictly (types
// and shapes; the auth owner checks the values).
func ParseAdminUserPreferences(obj jsonbody.Object) (auth.AdminPreferences, error) {
	var f jsonbody.Fields
	var in auth.AdminPreferences
	f.Only("", obj, "timezone", "language")
	if tz, ok := f.String("", obj, "timezone", false); ok {
		in.Timezone = &tz
	}
	if lang, ok := f.String("", obj, "language", false); ok {
		in.Language = &lang
	}
	if err := f.Err(); err != nil {
		return auth.AdminPreferences{}, err
	}
	return in, nil
}

// ListAdminUserApiKeys implements GET
// /api/application/users/{user_id}/api-keys (admin.users.api_keys_read).
func (h *Handlers) ListAdminUserApiKeys(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID, params openapi.ListAdminUserApiKeysParams) {
	h.userRead(w, r, func(svc *admin.Users, actor auth.AdminActor, subj authz.Subject) (any, error) {
		after, n, err := page.Params(params.Limit, params.Cursor, ids.Key)
		if err != nil {
			return nil, err
		}
		list, err := svc.APIKeys(r.Context(), actor, subj, userID, after, n)
		if err != nil {
			return nil, err
		}
		out := openapi.AdminUserApiKeyList{Data: make([]openapi.AdminUserApiKey, 0, len(list))}
		for _, k := range list {
			out.Data = append(out.Data, openapi.AdminUserApiKey{Id: k.ID, Kind: openapi.AdminUserApiKeyKind(k.Kind), Description: k.Description,
				ExpiresAt: utc(k.ExpiresAt), LastUsedAt: utc(k.LastUsedAt), CreatedAt: k.CreatedAt.UTC()})
		}
		if len(list) == n {
			out.NextCursor = page.Cursor(list[len(list)-1].ID)
		}
		return out, nil
	})
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// DeleteAdminUserApiKey implements DELETE
// /api/application/users/{user_id}/api-keys/{key_id}
// (admin.users.api_keys_delete, sudo).
func (h *Handlers) DeleteAdminUserApiKey(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID, keyID openapi.ApiKeyID) {
	h.userAction(w, r, http.StatusNoContent, func(svc *admin.Users, actor auth.AdminActor, subj authz.Subject) error {
		return svc.DeleteAPIKey(r.Context(), actor, subj, userID, keyID)
	})
}

// ListAdminUserSshKeys implements GET
// /api/application/users/{user_id}/ssh-keys (admin.users.ssh_keys_read).
func (h *Handlers) ListAdminUserSshKeys(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID) {
	h.userRead(w, r, func(svc *admin.Users, actor auth.AdminActor, subj authz.Subject) (any, error) {
		list, err := svc.SSHKeys(r.Context(), actor, subj, userID)
		if err != nil {
			return nil, err
		}
		out := openapi.SshKeyList{Data: make([]openapi.SshKey, 0, len(list))}
		for _, k := range list {
			out.Data = append(out.Data, openapi.SshKey{Id: k.ID, Name: k.Name, Type: openapi.SshKeyType(k.Type), Fingerprint: k.Fingerprint, CreatedAt: k.CreatedAt.UTC()})
		}
		return out, nil
	})
}

// DeleteAdminUserSshKey implements DELETE
// /api/application/users/{user_id}/ssh-keys/{ssh_key_id}
// (admin.users.ssh_keys_delete, sudo).
func (h *Handlers) DeleteAdminUserSshKey(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID, keyID openapi.SshKeyID) {
	h.userAction(w, r, http.StatusNoContent, func(svc *admin.Users, actor auth.AdminActor, subj authz.Subject) error {
		return svc.DeleteSSHKey(r.Context(), actor, subj, userID, keyID)
	})
}

// UnlinkAdminUserIdentity implements DELETE
// /api/application/users/{user_id}/identities/{idp_id}
// (admin.users.identity_unlink, sudo).
func (h *Handlers) UnlinkAdminUserIdentity(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID, idpID openapi.IdentityProviderID) {
	h.userAction(w, r, http.StatusNoContent, func(svc *admin.Users, actor auth.AdminActor, subj authz.Subject) error {
		return svc.UnlinkIdentity(r.Context(), actor, subj, userID, idpID)
	})
}

// SendAdminUserPasswordReset implements POST
// /api/application/users/{user_id}/password-reset (admin.users.password_reset,
// sudo). The answer says neither the address nor anything about the link.
func (h *Handlers) SendAdminUserPasswordReset(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID) {
	h.userAction(w, r, http.StatusAccepted, func(svc *admin.Users, actor auth.AdminActor, subj authz.Subject) error {
		return svc.SendPasswordReset(r.Context(), actor, subj, userID)
	})
}

// SetAdminUserServersSuspension implements PUT
// /api/application/users/{user_id}/servers/suspension
// (admin.users.servers_suspension and admin.servers.suspend, sudo).
func (h *Handlers) SetAdminUserServersSuspension(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID) {
	if !h.allow(w, r, permissions.AdminUsersServersSuspension) {
		return
	}
	h.userAction(w, r, http.StatusNoContent, func(svc *admin.Users, actor auth.AdminActor, subj authz.Subject) error {
		obj, err := jsonbody.Read(r)
		if err != nil {
			return err
		}
		var f jsonbody.Fields
		f.Only("", obj, "suspended")
		suspended, ok := obj["suspended"].(bool)
		if !ok {
			f.Add("/suspended", apierrors.ValidationFailed)
		}
		if err := f.Err(); err != nil {
			return err
		}
		return svc.SetServersSuspension(r.Context(), actor, subj, userID, suspended)
	})
}
