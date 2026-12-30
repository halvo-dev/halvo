// The SPEC-0010 admin user handlers (TASK-0092; D8, D9, D25, D33, D50):
// they parse the bodies strictly and call admin.Users, which calls the
// auth owner's services and authz.Roles, which decide every permission. Only
// what allows the operation at all is checked here, too, before a body is read.

package http

import (
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/admin"
	"github.com/halvo/halvo/internal/panel/auth"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// WithUsers wires the admin user management (app.go). Without it the user
// operations answer 501 not_implemented.
func (h *Handlers) WithUsers(u *admin.Users) *Handlers {
	h.users = u
	return h
}

// usersSvc returns the wired user management, or answers 501 and returns
// nil.
func (h *Handlers) usersSvc(w http.ResponseWriter, r *http.Request) *admin.Users {
	if h.users == nil {
		h.spec0010Unavailable(w, r)
	}
	return h.users
}

// actor is the auth.Admin actor of the request (its application key or
// session, TASK-0155).
func (h *Handlers) actor(w http.ResponseWriter, r *http.Request) (auth.AdminActor, bool) {
	a, ok := auth.AdminActorFrom(r.Context(), auth.Client{IP: authhttp.ClientIP(r), UserAgent: r.UserAgent()})
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
	}
	return a, ok
}

// ListUsers implements GET /api/application/users (admin.users.read;
// SPEC-0005 D23 with the D8 filters and fields). It moved here from the
// servers module (D50): this is the only implementation.
func (h *Handlers) ListUsers(w http.ResponseWriter, r *http.Request, params openapi.ListUsersParams) {
	svc := h.usersSvc(w, r)
	if svc == nil {
		return
	}
	f := admin.ListFilter{Cursor: params.Cursor, Limit: params.Limit, Suspended: params.Suspended, RootAdmin: params.RootAdmin, RoleID: params.RoleId}
	if params.Query != nil {
		f.Query = *params.Query
	}
	list, next, err := svc.List(r.Context(), authz.SubjectFrom(r.Context()), f)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.UserDirectoryList{Data: make([]openapi.UserDirectoryEntry, 0, len(list)), NextCursor: next}
	for _, u := range list {
		suspended := u.Suspended
		roles := roleRefs(u.Roles)
		out.Data = append(out.Data, openapi.UserDirectoryEntry{
			Id: u.ID, Username: u.Username, Email: u.Email, RootAdmin: u.RootAdmin, SetupPending: u.SetupPending,
			CreatedAt: u.CreatedAt.UTC(), Suspended: &suspended, Roles: &roles, AvatarUrl: avatarURL(u.AvatarURL),
		})
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// GetAdminUser implements GET /api/application/users/{user_id}
// (admin.users.read).
func (h *Handlers) GetAdminUser(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID) {
	svc := h.usersSvc(w, r)
	if svc == nil {
		return
	}
	u, err := svc.Get(r.Context(), authz.SubjectFrom(r.Context()), userID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, adminUserJSON(u))
}

// GetAdminUserByExternalID resolves an exact billing ID.
func (h *Handlers) GetAdminUserByExternalID(w http.ResponseWriter, r *http.Request, externalID string) {
	svc := h.usersSvc(w, r)
	if svc == nil {
		return
	}
	u, err := svc.GetByExternalID(r.Context(), authz.SubjectFrom(r.Context()), externalID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, adminUserJSON(u))
}

// CreateAdminUser implements POST /api/application/users
// (admin.users.manage; the account through auth.Admin.Create, TASK-0181).
func (h *Handlers) CreateAdminUser(w http.ResponseWriter, r *http.Request) {
	svc := h.usersSvc(w, r)
	if svc == nil {
		return
	}
	if svc.Accounts == nil {
		// The contract stub until auth.Admin.Create (TASK-0181) is wired.
		h.spec0010Unavailable(w, r)
		return
	}
	actor, ok := h.actor(w, r)
	if !ok || !h.allow(w, r, permissions.AdminUsersManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, roles, err := ParseAdminUserCreate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	u, err := svc.Create(r.Context(), actor, authz.SubjectFrom(r.Context()), in, roles)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusCreated, adminUserJSON(u))
}

// UpdateAdminUser implements PATCH /api/application/users/{user_id}
// (admin.users.manage, dominance through the auth owner).
func (h *Handlers) UpdateAdminUser(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID) {
	svc := h.usersSvc(w, r)
	if svc == nil {
		return
	}
	actor, ok := h.actor(w, r)
	if !ok || !h.allow(w, r, permissions.AdminUsersManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseAdminUserUpdate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	u, err := svc.Update(r.Context(), actor, authz.SubjectFrom(r.Context()), userID, in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, adminUserJSON(u))
}

// DeleteAdminUser implements DELETE /api/application/users/{user_id}
// (auth.Admin.Delete).
func (h *Handlers) DeleteAdminUser(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID) {
	svc := h.usersSvc(w, r)
	if svc == nil {
		return
	}
	actor, ok := h.actor(w, r)
	if !ok {
		return
	}
	if err := svc.Delete(r.Context(), actor, authz.SubjectFrom(r.Context()), userID); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DeleteAdminUserAvatar implements DELETE
// /api/application/users/{user_id}/avatar (auth.Admin.RemoveAvatar).
func (h *Handlers) DeleteAdminUserAvatar(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID) {
	h.userAction(w, r, http.StatusNoContent, func(svc *admin.Users, actor auth.AdminActor, subj authz.Subject) error {
		return svc.DeleteAvatar(r.Context(), actor, subj, userID)
	})
}

// ResetAdminUserMfa implements POST /api/application/users/{user_id}/mfa/reset
// (auth.Admin.ResetMFA: a session in sudo mode; an application key is 403
// api_key_not_allowed, TASK-0090 F6).
func (h *Handlers) ResetAdminUserMfa(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID) {
	svc := h.usersSvc(w, r)
	if svc == nil {
		return
	}
	actor, ok := h.actor(w, r)
	if !ok {
		return
	}
	if err := svc.ResetMFA(r.Context(), actor, authz.SubjectFrom(r.Context()), userID); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// SetAdminUserRoot implements PUT /api/application/users/{user_id}/root
// (auth.Admin.SetRoot: a human root admin in sudo mode).
func (h *Handlers) SetAdminUserRoot(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID) {
	svc := h.usersSvc(w, r)
	if svc == nil {
		return
	}
	actor, ok := h.actor(w, r)
	if !ok || !h.allow(w, r, permissions.AdminUsersManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "root_admin")
	root, isBool := obj["root_admin"].(bool)
	if !isBool {
		f.Add("/root_admin", apierrors.ValidationFailed)
	}
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	u, err := svc.SetRoot(r.Context(), actor, authz.SubjectFrom(r.Context()), userID, root)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, adminUserJSON(u))
}

// ParseAdminUserCreate reads AdminUserCreate strictly (types and shapes;
// the values are the auth owner's and authz's to check).
func ParseAdminUserCreate(obj jsonbody.Object) (admin.NewAccount, []string, error) {
	var f jsonbody.Fields
	var in admin.NewAccount
	f.Only("", obj, "username", "email", "password", "role_ids", "external_id", "is_managed_externally", "first_name", "last_name")
	in.AdminIdentityUpdate = parseIdentity(&f, obj)
	in.Username, _ = f.String("", obj, "username", true)
	in.Email, _ = f.String("", obj, "email", true)
	if pw, ok := f.String("", obj, "password", false); ok {
		s := secret.New(pw)
		in.Password = &s
	}
	var roles []string
	if v, ok := obj["role_ids"]; ok {
		list, isList := stringArray(v)
		if !isList {
			f.Add("/role_ids", apierrors.ValidationFailed)
		}
		roles = list
	}
	if err := f.Err(); err != nil {
		return admin.NewAccount{}, nil, err
	}
	return in, roles, nil
}

// ParseAdminUserUpdate reads AdminUserUpdate strictly: at least one field.
func ParseAdminUserUpdate(obj jsonbody.Object) (admin.Update, error) {
	var f jsonbody.Fields
	var in admin.Update
	f.Only("", obj, "username", "email", "email_verified", "password", "role_ids", "suspended",
		"external_id", "is_managed_externally", "first_name", "last_name")
	in.AdminIdentityUpdate = parseIdentity(&f, obj)
	if len(obj) == 0 {
		f.Add("", apierrors.ValidationFailed)
	}
	if s, ok := f.String("", obj, "username", false); ok {
		in.Username = &s
	}
	if s, ok := f.String("", obj, "email", false); ok {
		in.Email = &s
	}
	if s, ok := f.String("", obj, "password", false); ok {
		pw := secret.New(s)
		in.Password = &pw
	}
	for name, dst := range map[string]**bool{"email_verified": &in.EmailVerified, "suspended": &in.Suspended} {
		v, present := obj[name]
		if !present {
			continue
		}
		b, isBool := v.(bool)
		if !isBool {
			f.Add("/"+name, apierrors.ValidationFailed)
			continue
		}
		*dst = &b
	}
	if v, ok := obj["role_ids"]; ok {
		list, isList := stringArray(v)
		if !isList {
			f.Add("/role_ids", apierrors.ValidationFailed)
		} else {
			in.RoleIDs = &list
		}
	}
	if err := f.Err(); err != nil {
		return admin.Update{}, err
	}
	return in, nil
}

func parseIdentity(f *jsonbody.Fields, obj jsonbody.Object) auth.AdminIdentityUpdate {
	var in auth.AdminIdentityUpdate
	if v, present := obj["external_id"]; present {
		in.ExternalIDSet = true
		if v != nil {
			if id, ok := f.String("", obj, "external_id", false); ok {
				in.ExternalID = &id
			}
		}
	}
	if v, present := obj["is_managed_externally"]; present {
		if managed, ok := v.(bool); ok {
			in.IsManagedExternally = &managed
		} else {
			f.Add("/is_managed_externally", apierrors.ValidationFailed)
		}
	}
	if name, ok := f.String("", obj, "first_name", false); ok {
		in.FirstName = &name
	}
	if name, ok := f.String("", obj, "last_name", false); ok {
		in.LastName = &name
	}
	return in
}

func roleRefs(roles []authz.RoleRef) []openapi.RoleRef {
	out := make([]openapi.RoleRef, 0, len(roles))
	for _, r := range roles {
		out = append(out, openapi.RoleRef{Id: r.ID, Name: r.Name})
	}
	return out
}

func adminUserJSON(u admin.User) openapi.AdminUser {
	var suspendedAt *openapi.NullableDateTime
	if u.SuspendedAt != nil {
		t := u.SuspendedAt.UTC()
		suspendedAt = &t
	}
	return openapi.AdminUser{
		Id: u.ID, Username: u.Username, Email: u.Email, EmailVerified: u.EmailVerified, RootAdmin: u.RootAdmin,
		ExternalId: u.ExternalID, IsManagedExternally: &u.IsManagedExternally, FirstName: &u.FirstName, LastName: &u.LastName,
		Suspended: u.SuspendedAt != nil, SuspendedAt: suspendedAt, SetupPending: u.SetupPending, HasPassword: u.HasPassword,
		MfaEnabled: u.MFAEnabled, Roles: roleRefs(u.Roles), CreatedAt: u.CreatedAt.UTC(),
		AvatarUrl: avatarURL(u.AvatarURL), HasUploadedAvatar: u.HasUploadedAvatar,
		Language: (*openapi.AdminUserLanguage)(u.Language), Timezone: u.Timezone,
	}
}

// avatarURL is the avatar_url of a user, nil without a picture.
func avatarURL(address string) *openapi.AvatarUrl {
	if address == "" {
		return nil
	}
	return &address
}
